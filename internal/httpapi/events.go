package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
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
	subs map[chan AppEntityEvent]struct{}
}

func newAppEventHub() *appEventHub {
	return &appEventHub{subs: make(map[chan AppEntityEvent]struct{})}
}

func (h *appEventHub) subscribe() (<-chan AppEntityEvent, func()) {
	ch := make(chan AppEntityEvent, 64)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

func (h *appEventHub) publish(ev AppEntityEvent) {
	if ev.At == "" {
		ev.At = time.Now().UTC().Format(time.RFC3339)
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (s *Server) emitEntityChanged(entityType, id, projectID, action string) {
	if s.appEvents == nil {
		return
	}
	s.appEvents.publish(AppEntityEvent{
		EntityType: entityType,
		ID:         id,
		ProjectID:  projectID,
		Action:     action,
	})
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

	ch, unsub := s.appEvents.subscribe()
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
		case ev := <-ch:
			raw, _ := json.Marshal(ev)
			_, _ = fmt.Fprintf(w, "event: entity.changed\ndata: %s\n\n", raw)
			flusher.Flush()
		}
	}
}
