package storage

import (
	"context"
	"errors"
	"fmt"

	"github.com/Deta0ne/project-go-be/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const createProjectRoadmapsSchema = `
CREATE TABLE IF NOT EXISTS project_roadmaps (
    project_id VARCHAR(26) PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    model      TEXT        NOT NULL,
    payload    JSONB       NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);`

// upsertRoadmapQuery is shared between the standalone Save (regenerate flow)
// and the in-transaction insert called by PostgresProjectRepository.Create.
// ON CONFLICT keeps the operation idempotent so retries are safe.
const upsertRoadmapQuery = `
	INSERT INTO project_roadmaps (project_id, model, payload)
	VALUES ($1, $2, $3)
	ON CONFLICT (project_id) DO UPDATE
	SET model = EXCLUDED.model,
	    payload = EXCLUDED.payload,
	    updated_at = NOW()
	RETURNING created_at, updated_at;
`

type PostgresRoadmapRepository struct {
	pool *pgxpool.Pool
}

func NewPostgresRoadmapRepository(pool *pgxpool.Pool) *PostgresRoadmapRepository {
	return &PostgresRoadmapRepository{pool: pool}
}

func (r *PostgresRoadmapRepository) Init(ctx context.Context) error {
	if _, err := r.pool.Exec(ctx, createProjectRoadmapsSchema); err != nil {
		return fmt.Errorf("init project_roadmaps table: %w", err)
	}
	return nil
}

func (r *PostgresRoadmapRepository) Save(ctx context.Context, roadmap *domain.Roadmap) error {
	if err := r.pool.QueryRow(ctx, upsertRoadmapQuery, roadmap.ProjectID, roadmap.Model, []byte(roadmap.Payload)).
		Scan(&roadmap.CreatedAt, &roadmap.UpdatedAt); err != nil {
		return fmt.Errorf("save roadmap: %w", err)
	}
	return nil
}

func (r *PostgresRoadmapRepository) GetByProjectID(ctx context.Context, projectID string) (*domain.Roadmap, error) {
	const query = `
		SELECT project_id, model, payload, created_at, updated_at
		FROM project_roadmaps
		WHERE project_id = $1;
	`
	var (
		rm  domain.Roadmap
		raw []byte
	)
	if err := r.pool.QueryRow(ctx, query, projectID).
		Scan(&rm.ProjectID, &rm.Model, &raw, &rm.CreatedAt, &rm.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrRoadmapNotFound
		}
		return nil, fmt.Errorf("get roadmap: %w", err)
	}
	rm.Payload = raw
	return &rm, nil
}

// insertRoadmapTx is a package-private helper used by PostgresProjectRepository.Create
// so both rows (project + roadmap) live in the same atomic transaction without
// leaking pgx.Tx through the domain layer's RoadmapRepository interface.
func insertRoadmapTx(ctx context.Context, tx pgx.Tx, roadmap *domain.Roadmap) error {
	if err := tx.QueryRow(ctx, upsertRoadmapQuery, roadmap.ProjectID, roadmap.Model, []byte(roadmap.Payload)).
		Scan(&roadmap.CreatedAt, &roadmap.UpdatedAt); err != nil {
		return fmt.Errorf("insert roadmap (tx): %w", err)
	}
	return nil
}

// Compile-time assertion.
var _ domain.RoadmapRepository = (*PostgresRoadmapRepository)(nil)
