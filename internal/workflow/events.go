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
// Overflowing subscribers are removed and closed so the SSE handler finishes and the client reconnects from lastSentSeq.
func (h *EventHub) Publish(ev domain.AttemptEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	subs := h.subs[ev.RunID]
	for ch := range subs {
		select {
		case ch <- ev:
		default:
			delete(subs, ch)
			close(ch)
		}
	}
	if len(subs) == 0 {
		delete(h.subs, ev.RunID)
	}
}
