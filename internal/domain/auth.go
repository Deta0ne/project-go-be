package domain

import "context"

// Claims holds the user identity extracted from a validated JWT.
// Keeping this in domain avoids leaking JWT library types into upper layers.
type Claims struct {
	UserID string
	Email  string
	Username string
}

// AuthServicer defines the contract that handler and middleware layers depend on.
// Depending on an interface (not a concrete struct) keeps layers decoupled and testable.
type AuthServicer interface {
	Register(ctx context.Context, email, password, username string) (*User, error)
	Login(ctx context.Context, email, password string) (string, *User, error)
	ParseToken(tokenString string) (*Claims, error)
}
