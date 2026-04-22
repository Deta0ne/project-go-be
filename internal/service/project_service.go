package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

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
	roadmaps domain.RoadmapRepository
	ai       domain.RoadmapGenerator
}

func NewProjectService(
	projects domain.ProjectRepository,
	members domain.MembershipRepository,
	roadmaps domain.RoadmapRepository,
	ai domain.RoadmapGenerator,
) *ProjectService {
	return &ProjectService{projects: projects, members: members, roadmaps: roadmaps, ai: ai}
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

// Create runs validate -> AI -> atomic insert. The AI call happens BEFORE the
// transaction starts so a transient OpenAI failure never leaves a half-created
// project behind and we don't hold a DB connection while waiting on a network
// call to OpenAI.
func (s *ProjectService) Create(ctx context.Context, callerID, name, description string) (*domain.Project, *domain.Roadmap, error) {
	start := time.Now()
	slog.Info("project.create start",
		"caller_id", callerID,
		"name_len", len(strings.TrimSpace(name)),
		"description_len", len(description),
	)

	name = strings.TrimSpace(name)
	if name == "" {
		slog.Warn("project.create rejected", "reason", "name_empty", "caller_id", callerID)
		return nil, nil, domain.ErrProjectNameEmpty
	}
	if len(name) > projectNameMaxLen {
		slog.Warn("project.create rejected", "reason", "name_too_long", "caller_id", callerID, "len", len(name))
		return nil, nil, fmt.Errorf("create project: name too long")
	}
	if len(description) > projectDescriptionMaxLen {
		slog.Warn("project.create rejected", "reason", "description_too_long", "caller_id", callerID, "len", len(description))
		return nil, nil, fmt.Errorf("create project: description too long")
	}

	projectID := ulid.Make().String()
	brief, err := buildBrief(projectID, name, description)
	if err != nil {
		slog.Warn("project.create rejected",
			"reason", "invalid_description",
			"caller_id", callerID,
			"project_id", projectID,
			"err", err,
		)
		return nil, nil, err
	}
	slog.Debug("project.create validated",
		"project_id", projectID,
		"caller_id", callerID,
	)

	generated, err := s.ai.Generate(ctx, brief)
	if err != nil {
		// Sentinels (ErrRoadmapGenerationTimeout/Failed) are wrapped by the
		// generator already; propagate untouched so the handler can map to
		// 504/502 respectively.
		slog.Error("project.create ai_failed",
			"project_id", projectID,
			"caller_id", callerID,
			"elapsed", time.Since(start).Round(time.Millisecond),
			"err", err,
		)
		return nil, nil, err
	}

	project := &domain.Project{
		ID:          projectID,
		Name:        name,
		Description: description,
	}
	// RawPayload is the exact JSON the model produced — persist verbatim and
	// forward to the handler. No double marshal.
	roadmap := &domain.Roadmap{
		ProjectID: projectID,
		Model:     generated.Model,
		Payload:   generated.RawPayload,
	}

	if err := s.projects.Create(ctx, project, callerID, roadmap); err != nil {
		slog.Error("project.create db_failed",
			"project_id", projectID,
			"caller_id", callerID,
			"elapsed", time.Since(start).Round(time.Millisecond),
			"err", err,
		)
		return nil, nil, fmt.Errorf("create project: %w", err)
	}

	slog.Info("project.create ok",
		"project_id", projectID,
		"caller_id", callerID,
		"model", generated.Model,
		"items", len(generated.Payload.Items),
		"elapsed", time.Since(start).Round(time.Millisecond),
	)
	return project, roadmap, nil
}

// validateDescriptionPayload ensures the description string carries a JSON object
// with all required keys. Values must be non-empty strings; extra keys are ignored
// so the frontend stays free to enrich the payload.
func validateDescriptionPayload(raw string) error {
	_, err := parseDescriptionPayload(raw)
	return err
}

// parseDescriptionPayload validates AND returns the parsed payload so the AI
// brief can reuse the values without parsing JSON twice.
func parseDescriptionPayload(raw string) (map[string]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, domain.ErrProjectDescriptionInvalid
	}

	var payload map[string]any
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return nil, domain.ErrProjectDescriptionInvalid
	}

	out := make(map[string]string, len(requiredDescriptionFields))
	for _, key := range requiredDescriptionFields {
		v, ok := payload[key]
		if !ok {
			return nil, domain.ErrProjectDescriptionIncomplete
		}
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return nil, domain.ErrProjectDescriptionIncomplete
		}
		out[key] = strings.TrimSpace(s)
	}
	return out, nil
}

