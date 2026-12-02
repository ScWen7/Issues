package workflow

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

func workspaceDir(runnerID, path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if runnerID != "" {
		return filepath.Clean(path)
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	path = filepath.Clean(path)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return path
}

type WorkspaceLockHolder struct {
	RunnerID      string    `json:"runnerId,omitempty"`
	RunID         string    `json:"runId"`
	TaskID        string    `json:"taskId"`
	TaskTitle     string    `json:"taskTitle,omitempty"`
	WorkspacePath string    `json:"workspacePath"`
	CanonicalPath string    `json:"canonicalPath"`
	AcquiredAt    time.Time `json:"acquiredAt"`
}

func (h WorkspaceLockHolder) lockKey() string {
	if h.RunnerID != "" {
		return h.RunnerID + "\x00" + h.CanonicalPath
	}
	return h.CanonicalPath
}

type WorkspaceWaitState struct {
	Waiting         bool      `json:"waiting"`
	WorkspacePath   string    `json:"workspacePath"`
	CanonicalPath   string    `json:"canonicalPath"`
	Position        int       `json:"position"`
	HolderRunID     string    `json:"holderRunId"`
	HolderTaskID    string    `json:"holderTaskId,omitempty"`
	HolderTaskTitle string    `json:"holderTaskTitle,omitempty"`
	QueuedAt        time.Time `json:"queuedAt"`
}

type workspaceWaiter struct {
	holder   WorkspaceLockHolder
	queuedAt time.Time
	grantCh  chan struct{}
	granted  bool
}

type pathQueue struct {
	holder   *WorkspaceLockHolder
	refCount int
	waiters  []*workspaceWaiter
}

// WorkspaceLocker serializes writers by physical directory. Its zero value is ready to use.
type WorkspaceLocker struct {
	mu           sync.Mutex
	paths        map[string]*pathQueue
	waitersByRun map[string][]*workspaceWaiter
}

func (l *WorkspaceLocker) Acquire(ctx context.Context, path string, holder WorkspaceLockHolder, onWait func(WorkspaceWaitState)) (func(), bool, error) {
	dir := workspaceDir(holder.RunnerID, path)
	if dir == "" {
		return func() {}, false, nil
	}
	holder.WorkspacePath, holder.CanonicalPath = path, dir
	key := holder.lockKey()
	l.mu.Lock()
	if err := ctx.Err(); err != nil {
		l.mu.Unlock()
		return nil, false, err
	}
	if l.paths == nil {
		l.paths = make(map[string]*pathQueue)
		l.waitersByRun = make(map[string][]*workspaceWaiter)
	}
	q := l.paths[key]
	if q == nil {
		holder.AcquiredAt = time.Now().UTC()
		q = &pathQueue{holder: &holder}
		l.paths[key] = q
	}
	release := sync.OnceFunc(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.releaseLocked(key, q)
	})
	if q.holder.RunID == holder.RunID {
		q.refCount++
		l.mu.Unlock()
		return release, false, nil
	}

	// Retaining completed repositories until publication means two DAGs may request
	// their next repositories in opposite orders. Fail the closing edge of a cycle.
	if l.wouldCycleLocked(holder.RunID, q) {
		l.mu.Unlock()
		return nil, false, fmt.Errorf("%w: 多仓任务互相等待目录 %s，请重试", ErrWorkspaceBusy, key)
	}
	w := &workspaceWaiter{holder: holder, queuedAt: time.Now().UTC(), grantCh: make(chan struct{}, 1)}
	q.waiters = append(q.waiters, w)
	l.waitersByRun[holder.RunID] = append(l.waitersByRun[holder.RunID], w)
	state := w.state(q.holder, len(q.waiters))
	l.mu.Unlock()
	if onWait != nil {
		onWait(state)
	}
	select {
	case <-w.grantCh:
		if ctx.Err() == nil {
			return release, true, nil
		}
	case <-ctx.Done():
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if w.granted {
		l.releaseLocked(key, q)
	} else {
		i := slices.Index(q.waiters, w)
		q.waiters = slices.Delete(q.waiters, i, i+1)
		l.unindexLocked(w)
	}
	return nil, true, ctx.Err()
}

func (l *WorkspaceLocker) unindexLocked(w *workspaceWaiter) {
	id := w.holder.RunID
	ws := l.waitersByRun[id]
	i := slices.Index(ws, w)
	ws = slices.Delete(ws, i, i+1)
	if len(ws) == 0 {
		delete(l.waitersByRun, id)
	} else {
		l.waitersByRun[id] = ws
	}
}

func (l *WorkspaceLocker) releaseLocked(key string, q *pathQueue) {
	q.refCount--
	if q.refCount > 0 {
		return
	}
	if len(q.waiters) == 0 {
		delete(l.paths, key)
		return
	}
	next := q.waiters[0]
	q.waiters = slices.Delete(q.waiters, 0, 1)
	l.unindexLocked(next)
	next.granted = true
	next.holder.AcquiredAt = time.Now().UTC()
	q.holder, q.refCount = &next.holder, 1
	close(next.grantCh)
}

func (w *workspaceWaiter) state(holder *WorkspaceLockHolder, position int) WorkspaceWaitState {
	return WorkspaceWaitState{
		Waiting: true, WorkspacePath: w.holder.WorkspacePath, CanonicalPath: w.holder.CanonicalPath,
		Position: position, QueuedAt: w.queuedAt, HolderRunID: holder.RunID,
		HolderTaskID: holder.TaskID, HolderTaskTitle: holder.TaskTitle,
	}
}

// WaitState reports the run's oldest outstanding wait, including its current holder and position.
func (l *WorkspaceLocker) WaitState(runID string) *WorkspaceWaitState {
	l.mu.Lock()
	defer l.mu.Unlock()
	ws := l.waitersByRun[runID]
	if len(ws) == 0 {
		return nil
	}

	w := ws[0]
	q := l.paths[w.holder.lockKey()]
	state := w.state(q.holder, slices.Index(q.waiters, w)+1)
	return &state
}

// Recheck under the queue mutex so switching cannot cancel a writer that already won the lock.
func (l *WorkspaceLocker) cancelWait(runID string, cancel context.CancelCauseFunc) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.waitersByRun[runID]) == 0 {
		return false
	}
	cancel(errSwitchToWorktree)
	return true
}

func (l *WorkspaceLocker) wouldCycleLocked(runID string, queue *pathQueue) bool {
	seen := make(map[string]bool)
	var waitsForRun func(string) bool
	waitsForRun = func(id string) bool {
		if id == runID {
			return true
		}
		if seen[id] {
			return false
		}
		seen[id] = true
		for _, w := range l.waitersByRun[id] {
			q := l.paths[w.holder.lockKey()]
			if waitsForRun(q.holder.RunID) {
				return true
			}
			for _, earlier := range q.waiters {
				if earlier == w {
					break
				}
				if waitsForRun(earlier.holder.RunID) {
					return true
				}
			}
		}
		return false
	}
	if waitsForRun(queue.holder.RunID) {
		return true
	}
	for _, w := range queue.waiters {
		if waitsForRun(w.holder.RunID) {
			return true
		}
	}
	return false
}
