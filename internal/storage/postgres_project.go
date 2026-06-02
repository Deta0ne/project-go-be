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

const createProjectsSchema = `
CREATE TABLE IF NOT EXISTS projects (
    id          VARCHAR(26) PRIMARY KEY,
    name        TEXT        NOT NULL,
    description TEXT        NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);`

type PostgresProjectRepository struct {
	pool *pgxpool.Pool
}

func NewPostgresProjectRepository(pool *pgxpool.Pool) *PostgresProjectRepository {
	return &PostgresProjectRepository{pool: pool}
}

func (r *PostgresProjectRepository) Init(ctx context.Context) error {
	if _, err := r.pool.Exec(ctx, createProjectsSchema); err != nil {
		return fmt.Errorf("init projects table: %w", err)
	}
	return nil
}

// Create inserts the project, the creator's owner-membership AND (when supplied)
// the AI-generated roadmap inside a single transaction so we never end up with
// an ownerless project — or a project visible to the API without its roadmap —
// on partial failure.
func (r *PostgresProjectRepository) Create(ctx context.Context, project *domain.Project, creatorID string, roadmap *domain.Roadmap) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("create project: begin tx: %w", err)
	}
	// Rollback is a no-op after a successful commit, so it is safe to defer unconditionally.
	defer func() { _ = tx.Rollback(ctx) }()

	const insertProject = `
		INSERT INTO projects (id, name, description)
		VALUES ($1, $2, $3)
		RETURNING created_at, updated_at;
	`
	if err := tx.QueryRow(ctx, insertProject, project.ID, project.Name, project.Description).
		Scan(&project.CreatedAt, &project.UpdatedAt); err != nil {
		return fmt.Errorf("create project: insert: %w", err)
	}

	const insertOwner = `
		INSERT INTO project_members (project_id, user_id, role)
		VALUES ($1, $2, $3);
	`
	if _, err := tx.Exec(ctx, insertOwner, project.ID, creatorID, string(domain.RoleOwner)); err != nil {
		return fmt.Errorf("create project: insert owner membership: %w", err)
	}

	if roadmap != nil {
		// ProjectID may be set by the caller, but we enforce consistency here.
		roadmap.ProjectID = project.ID
		if err := insertRoadmapTx(ctx, tx, roadmap); err != nil {
			return fmt.Errorf("create project: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("create project: commit: %w", err)
	}
	return nil
}

func (r *PostgresProjectRepository) GetByID(ctx context.Context, id string) (*domain.Project, error) {
	const query = `
		SELECT id, name, description, created_at, updated_at
		FROM projects
		WHERE id = $1;
	`
	var p domain.Project
	if err := r.pool.QueryRow(ctx, query, id).
		Scan(&p.ID, &p.Name, &p.Description, &p.CreatedAt, &p.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrProjectNotFound
		}
		return nil, fmt.Errorf("get project by id: %w", err)
	}
	return &p, nil
}

// ListForUser joins on project_members so that the user's role gates visibility
// at the database level. The (user_id) index on project_members keeps this fast.
func (r *PostgresProjectRepository) ListForUser(ctx context.Context, userID string, limit, offset int) ([]domain.Project, error) {
	limit, offset = clampPagination(limit, offset)
	const query = `
		SELECT p.id, p.name, p.description, p.created_at, p.updated_at
		FROM projects p
		INNER JOIN project_members pm ON pm.project_id = p.id
		WHERE pm.user_id = $1
		ORDER BY p.created_at DESC, p.id DESC
		LIMIT $2 OFFSET $3;
	`
	rows, err := r.pool.Query(ctx, query, userID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list projects for user: %w", err)
	}
	defer rows.Close()

	projects := make([]domain.Project, 0)
	for rows.Next() {
		var p domain.Project
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, fmt.Errorf("list projects for user: scan: %w", err)
		}
		projects = append(projects, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list projects for user: rows: %w", err)
	}
	return projects, nil
}

// Update applies a partial patch. The dynamic SET clause is built from a known
// allow-list (name, description) so it cannot become a SQL injection vector.
func (r *PostgresProjectRepository) Update(ctx context.Context, id string, patch domain.ProjectUpdate) (*domain.Project, error) {
	setParts := make([]string, 0, 3)
	args := make([]any, 0, 4)
	idx := 1

	if patch.Name != nil {
		setParts = append(setParts, fmt.Sprintf("name = $%d", idx))
		args = append(args, *patch.Name)
		idx++
	}
	if patch.Description != nil {
		setParts = append(setParts, fmt.Sprintf("description = $%d", idx))
		args = append(args, *patch.Description)
		idx++
	}

	if len(setParts) == 0 {
		// Nothing to update — return the current row so the caller has a consistent value.
		return r.GetByID(ctx, id)
	}

	setParts = append(setParts, "updated_at = NOW()")
	args = append(args, id)
	query := fmt.Sprintf(`
		UPDATE projects
		SET %s
		WHERE id = $%d
		RETURNING id, name, description, created_at, updated_at;
	`, strings.Join(setParts, ", "), idx)

	var p domain.Project
	if err := r.pool.QueryRow(ctx, query, args...).
		Scan(&p.ID, &p.Name, &p.Description, &p.CreatedAt, &p.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrProjectNotFound
		}
		return nil, fmt.Errorf("update project: %w", err)
	}
	return &p, nil
}

func (r *PostgresProjectRepository) Delete(ctx context.Context, id string) error {
	// FK on project_messages is defined with ON DELETE CASCADE in Init, but
	// existing DBs created before that constraint (or without CASCADE) can leave
	// orphan rows or block DELETE. We always remove chat history for the project
	// in the same transaction as the project row so behavior is guaranteed.
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("delete project: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const delMessages = `DELETE FROM project_messages WHERE project_id = $1`
	if _, err := tx.Exec(ctx, delMessages, id); err != nil {
		return fmt.Errorf("delete project: delete project messages: %w", err)
	}

	const delProject = `DELETE FROM projects WHERE id = $1`
	tag, err := tx.Exec(ctx, delProject, id)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			return fmt.Errorf("delete project (%s): %w", pgErr.Code, err)
		}
		return fmt.Errorf("delete project: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrProjectNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("delete project: commit: %w", err)
	}
	return nil
}

// clampPagination keeps list endpoints bounded so that a malicious or buggy client
// cannot demand an unbounded scan.
func clampPagination(limit, offset int) (int, int) {
	const (
		defaultLimit = 50
		maxLimit     = 200
	)
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}
