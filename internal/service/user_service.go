package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/Deta0ne/project-go-be/internal/domain"
)

type UserService struct {
	userRepo domain.UserRepository
}

func NewUserService(userRepo domain.UserRepository) *UserService {
	return &UserService{userRepo: userRepo}
}

// GetPublicProfile returns the non-sensitive profile of any user by ID.
// Sensitive fields (e.g. PasswordHash) are stripped by domain.User.ToPublic().
func (s *UserService) GetPublicProfile(ctx context.Context, userID string) (*domain.PublicProfile, error) {
	user, err := s.userRepo.GetByID(ctx, userID)
	if err != nil {
		if errors.Is(err, domain.ErrUserNotFound) {
			return nil, domain.ErrUserNotFound
		}
		return nil, fmt.Errorf("get public profile: %w", err)
	}

	profile := user.ToPublic()
	return &profile, nil
}

// GetProfileByUsername returns the non-sensitive profile of any user by Username.
func (s *UserService) GetProfileByUsername(ctx context.Context, username string) (*domain.PublicProfile, error) {
	user, err := s.userRepo.GetByUsername(ctx, username)
	if err != nil {
		if errors.Is(err, domain.ErrUserNotFound) {
			return nil, domain.ErrUserNotFound
		}
		return nil, fmt.Errorf("get public profile by username: %w", err)
	}

	profile := user.ToPublic()
	return &profile, nil
}
