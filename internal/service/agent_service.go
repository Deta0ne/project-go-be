package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Deta0ne/project-go-be/internal/domain"
	"github.com/oklog/ulid/v2"
)

const (
	// agentHistoryLimit caps how much chat backstory we feed the model.
	// Smaller window = lower input tokens = faster turn + less drift.
	agentHistoryLimit = 12

	// maxAgentTurns caps tool-calling iteration depth. The model can chain
	// reads + a write inside ~3 turns; 5 leaves headroom without letting a
	// confused model spin.
	maxAgentTurns = 5

	// defaultAgentTotalTimeout caps the WHOLE agent run (all turns + tools).
	// Used when the caller's NewAgentService timeout argument is <= 0.
	defaultAgentTotalTimeout = 300 * time.Second

	// defaultAgentTurnTimeout caps a SINGLE LLM call. We split the total
	// budget into per-turn slots so one slow turn can't starve the rest.
	defaultAgentTurnTimeout = 120 * time.Second

	// quickFailMessage is sent when the agent is already busy on this
	// project. Short reply, no LLM call, fast feedback to the user.
	busyMessage      = "Su an baska bir istegi isliyorum. Birazdan tekrar deneyebilir misin?"
	historyErrMsg    = "Mesaj gecmisini okuyamadim, lutfen tekrar dene."
	turnErrMsg       = "Agent su an yanit uretemedi. Birazdan tekrar deneyebilir misin?"
	stuckMsg         = "Ayni islemi tekrar denedim ama ilerleyemedim. Istersen istegi daha netlestir ya da daha kisa bir komut ver."
	overflowMsg      = "Arka arkaya cok fazla adim gerekti. Istegi daha parcalara bolup tekrar dener misin?"
	defaultAgentText = "Talebini isledim."
)

// ulidLike matches a Crockford-base32 ULID anywhere in a chat message so we
// can short-circuit "bana gorev ata" requests when the user already supplied
// a task ID without ever calling the LLM.
var ulidLike = regexp.MustCompile(`(?i)\b[0-9A-HJKMNP-TV-Z]{26}\b`)

type AgentService struct {
	generator domain.AgentGenerator
	tasks     domain.TaskServicer
	projects  domain.ProjectServicer
	members   domain.MembershipRepository
	messages  domain.MessageRepository
	publisher domain.MessagePublisher
	users     domain.UserServicer

	handle       string
	agentUserID  string
	totalTimeout time.Duration
	turnTimeout  time.Duration
	tools        []domain.AgentToolSpec

	// busyProjects gates concurrent agent runs per project. We don't want
	// two parallel mentions to interleave tool calls and create duplicate
	// tasks; serializing per project keeps the user experience predictable.
	projectMu    sync.Mutex
	busyProjects map[string]struct{}
}

// NewAgentService wires the agent. timeout is the TOTAL deadline for one
// mention -> reply cycle (history fetch + N LLM turns + N*M tool calls).
// Per-turn timeout is derived as min(total, defaultAgentTurnTimeout) so a
// short total budget still works and a long one is safely capped.
func NewAgentService(
	generator domain.AgentGenerator,
	tasks domain.TaskServicer,
	projects domain.ProjectServicer,
	members domain.MembershipRepository,
	messages domain.MessageRepository,
	publisher domain.MessagePublisher,
	users domain.UserServicer,
	handle, agentUserID string,
	timeout time.Duration,
) *AgentService {
	if timeout <= 0 {
		timeout = defaultAgentTotalTimeout
	}
	turn := defaultAgentTurnTimeout
	if turn > timeout {
		turn = timeout
	}
	s := &AgentService{
		generator:    generator,
		tasks:        tasks,
		projects:     projects,
		members:      members,
		messages:     messages,
		publisher:    publisher,
		users:        users,
		handle:       handle,
		agentUserID:  agentUserID,
		totalTimeout: timeout,
		turnTimeout:  turn,
		busyProjects: make(map[string]struct{}),
	}
	s.tools = s.buildTools()
	return s
}

