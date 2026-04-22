package domain

import (
	"context"
	"errors"
	"time"
)

var (
	ErrNotProjectMember     = errors.New("user is not a member of this project")
	ErrAlreadyProjectMember = errors.New("user is already a member of this project")
	ErrLastOwner            = errors.New("project must keep at least one owner")
	ErrInvalidRole          = errors.New("invalid project role")
	ErrCannotTargetSelf     = errors.New("operation cannot target the caller")
)

// Membership represents a single user's role inside a single project.
// PrimaryKey is (ProjectID, UserID) at the storage layer.
type Membership struct {
	ProjectID string    `json:"project_id"`
	UserID    string    `json:"user_id"`
	Role      Role      `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

// MembershipRepository defines persistence operations for project_members.
// GetRole is the hot path used by every authorization check, so storage
// implementations MUST keep it to a single indexed lookup.
type MembershipRepository interface {
	Init(ctx context.Context) error
	// Add inserts a membership. Returns ErrAlreadyProjectMember on duplicate (project_id,user_id).
	Add(ctx context.Context, m *Membership) error
	// GetRole returns the caller's role on the given project. ErrNotProjectMember if absent.
	GetRole(ctx context.Context, projectID, userID string) (Role, error)
	List(ctx context.Context, projectID string) ([]Membership, error)
	// UpdateRole changes an existing membership's role.
	UpdateRole(ctx context.Context, projectID, userID string, role Role) (*Membership, error)
	Remove(ctx context.Context, projectID, userID string) error
	// CountByRole returns how many memberships in a project have the given role.
	// Used to enforce the "at least one owner" invariant.
	CountByRole(ctx context.Context, projectID string, role Role) (int, error)
}
