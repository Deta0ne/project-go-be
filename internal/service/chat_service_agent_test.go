package service

import (
	"context"
	"testing"
	"time"

	"github.com/Deta0ne/project-go-be/internal/domain"
	"github.com/Deta0ne/project-go-be/internal/realtime"
)

type chatTestMessageRepo struct{}

func (r *chatTestMessageRepo) Init(context.Context) error { return nil }
func (r *chatTestMessageRepo) Create(context.Context, *domain.Message) error { return nil }
func (r *chatTestMessageRepo) ListByProject(context.Context, string, string, int) ([]domain.MessageView, error) {
	return nil, nil
}
func (r *chatTestMessageRepo) GetByID(context.Context, string) (*domain.Message, error) {
	return nil, domain.ErrMessageNotFound
}
func (r *chatTestMessageRepo) Delete(context.Context, string) error { return nil }

type chatTestMemberRepo struct{}

func (r *chatTestMemberRepo) Init(context.Context) error { return nil }
func (r *chatTestMemberRepo) Add(context.Context, *domain.Membership) error { return nil }
func (r *chatTestMemberRepo) GetRole(context.Context, string, string) (domain.Role, error) {
	return domain.RoleMember, nil
}
func (r *chatTestMemberRepo) List(context.Context, string) ([]domain.Membership, error) { return nil, nil }
func (r *chatTestMemberRepo) UpdateRole(context.Context, string, string, domain.Role) (*domain.Membership, error) {
	return nil, nil
}
func (r *chatTestMemberRepo) Remove(context.Context, string, string) error { return nil }
func (r *chatTestMemberRepo) CountByRole(context.Context, string, domain.Role) (int, error) { return 1, nil }

type chatTestUserRepo struct{}

func (r *chatTestUserRepo) Create(context.Context, *domain.User) error { return nil }
func (r *chatTestUserRepo) GetByEmail(context.Context, string) (*domain.User, error) {
	return nil, domain.ErrUserNotFound
}
func (r *chatTestUserRepo) GetByUsername(context.Context, string) (*domain.User, error) {
	return nil, domain.ErrUserNotFound
}
func (r *chatTestUserRepo) GetByID(context.Context, string) (*domain.User, error) {
	return &domain.User{ID: "u1", Email: "u1@test.local", Username: "u1", CreatedAt: time.Now()}, nil
}
func (r *chatTestUserRepo) EnsureAgentUser(context.Context, string, string, string) error { return nil }

type spyAgentNotifier struct {
	calls int
}

func (s *spyAgentNotifier) OnMention(context.Context, string, string, string, domain.MessageView) {
	s.calls++
}

func TestChatServiceSendMessage_MentionTriggersAgent(t *testing.T) {
	agent := &spyAgentNotifier{}
	svc := NewChatService(
		&chatTestMessageRepo{},
		&chatTestMemberRepo{},
		&chatTestUserRepo{},
		realtime.NewHub(),
		agent,
		"Samaritan",
		domain.AgentUserID,
	)

	_, err := svc.SendMessage(context.Background(), "u1", "p1", "@Samaritan bir task ac")
	if err != nil {
		t.Fatalf("send message: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if agent.calls != 1 {
		t.Fatalf("expected agent to be called once, got %d", agent.calls)
	}
}

func TestChatServiceSendMessage_AgentMessageDoesNotRecurse(t *testing.T) {
	agent := &spyAgentNotifier{}
	svc := NewChatService(
		&chatTestMessageRepo{},
		&chatTestMemberRepo{},
		&chatTestUserRepo{},
		realtime.NewHub(),
		agent,
		"Samaritan",
		domain.AgentUserID,
	)

	_, err := svc.SendMessage(context.Background(), domain.AgentUserID, "p1", "@Samaritan test")
	if err != nil {
		t.Fatalf("send message: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if agent.calls != 0 {
		t.Fatalf("expected no agent recursion, got %d", agent.calls)
	}
}
