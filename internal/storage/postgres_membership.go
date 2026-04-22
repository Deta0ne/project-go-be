package storage

import (
	"context"
	"errors"
	"fmt"

	"github.com/Deta0ne/project-go-be/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const createProjectMembersSchema = `
CREATE TABLE IF NOT EXISTS project_members (
    project_id VARCHAR(26) NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    user_id    VARCHAR(26) NOT NULL REFERENCES users(id)    ON DELETE CASCADE,
    role       TEXT        NOT NULL CHECK (role IN ('owner','co_owner','member')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (project_id, user_id)
);
CREATE INDEX        IF NOT EXISTS idx_pm_user_id     ON project_members(user_id);
CREATE UNIQUE INDEX IF NOT EXISTS uniq_project_owner ON project_members(project_id) WHERE role = 'owner';
`

type PostgresMembershipRepository struct {
	pool *pgxpool.Pool
}

func NewPostgresMembershipRepository(pool *pgxpool.Pool) *PostgresMembershipRepository {
	return &PostgresMembershipRepository{pool: pool}
}

func (r *PostgresMembershipRepository) Init(ctx context.Context) error {
	if _, err := r.pool.Exec(ctx, createProjectMembersSchema); err != nil {
		return fmt.Errorf("init project_members table: %w", err)
	}
	return nil
}

func (r *PostgresMembershipRepository) Add(ctx context.Context, m *domain.Membership) error {
	const query = `
		INSERT INTO project_members (project_id, user_id, role)
		VALUES ($1, $2, $3)
		RETURNING created_at;
	`
	if err := r.pool.QueryRow(ctx, query, m.ProjectID, m.UserID, string(m.Role)).Scan(&m.CreatedAt); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			switch pgErr.Code {
			case "23505":
				// Composite PK violation == user already a member.
				// uniq_project_owner could also raise this when adding a second owner;
				// service layer guards against that case before calling Add.
				return domain.ErrAlreadyProjectMember
			case "23503":
				// FK violation — project or user missing. Surface as project-not-found
				// since user existence is verified at handler level for create flows.
				return domain.ErrProjectNotFound
			case "23514":
				return domain.ErrInvalidRole
			}
		}
		return fmt.Errorf("add membership: %w", err)
	}
	return nil
}

// GetRole is the hot path for authorization. Single indexed PK lookup.
func (r *PostgresMembershipRepository) GetRole(ctx context.Context, projectID, userID string) (domain.Role, error) {
	const query = `
		SELECT role
		FROM project_members
		WHERE project_id = $1 AND user_id = $2;
	`
	var role string
	if err := r.pool.QueryRow(ctx, query, projectID, userID).Scan(&role); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", domain.ErrNotProjectMember
		}
		return "", fmt.Errorf("get membership role: %w", err)
	}
	return domain.Role(role), nil
}

func (r *PostgresMembershipRepository) List(ctx context.Context, projectID string) ([]domain.Membership, error) {
	const query = `
		SELECT project_id, user_id, role, created_at
		FROM project_members
		WHERE project_id = $1
		ORDER BY created_at ASC, user_id ASC;
	`
	rows, err := r.pool.Query(ctx, query, projectID)
	if err != nil {
		return nil, fmt.Errorf("list memberships: %w", err)
	}
	defer rows.Close()

	members := make([]domain.Membership, 0)
	for rows.Next() {
		var m domain.Membership
		var role string
		if err := rows.Scan(&m.ProjectID, &m.UserID, &role, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("list memberships: scan: %w", err)
		}
		m.Role = domain.Role(role)
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list memberships: rows: %w", err)
	}
	return members, nil
}

func (r *PostgresMembershipRepository) UpdateRole(ctx context.Context, projectID, userID string, role domain.Role) (*domain.Membership, error) {
	const query = `
		UPDATE project_members
		SET role = $3
		WHERE project_id = $1 AND user_id = $2
		RETURNING project_id, user_id, role, created_at;
	`
	var m domain.Membership
	var stored string
	if err := r.pool.QueryRow(ctx, query, projectID, userID, string(role)).
		Scan(&m.ProjectID, &m.UserID, &stored, &m.CreatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrNotProjectMember
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			switch pgErr.Code {
			case "23505":
				// Trying to promote a second owner while one already exists.
				return nil, domain.ErrLastOwner
			case "23514":
				return nil, domain.ErrInvalidRole
			}
		}
		return nil, fmt.Errorf("update membership role: %w", err)
	}
	m.Role = domain.Role(stored)
	return &m, nil
}

func (r *PostgresMembershipRepository) Remove(ctx context.Context, projectID, userID string) error {
	const query = `DELETE FROM project_members WHERE project_id = $1 AND user_id = $2;`
	tag, err := r.pool.Exec(ctx, query, projectID, userID)
	if err != nil {
		return fmt.Errorf("remove membership: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotProjectMember
	}
	return nil
}

func (r *PostgresMembershipRepository) CountByRole(ctx context.Context, projectID string, role domain.Role) (int, error) {
	const query = `
		SELECT COUNT(*)
		FROM project_members
		WHERE project_id = $1 AND role = $2;
	`
	var count int
	if err := r.pool.QueryRow(ctx, query, projectID, string(role)).Scan(&count); err != nil {
		return 0, fmt.Errorf("count memberships by role: %w", err)
	}
	return count, nil
}