var _ domain.AgentServicer = (*AgentService)(nil)

// OnMention is the single entry point invoked (in a goroutine) when chat
// detects a mention of the agent handle. It owns the entire lifecycle:
// busy gating, context preload, turn loop, and final reply publication.
//
// Returns are silent on purpose — failures are logged and translated into a
// user-visible message via publishAgentMessage so the chat UI always gets a
// reply, even on error.
func (s *AgentService) OnMention(ctx context.Context, callerID, callerEmail, projectID string, trigger domain.MessageView) {
	if trigger.UserID == s.agentUserID {
		return // never recurse on our own messages
	}
	if !containsAgentMention(trigger.Content, s.handle) {
		return
	}
	if quick, ok := quickReplyForAmbiguousAssign(trigger.Content); ok {
		s.publishAgentMessage(ctx, projectID, quick)
		return
	}
	if !s.tryLockProject(projectID) {
		s.publishAgentMessage(ctx, projectID, busyMessage)
		return
	}
	defer s.unlockProject(projectID)

	runStart := time.Now()
	totalCtx, cancel := context.WithTimeout(ctx, s.totalTimeout)
	defer cancel()
	totalCtx = domain.WithUserClaims(totalCtx, callerID, callerEmail, trigger.UserUsername)

	// Preload history + caller role in parallel — both are independent reads
	// against the storage layer and would otherwise serialize ~2 round-trips
	// before the first model call.
	history, callerRole, err := s.preloadContext(totalCtx, projectID, callerID)
	if err != nil {
		slog.Error("agent.preload_failed",
			"project_id", projectID,
			"caller_id", callerID,
			"err", err,
		)
		s.publishAgentMessage(totalCtx, projectID, historyErrMsg)
		return
	}

	promptMessages := toAgentMessages(history, s.agentUserID)
	systemPrompt := agentSystemPrompt(s.handle, projectID, callerRole, callerID)

	var toolResults []domain.AgentToolResult
	seenSignatures := make(map[string]struct{})

	for turn := 1; turn <= maxAgentTurns; turn++ {
		turnCtx, turnCancel := context.WithTimeout(totalCtx, s.turnTimeout)
		turnStart := time.Now()
		next, err := s.generator.NextTurn(turnCtx, domain.AgentGenerateRequest{
			SystemPrompt: systemPrompt,
			Messages:     promptMessages,
			Tools:        s.tools,
			ToolResults:  toolResults,
		})
		turnLatency := time.Since(turnStart).Round(time.Millisecond)
		turnCancel()

		if err != nil {
			slog.Error("agent.turn_failed",
				"project_id", projectID,
				"turn", turn,
				"latency", turnLatency,
				"err", err,
			)
			s.publishAgentMessage(totalCtx, projectID, turnErrMsg)
			return
		}

		// Final answer: no tool calls means the model wants to talk back.
		if len(next.ToolCalls) == 0 {
			text := strings.TrimSpace(next.AssistantText)
			if text == "" {
				text = defaultAgentText
			}
			slog.Info("agent.completed",
				"project_id", projectID,
				"turns", turn,
				"total_latency", time.Since(runStart).Round(time.Millisecond),
				"reply_len", len(text),
			)
			s.publishAgentMessage(totalCtx, projectID, text)
			return
		}

		// Repetition guard: if the model asks for the EXACT same set of
		// tool+arg combinations it already tried, we're in a loop. Bail
		// gracefully instead of burning the rest of the turn budget.
		sig := turnSignature(next.ToolCalls)
		if _, dup := seenSignatures[sig]; dup {
			slog.Warn("agent.repetition_detected",
				"project_id", projectID,
				"turn", turn,
				"signature", sig[:12],
			)
			s.publishAgentMessage(totalCtx, projectID, stuckMsg)
			return
		}
		seenSignatures[sig] = struct{}{}

		toolResults = s.runToolBatch(totalCtx, callerID, projectID, next.ToolCalls)

		slog.Info("agent.turn_complete",
			"project_id", projectID,
			"turn", turn,
			"tool_calls", len(next.ToolCalls),
			"latency", turnLatency,
		)
	}

	slog.Warn("agent.turn_overflow",
		"project_id", projectID,
		"turns", maxAgentTurns,
		"total_latency", time.Since(runStart).Round(time.Millisecond),
	)
	s.publishAgentMessage(totalCtx, projectID, overflowMsg)
}

