package workflow

import (
	"sync"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// EventHub fans out live AttemptEvents per RunID to SSE subscribers.
type EventHub struct {
	mu   sync.Mutex
	subs map[string]map[chan domain.AttemptEvent]struct{}
}

// NewEventHub creates an in-process streaming event bus.
func NewEventHub() *EventHub {
	return &EventHub{
		subs: make(map[string]map[chan domain.AttemptEvent]struct{}),
	}
}

// Subscribe registers a listener channel for a runID and returns an unsubscribe closure.
func (h *EventHub) Subscribe(runID string) (<-chan domain.AttemptEvent, func()) {
	ch := make(chan domain.AttemptEvent, 64)
	h.mu.Lock()
	if h.subs[runID] == nil {
		h.subs[runID] = make(map[chan domain.AttemptEvent]struct{})
	}
	h.subs[runID][ch] = struct{}{}
	h.mu.Unlock()

	unsub := func() {
		h.mu.Lock()
		if set, ok := h.subs[runID]; ok {
			delete(set, ch)
			if len(set) == 0 {
				delete(h.subs, runID)
			}
		}
		h.mu.Unlock()
	}
	return ch, unsub
}

// Publish broadcasts an event to all subscribers of ev.RunID without blocking slow readers.
func (h *EventHub) Publish(ev domain.AttemptEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[ev.RunID] {
		select {
		case ch <- ev:
		default:
			// Disconnect rather than silently skipping a persisted event.
			delete(h.subs[ev.RunID], ch)
			close(ch)
		}
	}
}
