package domain

import (
	"context"
	"errors"
	"time"
)

var (
	ErrProjectNotFound             = errors.New("project not found")
	ErrProjectNameEmpty            = errors.New("project name is required")
	ErrInsufficientRole            = errors.New("insufficient role")
	ErrProjectDescriptionInvalid   = errors.New("project description must be a valid JSON object")
	ErrProjectDescriptionIncomplete = errors.New("project description must include description, team and estimatedDuration")
)

// Role represents a user's role inside a single project.
// Stored as TEXT + CHECK in postgres so that adding a new role later
// is a non-breaking change at the application level.
type Role string

const (
	RoleOwner   Role = "owner"
	RoleCoOwner Role = "co_owner"
	RoleMember  Role = "member"
)

// IsValid reports whether the role string is one of the known values.
func (r Role) IsValid() bool {
	switch r {
	case RoleOwner, RoleCoOwner, RoleMember:
		return true
	default:
		return false
	}
}

// rank exposes a numeric ordering used by AtLeast checks.
// Higher rank == more privileges. Keep ordering monotonic.
func (r Role) rank() int {
	switch r {
	case RoleOwner:
		return 3
	case RoleCoOwner:
		return 2
	case RoleMember:
		return 1
	default:
		return 0
	}
}

// AtLeast returns true when the receiver has equal or higher privileges than other.
// Use in service layer authorization helpers.
func (r Role) AtLeast(other Role) bool {
	return r.rank() >= other.rank()
}

// CanManageSettings returns true when the role is allowed to update project settings or members.
// Owners and co-owners may both manage; members may not.
func (r Role) CanManageSettings() bool {
	return r == RoleOwner || r == RoleCoOwner
}

// CanDelete returns true only for the project owner.
// Co-owners explicitly cannot delete by product requirement.
func (r Role) CanDelete() bool {
	return r == RoleOwner
}

// Project is the persisted aggregate root for a project.
// Membership lives in a separate table — this struct only carries project metadata.
type Project struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// ProjectUpdate carries the optional fields a caller may patch on a project.
// nil pointer == "do not change". Empty string is a valid update value (e.g. clearing description).
type ProjectUpdate struct {
	Name        *string
	Description *string
}

// ProjectRepository defines the persistence contract for the Project aggregate.
// Implementations live in internal/storage and MUST use parameterized queries.
type ProjectRepository interface {
	Init(ctx context.Context) error
	// Create inserts the project, the creator's owner membership AND (when
	// non-nil) the AI-generated roadmap atomically in a single transaction.
	// Passing roadmap == nil keeps the project-only insert behavior.
	Create(ctx context.Context, project *Project, creatorID string, roadmap *Roadmap) error
	GetByID(ctx context.Context, id string) (*Project, error)
	// ListForUser returns every project the given user belongs to (any role), newest first.
	ListForUser(ctx context.Context, userID string, limit, offset int) ([]Project, error)
	Update(ctx context.Context, id string, patch ProjectUpdate) (*Project, error)
	Delete(ctx context.Context, id string) error
}

// ProjectServicer is the business contract handlers depend on.
type ProjectServicer interface {
	// Create returns both the persisted project and the AI-generated roadmap
	// produced as part of the same atomic flow.
	Create(ctx context.Context, callerID, name, description string) (*Project, *Roadmap, error)
	Get(ctx context.Context, callerID, projectID string) (*Project, error)
	List(ctx context.Context, callerID string, limit, offset int) ([]Project, error)
	Update(ctx context.Context, callerID, projectID string, patch ProjectUpdate) (*Project, error)
	Delete(ctx context.Context, callerID, projectID string) error

	ListMembers(ctx context.Context, callerID, projectID string) ([]Membership, error)
	AddMember(ctx context.Context, callerID, projectID, targetUserID string, role Role) (*Membership, error)
	UpdateMemberRole(ctx context.Context, callerID, projectID, targetUserID string, role Role) (*Membership, error)
	RemoveMember(ctx context.Context, callerID, projectID, targetUserID string) error

	// GetRoadmap returns the latest persisted roadmap for the project. Caller
	// must be a project member.
	GetRoadmap(ctx context.Context, callerID, projectID string) (*Roadmap, error)
	// RegenerateRoadmap re-runs the AI generation for an existing project and
	// upserts the result. Requires co_owner+ role.
	RegenerateRoadmap(ctx context.Context, callerID, projectID string) (*Roadmap, error)
}