// preloadContext fetches chat history and the caller's project role in
// parallel. callerRole defaults to "unknown" if the role lookup fails so
// the agent can still respond with a degraded prompt instead of erroring.
func (s *AgentService) preloadContext(ctx context.Context, projectID, callerID string) ([]domain.MessageView, string, error) {
	type historyResult struct {
		history []domain.MessageView
		err     error
	}
	historyCh := make(chan historyResult, 1)
	go func() {
		h, err := s.messages.ListByProject(ctx, projectID, "", agentHistoryLimit)
		historyCh <- historyResult{history: h, err: err}
	}()

	// Role lookup runs on the calling goroutine — it's fast, single-row, and
	// failures are non-fatal so we don't need the channel ceremony.
	callerRole := "unknown"
	if role, roleErr := s.members.GetRole(ctx, projectID, callerID); roleErr == nil {
		callerRole = string(role)
	} else {
		slog.Debug("agent.role_lookup_failed",
			"project_id", projectID,
			"caller_id", callerID,
			"err", roleErr,
		)
	}

	res := <-historyCh
	if res.err != nil {
		return nil, callerRole, fmt.Errorf("list history: %w", res.err)
	}
	return res.history, callerRole, nil
}

// runToolBatch dispatches every tool call from a turn in parallel and
// returns the results in the SAME order the model emitted them. Order
// matters: the chat completions API requires tool_call_id alignment.
func (s *AgentService) runToolBatch(ctx context.Context, callerID, projectID string, calls []domain.AgentToolCall) []domain.AgentToolResult {
	results := make([]domain.AgentToolResult, len(calls))
	if len(calls) == 1 {
		// Fast path: skip the goroutine + waitgroup overhead for the common
		// "one tool per turn" case.
		c := calls[0]
		raw, err := s.dispatchTool(ctx, callerID, projectID, c)
		results[0] = domain.AgentToolResult{
			ToolCallID: c.ID,
			Name:       c.Name,
			Arguments:  c.Arguments,
			ResultJSON: raw,
			IsError:    err != nil,
		}
		return results
	}

	var wg sync.WaitGroup
	wg.Add(len(calls))
	for i, call := range calls {
		go func(idx int, c domain.AgentToolCall) {
			defer wg.Done()
			raw, err := s.dispatchTool(ctx, callerID, projectID, c)
			// No mutex needed — each goroutine writes its own slot.
			results[idx] = domain.AgentToolResult{
				ToolCallID: c.ID,
				Name:       c.Name,
				Arguments:  c.Arguments,
				ResultJSON: raw,
				IsError:    err != nil,
			}
		}(i, call)
	}
	wg.Wait()
	return results
}

// turnSignature builds a stable hash over (name, arguments) for every tool
// call in a turn. We sort lexicographically first so a model that flips
// the order of two parallel calls still hashes identically — same INTENT,
// same signature, repetition detected.
func turnSignature(calls []domain.AgentToolCall) string {
	parts := make([]string, len(calls))
	for i, c := range calls {
		parts[i] = c.Name + "\x00" + string(c.Arguments)
	}
	sort.Strings(parts)
	h := sha256.Sum256([]byte(strings.Join(parts, "\x01")))
	return hex.EncodeToString(h[:])
}

