package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Deta0ne/project-go-be/internal/domain"
	"github.com/oklog/ulid/v2"
)

// requiredDescriptionFields are the keys the create payload must contain in its
// JSON-encoded description string. The downstream AI step expects these to plan
// the roadmap (project goal, team composition, estimated duration).
// Order is irrelevant; extra fields are allowed and preserved as-is.
var requiredDescriptionFields = []string{"description", "team", "estimatedDuration"}

const (
	projectNameMaxLen        = 120
	projectDescriptionMaxLen = 2000
)

type ProjectService struct {
	projects domain.ProjectRepository
	members  domain.MembershipRepository
}

func NewProjectService(projects domain.ProjectRepository, members domain.MembershipRepository) *ProjectService {
	return &ProjectService{projects: projects, members: members}
}

// requireRoleAtLeast is the central authorization gate used by every mutating method.
// Returns:
//   - domain.ErrNotProjectMember when the caller has no membership at all
//   - domain.ErrInsufficientRole  when the caller is a member but lacks privilege
//
// Handlers map both to 403 to avoid leaking project existence to non-members.
func (s *ProjectService) requireRoleAtLeast(ctx context.Context, projectID, userID string, minRole domain.Role) (domain.Role, error) {
	role, err := s.members.GetRole(ctx, projectID, userID)
	if err != nil {
		return "", err
	}
	if !role.AtLeast(minRole) {
		return role, domain.ErrInsufficientRole
	}
	return role, nil
}

func (s *ProjectService) Create(ctx context.Context, callerID, name, description string) (*domain.Project, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, domain.ErrProjectNameEmpty
	}
	if len(name) > projectNameMaxLen {
		return nil, fmt.Errorf("create project: name too long")
	}
	if len(description) > projectDescriptionMaxLen {
		return nil, fmt.Errorf("create project: description too long")
	}
	if err := validateDescriptionPayload(description); err != nil {
		return nil, err
	}

	project := &domain.Project{
		ID:          ulid.Make().String(),
		Name:        name,
		Description: description,
	}

	if err := s.projects.Create(ctx, project, callerID); err != nil {
		return nil, fmt.Errorf("create project: %w", err)
	}
	return project, nil
}

// validateDescriptionPayload ensures the description string carries a JSON object
// with all required keys. Values must be non-empty strings; extra keys are ignored
// so the frontend stays free to enrich the payload.
func validateDescriptionPayload(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return domain.ErrProjectDescriptionInvalid
	}

	var payload map[string]any
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return domain.ErrProjectDescriptionInvalid
	}

	for _, key := range requiredDescriptionFields {
		v, ok := payload[key]
		if !ok {
			return domain.ErrProjectDescriptionIncomplete
		}
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return domain.ErrProjectDescriptionIncomplete
		}
	}
	return nil
}

func (s *ProjectService) Get(ctx context.Context, callerID, projectID string) (*domain.Project, error) {
	if _, err := s.requireRoleAtLeast(ctx, projectID, callerID, domain.RoleMember); err != nil {
		return nil, err
	}
	project, err := s.projects.GetByID(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("get project: %w", err)
	}
	return project, nil
}

