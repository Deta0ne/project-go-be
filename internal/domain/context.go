package domain

import "context"

// contextKey is a private type to prevent key collisions with other packages.
type contextKey string

const (
	userIDContextKey    contextKey = "auth_user_id"
	userEmailContextKey contextKey = "auth_user_email"
	usernameContextKey  contextKey = "auth_username"
)

// WithUserClaims stores authenticated user identity into the context.
// Called once by AuthMiddleware after token validation.
func WithUserClaims(ctx context.Context, userID, email, username string) context.Context {
	ctx = context.WithValue(ctx, userIDContextKey, userID)
	ctx = context.WithValue(ctx, userEmailContextKey, email)
	ctx = context.WithValue(ctx, usernameContextKey, username)
	return ctx
}

// UserIDFromContext extracts the authenticated user's ID from the context.
func UserIDFromContext(ctx context.Context) (string, bool) {
	userID, ok := ctx.Value(userIDContextKey).(string)
	return userID, ok
}

// UserEmailFromContext extracts the authenticated user's email from the context.
func UserEmailFromContext(ctx context.Context) (string, bool) {
	email, ok := ctx.Value(userEmailContextKey).(string)
	return email, ok
}

// UsernameFromContext extracts the authenticated user's username from context.
func UsernameFromContext(ctx context.Context) (string, bool) {
	username, ok := ctx.Value(usernameContextKey).(string)
	return username, ok
}
