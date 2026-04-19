package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Deta0ne/project-go-be/internal/domain"
	"github.com/oklog/ulid/v2"
)

const (
	taskTitleMaxLen       = 200
	taskDescriptionMaxLen = 5000
)

type TaskService struct {
	tasks   domain.TaskRepository
	members domain.MembershipRepository
}

func NewTaskService(tasks domain.TaskRepository, members domain.MembershipRepository) *TaskService {
	return &TaskService{tasks: tasks, members: members}
}

func (s *TaskService) Create(ctx context.Context, callerID, projectID string, input domain.TaskCreateInput) (*domain.Task, error) {
	if _, err := s.memberRole(ctx, projectID, callerID, domain.RoleMember); err != nil {
		return nil, err
	}

	title := strings.TrimSpace(input.Title)
	if title == "" {
		return nil, domain.ErrTaskTitleEmpty
	}
	if len(title) > taskTitleMaxLen {
		return nil, fmt.Errorf("create task: title too long")
	}
	if len(input.Description) > taskDescriptionMaxLen {
		return nil, fmt.Errorf("create task: description too long")
	}

	if input.Status == "" {
		input.Status = domain.TaskStatusTodo
	} else if !input.Status.IsValid() {
		return nil, domain.ErrInvalidTaskStatus
	}
	if input.Priority == "" {
		input.Priority = domain.TaskPriorityMedium
	} else if !input.Priority.IsValid() {
		return nil, domain.ErrInvalidTaskPriority
	}

	if input.AssigneeID != nil {
		if _, err := s.members.GetRole(ctx, projectID, *input.AssigneeID); err != nil {
			if errors.Is(err, domain.ErrNotProjectMember) {
				return nil, domain.ErrTaskAssigneeUnknown
			}
			return nil, fmt.Errorf("create task: verify assignee: %w", err)
		}
	}

	task := &domain.Task{
		ID:          ulid.Make().String(),
		ProjectID:   projectID,
		Title:       title,
		Description: input.Description,
		Status:      input.Status,
		Priority:    input.Priority,
		AssigneeID:  input.AssigneeID,
		CreatedBy:   callerID,
		DueDate:     input.DueDate,
	}
	if err := s.tasks.Create(ctx, task); err != nil {
		return nil, fmt.Errorf("create task: %w", err)
	}
	return task, nil
}

func (s *TaskService) Get(ctx context.Context, callerID, taskID string) (*domain.Task, error) {
	task, err := s.tasks.GetByID(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("get task: %w", err)
	}
	if _, err := s.memberRole(ctx, task.ProjectID, callerID, domain.RoleMember); err != nil {
		// Avoid leaking task existence to non-members: collapse to NotFound.
		if errors.Is(err, domain.ErrNotProjectMember) {
			return nil, domain.ErrTaskNotFound
		}
		return nil, err
	}
	return task, nil
}

func (s *TaskService) ListByProject(ctx context.Context, callerID, projectID string, filter domain.TaskFilter) ([]domain.Task, error) {
	if _, err := s.memberRole(ctx, projectID, callerID, domain.RoleMember); err != nil {
		return nil, err
	}
	if err := validateFilter(filter); err != nil {
		return nil, err
	}
	tasks, err := s.tasks.ListByProject(ctx, projectID, filter)
	if err != nil {
		return nil, fmt.Errorf("list project tasks: %w", err)
	}
	return tasks, nil
}

// ListMine returns tasks assigned to the caller across all of their projects.
// Membership is implicit: tasks live inside projects the caller may not be a
// member of any longer (rare, but ON DELETE SET NULL doesn't fire on membership
// removal). We additionally filter to projects the caller currently belongs to
// at the storage level via the assignee_id index — fast and correct because
// assignment can only be set while the assignee is a member.
func (s *TaskService) ListMine(ctx context.Context, callerID string, filter domain.TaskFilter) ([]domain.Task, error) {
	if err := validateFilter(filter); err != nil {
		return nil, err
	}
	tasks, err := s.tasks.ListAssignedTo(ctx, callerID, filter)
	if err != nil {
		return nil, fmt.Errorf("list my tasks: %w", err)
	}
	return tasks, nil
}

