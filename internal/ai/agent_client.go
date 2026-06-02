package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/Deta0ne/project-go-be/internal/domain"
)

const (
	defaultAgentBaseURL = "https://api.openai.com/v1"
	maxAgentRespBytes   = 1 << 20 // 1 MiB cap on the wire response, defensive

	// agentMaxCompletionTokens caps the agent's output. Tool-calling turns
	// rarely need long prose; bounding the budget reduces tail latency and
	// prevents a runaway model from consuming the whole timeout window.
	agentMaxCompletionTokens = 128000

	// agentRetryAttempts: 1 = no retry, 2 = single retry. We mirror the
	// OpenAI client's "retry once on transient failure" policy. More retries
	// would conflict with the per-turn deadline budget.
	agentRetryAttempts = 2
	agentRetryBackoff  = 350 * time.Millisecond
)

// AgentClient calls the OpenAI Chat Completions API for agentic, tool-calling
// turns. Safe for concurrent use; the *http.Client + transport are reused
// across calls so TLS + HTTP/2 connections are amortized.
//
// timeout is enforced PER call as a defensive cap; the parent context (the
// service's per-turn deadline) is the primary cancellation signal so the
// service can budget multiple turns inside a larger total deadline.
type AgentClient struct {
	httpClient *http.Client
	endpoint   string
	apiKey     string
	model      string
	timeout    time.Duration
}

