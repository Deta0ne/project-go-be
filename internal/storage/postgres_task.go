package storage

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Deta0ne/project-go-be/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const createTasksSchema = `
CREATE TABLE IF NOT EXISTS tasks (
    id           VARCHAR(26) PRIMARY KEY,
    project_id   VARCHAR(26) NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    title        TEXT        NOT NULL,
    description  TEXT        NOT NULL DEFAULT '',
    status       TEXT        NOT NULL DEFAULT 'todo'   CHECK (status   IN ('todo','in_progress','done')),
    priority     TEXT        NOT NULL DEFAULT 'medium' CHECK (priority IN ('low','medium','high')),
    assignee_id  VARCHAR(26)          REFERENCES users(id) ON DELETE SET NULL,
    created_by   VARCHAR(26) NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    due_date     TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_tasks_project_id     ON tasks(project_id);
CREATE INDEX IF NOT EXISTS idx_tasks_assignee_id    ON tasks(assignee_id) WHERE assignee_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_project_status ON tasks(project_id, status);
`

type PostgresTaskRepository struct {
	pool *pgxpool.Pool
}

func NewPostgresTaskRepository(pool *pgxpool.Pool) *PostgresTaskRepository {
	return &PostgresTaskRepository{pool: pool}
}

func (r *PostgresTaskRepository) Init(ctx context.Context) error {
	if _, err := r.pool.Exec(ctx, createTasksSchema); err != nil {
		return fmt.Errorf("init tasks table: %w", err)
	}
	return nil
}

func (r *PostgresTaskRepository) Create(ctx context.Context, task *domain.Task) error {
	const query = `
		INSERT INTO tasks (id, project_id, title, description, status, priority, assignee_id, created_by, due_date)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING created_at, updated_at;
	`
	err := r.pool.QueryRow(
		ctx, query,
		task.ID, task.ProjectID, task.Title, task.Description,
		string(task.Status), string(task.Priority),
		task.AssigneeID, task.CreatedBy, task.DueDate,
	).Scan(&task.CreatedAt, &task.UpdatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			switch pgErr.Code {
			case "23503":
				// FK violation. ConstraintName disambiguates project vs assignee.
				if strings.Contains(pgErr.ConstraintName, "assignee") {
					return domain.ErrTaskAssigneeUnknown
				}
				return domain.ErrProjectNotFound
			case "23514":
				return domain.ErrInvalidTaskStatus
			}
		}
		return fmt.Errorf("create task: %w", err)
	}
	return nil
}

func (r *PostgresTaskRepository) GetByID(ctx context.Context, id string) (*domain.Task, error) {
	const query = `
		SELECT id, project_id, title, description, status, priority,
		       assignee_id, created_by, due_date, created_at, updated_at
		FROM tasks
		WHERE id = $1;
	`
	t, err := scanTask(r.pool.QueryRow(ctx, query, id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrTaskNotFound
		}
		return nil, fmt.Errorf("get task by id: %w", err)
	}
	return t, nil
}

func (r *PostgresTaskRepository) ListByProject(ctx context.Context, projectID string, filter domain.TaskFilter) ([]domain.Task, error) {
	conds := []string{"project_id = $1"}
	args := []any{projectID}
	idx := 2

	if filter.Status != nil {
		conds = append(conds, fmt.Sprintf("status = $%d", idx))
		args = append(args, string(*filter.Status))
		idx++
	}
	if filter.Priority != nil {
		conds = append(conds, fmt.Sprintf("priority = $%d", idx))
		args = append(args, string(*filter.Priority))
		idx++
	}
	if filter.AssigneeID != nil {
		conds = append(conds, fmt.Sprintf("assignee_id = $%d", idx))
		args = append(args, *filter.AssigneeID)
		idx++
	}

	limit, offset := clampPagination(filter.Limit, filter.Offset)
	args = append(args, limit, offset)

	query := fmt.Sprintf(`
		SELECT id, project_id, title, description, status, priority,
		       assignee_id, created_by, due_date, created_at, updated_at
		FROM tasks
		WHERE %s
		ORDER BY created_at DESC, id DESC
		LIMIT $%d OFFSET $%d;
	`, strings.Join(conds, " AND "), idx, idx+1)

	return r.queryTasks(ctx, query, args...)
}