func (s *TaskService) Update(ctx context.Context, callerID, taskID string, patch domain.TaskUpdate) (*domain.Task, error) {
	task, err := s.tasks.GetByID(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("update task: load: %w", err)
	}
	if _, err := s.memberRole(ctx, task.ProjectID, callerID, domain.RoleMember); err != nil {
		if errors.Is(err, domain.ErrNotProjectMember) {
			return nil, domain.ErrTaskNotFound
		}
		return nil, err
	}

	if patch.Title != nil {
		trimmed := strings.TrimSpace(*patch.Title)
		if trimmed == "" {
			return nil, domain.ErrTaskTitleEmpty
		}
		if len(trimmed) > taskTitleMaxLen {
			return nil, fmt.Errorf("update task: title too long")
		}
		patch.Title = &trimmed
	}
	if patch.Description != nil && len(*patch.Description) > taskDescriptionMaxLen {
		return nil, fmt.Errorf("update task: description too long")
	}
	if patch.Status != nil && !patch.Status.IsValid() {
		return nil, domain.ErrInvalidTaskStatus
	}
	if patch.Priority != nil && !patch.Priority.IsValid() {
		return nil, domain.ErrInvalidTaskPriority
	}
	if patch.AssigneeID != nil && !patch.ClearAssignee {
		if _, err := s.members.GetRole(ctx, task.ProjectID, *patch.AssigneeID); err != nil {
			if errors.Is(err, domain.ErrNotProjectMember) {
				return nil, domain.ErrTaskAssigneeUnknown
			}
			return nil, fmt.Errorf("update task: verify assignee: %w", err)
		}
	}

	updated, err := s.tasks.Update(ctx, taskID, patch)
	if err != nil {
		return nil, fmt.Errorf("update task: %w", err)
	}
	return updated, nil
}

// Delete authorizes either the original creator or a project owner/co-owner.
// Plain members cannot delete arbitrary tasks they did not create.
func (s *TaskService) Delete(ctx context.Context, callerID, taskID string) error {
	task, err := s.tasks.GetByID(ctx, taskID)
	if err != nil {
		return fmt.Errorf("delete task: load: %w", err)
	}
	role, err := s.members.GetRole(ctx, task.ProjectID, callerID)
	if err != nil {
		if errors.Is(err, domain.ErrNotProjectMember) {
			return domain.ErrTaskNotFound
		}
		return fmt.Errorf("delete task: get role: %w", err)
	}
	if task.CreatedBy != callerID && !role.CanManageSettings() {
		return domain.ErrInsufficientRole
	}
	if err := s.tasks.Delete(ctx, taskID); err != nil {
		return fmt.Errorf("delete task: %w", err)
	}
	return nil
}

// memberRole is a thin wrapper that enforces a minimum role and returns the actual one.
// Mirrors ProjectService.requireRoleAtLeast but lives here to avoid cross-service coupling.
func (s *TaskService) memberRole(ctx context.Context, projectID, userID string, minRole domain.Role) (domain.Role, error) {
	role, err := s.members.GetRole(ctx, projectID, userID)
	if err != nil {
		return "", err
	}
	if !role.AtLeast(minRole) {
		return role, domain.ErrInsufficientRole
	}
	return role, nil
}

func validateFilter(f domain.TaskFilter) error {
	if f.Status != nil && !f.Status.IsValid() {
		return domain.ErrInvalidTaskStatus
	}
	if f.Priority != nil && !f.Priority.IsValid() {
		return domain.ErrInvalidTaskPriority
	}
	return nil
}

var _ domain.TaskServicer = (*TaskService)(nil)
