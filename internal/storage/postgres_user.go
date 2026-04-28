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

// usersSchemaStatements run on every boot. CREATE TABLE IF NOT EXISTS protects
// fresh installs; the ALTER + UPDATE + NOT NULL + UNIQUE block migrates older
// DBs that were created before the username column existed. ADD COLUMN IF NOT
// EXISTS is idempotent, the UPDATE only touches rows where username is still
// NULL, and the NOT NULL / UNIQUE constraints are only re-applied when missing.
var usersSchemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS users (
        id VARCHAR(26) PRIMARY KEY,
        email TEXT NOT NULL UNIQUE,
        username TEXT NOT NULL UNIQUE,
        password_hash TEXT NOT NULL,
        created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
    );`,
	`ALTER TABLE users ADD COLUMN IF NOT EXISTS username TEXT;`,
	// Backfill existing rows with a deterministic placeholder derived from the
	// user id so the NOT NULL + UNIQUE constraints below can be applied. Users
	// can later change their username via a (yet-to-be-built) profile endpoint.
	`UPDATE users
	    SET username = 'user_' || lower(right(id, 8))
	  WHERE username IS NULL;`,
	`ALTER TABLE users ALTER COLUMN username SET NOT NULL;`,
	`CREATE UNIQUE INDEX IF NOT EXISTS users_username_key ON users (username);`,
}

type PostgresUserRepository struct {
	pool *pgxpool.Pool
}

func NewPostgresUserRepository(pool *pgxpool.Pool) *PostgresUserRepository {
	return &PostgresUserRepository{pool: pool}
}

func (r *PostgresUserRepository) Init(ctx context.Context) error {
	for _, stmt := range usersSchemaStatements {
		if _, err := r.pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("init users table: %w", err)
		}
	}
	return nil
}

func (r *PostgresUserRepository) Create(ctx context.Context, user *domain.User) error {
	query := `
		INSERT INTO users (id, email, username, password_hash)
		VALUES ($1, $2, $3, $4)
		RETURNING created_at;
	`

	err := r.pool.QueryRow(ctx, query, user.ID, user.Email, user.Username, user.PasswordHash).Scan(&user.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			switch pgErr.ConstraintName {
			case "users_email_key":
				return domain.ErrEmailAlreadyExists
			case "users_username_key":
				return domain.ErrUsernameExists
			default:
				return domain.ErrEmailAlreadyExists
			}
		}
		return fmt.Errorf("create user: %w", err)
	}

	return nil
}

func (r *PostgresUserRepository) GetByEmail(ctx context.Context, email string) (*domain.User, error) {
	query := `
		SELECT id, email, username, password_hash, created_at
		FROM users
		WHERE email = $1;
	`

	var user domain.User
	if err := r.pool.QueryRow(ctx, query, email).Scan(&user.ID, &user.Email, &user.Username, &user.PasswordHash, &user.CreatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrUserNotFound
		}
		return nil, fmt.Errorf("get user by email: %w", err)
	}

	return &user, nil
}

func (r *PostgresUserRepository) GetByUsername(ctx context.Context, username string) (*domain.User, error) {
	query := `
		SELECT id, email, username, password_hash, created_at
		FROM users
		WHERE username = $1;
	`

	var user domain.User
	if err := r.pool.QueryRow(ctx, query, username).Scan(&user.ID, &user.Email, &user.Username, &user.PasswordHash, &user.CreatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrUserNotFound
		}
		return nil, fmt.Errorf("get user by username: %w", err)
	}

	return &user, nil
}

func (r *PostgresUserRepository) GetByID(ctx context.Context, id string) (*domain.User, error) {
	query := `
		SELECT id, email, username, password_hash, created_at
		FROM users
		WHERE id = $1;
	`

	var user domain.User
	if err := r.pool.QueryRow(ctx, query, id).Scan(&user.ID, &user.Email, &user.Username, &user.PasswordHash, &user.CreatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrUserNotFound
		}
		return nil, fmt.Errorf("get user by id: %w", err)
	}

	return &user, nil
}

func (r *PostgresUserRepository) EnsureAgentUser(ctx context.Context, id, email, username string) error {
	const query = `
		INSERT INTO users (id, email, username, password_hash)
		VALUES ($1, $2, $3, '!')
		ON CONFLICT (id) DO UPDATE
		SET email = EXCLUDED.email,
		    username = EXCLUDED.username;
	`
	if _, err := r.pool.Exec(ctx, query, id, email, username); err != nil {
		return fmt.Errorf("ensure agent user: %w", err)
	}
	return nil
}
