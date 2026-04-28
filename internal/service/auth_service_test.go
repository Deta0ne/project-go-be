package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Deta0ne/project-go-be/internal/domain"
	"github.com/Deta0ne/project-go-be/internal/service"
	"github.com/Deta0ne/project-go-be/internal/storage"
)

func newTestAuthService(t *testing.T) *service.AuthService {
	t.Helper()
	repo := storage.NewInMemoryUserRepository()
	svc, err := service.NewAuthService(repo, "test-secret-key", "issuer", time.Hour)
	if err != nil {
		t.Fatalf("create auth service: %v", err)
	}
	return svc
}

func TestAuthService_Register(t *testing.T) {
	tests := []struct {
		name          string
		email         string
		password      string
		username      string
		setup         func(svc *service.AuthService)
		expectedError error
	}{
		{
			name:          "valid registration",
			email:         "test@test.com",
			password:      "secret123",
			username:      "test_user",
			expectedError: nil,
		},
		{
			name:          "empty email",
			email:         "",
			password:      "secret123",
			username:      "test_user",
			expectedError: domain.ErrEmailInvalid,
		},
		{
			name:          "short password",
			email:         "test2@test.com",
			password:      "123",
			username:      "test_user",
			expectedError: domain.ErrPasswordTooShort,
		},
		{
			name:     "duplicate email",
			email:    "duplicate@test.com",
			password: "secret123",
			username: "test_user",
			setup: func(svc *service.AuthService) {
				_, _ = svc.Register(context.Background(), "duplicate@test.com", "secret123", "existing_user")
			},
			expectedError: domain.ErrEmailAlreadyExists,
		},
		{
			name:          "missing username",
			email:         "test3@test.com",
			password:      "secret123",
			username:      "",
			expectedError: domain.ErrUsernameRequired,
		},
		{
			name:          "invalid username format",
			email:         "test4@test.com",
			password:      "secret123",
			username:      "bad-username",
			expectedError: domain.ErrUsernameInvalid,
		},
		{
			name:     "duplicate username",
			email:    "unique1@test.com",
			password: "secret123",
			username: "sameuser",
			setup: func(svc *service.AuthService) {
				_, _ = svc.Register(context.Background(), "unique2@test.com", "secret123", "sameuser")
			},
			expectedError: domain.ErrUsernameExists,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := newTestAuthService(t)

			if tt.setup != nil {
				tt.setup(svc)
			}

			_, err := svc.Register(context.Background(), tt.email, tt.password, tt.username)

			if tt.expectedError != nil {
				if err == nil {
					t.Errorf("expected error %v, got nil", tt.expectedError)
					return
				}
				if !errors.Is(err, tt.expectedError) {
					t.Errorf("expected error %v, got %v", tt.expectedError, err)
				}
			} else if err != nil {
				t.Errorf("expected no error, got %v", err)
			}
		})
	}
}

func TestAuthService_Login(t *testing.T) {
	tests := []struct {
		name          string
		email         string
		password      string
		expectedError error
	}{
		{
			name:          "valid login",
			email:         "test@test.com",
			password:      "secret123",
			expectedError: nil,
		},
		{
			name:          "wrong password",
			email:         "test@test.com",
			password:      "wrongpass",
			expectedError: domain.ErrInvalidCredentials,
		},
		{
			name:          "non-existent user",
			email:         "notfound@test.com",
			password:      "secret123",
			expectedError: domain.ErrInvalidCredentials,
		},
		{
			name:          "empty credentials",
			email:         "",
			password:      "",
			expectedError: domain.ErrInvalidCredentials,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := newTestAuthService(t)
			_, _ = svc.Register(context.Background(), "test@test.com", "secret123", "test_user")

			token, user, err := svc.Login(context.Background(), tt.email, tt.password)

			if tt.expectedError != nil {
				if !errors.Is(err, tt.expectedError) {
					t.Errorf("expected error %v, got %v", tt.expectedError, err)
				}
			} else {
				if err != nil {
					t.Errorf("expected no error, got %v", err)
				}
				if token == "" {
					t.Errorf("expected token, got empty string")
				}
				if user == nil {
					t.Errorf("expected user, got nil")
				}
			}
		})
	}
}