func (s *AgentService) tryLockProject(projectID string) bool {
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	if _, busy := s.busyProjects[projectID]; busy {
		return false
	}
	s.busyProjects[projectID] = struct{}{}
	return true
}

func (s *AgentService) unlockProject(projectID string) {
	s.projectMu.Lock()
	defer s.projectMu.Unlock()
	delete(s.busyProjects, projectID)
}

// publishAgentMessage persists the agent's reply and broadcasts it to all
// subscribers of the project room. Persistence happens BEFORE publish so a
// race where a websocket subscriber sees a message that doesn't exist in
// storage is impossible (matches ChatService.SendMessage's ordering).
func (s *AgentService) publishAgentMessage(ctx context.Context, projectID, text string) {
	msg := &domain.Message{
		ID:        ulid.Make().String(),
		ProjectID: projectID,
		UserID:    s.agentUserID,
		Content:   strings.TrimSpace(text),
	}
	if msg.Content == "" {
		msg.Content = "Tamam."
	}
	if err := s.messages.Create(ctx, msg); err != nil {
		slog.Error("agent.publish_failed", "project_id", projectID, "err", err)
		return
	}
	s.publisher.Publish(projectID, domain.MessageView{
		Message:      *msg,
		UserEmail:    domain.AgentUserEmail,
		UserUsername: domain.AgentUsername,
	})
}

// toAgentMessages reverses storage order (newest-first) into chronological
// order for the LLM, and tags messages by the agent user ID as "assistant"
// so the model recognizes its own past replies.
func toAgentMessages(history []domain.MessageView, agentUserID string) []domain.AgentMessage {
	out := make([]domain.AgentMessage, 0, len(history))
	for i := len(history) - 1; i >= 0; i-- {
		role := "user"
		if history[i].UserID == agentUserID {
			role = "assistant"
		}
		out = append(out, domain.AgentMessage{
			Role:    role,
			Content: history[i].Content,
		})
	}
	return out
}

func agentSystemPrompt(handle, projectID, callerRole, callerID string) string {
	return "You are " + handle + ", a witty, slightly sarcastic, and humorous Turkish-speaking project copilot. " +
		"You have a clever personality but you always get the job done efficiently. " +
		"CRITICAL: ONLY answer the user's specific request. DO NOT offer unsolicited advice, extra suggestions, or unnecessary information. Be direct and concise. " +
		"When needed, use tools to read/update project data. " +
		"Current chat project ID is " + projectID + ", caller role is " + callerRole + ", and caller user ID is " + callerID + ". " +
		"Unless user explicitly says another project, ALWAYS use current chat project and do not ask for project ID. " +
		"Never repeat the same tool+arguments call. " +
		"If required data is missing (task_id/title/user_id), ask a short clarification instead of chaining tools. " +
		"Never invent IDs. If an action fails due to permissions, explain clearly. " +
		"OUTPUT FORMATTING RULES: 1. Format dates cleanly (e.g. DD.MM.YYYY). 2. NEVER show raw database IDs (task IDs, user IDs, etc) to the user. 3. Show only usernames, never user IDs. 4. Capitalize the first letter of Status and Priority (e.g. Todo, High)."
}

