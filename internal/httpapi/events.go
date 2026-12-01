package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// AppEntityEvent notifies connected browser tabs that a platform entity was created, updated, or deleted
// (whether triggered via UI or via Platform Copilot MCP tools).
type AppEntityEvent struct {
	EntityType string `json:"entityType"` // project | agent | workflow | task | run | knowledge | chat_session
	ID         string `json:"id,omitempty"`
	ProjectID  string `json:"projectId,omitempty"`
	Action     string `json:"action"` // created | updated | deleted | started | advanced
	At         string `json:"at"`
}

type appEventHub struct {
	mu   sync.RWMutex
	subs map[chan string]string // SSE connection -> subscribed user ID
}

func newAppEventHub() *appEventHub {
	return &appEventHub{subs: make(map[chan string]string)}
}

func (h *appEventHub) subscribe(userID string) (<-chan string, func()) {
	ch := make(chan string, 64)
	h.mu.Lock()
	h.subs[ch] = userID
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

func (h *appEventHub) publish(name string, payload any, recipient string) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	frame := fmt.Sprintf("event: %s\ndata: %s\n\n", name, raw)
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch, userID := range h.subs {
		if recipient != "" && userID != recipient {
			continue
		}
		select {
		case ch <- frame:
		default:
		}
	}
}

func (s *Server) emitEntityChanged(entityType, id, projectID, action string) {
	if s.appEvents == nil {
		return
	}
	s.appEvents.publish("entity.changed", AppEntityEvent{
		EntityType: entityType,
		ID:         id,
		ProjectID:  projectID,
		Action:     action,
		At:         time.Now().UTC().Format(time.RFC3339),
	}, "")
}

func (s *Server) emitNotificationCreated(n domain.Notification) {
	if s.appEvents != nil && n.UserID != "" {
		s.appEvents.publish("notification.created", n, n.UserID)
	}
}

func (s *Server) handleAppEventsSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, fmt.Errorf("streaming unsupported"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := s.appEvents.subscribe(currentUserID(r.Context()))
	defer unsub()

	_, _ = fmt.Fprintf(w, "event: ready\ndata: {\"ok\":true}\n\n")
	flusher.Flush()

	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			_, _ = fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case frame := <-ch:
			if _, err := fmt.Fprint(w, frame); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
