package domain

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var (
	ErrRoadmapNotFound          = errors.New("roadmap not found")
	ErrRoadmapGenerationFailed  = errors.New("roadmap generation failed")
	ErrRoadmapGenerationTimeout = errors.New("roadmap generation timed out")
)

// ProjectBrief is the validated, structured input handed to the RoadmapGenerator.
// Built from the JSON-encoded description payload (description/team/estimatedDuration)
// after the project service parses it. Kept narrow on purpose so the AI prompt
// receives only the fields that influence planning.
type ProjectBrief struct {
	ProjectID         string `json:"project_id"`
	Name              string `json:"name"`
	Description       string `json:"description"`
	Team              string `json:"team"`
	EstimatedDuration string `json:"estimated_duration"`
}

// Milestone is a coarse-grained phase the roadmap is split into (e.g. "MVP", "Beta").
// Items reference the milestone they belong to via MilestoneIndex.
type Milestone struct {
	Title             string `json:"title"`
	Description       string `json:"description"`
	EstimatedDuration string `json:"estimated_duration"`
}

// RoadmapItem is an actionable suggested task. SuggestedAssigneeLabel is a free-form
// label coming from the team composition (e.g. "Backend Dev #1") because at project
// creation time the only real member is the owner — the frontend later maps labels
// to real user IDs when committing to /projects/{id}/tasks.
type RoadmapItem struct {
	Title                  string       `json:"title"`
	Description            string       `json:"description"`
	Priority               TaskPriority `json:"priority"`
	EstimatedDays          int          `json:"estimated_days"`
	MilestoneIndex         int          `json:"milestone_index"`
	DependsOn              []string     `json:"depends_on"`
	SuggestedRole          string       `json:"suggested_role"`
	SuggestedAssigneeLabel string       `json:"suggested_assignee_label"`
}

// TeamMember is the normalized representation of a project team member. The AI
// parses the free-text team composition from the project brief and produces a
// clean list of name+role pairs that the frontend can present to users.
type TeamMember struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

// RoadmapPayload is the structured, schema-validated AI output. Stored as JSONB
// so future schema additions are non-breaking at the storage layer.
type RoadmapPayload struct {
	Summary     string        `json:"summary"`
	TeamMembers []TeamMember  `json:"team_members"`
	Milestones  []Milestone   `json:"milestones"`
	Items       []RoadmapItem `json:"items"`
}

// Roadmap is the persisted aggregate. Payload is kept as json.RawMessage so the
// repository can round-trip the AI output untouched and the handler can stream it
// straight to the client without re-marshaling.
type Roadmap struct {
	ProjectID string          `json:"project_id"`
	Model     string          `json:"model"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// GeneratedRoadmap is the full result of a RoadmapGenerator.Generate call.
// Payload is the typed view (handy for logging / validation) and RawPayload is
// the exact byte sequence the provider produced — we persist this verbatim
// (JSONB in postgres) and forward it to the HTTP response so we never pay the
// cost of re-marshaling the same structure twice.
type GeneratedRoadmap struct {
	Payload    *RoadmapPayload
	RawPayload json.RawMessage
	Model      string
}

// RoadmapGenerator is the abstraction the service layer depends on. Concrete
// implementation lives in internal/ai (OpenAI).
type RoadmapGenerator interface {
	Generate(ctx context.Context, brief ProjectBrief) (*GeneratedRoadmap, error)
}

// RoadmapRepository is the persistence contract for project roadmaps.
// The atomic project-create flow does not go through this interface; instead the
// project repository writes the roadmap row inside its own transaction using a
// package-private helper (see storage/postgres_roadmap.go). This keeps the
// domain layer free of any persistence-driver imports.
type RoadmapRepository interface {
	Init(ctx context.Context) error
	Save(ctx context.Context, roadmap *Roadmap) error
	GetByProjectID(ctx context.Context, projectID string) (*Roadmap, error)
}
