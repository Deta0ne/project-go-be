package domain

import (
	"context"
	"errors"
	"time"
)

var (
	ErrTaskNotFound        = errors.New("task not found")
	ErrTaskTitleEmpty      = errors.New("task title is required")
	ErrInvalidTaskStatus   = errors.New("invalid task status")
	ErrInvalidTaskPriority = errors.New("invalid task priority")
	ErrTaskAssigneeUnknown = errors.New("assignee user not found")
)

type TaskStatus string

const (
	TaskStatusTodo       TaskStatus = "todo"
	TaskStatusInProgress TaskStatus = "in_progress"
	TaskStatusDone       TaskStatus = "done"
)

func (s TaskStatus) IsValid() bool {
	switch s {
	case TaskStatusTodo, TaskStatusInProgress, TaskStatusDone:
		return true
	default:
		return false
	}
}

type TaskPriority string

const (
	TaskPriorityLow    TaskPriority = "low"
	TaskPriorityMedium TaskPriority = "medium"
	TaskPriorityHigh   TaskPriority = "high"
)

func (p TaskPriority) IsValid() bool {
	switch p {
	case TaskPriorityLow, TaskPriorityMedium, TaskPriorityHigh:
		return true
	default:
		return false
	}
}

// Task is the persisted task aggregate.
// AssigneeID and DueDate are optional (nullable in the DB).
type Task struct {
	ID          string       `json:"id"`
	ProjectID   string       `json:"project_id"`
	Title       string       `json:"title"`
	Description string       `json:"description"`
	Status      TaskStatus   `json:"status"`
	Priority    TaskPriority `json:"priority"`
	AssigneeID  *string      `json:"assignee_id,omitempty"`
	CreatedBy   string       `json:"created_by"`
	DueDate     *time.Time   `json:"due_date,omitempty"`
	CreatedAt   time.Time    `json:"created_at"`
	UpdatedAt   time.Time    `json:"updated_at"`
}

// TaskUpdate carries the optional fields a caller may patch on a task.
// Pointer == "field present in request"; nil == "do not change".
// To unset assignee or due_date, callers should set the pointer to a sentinel handled at handler level.
type TaskUpdate struct {
	Title       *string
	Description *string
	Status      *TaskStatus
	Priority    *TaskPriority
	// AssigneeID pointer semantics: nil = no change. To clear, see ClearAssignee.
	AssigneeID    *string
	ClearAssignee bool
	DueDate       *time.Time
	ClearDueDate  bool
}

// TaskFilter is the query DSL accepted by list endpoints.
// Zero values mean "no filter". Limit is capped at the storage layer.
type TaskFilter struct {
	Status     *TaskStatus
	Priority   *TaskPriority
	AssigneeID *string
	Limit      int
	Offset     int
}

// TaskRepository defines persistence operations for tasks.
type TaskRepository interface {
	Init(ctx context.Context) error
	Create(ctx context.Context, task *Task) error
	GetByID(ctx context.Context, id string) (*Task, error)
	ListByProject(ctx context.Context, projectID string, filter TaskFilter) ([]Task, error)
	ListAssignedTo(ctx context.Context, userID string, filter TaskFilter) ([]Task, error)
	Update(ctx context.Context, id string, patch TaskUpdate) (*Task, error)
	Delete(ctx context.Context, id string) error
}

// TaskServicer is the business contract handlers depend on.
type TaskServicer interface {
	Create(ctx context.Context, callerID, projectID string, input TaskCreateInput) (*Task, error)
	Get(ctx context.Context, callerID, taskID string) (*Task, error)
	ListByProject(ctx context.Context, callerID, projectID string, filter TaskFilter) ([]Task, error)
	ListMine(ctx context.Context, callerID string, filter TaskFilter) ([]Task, error)
	Update(ctx context.Context, callerID, taskID string, patch TaskUpdate) (*Task, error)
	Delete(ctx context.Context, callerID, taskID string) error
}

// TaskCreateInput is the validated payload accepted by TaskServicer.Create.
// Status and Priority default to todo/medium when zero-valued.
type TaskCreateInput struct {
	Title       string
	Description string
	Status      TaskStatus
	Priority    TaskPriority
	AssigneeID  *string
	DueDate     *time.Time
}