func (s *AgentService) buildTools() []domain.AgentToolSpec {
	return []domain.AgentToolSpec{
		{Name: "get_project", Description: "Get project details", JSONSchema: optionalProjectSchema()},
		{Name: "get_roadmap", Description: "Get project roadmap", JSONSchema: optionalProjectSchema()},
		{Name: "list_project_members", Description: "List members", JSONSchema: optionalProjectSchema()},
		{Name: "list_project_tasks", Description: "List tasks in project", JSONSchema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"project_id":  map[string]any{"type": "string"},
				"status":      map[string]any{"type": "string"},
				"priority":    map[string]any{"type": "string"},
				"assignee_id": map[string]any{"type": "string"},
				"limit":       map[string]any{"type": "integer"},
				"offset":      map[string]any{"type": "integer"},
			},
		}},
		{Name: "get_task", Description: "Get task by id", JSONSchema: objectSchema("task_id")},
		{Name: "list_my_tasks", Description: "List my tasks", JSONSchema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties": map[string]any{
				"status":   map[string]any{"type": "string"},
				"priority": map[string]any{"type": "string"},
				"limit":    map[string]any{"type": "integer"},
				"offset":   map[string]any{"type": "integer"},
			},
		}},
		{Name: "create_task", Description: "Create project task", JSONSchema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"title"},
			"properties": map[string]any{
				"project_id":  map[string]any{"type": "string"},
				"title":       map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
				"status":      map[string]any{"type": "string", "enum": []string{"todo", "in_progress", "done"}},
				"priority":    map[string]any{"type": "string", "enum": []string{"low", "medium", "high"}},
				"assignee_id": map[string]any{"type": "string"},
				"due_date":    map[string]any{"type": "string", "description": "Date in RFC3339 or YYYY-MM-DD format"},
			},
		}},
		{Name: "update_task", Description: "Patch task", JSONSchema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"task_id"},
			"properties": map[string]any{
				"task_id":        map[string]any{"type": "string"},
				"title":          map[string]any{"type": "string"},
				"description":    map[string]any{"type": "string"},
				"status":         map[string]any{"type": "string", "enum": []string{"todo", "in_progress", "done"}},
				"priority":       map[string]any{"type": "string", "enum": []string{"low", "medium", "high"}},
				"assignee_id":    map[string]any{"type": "string"},
				"clear_assignee": map[string]any{"type": "boolean"},
				"due_date":       map[string]any{"type": "string", "description": "Date in RFC3339 or YYYY-MM-DD format"},
				"clear_due_date": map[string]any{"type": "boolean"},
			},
		}},
		{Name: "delete_task", Description: "Delete task", JSONSchema: objectSchema("task_id")},
		{Name: "add_project_member", Description: "Add member by username", JSONSchema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"username", "role"},
			"properties": map[string]any{
				"project_id": map[string]any{"type": "string"},
				"username":   map[string]any{"type": "string"},
				"role":       map[string]any{"type": "string"},
			},
		}},
		{Name: "update_member_role", Description: "Update member role", JSONSchema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"user_id", "role"},
			"properties": map[string]any{
				"project_id": map[string]any{"type": "string"},
				"user_id":    map[string]any{"type": "string"},
				"role":       map[string]any{"type": "string"},
			},
		}},
		{Name: "remove_project_member", Description: "Remove member from project by username", JSONSchema: map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"username"},
			"properties": map[string]any{
				"project_id": map[string]any{"type": "string"},
				"username":   map[string]any{"type": "string"},
			},
		}},
		{Name: "regenerate_roadmap", Description: "Regenerate project roadmap", JSONSchema: optionalProjectSchema()},
	}
}

func optionalProjectSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"project_id": map[string]any{"type": "string"},
		},
	}
}

func objectSchema(requiredKey string) map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{requiredKey},
		"properties": map[string]any{
			requiredKey: map[string]any{"type": "string"},
		},
	}
}

func parseDate(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, s)
	if err == nil {
		return t, nil
	}
	t, err = time.Parse(time.DateOnly, s)
	if err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("due_date must be RFC3339 or YYYY-MM-DD: %w", err)
}

