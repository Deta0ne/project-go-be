package domain

import (
	"context"
	"errors"
	"time"
)

var (
	ErrMessageNotFound  = errors.New("message not found")
	ErrMessageEmpty     = errors.New("message content is required")
	ErrMessageTooLong   = errors.New("message content exceeds maximum length")
	ErrNotMessageAuthor = errors.New("only the author can modify this message")
)

// MessageMaxLen is the hard upper bound on message content length (in bytes).
// Keeping this in domain so storage column sizing and service-layer validation
// stay in sync.
const MessageMaxLen = 4000

// Message is the persisted aggregate for a single chat message inside a project room.
// EditedAt is nil when the message has never been edited.
type Message struct {
	ID        string     `json:"id"`
	ProjectID string     `json:"project_id"`
	UserID    string     `json:"user_id"`
	Content   string     `json:"content"`
	CreatedAt time.Time  `json:"created_at"`
	EditedAt  *time.Time `json:"edited_at,omitempty"`
}

// MessageView is the read model exposed to clients. It denormalizes the
// author's email so the frontend can render a message (with sender label)
// from a single response without a second round trip to /users/{id}.
type MessageView struct {
	Message
	UserEmail    string `json:"user_email"`
	UserUsername string `json:"user_username"`
}

// MessageRepository defines persistence operations for project_messages.
// ListByProject uses keyset (cursor) pagination ordered by id DESC so that
// infinite-scroll history loads stay O(log n) regardless of room size.
type MessageRepository interface {
	Init(ctx context.Context) error
	Create(ctx context.Context, m *Message) error
	// ListByProject returns messages newest-first. If beforeID is non-empty,
	// only messages with id < beforeID are returned (cursor pagination).
	ListByProject(ctx context.Context, projectID, beforeID string, limit int) ([]MessageView, error)
	GetByID(ctx context.Context, id string) (*Message, error)
	Delete(ctx context.Context, id string) error
}

// MessagePublisher is the interface for fanning out messages to real-time subscribers.
type MessagePublisher interface {
	Publish(projectID string, msg MessageView)
}

// ChatServicer is the business contract handlers depend on.
// Subscribe returns a receive-only channel of MessageView plus a cleanup
// function the caller MUST invoke (typically via defer) to release the
// underlying hub subscription and avoid goroutine leaks.
type ChatServicer interface {
	SendMessage(ctx context.Context, callerID, projectID, content string) (*MessageView, error)
	ListMessages(ctx context.Context, callerID, projectID, beforeID string, limit int) ([]MessageView, error)
	DeleteMessage(ctx context.Context, callerID, messageID string) error
	Subscribe(ctx context.Context, callerID, projectID string) (<-chan MessageView, func(), error)
}
