package workflow

import (
	"testing"
	"time"
)

// WaitForRun waits for the current execution to finish its deferred cleanup.
func (e *Engine) WaitForRun(t *testing.T, runID string, timeout time.Duration) {
	t.Helper()
	e.mu.Lock()
	done := e.activeRunDone[runID]
	e.mu.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for run %s to finish", runID)
	}
}
