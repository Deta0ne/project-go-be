package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/Deta0ne/project-go-be/internal/domain"
)

type ProjectHandler struct {
	projects domain.ProjectServicer
	users    domain.UserRepository
}

func NewProjectHandler(projects domain.ProjectServicer, users domain.UserRepository) *ProjectHandler {
	return &ProjectHandler{projects: projects, users: users}
}

type createProjectRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type updateProjectRequest struct {
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
}

type addMemberRequest struct {
	Username string `json:"username"`
	Role     string `json:"role"`
}

type updateMemberRoleRequest struct {
	Role string `json:"role"`
}

// createProjectResponse wraps the project + AI-generated roadmap so the FE
// gets everything it needs to render the planning view in a single round-trip.
type createProjectResponse struct {
	Project *domain.Project `json:"project"`
	Roadmap *domain.Roadmap `json:"roadmap"`
}

func (h *ProjectHandler) Create(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req createProjectRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	project, roadmap, err := h.projects.Create(r.Context(), callerID, req.Name, req.Description)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, createProjectResponse{Project: project, Roadmap: roadmap})
}

func (h *ProjectHandler) List(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	limit, offset := readPagination(r)
	projects, err := h.projects.List(r.Context(), callerID, limit, offset)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, projects)
}

func (h *ProjectHandler) Get(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	projectID := r.PathValue("id")
	if projectID == "" {
		writeJSONError(w, http.StatusBadRequest, "project id is required")
		return
	}
	project, err := h.projects.Get(r.Context(), callerID, projectID)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, project)
}

func (h *ProjectHandler) Update(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	projectID := r.PathValue("id")
	if projectID == "" {
		writeJSONError(w, http.StatusBadRequest, "project id is required")
		return
	}

	var req updateProjectRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	patch := domain.ProjectUpdate{
		Name:        req.Name,
		Description: req.Description,
	}
	project, err := h.projects.Update(r.Context(), callerID, projectID, patch)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, project)
}

func (h *ProjectHandler) Delete(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	projectID := r.PathValue("id")
	if projectID == "" {
		writeJSONError(w, http.StatusBadRequest, "project id is required")
		return
	}
	if err := h.projects.Delete(r.Context(), callerID, projectID); err != nil {
		writeProjectError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *ProjectHandler) ListMembers(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	projectID := r.PathValue("id")
	if projectID == "" {
		writeJSONError(w, http.StatusBadRequest, "project id is required")
		return
	}
	members, err := h.projects.ListMembers(r.Context(), callerID, projectID)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, members)
}

func (h *ProjectHandler) AddMember(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	projectID := r.PathValue("id")
	if projectID == "" {
		writeJSONError(w, http.StatusBadRequest, "project id is required")
		return
	}

	var req addMemberRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Username == "" {
		writeJSONError(w, http.StatusBadRequest, "username is required")
		return
	}

	user, err := h.users.GetByUsername(r.Context(), req.Username)
	if err != nil {
		if errors.Is(err, domain.ErrUserNotFound) {
			writeJSONError(w, http.StatusNotFound, "user not found")
			return
		}
		writeProjectError(w, err)
		return
	}

	m, err := h.projects.AddMember(r.Context(), callerID, projectID, user.ID, domain.Role(req.Role))
	if err != nil {
		writeProjectError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

func (h *ProjectHandler) UpdateMemberRole(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	projectID := r.PathValue("id")
	targetID := r.PathValue("userId")
	if projectID == "" || targetID == "" {
		writeJSONError(w, http.StatusBadRequest, "project id and user id are required")
		return
	}

	var req updateMemberRoleRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	m, err := h.projects.UpdateMemberRole(r.Context(), callerID, projectID, targetID, domain.Role(req.Role))
	if err != nil {
		writeProjectError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (h *ProjectHandler) RemoveMember(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	projectID := r.PathValue("id")
	targetID := r.PathValue("userId")
	if projectID == "" || targetID == "" {
		writeJSONError(w, http.StatusBadRequest, "project id and user id are required")
		return
	}
	if err := h.projects.RemoveMember(r.Context(), callerID, projectID, targetID); err != nil {
		writeProjectError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *ProjectHandler) GetRoadmap(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	projectID := r.PathValue("id")
	if projectID == "" {
		writeJSONError(w, http.StatusBadRequest, "project id is required")
		return
	}
	roadmap, err := h.projects.GetRoadmap(r.Context(), callerID, projectID)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, roadmap)
}

func (h *ProjectHandler) RegenerateRoadmap(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	projectID := r.PathValue("id")
	if projectID == "" {
		writeJSONError(w, http.StatusBadRequest, "project id is required")
		return
	}
	roadmap, err := h.projects.RegenerateRoadmap(r.Context(), callerID, projectID)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, roadmap)
}

// writeProjectError centralizes the sentinel-error -> HTTP-status mapping for the
// project + membership domain. Membership-related "not member" errors are mapped
// to 403 (after a route-level membership check); for the Get endpoint we collapse
// to 404 to avoid leaking project existence to outsiders.
func writeProjectError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrProjectNotFound):
		writeJSONError(w, http.StatusNotFound, "project not found")
	case errors.Is(err, domain.ErrNotProjectMember):
		// Treat as not-found to avoid disclosing private projects.
		writeJSONError(w, http.StatusNotFound, "project not found")
	case errors.Is(err, domain.ErrInsufficientRole):
		writeJSONError(w, http.StatusForbidden, "insufficient role")
	case errors.Is(err, domain.ErrAlreadyProjectMember):
		writeJSONError(w, http.StatusConflict, "user is already a member")
	case errors.Is(err, domain.ErrLastOwner):
		writeJSONError(w, http.StatusConflict, "project must keep at least one owner")
	case errors.Is(err, domain.ErrInvalidRole):
		writeJSONError(w, http.StatusBadRequest, "invalid role")
	case errors.Is(err, domain.ErrCannotTargetSelf):
		writeJSONError(w, http.StatusBadRequest, "cannot target yourself")
	case errors.Is(err, domain.ErrProjectNameEmpty):
		writeJSONError(w, http.StatusBadRequest, "project name is required")
	case errors.Is(err, domain.ErrProjectDescriptionInvalid):
		writeJSONError(w, http.StatusBadRequest, "project description must be a valid JSON object string")
	case errors.Is(err, domain.ErrProjectDescriptionIncomplete):
		writeJSONError(w, http.StatusBadRequest, "project description must include description, team and estimatedDuration")
	case errors.Is(err, domain.ErrUserNotFound):
		writeJSONError(w, http.StatusNotFound, "user not found")
	case errors.Is(err, domain.ErrRoadmapGenerationTimeout):
		writeJSONError(w, http.StatusGatewayTimeout, "roadmap generation timed out")
	case errors.Is(err, domain.ErrRoadmapGenerationFailed):
		writeJSONError(w, http.StatusBadGateway, "roadmap generation failed")
	case errors.Is(err, domain.ErrRoadmapNotFound):
		writeJSONError(w, http.StatusNotFound, "roadmap not found")
	default:
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
	}
}

// decodeJSONBody is a strict JSON decoder used by every handler in this package.
// It rejects unknown fields and bodies larger than maxRequestBodyBytes,
// matching the conventions established by the auth handler.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid request body")
	}
	return nil
}
