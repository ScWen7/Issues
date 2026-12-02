package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/chat"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

func (s *Server) registerChatRoutes() {
	s.mux.HandleFunc("GET /api/chat/sessions", s.handleListChatSessions)
	s.mux.HandleFunc("POST /api/chat/sessions", s.handleCreateChatSession)
	s.mux.HandleFunc("GET /api/chat/sessions/{id}", s.handleGetChatSession)
	s.mux.HandleFunc("PATCH /api/chat/sessions/{id}", s.handleUpdateChatSession)
	s.mux.HandleFunc("DELETE /api/chat/sessions/{id}", s.handleDeleteChatSession)
	s.mux.HandleFunc("POST /api/chat/sessions/{id}/messages", s.handleSendChatMessage)
	s.mux.HandleFunc("DELETE /api/chat/sessions/{id}/messages/{msgId}", s.handleDeleteChatMessage)
	s.mux.HandleFunc("POST /api/chat/sessions/{id}/regenerate", s.handleRegenerateChatMessage)
	s.mux.HandleFunc("POST /api/chat/sessions/{id}/stop", s.handleStopChatSession)
	s.mux.HandleFunc("GET /api/chat/sessions/{id}/events", s.handleChatEventsSSE)
	s.mux.HandleFunc("POST /api/chat/sessions/{id}/promote", s.handlePromoteChatSession)
}

func (s *Server) requireChat(w http.ResponseWriter) bool {
	if s.chat == nil {
		writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("chat service not configured"))
		return false
	}
	return true
}

func (s *Server) handleListChatSessions(w http.ResponseWriter, r *http.Request) {
	if !s.requireChat(w) {
		return
	}
	sessions, err := s.chat.ListSessions(r.Context(), r.URL.Query().Get("projectId"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": nonNil(sessions)})
}

func (s *Server) handleCreateChatSession(w http.ResponseWriter, r *http.Request) {
	if !s.requireChat(w) {
		return
	}
	var in struct {
		ProjectID  string `json:"projectId"`
		Title      string `json:"title"`
		ModelAlias string `json:"modelAlias"`
		AgentID    string `json:"agentId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	sess, err := s.chat.CreateSession(r.Context(), in.ProjectID, in.Title, in.ModelAlias, in.AgentID)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.emitEntityChanged("chat_session", sess.ID, sess.ProjectID, "created")
	writeJSON(w, http.StatusCreated, sess)
}

func (s *Server) handleGetChatSession(w http.ResponseWriter, r *http.Request) {
	if !s.requireChat(w) {
		return
	}
	detail, err := s.chat.GetSessionDetail(r.Context(), r.PathValue("id"))
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handleUpdateChatSession(w http.ResponseWriter, r *http.Request) {
	if !s.requireChat(w) {
		return
	}
	var patch struct {
		Title      *string `json:"title"`
		Pinned     *bool   `json:"pinned"`
		ModelAlias *string `json:"modelAlias"`
		AgentID    *string `json:"agentId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	sess, err := s.chat.UpdateSession(r.Context(), r.PathValue("id"), patch.Title, patch.Pinned, patch.ModelAlias, patch.AgentID)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.emitEntityChanged("chat_session", sess.ID, sess.ProjectID, "updated")
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleDeleteChatSession(w http.ResponseWriter, r *http.Request) {
	if !s.requireChat(w) {
		return
	}
	session, err := s.store.GetChatSession(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	err = s.chat.DeleteSession(r.Context(), session.ID)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.emitEntityChanged("chat_session", session.ID, session.ProjectID, "deleted")
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleSendChatMessage(w http.ResponseWriter, r *http.Request) {
	if !s.requireChat(w) {
		return
	}
	var in chat.SendMessageInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.SessionID = r.PathValue("id")
	res, err := s.chat.SendMessage(r.Context(), in)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, chat.ErrSessionBusy) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	status := http.StatusOK
	if in.Async {
		status = http.StatusAccepted
	}
	writeJSON(w, status, res)
}

func (s *Server) handleDeleteChatMessage(w http.ResponseWriter, r *http.Request) {
	if !s.requireChat(w) {
		return
	}
	err := s.chat.DeleteMessage(r.Context(), r.PathValue("id"), r.PathValue("msgId"))
	if errors.Is(err, chat.ErrSessionBusy) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleRegenerateChatMessage(w http.ResponseWriter, r *http.Request) {
	if !s.requireChat(w) {
		return
	}
	var in chat.RegenerateInput
	if !readOptionalJSON(w, r, &in) {
		return
	}
	in.SessionID = r.PathValue("id")
	msg, err := s.chat.RegenerateLastAssistant(r.Context(), in)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, chat.ErrSessionBusy) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	status := http.StatusOK
	if in.Async {
		status = http.StatusAccepted
	}
	writeJSON(w, status, msg)
}

func (s *Server) handleStopChatSession(w http.ResponseWriter, r *http.Request) {
	if !s.requireChat(w) {
		return
	}
	id := r.PathValue("id")
	stopped := s.chat.StopSession(id)
	writeJSON(w, http.StatusOK, map[string]any{"stopped": stopped, "sessionId": id})
}

func (s *Server) handleChatEventsSSE(w http.ResponseWriter, r *http.Request) {
	if !s.requireChat(w) {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, fmt.Errorf("streaming unsupported"))
		return
	}
	sessionID := r.PathValue("id")
	ch, unsub := s.chat.Hub().Subscribe(sessionID)
	defer unsub()
	snap, err := s.chat.GetSessionDetail(r.Context(), sessionID)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	b, _ := json.Marshal(snap)
	_, _ = fmt.Fprintf(w, "event: chat_snapshot\ndata: %s\n\n", b)
	flusher.Flush()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-ch:
			if ev.Seq <= snap.SnapshotSeq {
				continue
			}
			b, _ := json.Marshal(ev)
			_, _ = fmt.Fprintf(w, "event: chat_event\ndata: %s\n\n", b)
			flusher.Flush()
		case <-ticker.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}

func (s *Server) handlePromoteChatSession(w http.ResponseWriter, r *http.Request) {
	if !s.requireChat(w) {
		return
	}
	var in struct {
		Title              string `json:"title,omitempty"`
		WorkflowTemplateID string `json:"workflowTemplateId,omitempty"`
		AutoStart          *bool  `json:"autoStart,omitempty"`
	}
	if !readOptionalJSON(w, r, &in) {
		return
	}
	autoStart := true
	if in.AutoStart != nil {
		autoStart = *in.AutoStart
	}
	created, sess, err := s.chat.PromoteToTask(r.Context(), r.PathValue("id"), in.Title, in.WorkflowTemplateID, autoStart)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"task":    created.Task,
		"run":     created.Run,
		"session": sess,
	})
}
