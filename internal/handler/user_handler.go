package handler

import (
	"errors"
	"net/http"

	"github.com/Deta0ne/project-go-be/internal/domain"
)

type UserHandler struct {
	userService domain.UserServicer
}

func NewUserHandler(userService domain.UserServicer) *UserHandler {
	return &UserHandler{userService: userService}
}

// GetProfile handles GET /users/{id}.
// Returns the public profile of any user. No authentication required.
func (h *UserHandler) GetProfile(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("id")
	if userID == "" {
		writeJSONError(w, http.StatusBadRequest, "user id is required")
		return
	}

	profile, err := h.userService.GetPublicProfile(r.Context(), userID)
	if err != nil {
		if errors.Is(err, domain.ErrUserNotFound) {
			writeJSONError(w, http.StatusNotFound, "user not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
		return
	}

	writeJSON(w, http.StatusOK, profile)
}
