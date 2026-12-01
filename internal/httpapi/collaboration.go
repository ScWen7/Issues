package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func currentUserID(ctx context.Context) string {
	if user := currentUserFromContext(ctx); user != nil {
		return user.ID
	}
	return ""
}

func writeAssignmentError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, workflow.ErrInvalidAssignment):
		writeErr(w, http.StatusBadRequest, err)
	case errors.Is(err, repo.ErrNotFound):
		writeErr(w, http.StatusNotFound, err)
	default:
		writeErr(w, http.StatusInternalServerError, err)
	}
}

func (s *Server) handleAssignTask(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AssigneeID  *string                    `json:"assigneeId"`
		SetAssignee bool                       `json:"setAssignee"`
		StageKey    domain.StageKey            `json:"stageKey"`
		StageOwners map[domain.StageKey]string `json:"stageOwners"`
		Note        string                     `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in := workflow.AssignTaskInput{
		TaskID: r.PathValue("id"), SetAssignee: body.SetAssignee,
		StageKey: body.StageKey, StageOwners: body.StageOwners,
		AssignedByID: currentUserID(r.Context()), Note: body.Note,
	}
	if body.AssigneeID != nil {
		in.AssigneeID = *body.AssigneeID
		in.SetAssignee = true
	}
	task, err := s.engine.AssignTask(r.Context(), in)
	if err != nil {
		writeAssignmentError(w, err)
		return
	}
	events, err := s.store.ListTaskAssignmentEvents(r.Context(), task.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"task": task, "assignmentEvents": nonNil(events)})
}

func (s *Server) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID := currentUserID(ctx)
	if userID == "" {
		writeJSON(w, http.StatusOK, map[string]any{"notifications": []domain.Notification{}, "unreadCount": 0})
		return
	}
	query := r.URL.Query()
	limit, _ := strconv.Atoi(query.Get("limit"))
	notifications, err := s.store.ListNotifications(ctx, userID, query.Get("unreadOnly") == "true", limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	count, err := s.store.CountUnreadNotifications(ctx, userID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notifications": nonNil(notifications), "unreadCount": count})
}

func (s *Server) handleReadNotification(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID := currentUserID(ctx)
	err := s.store.MarkNotificationRead(ctx, userID, r.PathValue("id"), time.Now().UTC())
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	count, err := s.store.CountUnreadNotifications(ctx, userID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "unreadCount": count})
}

func (s *Server) handleReadAllNotifications(w http.ResponseWriter, r *http.Request) {
	if err := s.store.MarkAllNotificationsRead(r.Context(), currentUserID(r.Context()), time.Now().UTC()); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "unreadCount": 0})
}
