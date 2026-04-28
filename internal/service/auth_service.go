package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Deta0ne/project-go-be/internal/domain"
	"github.com/golang-jwt/jwt/v5"
	"github.com/oklog/ulid/v2"
	"golang.org/x/crypto/bcrypt"
)

type AuthService struct {
	userRepo  domain.UserRepository
	jwtSecret []byte
	jwtIssuer string
	jwtTTL    time.Duration
}

// authClaims is an internal JWT payload type; unexported because callers receive *domain.Claims.
type authClaims struct {
	UserID   string `json:"user_id"`
	Email    string `json:"email"`
	Username string `json:"username"`
	jwt.RegisteredClaims
}

var usernameRegex = regexp.MustCompile(`^[a-z0-9_]{3,30}$`)

func NewAuthService(userRepo domain.UserRepository, jwtSecret string, jwtIssuer string, jwtTTL time.Duration) (*AuthService, error) {
	if jwtSecret == "" {
		return nil, fmt.Errorf("new auth service: jwt secret is required")
	}

	return &AuthService{
		userRepo:  userRepo,
		jwtSecret: []byte(jwtSecret),
		jwtIssuer: jwtIssuer,
		jwtTTL:    jwtTTL,
	}, nil
}

func (s *AuthService) Register(ctx context.Context, email, password, username string) (*domain.User, error) {
	normalizedEmail := strings.ToLower(strings.TrimSpace(email))
	normalizedUsername := strings.ToLower(strings.TrimSpace(username))
	if normalizedEmail == "" {
		return nil, domain.ErrEmailInvalid
	}
	if normalizedUsername == "" {
		return nil, domain.ErrUsernameRequired
	}
	if !usernameRegex.MatchString(normalizedUsername) {
		return nil, domain.ErrUsernameInvalid
	}
	if len(password) < 8 {
		return nil, domain.ErrPasswordTooShort
	}

	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("register: hash password: %w", err)
	}

	user := &domain.User{
		ID:           ulid.Make().String(),
		Email:        normalizedEmail,
		Username:     normalizedUsername,
		PasswordHash: string(hashedPassword),
	}

	if err := s.userRepo.Create(ctx, user); err != nil {
		if errors.Is(err, domain.ErrEmailAlreadyExists) || errors.Is(err, domain.ErrUsernameExists) {
			return nil, err
		}
		return nil, fmt.Errorf("register: create user: %w", err)
	}

	return user, nil
}

func (s *AuthService) Login(ctx context.Context, email string, password string) (string, *domain.User, error) {
	normalizedEmail := strings.ToLower(strings.TrimSpace(email))
	// password is intentionally NOT trimmed — leading/trailing spaces are part of the credential.
	if normalizedEmail == "" || password == "" {
		return "", nil, domain.ErrInvalidCredentials
	}

	user, err := s.userRepo.GetByEmail(ctx, normalizedEmail)
	if err != nil {
		if errors.Is(err, domain.ErrUserNotFound) {
			return "", nil, domain.ErrInvalidCredentials
		}
		return "", nil, fmt.Errorf("login: get user by email: %w", err)
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		return "", nil, domain.ErrInvalidCredentials
	}

	token, err := s.generateToken(user)
	if err != nil {
		return "", nil, fmt.Errorf("login: generate token: %w", err)
	}

	return token, user, nil
}

func (s *AuthService) ParseToken(tokenString string) (*domain.Claims, error) {
	raw := &authClaims{}
	token, err := jwt.ParseWithClaims(tokenString, raw, func(token *jwt.Token) (any, error) {
		if token.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, fmt.Errorf("unexpected signing method: %s", token.Method.Alg())
		}
		return s.jwtSecret, nil
	})
	if err != nil {
		return nil, fmt.Errorf("parse token: %w", err)
	}

	if !token.Valid {
		return nil, fmt.Errorf("parse token: token is invalid")
	}

	return &domain.Claims{
		UserID:   raw.UserID,
		Email:    raw.Email,
		Username: raw.Username,
	}, nil
}

func (s *AuthService) generateToken(user *domain.User) (string, error) {
	now := time.Now().UTC()
	claims := authClaims{
		UserID:   user.ID,
		Email:    user.Email,
		Username: user.Username,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    s.jwtIssuer,
			Subject:   user.ID,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(s.jwtTTL)),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	tokenString, err := token.SignedString(s.jwtSecret)
	if err != nil {
		return "", fmt.Errorf("sign token: %w", err)
	}

	return tokenString, nil
}
