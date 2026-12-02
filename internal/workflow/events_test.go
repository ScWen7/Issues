package workflow

import (
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func TestEventHubClosesOverflowingSubscriberWithoutAffectingFastReader(t *testing.T) {
	hub := NewEventHub()
	slowCh, slowUnsub := hub.Subscribe("run-1")
	defer slowUnsub()
	fastCh, fastUnsub := hub.Subscribe("run-1")
	defer fastUnsub()

	const total = 80
	for seq := int64(1); seq <= total; seq++ {
		hub.Publish(domain.AttemptEvent{RunID: "run-1", Seq: seq})
		select {
		case ev, ok := <-fastCh:
			if !ok || ev.Seq != seq {
				t.Fatalf("fast subscriber got (%+v, %v), want seq=%d", ev, ok, seq)
			}
		default:
			t.Fatalf("fast subscriber missed seq=%d", seq)
		}
	}

	var drained int
	closed := false
	for !closed {
		select {
		case _, ok := <-slowCh:
			if !ok {
				closed = true
			} else {
				drained++
			}
		default:
			t.Fatalf("slow subscriber stayed open after %d events (drained %d)", total, drained)
		}
	}
	if drained != 64 {
		t.Fatalf("drained %d buffered events before close, want 64", drained)
	}
	// Unsubscribing and further publishes must remain race-free and panic-free.
	slowUnsub()
	hub.Publish(domain.AttemptEvent{RunID: "run-1", Seq: total + 1})
	if ev, ok := <-fastCh; !ok || ev.Seq != total+1 {
		t.Fatalf("fast subscriber after slow close got (%+v, %v)", ev, ok)
	}
}
