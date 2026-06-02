package middleware

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/Deta0ne/project-go-be/internal/domain"
)

// AuthMiddleware depends on the domain.AuthServicer interface, not a concrete implementation.
func AuthMiddleware(authService domain.AuthServicer, cookieName string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tokenString := tokenFromCookie(r, cookieName)
			if tokenString == "" {
				tokenString = tokenFromAuthorizationHeader(r)
			}

			if tokenString == "" {
				writeUnauthorized(w)
				return
			}

			claims, err := authService.ParseToken(tokenString)
			if err != nil {
				writeUnauthorized(w)
				return
			}

			ctx := domain.WithUserClaims(r.Context(), claims.UserID, claims.Email, claims.Username)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func tokenFromCookie(r *http.Request, cookieName string) string {
	cookie, err := r.Cookie(cookieName)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(cookie.Value)
}

func tokenFromAuthorizationHeader(r *http.Request) string {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if header == "" {
		return ""
	}
	const bearerPrefix = "Bearer "
	if !strings.HasPrefix(header, bearerPrefix) {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(header, bearerPrefix))
}

func writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
}