// buildBrief turns the JSON-encoded description into the structured input the
// AI generator consumes. Returns the same sentinel errors as the validator so
// callers can react identically.
func buildBrief(projectID, name, description string) (domain.ProjectBrief, error) {
	fields, err := parseDescriptionPayload(description)
	if err != nil {
		return domain.ProjectBrief{}, err
	}
	return domain.ProjectBrief{
		ProjectID:         projectID,
		Name:              name,
		Description:       fields["description"],
		Team:              fields["team"],
		EstimatedDuration: fields["estimatedDuration"],
	}, nil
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

// GetRoadmap returns the latest persisted roadmap for the project. Membership
// is required; non-members get a not-found-like error to avoid leaking project
// existence (handler maps to 404).
func (s *ProjectService) GetRoadmap(ctx context.Context, callerID, projectID string) (*domain.Roadmap, error) {
	if _, err := s.requireRoleAtLeast(ctx, projectID, callerID, domain.RoleMember); err != nil {
		return nil, err
	}
	roadmap, err := s.roadmaps.GetByProjectID(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("get roadmap: %w", err)
	}
	return roadmap, nil
}

// RegenerateRoadmap re-runs the AI generator against the current project
// description and upserts the result. Requires co_owner+. Useful when the
// initial generation failed (and the project was therefore not created), OR
// after a project description update where the FE wants a refreshed roadmap.
func (s *ProjectService) RegenerateRoadmap(ctx context.Context, callerID, projectID string) (*domain.Roadmap, error) {
	start := time.Now()
	slog.Info("project.regenerate_roadmap start",
		"project_id", projectID,
		"caller_id", callerID,
	)

	if _, err := s.requireRoleAtLeast(ctx, projectID, callerID, domain.RoleCoOwner); err != nil {
		slog.Warn("project.regenerate_roadmap rejected",
			"reason", "auth",
			"project_id", projectID,
			"caller_id", callerID,
			"err", err,
		)
		return nil, err
	}
	project, err := s.projects.GetByID(ctx, projectID)
	if err != nil {
		slog.Error("project.regenerate_roadmap load_failed",
			"project_id", projectID,
			"err", err,
		)
		return nil, fmt.Errorf("regenerate roadmap: load project: %w", err)
	}
	brief, err := buildBrief(project.ID, project.Name, project.Description)
	if err != nil {
		slog.Warn("project.regenerate_roadmap invalid_description",
			"project_id", projectID,
			"err", err,
		)
		return nil, err
	}

	generated, err := s.ai.Generate(ctx, brief)
	if err != nil {
		slog.Error("project.regenerate_roadmap ai_failed",
			"project_id", projectID,
			"elapsed", time.Since(start).Round(time.Millisecond),
			"err", err,
		)
		return nil, err
	}
	roadmap := &domain.Roadmap{
		ProjectID: project.ID,
		Model:     generated.Model,
		Payload:   generated.RawPayload,
	}
	if err := s.roadmaps.Save(ctx, roadmap); err != nil {
		slog.Error("project.regenerate_roadmap save_failed",
			"project_id", projectID,
			"err", err,
		)
		return nil, fmt.Errorf("regenerate roadmap: %w", err)
	}

	slog.Info("project.regenerate_roadmap ok",
		"project_id", projectID,
		"caller_id", callerID,
		"model", generated.Model,
		"items", len(generated.Payload.Items),
		"elapsed", time.Since(start).Round(time.Millisecond),
	)
	return roadmap, nil
}

// Compile-time assertion that ProjectService satisfies the domain interface.
var _ domain.ProjectServicer = (*ProjectService)(nil)
