package domain

import (
	"context"
	"errors"
	"time"
)

var (
	ErrUserNotFound       = errors.New("user not found")
	ErrEmailAlreadyExists = errors.New("email already exists")
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrEmailInvalid       = errors.New("invalid email format")
	ErrPasswordTooShort   = errors.New("password must be at least 8 characters")
	ErrUsernameInvalid    = errors.New("invalid username format")
	ErrUsernameRequired   = errors.New("username is required")
	ErrUsernameExists     = errors.New("username already exists")
)

const (
	MinUsernameLen = 3
	MaxUsernameLen = 30
)

// User is the full internal representation. PasswordHash must never leave the service layer.
type User struct {
	ID           string
	Email        string
	Username     string
	PasswordHash string
	CreatedAt    time.Time
}

// PublicProfile is the safe, read-only view of a user exposed to other users.
// PasswordHash is intentionally absent.
type PublicProfile struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	Username  string    `json:"username"`
	CreatedAt time.Time `json:"created_at"`
}

// ToPublic converts a User to its public representation.
// Use this whenever user data leaves the service layer toward a response.
func (u *User) ToPublic() PublicProfile {
	return PublicProfile{
		ID:        u.ID,
		Email:     u.Email,
		Username:  u.Username,
		CreatedAt: u.CreatedAt,
	}
}

// UserRepository defines the persistence contract for the User aggregate.
type UserRepository interface {
	Create(ctx context.Context, user *User) error
	GetByEmail(ctx context.Context, email string) (*User, error)
	GetByID(ctx context.Context, id string) (*User, error)
	GetByUsername(ctx context.Context, username string) (*User, error)
	EnsureAgentUser(ctx context.Context, id, email, username string) error
}

// UserServicer defines the business operations for user-related features.
type UserServicer interface {
	GetPublicProfile(ctx context.Context, userID string) (*PublicProfile, error)
	GetProfileByUsername(ctx context.Context, username string) (*PublicProfile, error)
}
