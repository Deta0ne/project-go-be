package service

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Deta0ne/project-go-be/internal/domain"
	"github.com/Deta0ne/project-go-be/internal/realtime"
	"github.com/oklog/ulid/v2"
)

type ChatService struct {
	messages domain.MessageRepository
	members  domain.MembershipRepository
	users    domain.UserRepository
	hub      *realtime.Hub
	agent    domain.AgentNotifier
	handle   string
	agentID  string
}

type userDisplay struct {
	email    string
	username string
}

func NewChatService(
	messages domain.MessageRepository,
	members domain.MembershipRepository,
	users domain.UserRepository,
	hub *realtime.Hub,
	agent domain.AgentNotifier,
	handle string,
	agentID string,
) *ChatService {
	return &ChatService{
		messages: messages,
		members:  members,
		users:    users,
		hub:      hub,
		agent:    agent,
		handle:   handle,
		agentID:  agentID,
	}
}

// requireMembership is the authorization gate for every chat operation.
// Any member role (owner / co_owner / member) can read, write, and subscribe.
// Non-members get domain.ErrNotProjectMember; the handler flattens both
// "not a member" and "project does not exist" to 404 to avoid leaking
// project existence to outsiders.
func (s *ChatService) requireMembership(ctx context.Context, projectID, userID string) error {
	if _, err := s.members.GetRole(ctx, projectID, userID); err != nil {
		return err
	}
	return nil
}

// SendMessage validates, persists, and broadcasts a new message.
// The broadcast happens AFTER the DB commit so subscribers never see a
// message that does not exist in storage (avoids a "ghost message" race
// if the Postgres insert fails).
func (s *ChatService) SendMessage(ctx context.Context, callerID, projectID, content string) (*domain.MessageView, error) {
	if err := s.requireMembership(ctx, projectID, callerID); err != nil {
		return nil, err
	}

	content = strings.TrimSpace(content)
	if content == "" {
		return nil, domain.ErrMessageEmpty
	}
	if len(content) > domain.MessageMaxLen {
		return nil, domain.ErrMessageTooLong
	}

	msg := &domain.Message{
		ID:        ulid.Make().String(),
		ProjectID: projectID,
		UserID:    callerID,
		Content:   content,
	}
	if err := s.messages.Create(ctx, msg); err != nil {
		slog.Error("chat.send_message db_failed",
			"project_id", projectID,
			"caller_id", callerID,
			"err", err,
		)
		return nil, fmt.Errorf("send message: %w", err)
	}

	view := &domain.MessageView{
		Message: *msg,
	}
	display := s.resolveUserDisplay(ctx, callerID)
	view.UserEmail = display.email
	view.UserUsername = display.username
	s.hub.Publish(projectID, *view)

	slog.Info("chat.send_message ok",
		"project_id", projectID,
		"caller_id", callerID,
		"message_id", msg.ID,
	)
	if s.agent != nil && callerID != s.agentID && containsAgentMention(content, s.handle) {
		go s.agent.OnMention(context.Background(), callerID, view.UserEmail, projectID, *view)
	}
	return view, nil
}

// resolveUserDisplay returns the authenticated user's email and username. Fast path: the
// JWT claims already in the context (populated by auth middleware). Slow
// path: users repo lookup — only reached for non-HTTP callers (future
// tests, internal tooling) that bypass the middleware. A lookup failure
// is logged but does not fail the parent operation; an empty string flows
// through to the view and the frontend can treat it as "unknown sender".
func (s *ChatService) resolveUserDisplay(ctx context.Context, userID string) userDisplay {
	email, emailOK := domain.UserEmailFromContext(ctx)
	username, usernameOK := domain.UsernameFromContext(ctx)
	if emailOK || usernameOK {
		return userDisplay{email: email, username: username}
	}
	user, err := s.users.GetByID(ctx, userID)
	if err != nil {
		slog.Warn("chat.user_lookup_failed", "user_id", userID, "err", err)
		return userDisplay{}
	}
	return userDisplay{email: user.Email, username: user.Username}
}

func (s *ChatService) ListMessages(ctx context.Context, callerID, projectID, beforeID string, limit int) ([]domain.MessageView, error) {
	if err := s.requireMembership(ctx, projectID, callerID); err != nil {
		return nil, err
	}
	messages, err := s.messages.ListByProject(ctx, projectID, beforeID, limit)
	if err != nil {
		return nil, fmt.Errorf("list messages: %w", err)
	}
	return messages, nil
}

// DeleteMessage removes a message. Only the original author may delete it.
// Moderation by co_owner/owner is intentionally out of scope for the first
// release — see plan "Kapsam dışı".
func (s *ChatService) DeleteMessage(ctx context.Context, callerID, messageID string) error {
	msg, err := s.messages.GetByID(ctx, messageID)
	if err != nil {
		return err
	}
	// A caller might not even be a member anymore (e.g. removed from the
	// project after posting). Enforce current membership so ex-members can't
	// reach back in and mutate history.
	if err := s.requireMembership(ctx, msg.ProjectID, callerID); err != nil {
		return err
	}
	if msg.UserID != callerID {
		return domain.ErrNotMessageAuthor
	}
	if err := s.messages.Delete(ctx, messageID); err != nil {
		return fmt.Errorf("delete message: %w", err)
	}
	slog.Info("chat.delete_message ok",
		"project_id", msg.ProjectID,
		"caller_id", callerID,
		"message_id", messageID,
	)
	return nil
}

// Subscribe returns a live channel of messages for a project room plus a
// cleanup function. The caller MUST call cleanup (typically via defer) so
// the hub can reclaim the slot and avoid leaking a goroutine.
func (s *ChatService) Subscribe(ctx context.Context, callerID, projectID string) (<-chan domain.MessageView, func(), error) {
	if err := s.requireMembership(ctx, projectID, callerID); err != nil {
		return nil, nil, err
	}
	ch, cancel := s.hub.Subscribe(projectID)
	return ch, cancel, nil
}

var _ domain.ChatServicer = (*ChatService)(nil)

func containsAgentMention(content, handle string) bool {
	handle = strings.TrimSpace(handle)
	if handle == "" {
		return false
	}
	return strings.Contains(strings.ToLower(content), "@"+strings.ToLower(handle))
}
