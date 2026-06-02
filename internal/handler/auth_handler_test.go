package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Deta0ne/project-go-be/internal/handler"
	"github.com/Deta0ne/project-go-be/internal/service"
	"github.com/Deta0ne/project-go-be/internal/storage"
)

func newTestHandler(t *testing.T) (*handler.AuthHandler, *service.AuthService) {
	t.Helper()
	repo := storage.NewInMemoryUserRepository()
	svc, err := service.NewAuthService(repo, "test-secret-key", "issuer", time.Hour)
	if err != nil {
		t.Fatalf("create auth service: %v", err)
	}
	return handler.NewAuthHandler(svc, "auth_token", time.Hour, http.SameSiteLaxMode, false), svc
}

func TestAuthHandler_Register(t *testing.T) {
	tests := []struct {
		name           string
		requestBody    any
		setup          func(svc *service.AuthService)
		expectedStatus int
	}{
		{
			name:           "valid registration",
			requestBody:    map[string]string{"email": "test@test.com", "password": "secret123", "username": "test_user"},
			expectedStatus: http.StatusCreated,
		},
		{
			name:           "invalid JSON",
			requestBody:    "invalid json",
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "missing fields",
			requestBody:    map[string]string{"email": "", "password": "secret123"},
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "invalid email format",
			requestBody:    map[string]string{"email": "notanemail", "password": "secret123", "username": "test_user"},
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "missing username",
			requestBody:    map[string]string{"email": "test@test.com", "password": "secret123"},
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:        "existing email",
			requestBody: map[string]string{"email": "existing@test.com", "password": "secret123", "username": "new_user"},
			setup: func(svc *service.AuthService) {
				_, _ = svc.Register(context.Background(), "existing@test.com", "secret123", "existing_user")
			},
			expectedStatus: http.StatusConflict,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, svc := newTestHandler(t)

			if tt.setup != nil {
				tt.setup(svc)
			}

			var body []byte
			if s, ok := tt.requestBody.(string); ok {
				body = []byte(s)
			} else {
				body, _ = json.Marshal(tt.requestBody)
			}

			req := httptest.NewRequest(http.MethodPost, "/auth/register", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")

			rr := httptest.NewRecorder()
			h.Register(rr, req)

			if rr.Code != tt.expectedStatus {
				t.Errorf("expected status %d, got %d", tt.expectedStatus, rr.Code)
			}
		})
	}
}

func TestAuthHandler_Login(t *testing.T) {
	tests := []struct {
		name           string
		requestBody    any
		expectedStatus int
		expectCookie   bool
	}{
		{
			name:           "valid login",
			requestBody:    map[string]string{"email": "test@test.com", "password": "secret123"},
			expectedStatus: http.StatusOK,
			expectCookie:   true,
		},
		{
			name:           "wrong credentials",
			requestBody:    map[string]string{"email": "test@test.com", "password": "wrong"},
			expectedStatus: http.StatusUnauthorized,
			expectCookie:   false,
		},
		{
			name:           "invalid format",
			requestBody:    "invalid json",
			expectedStatus: http.StatusBadRequest,
			expectCookie:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, svc := newTestHandler(t)
			_, _ = svc.Register(context.Background(), "test@test.com", "secret123", "test_user")

			var body []byte
			if s, ok := tt.requestBody.(string); ok {
				body = []byte(s)
			} else {
				body, _ = json.Marshal(tt.requestBody)
			}

			req := httptest.NewRequest(http.MethodPost, "/auth/login", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")

			rr := httptest.NewRecorder()
			h.Login(rr, req)

			if rr.Code != tt.expectedStatus {
				t.Errorf("expected status %d, got %d", tt.expectedStatus, rr.Code)
			}

			if tt.expectCookie {
				found := false
				for _, c := range rr.Result().Cookies() {
					if c.Name == "auth_token" {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("expected auth_token cookie to be set")
				}
			}
		})
	}
}
