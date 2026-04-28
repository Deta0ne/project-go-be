package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/Deta0ne/project-go-be/internal/domain"
)

const maxRequestBodyBytes = 1 << 20 // 1 MB

type AuthHandler struct {
	authService    domain.AuthServicer
	cookieName     string
	tokenTTL       time.Duration
	cookieSameSite http.SameSite
	cookieSecure   bool
}

type authRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Username string `json:"username,omitempty"`
}

// NewAuthHandler wires the auth service plus the cookie attributes used for
// login/logout Set-Cookie headers. SameSite + Secure must be configured
// explicitly because browser cross-origin credential rules depend on them
// (SameSite=None + Secure=true is required when the FE runs on a different
// origin from the API).
func NewAuthHandler(
	authService domain.AuthServicer,
	cookieName string,
	tokenTTL time.Duration,
	cookieSameSite http.SameSite,
	cookieSecure bool,
) *AuthHandler {
	return &AuthHandler{
		authService:    authService,
		cookieName:     cookieName,
		tokenTTL:       tokenTTL,
		cookieSameSite: cookieSameSite,
		cookieSecure:   cookieSecure,
	}
}

func (h *AuthHandler) Register(w http.ResponseWriter, r *http.Request) {
	req, err := decodeAuthRequest(w, r, true)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.Password) < 8 {
		writeJSONError(w, http.StatusBadRequest, "password must be at least 8 characters")
		return
	}

	user, err := h.authService.Register(r.Context(), req.Email, req.Password, req.Username)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrEmailAlreadyExists):
			writeJSONError(w, http.StatusConflict, "email already exists")
		case errors.Is(err, domain.ErrUsernameExists):
			writeJSONError(w, http.StatusConflict, "username already exists")
		case errors.Is(err, domain.ErrEmailInvalid):
			writeJSONError(w, http.StatusBadRequest, "invalid email format")
		case errors.Is(err, domain.ErrUsernameInvalid):
			writeJSONError(w, http.StatusBadRequest, "invalid username format")
		case errors.Is(err, domain.ErrUsernameRequired):
			writeJSONError(w, http.StatusBadRequest, "username is required")
		case errors.Is(err, domain.ErrPasswordTooShort):
			writeJSONError(w, http.StatusBadRequest, "password must be at least 8 characters")
		default:
			writeJSONError(w, http.StatusInternalServerError, "internal server error")
		}
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":         user.ID,
		"email":      user.Email,
		"username":   user.Username,
		"created_at": user.CreatedAt,
	})
}

func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	req, err := decodeAuthRequest(w, r, false)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	token, _, err := h.authService.Login(r.Context(), req.Email, req.Password)
	if err != nil {
		if errors.Is(err, domain.ErrInvalidCredentials) {
			writeJSONError(w, http.StatusUnauthorized, "invalid credentials")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     h.cookieName,
		Value:    token,
		Path:     "/",
		Expires:  time.Now().Add(h.tokenTTL),
		MaxAge:   int(h.tokenTTL.Seconds()),
		HttpOnly: true,
		Secure:   h.cookieSecure,
		SameSite: h.cookieSameSite,
	})

	writeJSON(w, http.StatusOK, map[string]string{
		"message": "login successful",
	})
}

func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     h.cookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   h.cookieSecure,
		SameSite: h.cookieSameSite,
	})

	writeJSON(w, http.StatusOK, map[string]string{
		"message": "logout successful",
	})
}

func decodeAuthRequest(w http.ResponseWriter, r *http.Request, requireUsername bool) (*authRequest, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)

	var req authRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&req); err != nil {
		return nil, fmt.Errorf("invalid request body")
	}

	req.Email = strings.TrimSpace(req.Email)
	req.Username = strings.TrimSpace(req.Username)
	// Password is intentionally NOT trimmed — spaces are valid credential characters.

	if req.Email == "" || req.Password == "" {
		return nil, fmt.Errorf("email and password are required")
	}
	if requireUsername && req.Username == "" {
		return nil, fmt.Errorf("username is required")
	}

	if !isValidEmail(req.Email) {
		return nil, fmt.Errorf("invalid email format")
	}

	return &req, nil
}

// isValidEmail performs a basic RFC 5322 format check using the standard library.
// addr.Address == email ensures no display-name format like "Name <user@domain.com>" slips through.
func isValidEmail(email string) bool {
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email {
		return false
	}
	parts := strings.SplitN(addr.Address, "@", 2)
	return len(parts) == 2 && strings.Contains(parts[1], ".")
}

func writeJSON(w http.ResponseWriter, statusCode int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, statusCode int, message string) {
	writeJSON(w, statusCode, map[string]string{"error": message})
}