func (r *PostgresTaskRepository) ListAssignedTo(ctx context.Context, userID string, filter domain.TaskFilter) ([]domain.Task, error) {
	conds := []string{"assignee_id = $1"}
	args := []any{userID}
	idx := 2

	if filter.Status != nil {
		conds = append(conds, fmt.Sprintf("status = $%d", idx))
		args = append(args, string(*filter.Status))
		idx++
	}
	if filter.Priority != nil {
		conds = append(conds, fmt.Sprintf("priority = $%d", idx))
		args = append(args, string(*filter.Priority))
		idx++
	}

	limit, offset := clampPagination(filter.Limit, filter.Offset)
	args = append(args, limit, offset)

	query := fmt.Sprintf(`
		SELECT id, project_id, title, description, status, priority,
		       assignee_id, created_by, due_date, created_at, updated_at
		FROM tasks
		WHERE %s
		ORDER BY created_at DESC, id DESC
		LIMIT $%d OFFSET $%d;
	`, strings.Join(conds, " AND "), idx, idx+1)

	return r.queryTasks(ctx, query, args...)
}

// Update applies a partial patch. SET fragments are built from a fixed allow-list,
// keeping queries parameterized and immune to injection.
func (r *PostgresTaskRepository) Update(ctx context.Context, id string, patch domain.TaskUpdate) (*domain.Task, error) {
	setParts := make([]string, 0, 7)
	args := make([]any, 0, 8)
	idx := 1

	if patch.Title != nil {
		setParts = append(setParts, fmt.Sprintf("title = $%d", idx))
		args = append(args, *patch.Title)
		idx++
	}
	if patch.Description != nil {
		setParts = append(setParts, fmt.Sprintf("description = $%d", idx))
		args = append(args, *patch.Description)
		idx++
	}
	if patch.Status != nil {
		setParts = append(setParts, fmt.Sprintf("status = $%d", idx))
		args = append(args, string(*patch.Status))
		idx++
	}
	if patch.Priority != nil {
		setParts = append(setParts, fmt.Sprintf("priority = $%d", idx))
		args = append(args, string(*patch.Priority))
		idx++
	}
	switch {
	case patch.ClearAssignee:
		setParts = append(setParts, "assignee_id = NULL")
	case patch.AssigneeID != nil:
		setParts = append(setParts, fmt.Sprintf("assignee_id = $%d", idx))
		args = append(args, *patch.AssigneeID)
		idx++
	}
	switch {
	case patch.ClearDueDate:
		setParts = append(setParts, "due_date = NULL")
	case patch.DueDate != nil:
		setParts = append(setParts, fmt.Sprintf("due_date = $%d", idx))
		args = append(args, *patch.DueDate)
		idx++
	}

	if len(setParts) == 0 {
		return r.GetByID(ctx, id)
	}

	setParts = append(setParts, "updated_at = NOW()")
	args = append(args, id)
	query := fmt.Sprintf(`
		UPDATE tasks
		SET %s
		WHERE id = $%d
		RETURNING id, project_id, title, description, status, priority,
		          assignee_id, created_by, due_date, created_at, updated_at;
	`, strings.Join(setParts, ", "), idx)

	t, err := scanTask(r.pool.QueryRow(ctx, query, args...))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrTaskNotFound
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			switch pgErr.Code {
			case "23503":
				if strings.Contains(pgErr.ConstraintName, "assignee") {
					return nil, domain.ErrTaskAssigneeUnknown
				}
			case "23514":
				return nil, domain.ErrInvalidTaskStatus
			}
		}
		return nil, fmt.Errorf("update task: %w", err)
	}
	return t, nil
}

func (r *PostgresTaskRepository) Delete(ctx context.Context, id string) error {
	const query = `DELETE FROM tasks WHERE id = $1;`
	tag, err := r.pool.Exec(ctx, query, id)
	if err != nil {
		return fmt.Errorf("delete task: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrTaskNotFound
	}
	return nil
}

// rowScanner abstracts pgx.Row so the same scan helper works for QueryRow and Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanTask(row rowScanner) (*domain.Task, error) {
	var (
		t        domain.Task
		status   string
		priority string
	)
	if err := row.Scan(
		&t.ID, &t.ProjectID, &t.Title, &t.Description, &status, &priority,
		&t.AssigneeID, &t.CreatedBy, &t.DueDate, &t.CreatedAt, &t.UpdatedAt,
	); err != nil {
		return nil, err
	}
	t.Status = domain.TaskStatus(status)
	t.Priority = domain.TaskPriority(priority)
	return &t, nil
}

func (r *PostgresTaskRepository) queryTasks(ctx context.Context, query string, args ...any) ([]domain.Task, error) {
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query tasks: %w", err)
	}
	defer rows.Close()

	tasks := make([]domain.Task, 0)
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, fmt.Errorf("query tasks: scan: %w", err)
		}
		tasks = append(tasks, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query tasks: rows: %w", err)
	}
	return tasks, nil
}
