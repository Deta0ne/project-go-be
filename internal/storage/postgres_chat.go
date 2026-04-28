package storage

import (
	"context"
	"errors"
	"fmt"

	"github.com/Deta0ne/project-go-be/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const createProjectMessagesSchema = `
CREATE TABLE IF NOT EXISTS project_messages (
    id         VARCHAR(26) PRIMARY KEY,
    project_id VARCHAR(26) NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    user_id    VARCHAR(26) NOT NULL REFERENCES users(id)    ON DELETE CASCADE,
    content    TEXT        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    edited_at  TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_project_messages_project_id_desc
    ON project_messages (project_id, id DESC);
`

type PostgresMessageRepository struct {
	pool *pgxpool.Pool
}

func NewPostgresMessageRepository(pool *pgxpool.Pool) *PostgresMessageRepository {
	return &PostgresMessageRepository{pool: pool}
}

func (r *PostgresMessageRepository) Init(ctx context.Context) error {
	if _, err := r.pool.Exec(ctx, createProjectMessagesSchema); err != nil {
		return fmt.Errorf("init project_messages table: %w", err)
	}
	return nil
}

func (r *PostgresMessageRepository) Create(ctx context.Context, m *domain.Message) error {
	const query = `
		INSERT INTO project_messages (id, project_id, user_id, content)
		VALUES ($1, $2, $3, $4)
		RETURNING created_at;
	`
	if err := r.pool.QueryRow(ctx, query, m.ID, m.ProjectID, m.UserID, m.Content).
		Scan(&m.CreatedAt); err != nil {
		return fmt.Errorf("create message: %w", err)
	}
	return nil
}

// ListByProject returns at most limit messages for the given project, newest
// first. When beforeID is non-empty only rows with id < beforeID are returned,
// enabling keyset pagination for the scroll-up "load older" UX. ULIDs sort
// lexicographically in creation order so a string comparison is sufficient.
func (r *PostgresMessageRepository) ListByProject(ctx context.Context, projectID, beforeID string, limit int) ([]domain.MessageView, error) {
	limit = clampMessageLimit(limit)

	// The two-branch query keeps parameter indices simple and avoids the "$2
	// is empty string" subtlety of passing a sentinel value that ULID compares
	// greater than every real id.
	var (
		rows pgx.Rows
		err  error
	)
	if beforeID == "" {
		const query = `
			SELECT m.id, m.project_id, m.user_id, m.content, m.created_at, m.edited_at, u.email, u.username
			FROM project_messages m
			INNER JOIN users u ON u.id = m.user_id
			WHERE m.project_id = $1
			ORDER BY m.id DESC
			LIMIT $2;
		`
		rows, err = r.pool.Query(ctx, query, projectID, limit)
	} else {
		const query = `
			SELECT m.id, m.project_id, m.user_id, m.content, m.created_at, m.edited_at, u.email, u.username
			FROM project_messages m
			INNER JOIN users u ON u.id = m.user_id
			WHERE m.project_id = $1 AND m.id < $2
			ORDER BY m.id DESC
			LIMIT $3;
		`
		rows, err = r.pool.Query(ctx, query, projectID, beforeID, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("list messages: %w", err)
	}
	defer rows.Close()

	messages := make([]domain.MessageView, 0, limit)
	for rows.Next() {
		var v domain.MessageView
		if err := rows.Scan(
			&v.ID, &v.ProjectID, &v.UserID, &v.Content,
			&v.CreatedAt, &v.EditedAt, &v.UserEmail, &v.UserUsername,
		); err != nil {
			return nil, fmt.Errorf("list messages: scan: %w", err)
		}
		messages = append(messages, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list messages: rows: %w", err)
	}
	return messages, nil
}

func (r *PostgresMessageRepository) GetByID(ctx context.Context, id string) (*domain.Message, error) {
	const query = `
		SELECT id, project_id, user_id, content, created_at, edited_at
		FROM project_messages
		WHERE id = $1;
	`
	var m domain.Message
	if err := r.pool.QueryRow(ctx, query, id).
		Scan(&m.ID, &m.ProjectID, &m.UserID, &m.Content, &m.CreatedAt, &m.EditedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrMessageNotFound
		}
		return nil, fmt.Errorf("get message: %w", err)
	}
	return &m, nil
}

func (r *PostgresMessageRepository) Delete(ctx context.Context, id string) error {
	const query = `DELETE FROM project_messages WHERE id = $1;`
	tag, err := r.pool.Exec(ctx, query, id)
	if err != nil {
		return fmt.Errorf("delete message: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrMessageNotFound
	}
	return nil
}

// clampMessageLimit applies chat-specific bounds. Chat history calls are
// typically smaller than generic list endpoints but we still cap at a
// reasonable ceiling so a bad client cannot drain a whole room in one shot.
func clampMessageLimit(limit int) int {
	const (
		defaultLimit = 50
		maxLimit     = 100
	)
	if limit <= 0 {
		return defaultLimit
	}
	if limit > maxLimit {
		return maxLimit
	}
	return limit
}

var _ domain.MessageRepository = (*PostgresMessageRepository)(nil)