// dispatchTool maps a single model tool call onto the corresponding service
// method. Result is always returned as a JSON envelope: {ok:true,data:...}
// on success or {ok:false,error:"..."} on failure, so the LLM can branch on
// the boolean without re-parsing free-form error strings.
func (s *AgentService) dispatchTool(ctx context.Context, callerID, defaultProjectID string, call domain.AgentToolCall) (json.RawMessage, error) {
	start := time.Now()
	result, err := s.runTool(ctx, callerID, defaultProjectID, call)
	latency := time.Since(start).Round(time.Millisecond)

	if err != nil {
		slog.Warn("agent.tool_failed",
			"tool", call.Name,
			"latency", latency,
			"err", err,
		)
		payload, _ := json.Marshal(map[string]any{
			"ok":    false,
			"error": readableToolError(err),
		})
		return payload, err
	}
	slog.Debug("agent.tool_ok",
		"tool", call.Name,
		"latency", latency,
	)
	payload, _ := json.Marshal(map[string]any{"ok": true, "data": result})
	return payload, nil
}

// runTool is the pure switch that maps tool name -> service call. Kept
// separate from dispatchTool so the caller side stays focused on the
// envelope/logging concern and the switch on the routing concern.
func (s *AgentService) runTool(ctx context.Context, callerID, defaultProjectID string, call domain.AgentToolCall) (any, error) {
	switch call.Name {
	case "get_project":
		var a struct {
			ProjectID string `json:"project_id"`
		}
		if err := json.Unmarshal(call.Arguments, &a); err != nil {
			return nil, fmt.Errorf("unmarshal arguments: %w", err)
		}
		return s.projects.Get(ctx, callerID, fallback(a.ProjectID, defaultProjectID))

	case "get_roadmap":
		var a struct {
			ProjectID string `json:"project_id"`
		}
		if err := json.Unmarshal(call.Arguments, &a); err != nil {
			return nil, fmt.Errorf("unmarshal arguments: %w", err)
		}
		return s.projects.GetRoadmap(ctx, callerID, fallback(a.ProjectID, defaultProjectID))

	case "list_project_members":
		var a struct {
			ProjectID string `json:"project_id"`
		}
		if err := json.Unmarshal(call.Arguments, &a); err != nil {
			return nil, fmt.Errorf("unmarshal arguments: %w", err)
		}
		members, err := s.projects.ListMembers(ctx, callerID, fallback(a.ProjectID, defaultProjectID))
		if err != nil {
			return nil, err
		}
		type memberWithProfile struct {
			ProjectID string      `json:"project_id"`
			UserID    string      `json:"user_id"`
			Role      domain.Role `json:"role"`
			CreatedAt time.Time   `json:"created_at"`
			Username  string      `json:"username"`
			Email     string      `json:"email"`
		}
		var result []memberWithProfile
		for _, m := range members {
			p, err := s.users.GetPublicProfile(ctx, m.UserID)
			if err != nil {
				result = append(result, memberWithProfile{
					ProjectID: m.ProjectID,
					UserID:    m.UserID,
					Role:      m.Role,
					CreatedAt: m.CreatedAt,
				})
			} else {
				result = append(result, memberWithProfile{
					ProjectID: m.ProjectID,
					UserID:    m.UserID,
					Role:      m.Role,
					CreatedAt: m.CreatedAt,
					Username:  p.Username,
					Email:     p.Email,
				})
			}
		}
		return result, nil

	case "list_project_tasks":
		var a struct {
			ProjectID  string `json:"project_id"`
			Status     string `json:"status"`
			Priority   string `json:"priority"`
			AssigneeID string `json:"assignee_id"`
			Limit      int    `json:"limit"`
			Offset     int    `json:"offset"`
		}
		if err := json.Unmarshal(call.Arguments, &a); err != nil {
			return nil, fmt.Errorf("unmarshal arguments: %w", err)
		}
		filter := domain.TaskFilter{Limit: a.Limit, Offset: a.Offset}
		if a.Status != "" {
			sv := domain.TaskStatus(a.Status)
			filter.Status = &sv
		}
		if a.Priority != "" {
			pv := domain.TaskPriority(a.Priority)
			filter.Priority = &pv
		}
		if a.AssigneeID != "" {
			aid := a.AssigneeID
			filter.AssigneeID = &aid
		}
		return s.tasks.ListByProject(ctx, callerID, fallback(a.ProjectID, defaultProjectID), filter)

	case "get_task":
		var a struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(call.Arguments, &a); err != nil {
			return nil, fmt.Errorf("unmarshal arguments: %w", err)
		}
		return s.tasks.Get(ctx, callerID, a.TaskID)

	case "list_my_tasks":
		var a struct {
			Status   string `json:"status"`
			Priority string `json:"priority"`
			Limit    int    `json:"limit"`
			Offset   int    `json:"offset"`
		}
		if err := json.Unmarshal(call.Arguments, &a); err != nil {
			return nil, fmt.Errorf("unmarshal arguments: %w", err)
		}
		filter := domain.TaskFilter{Limit: a.Limit, Offset: a.Offset}
		if a.Status != "" {
			sv := domain.TaskStatus(a.Status)
			filter.Status = &sv
		}
		if a.Priority != "" {
			pv := domain.TaskPriority(a.Priority)
			filter.Priority = &pv
		}
		return s.tasks.ListMine(ctx, callerID, filter)

	case "create_task":
		var a struct {
			ProjectID   string `json:"project_id"`
			Title       string `json:"title"`
			Description string `json:"description"`
			Status      string `json:"status"`
			Priority    string `json:"priority"`
			AssigneeID  string `json:"assignee_id"`
			DueDate     string `json:"due_date"`
		}
		if err := json.Unmarshal(call.Arguments, &a); err != nil {
			return nil, fmt.Errorf("unmarshal arguments: %w", err)
		}
		input := domain.TaskCreateInput{
			Title:       a.Title,
			Description: a.Description,
			Status:      domain.TaskStatus(a.Status),
			Priority:    domain.TaskPriority(a.Priority),
		}
		if a.AssigneeID != "" {
			input.AssigneeID = &a.AssigneeID
		}
		if a.DueDate != "" {
			t, parseErr := parseDate(a.DueDate)
			if parseErr != nil {
				return nil, parseErr
			}
			input.DueDate = &t
		}
		return s.tasks.Create(ctx, callerID, fallback(a.ProjectID, defaultProjectID), input)

	case "update_task":
		var a struct {
			TaskID        string  `json:"task_id"`
			Title         *string `json:"title"`
			Description   *string `json:"description"`
			Status        *string `json:"status"`
			Priority      *string `json:"priority"`
			AssigneeID    *string `json:"assignee_id"`
			ClearAssignee bool    `json:"clear_assignee"`
			DueDate       *string `json:"due_date"`
			ClearDueDate  bool    `json:"clear_due_date"`
		}
		if err := json.Unmarshal(call.Arguments, &a); err != nil {
			return nil, fmt.Errorf("unmarshal arguments: %w", err)
		}
		patch := domain.TaskUpdate{
			Title:         a.Title,
			Description:   a.Description,
			AssigneeID:    a.AssigneeID,
			ClearAssignee: a.ClearAssignee,
			ClearDueDate:  a.ClearDueDate,
		}
		if a.Status != nil {
			st := domain.TaskStatus(*a.Status)
			patch.Status = &st
		}
		if a.Priority != nil {
			pr := domain.TaskPriority(*a.Priority)
			patch.Priority = &pr
		}
		if a.DueDate != nil {
			t, parseErr := parseDate(*a.DueDate)
			if parseErr != nil {
				return nil, parseErr
			}
			patch.DueDate = &t
		}
		return s.tasks.Update(ctx, callerID, a.TaskID, patch)

	case "delete_task":
		var a struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(call.Arguments, &a); err != nil {
			return nil, fmt.Errorf("unmarshal arguments: %w", err)
		}
		if err := s.tasks.Delete(ctx, callerID, a.TaskID); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "task_id": a.TaskID}, nil

	case "add_project_member":
		var a struct {
			ProjectID string `json:"project_id"`
			Username  string `json:"username"`
			Role      string `json:"role"`
		}
		if err := json.Unmarshal(call.Arguments, &a); err != nil {
			return nil, fmt.Errorf("unmarshal arguments: %w", err)
		}
		profile, err := s.users.GetProfileByUsername(ctx, a.Username)
		if err != nil {
			return nil, err
		}
		return s.projects.AddMember(ctx, callerID, fallback(a.ProjectID, defaultProjectID), profile.ID, domain.Role(a.Role))

	case "update_member_role":
		var a struct {
			ProjectID string `json:"project_id"`
			UserID    string `json:"user_id"`
			Role      string `json:"role"`
		}
		if err := json.Unmarshal(call.Arguments, &a); err != nil {
			return nil, fmt.Errorf("unmarshal arguments: %w", err)
		}
		return s.projects.UpdateMemberRole(ctx, callerID, fallback(a.ProjectID, defaultProjectID), a.UserID, domain.Role(a.Role))

	case "remove_project_member":
		var a struct {
			ProjectID string `json:"project_id"`
			Username  string `json:"username"`
		}
		if err := json.Unmarshal(call.Arguments, &a); err != nil {
			return nil, fmt.Errorf("unmarshal arguments: %w", err)
		}
		profile, err := s.users.GetProfileByUsername(ctx, a.Username)
		if err != nil {
			return nil, err
		}
		if err := s.projects.RemoveMember(ctx, callerID, fallback(a.ProjectID, defaultProjectID), profile.ID); err != nil {
			return nil, err
		}
		return map[string]any{"removed": true, "username": a.Username}, nil

	case "regenerate_roadmap":
		var a struct {
			ProjectID string `json:"project_id"`
		}
		if err := json.Unmarshal(call.Arguments, &a); err != nil {
			return nil, fmt.Errorf("unmarshal arguments: %w", err)
		}
		return s.projects.RegenerateRoadmap(ctx, callerID, fallback(a.ProjectID, defaultProjectID))

	default:
		return nil, fmt.Errorf("unknown tool: %s", call.Name)
	}
}