func (s *ProjectService) List(ctx context.Context, callerID string, limit, offset int) ([]domain.Project, error) {
	projects, err := s.projects.ListForUser(ctx, callerID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	return projects, nil
}

func (s *ProjectService) Update(ctx context.Context, callerID, projectID string, patch domain.ProjectUpdate) (*domain.Project, error) {
	if _, err := s.requireRoleAtLeast(ctx, projectID, callerID, domain.RoleCoOwner); err != nil {
		return nil, err
	}

	if patch.Name != nil {
		trimmed := strings.TrimSpace(*patch.Name)
		if trimmed == "" {
			return nil, domain.ErrProjectNameEmpty
		}
		if len(trimmed) > projectNameMaxLen {
			return nil, fmt.Errorf("update project: name too long")
		}
		patch.Name = &trimmed
	}
	if patch.Description != nil {
		if len(*patch.Description) > projectDescriptionMaxLen {
			return nil, fmt.Errorf("update project: description too long")
		}
		if err := validateDescriptionPayload(*patch.Description); err != nil {
			return nil, err
		}
	}

	project, err := s.projects.Update(ctx, projectID, patch)
	if err != nil {
		return nil, fmt.Errorf("update project: %w", err)
	}
	return project, nil
}

func (s *ProjectService) Delete(ctx context.Context, callerID, projectID string) error {
	if _, err := s.requireRoleAtLeast(ctx, projectID, callerID, domain.RoleOwner); err != nil {
		return err
	}
	if err := s.projects.Delete(ctx, projectID); err != nil {
		return fmt.Errorf("delete project: %w", err)
	}
	return nil
}

func (s *ProjectService) ListMembers(ctx context.Context, callerID, projectID string) ([]domain.Membership, error) {
	if _, err := s.requireRoleAtLeast(ctx, projectID, callerID, domain.RoleMember); err != nil {
		return nil, err
	}
	members, err := s.members.List(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("list members: %w", err)
	}
	return members, nil
}

// AddMember invites a user to a project. Adding (or promoting to) owner is rejected
// because each project may have exactly one owner; ownership transfer must go through UpdateMemberRole.
func (s *ProjectService) AddMember(ctx context.Context, callerID, projectID, targetUserID string, role domain.Role) (*domain.Membership, error) {
	if !role.IsValid() {
		return nil, domain.ErrInvalidRole
	}
	if role == domain.RoleOwner {
		// Adding a second owner directly would violate uniq_project_owner.
		return nil, domain.ErrLastOwner
	}
	if _, err := s.requireRoleAtLeast(ctx, projectID, callerID, domain.RoleCoOwner); err != nil {
		return nil, err
	}
	if targetUserID == callerID {
		return nil, domain.ErrCannotTargetSelf
	}

	m := &domain.Membership{
		ProjectID: projectID,
		UserID:    targetUserID,
		Role:      role,
	}
	if err := s.members.Add(ctx, m); err != nil {
		return nil, fmt.Errorf("add member: %w", err)
	}
	return m, nil
}

// UpdateMemberRole supports both privilege adjustments and ownership transfer.
//   - Promoting someone to owner is allowed only for the current owner and
//     atomically demotes the previous owner to co_owner so the partial unique
//     index (uniq_project_owner) is never violated.
//   - Other role changes require co_owner+.
func (s *ProjectService) UpdateMemberRole(ctx context.Context, callerID, projectID, targetUserID string, newRole domain.Role) (*domain.Membership, error) {
	if !newRole.IsValid() {
		return nil, domain.ErrInvalidRole
	}
	if targetUserID == callerID {
		return nil, domain.ErrCannotTargetSelf
	}

	callerRole, err := s.members.GetRole(ctx, projectID, callerID)
	if err != nil {
		return nil, err
	}

	targetRole, err := s.members.GetRole(ctx, projectID, targetUserID)
	if err != nil {
		return nil, fmt.Errorf("update member role: read target: %w", err)
	}

	switch newRole {
	case domain.RoleOwner:
		if callerRole != domain.RoleOwner {
			return nil, domain.ErrInsufficientRole
		}
		if _, err := s.members.UpdateRole(ctx, projectID, callerID, domain.RoleCoOwner); err != nil {
			return nil, fmt.Errorf("update member role: demote previous owner: %w", err)
		}
		updated, err := s.members.UpdateRole(ctx, projectID, targetUserID, domain.RoleOwner)
		if err != nil {
			return nil, fmt.Errorf("update member role: promote target: %w", err)
		}
		return updated, nil
	default:
		if !callerRole.CanManageSettings() {
			return nil, domain.ErrInsufficientRole
		}
		if targetRole == domain.RoleOwner {
			// Demoting the sole owner would leave the project ownerless.
			return nil, domain.ErrLastOwner
		}
		updated, err := s.members.UpdateRole(ctx, projectID, targetUserID, newRole)
		if err != nil {
			return nil, fmt.Errorf("update member role: %w", err)
		}
		return updated, nil
	}
}

// RemoveMember refuses to remove the project's only owner so the project never goes ownerless.
func (s *ProjectService) RemoveMember(ctx context.Context, callerID, projectID, targetUserID string) error {
	if _, err := s.requireRoleAtLeast(ctx, projectID, callerID, domain.RoleCoOwner); err != nil {
		return err
	}
	if targetUserID == callerID {
		return domain.ErrCannotTargetSelf
	}

	targetRole, err := s.members.GetRole(ctx, projectID, targetUserID)
	if err != nil {
		return fmt.Errorf("remove member: read target: %w", err)
	}
	if targetRole == domain.RoleOwner {
		// uniq_project_owner means this is also the only owner.
		return domain.ErrLastOwner
	}

	if err := s.members.Remove(ctx, projectID, targetUserID); err != nil {
		return fmt.Errorf("remove member: %w", err)
	}
	return nil
}

// Compile-time assertion that ProjectService satisfies the domain interface.
var _ domain.ProjectServicer = (*ProjectService)(nil)
