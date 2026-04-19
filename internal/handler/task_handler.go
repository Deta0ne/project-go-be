package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/Deta0ne/project-go-be/internal/domain"
)

type TaskHandler struct {
	tasks domain.TaskServicer
}

func NewTaskHandler(tasks domain.TaskServicer) *TaskHandler {
	return &TaskHandler{tasks: tasks}
}

type createTaskRequest struct {
	Title       string     `json:"title"`
	Description string     `json:"description"`
	Status      string     `json:"status,omitempty"`
	Priority    string     `json:"priority,omitempty"`
	AssigneeID  *string    `json:"assignee_id,omitempty"`
	DueDate     *time.Time `json:"due_date,omitempty"`
}

func (h *TaskHandler) CreateInProject(w http.ResponseWriter, r *http.Request) {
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

	var req createTaskRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	input := domain.TaskCreateInput{
		Title:       req.Title,
		Description: req.Description,
		Status:      domain.TaskStatus(req.Status),
		Priority:    domain.TaskPriority(req.Priority),
		AssigneeID:  req.AssigneeID,
		DueDate:     req.DueDate,
	}
	task, err := h.tasks.Create(r.Context(), callerID, projectID, input)
	if err != nil {
		writeTaskError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, task)
}

func (h *TaskHandler) ListByProject(w http.ResponseWriter, r *http.Request) {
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
	filter, err := readTaskFilter(r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	tasks, err := h.tasks.ListByProject(r.Context(), callerID, projectID, filter)
	if err != nil {
		writeTaskError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tasks)
}

func (h *TaskHandler) ListMine(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	filter, err := readTaskFilter(r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	// AssigneeID is implicit on this endpoint; ignore any client value.
	filter.AssigneeID = nil
	tasks, err := h.tasks.ListMine(r.Context(), callerID, filter)
	if err != nil {
		writeTaskError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tasks)
}

func (h *TaskHandler) Get(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	taskID := r.PathValue("id")
	if taskID == "" {
		writeJSONError(w, http.StatusBadRequest, "task id is required")
		return
	}
	task, err := h.tasks.Get(r.Context(), callerID, taskID)
	if err != nil {
		writeTaskError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (h *TaskHandler) Update(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	taskID := r.PathValue("id")
	if taskID == "" {
		writeJSONError(w, http.StatusBadRequest, "task id is required")
		return
	}

	patch, err := decodeTaskUpdate(w, r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	task, err := h.tasks.Update(r.Context(), callerID, taskID, patch)
	if err != nil {
		writeTaskError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (h *TaskHandler) Delete(w http.ResponseWriter, r *http.Request) {
	callerID, ok := domain.UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	taskID := r.PathValue("id")
	if taskID == "" {
		writeJSONError(w, http.StatusBadRequest, "task id is required")
		return
	}
	if err := h.tasks.Delete(r.Context(), callerID, taskID); err != nil {
		writeTaskError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// decodeTaskUpdate distinguishes three states for nullable fields (assignee_id, due_date):
//   - key absent          -> no change
//   - key present, null   -> clear the field
//   - key present, value  -> set the field
//
// We achieve this by first decoding into a map of RawMessage so we can detect
// presence, then unmarshalling each known key individually.
func decodeTaskUpdate(w http.ResponseWriter, r *http.Request) (domain.TaskUpdate, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)

	var raw map[string]json.RawMessage
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return domain.TaskUpdate{}, fmt.Errorf("invalid request body")
	}

	var patch domain.TaskUpdate
	allowed := map[string]struct{}{
		"title": {}, "description": {}, "status": {}, "priority": {},
		"assignee_id": {}, "due_date": {},
	}
	for key := range raw {
		if _, ok := allowed[key]; !ok {
			return domain.TaskUpdate{}, fmt.Errorf("unknown field: %s", key)
		}
	}

	if v, ok := raw["title"]; ok {
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return domain.TaskUpdate{}, fmt.Errorf("title must be a string")
		}
		patch.Title = &s
	}
	if v, ok := raw["description"]; ok {
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return domain.TaskUpdate{}, fmt.Errorf("description must be a string")
		}
		patch.Description = &s
	}
	if v, ok := raw["status"]; ok {
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return domain.TaskUpdate{}, fmt.Errorf("status must be a string")
		}
		st := domain.TaskStatus(s)
		patch.Status = &st
	}
	if v, ok := raw["priority"]; ok {
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return domain.TaskUpdate{}, fmt.Errorf("priority must be a string")
		}
		p := domain.TaskPriority(s)
		patch.Priority = &p
	}
	if v, ok := raw["assignee_id"]; ok {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			patch.ClearAssignee = true
		} else {
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				return domain.TaskUpdate{}, fmt.Errorf("assignee_id must be a string or null")
			}
			patch.AssigneeID = &s
		}
	}
	if v, ok := raw["due_date"]; ok {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			patch.ClearDueDate = true
		} else {
			var t time.Time
			if err := json.Unmarshal(v, &t); err != nil {
				return domain.TaskUpdate{}, fmt.Errorf("due_date must be RFC3339 timestamp or null")
			}
			patch.DueDate = &t
		}
	}
	return patch, nil
}

// readTaskFilter pulls optional list-filter parameters from the query string.
// Unknown query params are ignored (they may be added by future versions).
func readTaskFilter(r *http.Request) (domain.TaskFilter, error) {
	q := r.URL.Query()
	var f domain.TaskFilter

	if v := q.Get("status"); v != "" {
		s := domain.TaskStatus(v)
		if !s.IsValid() {
			return f, fmt.Errorf("invalid status filter")
		}
		f.Status = &s
	}
	if v := q.Get("priority"); v != "" {
		p := domain.TaskPriority(v)
		if !p.IsValid() {
			return f, fmt.Errorf("invalid priority filter")
		}
		f.Priority = &p
	}
	if v := q.Get("assignee_id"); v != "" {
		id := v
		f.AssigneeID = &id
	}

	limit, offset := readPagination(r)
	f.Limit = limit
	f.Offset = offset
	return f, nil
}

// readPagination parses ?limit and ?offset, falling back to zeros so the
// storage layer can apply defaults uniformly.
func readPagination(r *http.Request) (int, int) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	return limit, offset
}

func writeTaskError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrTaskNotFound):
		writeJSONError(w, http.StatusNotFound, "task not found")
	case errors.Is(err, domain.ErrProjectNotFound):
		writeJSONError(w, http.StatusNotFound, "project not found")
	case errors.Is(err, domain.ErrNotProjectMember):
		writeJSONError(w, http.StatusNotFound, "project not found")
	case errors.Is(err, domain.ErrInsufficientRole):
		writeJSONError(w, http.StatusForbidden, "insufficient role")
	case errors.Is(err, domain.ErrTaskAssigneeUnknown):
		writeJSONError(w, http.StatusBadRequest, "assignee must be a project member")
	case errors.Is(err, domain.ErrTaskTitleEmpty):
		writeJSONError(w, http.StatusBadRequest, "title is required")
	case errors.Is(err, domain.ErrInvalidTaskStatus):
		writeJSONError(w, http.StatusBadRequest, "invalid status")
	case errors.Is(err, domain.ErrInvalidTaskPriority):
		writeJSONError(w, http.StatusBadRequest, "invalid priority")
	default:
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
	}
}