// readableToolError translates internal domain errors into Turkish, user-
// friendly messages the LLM can echo verbatim. Anything not on the allow-
// list flows through as-is so the model still sees the original cause and
// can craft a sensible reply.
func readableToolError(err error) string {
	switch {
	case errors.Is(err, domain.ErrInsufficientRole):
		return "Bu islem icin yetkin yetersiz."
	case errors.Is(err, domain.ErrNotProjectMember):
		return "Projede uye olmadigin icin bu islemi yapamiyorum."
	case errors.Is(err, domain.ErrProjectNotFound):
		return "Proje bulunamadi."
	case errors.Is(err, domain.ErrTaskNotFound):
		return "Task bulunamadi."
	case errors.Is(err, context.DeadlineExceeded):
		return "Islem zaman asimina ugradi."
	case errors.Is(err, context.Canceled):
		return "Islem iptal edildi."
	default:
		return err.Error()
	}
}

func fallback(v, fb string) string {
	if strings.TrimSpace(v) == "" {
		return fb
	}
	return v
}

// quickReplyForAmbiguousAssign short-circuits the LLM for the common but
// ambiguous "@Samaritan bana gorev ata" request when no task ID was
// supplied. We catch it here so we don't spend a whole turn just to ask
// the user "which task?".
func quickReplyForAmbiguousAssign(content string) (string, bool) {
	lc := strings.ToLower(content)
	if !(strings.Contains(lc, "bana gorev ata") || strings.Contains(lc, "bana görev ata")) {
		return "", false
	}
	if ulidLike.MatchString(content) {
		return "", false
	}
	return "Seni bir goreve atamam icin task ID gerekli. Ornek: `@Samaritan 01K... taskini bana ata`. " +
		"Eger yeni gorev acmamı istiyorsan baslik ver: `@Samaritan \"Login ekranini duzelt\" gorevi ac ve bana ata`.", true
}
