package storage

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/Deta0ne/project-go-be/internal/domain"
)

type InMemoryUserRepository struct {
	mu    sync.RWMutex
	users map[string]*domain.User
}

func NewInMemoryUserRepository() *InMemoryUserRepository {
	return &InMemoryUserRepository{
		users: make(map[string]*domain.User),
	}
}

func (r *InMemoryUserRepository) Create(ctx context.Context, user *domain.User) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	// Check for existing email
	for _, u := range r.users {
		if strings.EqualFold(u.Email, user.Email) {
			return domain.ErrEmailAlreadyExists
		}
		if strings.EqualFold(u.Username, user.Username) {
			return domain.ErrUsernameExists
		}
	}

	user.CreatedAt = time.Now().UTC()
	r.users[user.ID] = user

	return nil
}

func (r *InMemoryUserRepository) GetByEmail(ctx context.Context, email string) (*domain.User, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	for _, u := range r.users {
		if strings.EqualFold(u.Email, email) {
			// Return a copy so callers cannot mutate the stored record through the pointer.
			copy := *u
			return &copy, nil
		}
	}

	return nil, domain.ErrUserNotFound
}

func (r *InMemoryUserRepository) GetByUsername(ctx context.Context, username string) (*domain.User, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	for _, u := range r.users {
		if strings.EqualFold(u.Username, username) {
			copy := *u
			return &copy, nil
		}
	}

	return nil, domain.ErrUserNotFound
}

func (r *InMemoryUserRepository) GetByID(ctx context.Context, id string) (*domain.User, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	u, ok := r.users[id]
	if !ok {
		return nil, domain.ErrUserNotFound
	}

	copy := *u
	return &copy, nil
}

func (r *InMemoryUserRepository) EnsureAgentUser(ctx context.Context, id, email, username string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, ok := r.users[id]; ok {
		r.users[id].Email = email
		r.users[id].Username = username
		return nil
	}
	r.users[id] = &domain.User{
		ID:           id,
		Email:        email,
		Username:     username,
		PasswordHash: "!",
		CreatedAt:    time.Now().UTC(),
	}
	return nil
}