func NewAgentClient(apiKey, model string, timeout time.Duration) *AgentClient {
	if model == "" {
		model = "gpt-4o-mini"
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &AgentClient{
		// Reuse the same transport tuning as the roadmap client. We hit the
		// same host (api.openai.com), so sharing the connection pool would be
		// strictly better, but constructing an independent transport with the
		// same shape is fine — both are tuned for low-concurrency, single-host
		// use and stay well under provider rate limits.
		httpClient: &http.Client{Transport: newOpenAITransport()},
		endpoint:   defaultAgentBaseURL + chatEndpoint,
		apiKey:     apiKey,
		model:      model,
		timeout:    timeout,
	}
}

var _ domain.AgentGenerator = (*AgentClient)(nil)

// Wire types — only the fields we use. Temperature is intentionally omitted:
// reasoning models reject non-default values and tool-calling on chat
// completions doesn't need it tuned.
type agentChatRequest struct {
	Model               string         `json:"model"`
	Messages            []agentMessage `json:"messages"`
	Tools               []agentTool    `json:"tools,omitempty"`
	ToolChoice          string         `json:"tool_choice,omitempty"`
	MaxCompletionTokens int            `json:"max_completion_tokens,omitempty"`
}

type agentMessage struct {
	Role       string          `json:"role"`
	Content    string          `json:"content,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Name       string          `json:"name,omitempty"`
	ToolCalls  []agentToolCall `json:"tool_calls,omitempty"`
}

type agentTool struct {
	Type     string            `json:"type"`
	Function agentToolFunction `json:"function"`
}

type agentToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters"`
}

type agentToolCall struct {
	ID       string                `json:"id"`
	Type     string                `json:"type"`
	Function agentToolCallFunction `json:"function"`
}

type agentToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type agentChatResponse struct {
	Choices []struct {
		Message agentMessage `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// NextTurn issues a single chat completions call, optionally feeding back
// previous tool results, and returns the model's next step (assistant text
// and/or tool invocations).
func (c *AgentClient) NextTurn(parentCtx context.Context, req domain.AgentGenerateRequest) (*domain.AgentTurn, error) {
	// Defensive cap on top of the parent deadline. If the caller forgot to
	// set a deadline this prevents the request from hanging indefinitely;
	// otherwise the parent context's earlier deadline wins.
	ctx, cancel := context.WithTimeout(parentCtx, c.timeout)
	defer cancel()

	body, err := buildAgentRequestBody(c.model, req)
	if err != nil {
		return nil, fmt.Errorf("marshal agent request: %w", err)
	}

	rawResp, err := c.doWithRetry(ctx, body)
	if err != nil {
		return nil, err
	}

	return parseAgentResponse(rawResp)
}

// doWithRetry retries once on 429 / 5xx / transport errors inside the
// caller's deadline. Non-retryable 4xx errors (auth, schema, model) fail
// fast so the cause is visible in logs.
func (c *AgentClient) doWithRetry(ctx context.Context, body []byte) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < agentRetryAttempts; attempt++ {
		if attempt > 0 {
			slog.Warn("agent.http retry",
				"endpoint", c.endpoint,
				"attempt", attempt+1,
				"backoff", agentRetryBackoff,
				"prev_err", redactErr(lastErr),
			)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(agentRetryBackoff):
			}
		}

		callStart := time.Now()
		respBody, status, err := c.do(ctx, body)
		latency := time.Since(callStart).Round(time.Millisecond)

		if err != nil {
			lastErr = err
			// transport error (timeout, DNS, TLS, connection reset) — retry
			slog.Warn("agent.http transport_error",
				"endpoint", c.endpoint,
				"attempt", attempt+1,
				"latency", latency,
				"err", redactErr(err),
			)
			continue
		}
		if status >= 200 && status < 300 {
			slog.Debug("agent.http ok",
				"endpoint", c.endpoint,
				"status", status,
				"attempt", attempt+1,
				"latency", latency,
				"resp_bytes", len(respBody),
			)
			return respBody, nil
		}
		if status != http.StatusTooManyRequests && status < 500 {
			// 4xx (other than 429) is the model/config talking to us — no
			// retry can fix auth, schema, or invalid model.
			slog.Error("agent.http non_retryable",
				"endpoint", c.endpoint,
				"status", status,
				"attempt", attempt+1,
				"latency", latency,
				"body_preview", truncate(respBody, maxLoggedBodySize),
			)
			return nil, fmt.Errorf("agent completion status %d: %s", status, truncate(respBody, maxLoggedBodySize))
		}
		slog.Warn("agent.http retryable",
			"endpoint", c.endpoint,
			"status", status,
			"attempt", attempt+1,
			"latency", latency,
			"body_preview", truncate(respBody, maxLoggedBodySize),
		)
		lastErr = fmt.Errorf("agent completion status %d: %s", status, truncate(respBody, maxLoggedBodySize))
	}
	if lastErr == nil {
		lastErr = errors.New("agent completion failed: unknown error")
	}
	return nil, lastErr
}

func (c *AgentClient) do(ctx context.Context, body []byte) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("User-Agent", defaultUserAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	// Drain into the shared bufferPool then copy out — same pattern as the
	// OpenAI client to keep the hot path allocation-light and the buffer's
	// bytes safe to reuse after Put.
	buf := bufferPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer bufferPool.Put(buf)

	if _, err := io.Copy(buf, io.LimitReader(resp.Body, maxAgentRespBytes)); err != nil {
		return nil, resp.StatusCode, err
	}
	out := make([]byte, buf.Len())
	copy(out, buf.Bytes())
	return out, resp.StatusCode, nil
}

// buildAgentRequestBody assembles the chat completions wire payload.
// The system prompt + user/assistant transcript come first, then a single
// assistant tool_calls message followed by one "tool" message per result —
// this is the sequence the API requires when continuing a tool-calling turn.
func buildAgentRequestBody(model string, req domain.AgentGenerateRequest) ([]byte, error) {
	wireMessages := make([]agentMessage, 0, len(req.Messages)+len(req.ToolResults)+2)
	if req.SystemPrompt != "" {
		wireMessages = append(wireMessages, agentMessage{Role: "system", Content: req.SystemPrompt})
	}
	for _, m := range req.Messages {
		wireMessages = append(wireMessages, agentMessage{Role: m.Role, Content: m.Content})
	}
	if len(req.ToolResults) > 0 {
		assistantToolCalls := make([]agentToolCall, 0, len(req.ToolResults))
		for _, tr := range req.ToolResults {
			assistantToolCalls = append(assistantToolCalls, agentToolCall{
				ID:   tr.ToolCallID,
				Type: "function",
				Function: agentToolCallFunction{
					Name:      tr.Name,
					Arguments: string(tr.Arguments),
				},
			})
		}
		wireMessages = append(wireMessages, agentMessage{
			Role:      "assistant",
			ToolCalls: assistantToolCalls,
		})
		for _, tr := range req.ToolResults {
			wireMessages = append(wireMessages, agentMessage{
				Role:       "tool",
				ToolCallID: tr.ToolCallID,
				Name:       tr.Name,
				Content:    string(tr.ResultJSON),
			})
		}
	}

	tools := make([]agentTool, 0, len(req.Tools))
	for _, t := range req.Tools {
		tools = append(tools, agentTool{
			Type: "function",
			Function: agentToolFunction{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.JSONSchema,
			},
		})
	}

	return json.Marshal(agentChatRequest{
		Model:               model,
		Messages:            wireMessages,
		Tools:               tools,
		ToolChoice:          "auto",
		MaxCompletionTokens: agentMaxCompletionTokens,
	})
}

func parseAgentResponse(raw []byte) (*domain.AgentTurn, error) {
	var decoded agentChatResponse
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, fmt.Errorf("decode agent response: %w", err)
	}
	if decoded.Error != nil {
		return nil, fmt.Errorf("openai error %s: %s", decoded.Error.Type, decoded.Error.Message)
	}
	if len(decoded.Choices) == 0 {
		return nil, errors.New("agent response had no choices")
	}

	msg := decoded.Choices[0].Message
	turn := &domain.AgentTurn{AssistantText: msg.Content}
	if len(msg.ToolCalls) > 0 {
		turn.ToolCalls = make([]domain.AgentToolCall, 0, len(msg.ToolCalls))
		for _, tc := range msg.ToolCalls {
			turn.ToolCalls = append(turn.ToolCalls, domain.AgentToolCall{
				ID:        tc.ID,
				Name:      tc.Function.Name,
				Arguments: json.RawMessage(tc.Function.Arguments),
			})
		}
	}
	return turn, nil
}
