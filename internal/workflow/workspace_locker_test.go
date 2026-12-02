package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for channel")
		panic("unreachable")
	}
}

func TestWorkspaceLockerFIFOAndCancellation(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	for _, cancelMiddle := range []bool{false, true} {
		var l workflow.WorkspaceLocker
		holder := workflow.WorkspaceLockHolder{RunID: "owner", TaskTitle: "owner title"}
		release, waited, err := l.Acquire(t.Context(), dir, holder, nil)
		if err != nil || waited {
			t.Fatalf("first acquire: waited=%v err=%v", waited, err)
		}
		inner, waited, err := l.Acquire(t.Context(), link, holder, nil)
		if err != nil || waited {
			t.Fatalf("reentrant acquire: waited=%v err=%v", waited, err)
		}
		release()
		release()

		type result struct {
			id      string
			release func()
			err     error
		}
		results := make(chan result, 3)
		ctx, cancel := context.WithCancel(t.Context())
		for i, id := range []string{"1", "2", "3"} {
			c := t.Context()
			if i == 1 {
				c = ctx
			}
			queued := make(chan workflow.WorkspaceWaitState, 1)
			go func() {
				unlock, _, err := l.Acquire(c, link, workflow.WorkspaceLockHolder{RunID: id}, func(ws workflow.WorkspaceWaitState) { queued <- ws })
				results <- result{id, unlock, err}
			}()
			ws := receive(t, queued)
			if ws.Position != i+1 || ws.HolderTaskTitle != holder.TaskTitle || ws.CanonicalPath == link {
				t.Fatalf("unexpected wait state: %+v", ws)
			}
		}
		want := []string{"1", "2", "3"}
		if cancelMiddle {
			cancel()
			res := receive(t, results)
			if res.id != "2" || res.release != nil || !errors.Is(res.err, context.Canceled) || l.WaitState("2") != nil || l.WaitState("3").Position != 2 {
				t.Fatalf("cancelled waiter not removed: %+v", res)
			}
			want = []string{"1", "3"}
		}
		inner()
		for i, id := range want {
			res := receive(t, results)
			if res.id != id || res.err != nil || l.WaitState(id) != nil {
				t.Fatalf("grant: got %+v, want %s", res, id)
			}
			if i+1 < len(want) {
				if ws := l.WaitState(want[i+1]); ws == nil || ws.Position != 1 || ws.HolderRunID != id {
					t.Fatalf("stale live state: %+v", ws)
				}
			}
			res.release()
			res.release()
		}
		cancel()
	}
}

func TestWorkspaceLockerGrantDuringCancellation(t *testing.T) {
	var l workflow.WorkspaceLocker
	dir := t.TempDir()
	release, _, _ := l.Acquire(t.Context(), dir, workflow.WorkspaceLockHolder{RunID: "A"}, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, waited, err := l.Acquire(ctx, dir, workflow.WorkspaceLockHolder{RunID: "B"}, func(workflow.WorkspaceWaitState) {
		release()
		cancel()
	})
	if !waited || !errors.Is(err, context.Canceled) {
		t.Fatalf("racing grant: waited=%v err=%v", waited, err)
	}
	ctx, timeout := context.WithTimeout(t.Context(), time.Second)
	defer timeout()
	release, waited, err = l.Acquire(ctx, dir, workflow.WorkspaceLockHolder{RunID: "C"}, nil)
	if waited || err != nil {
		t.Fatalf("cancelled owner leaked: waited=%v err=%v", waited, err)
	}
	release()
}

type localCall struct {
	dir   string
	write chan string
}

type localPilot struct {
	eng    *workflow.Engine
	store  *postgres.Store
	proj   domain.Project
	calls  chan localCall
	events map[string]<-chan domain.AttemptEvent
}

func newLocalPilot(t *testing.T, multi bool) *localPilot {
	t.Helper()
	store := pgtest.Open(t)
	dir := initTempGitRepo(t)
	p := &localPilot{store: store, calls: make(chan localCall, 8), events: make(map[string]<-chan domain.AttemptEvent)}
	if multi {
		p.proj = seedMultiRepoProject(t, t.Context(), store, dir, initTempGitRepo(t))
	} else {
		p.proj = seedStopTestProject(t, t.Context(), store, dir)
		now := time.Now().UTC()
		if err := store.UpsertStageSOP(t.Context(), domain.StageSOP{
			ProjectID: p.proj.ID, StageKey: domain.StageImplement, SOPKey: domain.SOPKeyDefault, Name: "write",
			Steps:     []domain.StepSpec{{Key: "implement", Name: "write", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"}},
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	executor := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.GateTool == "submit_implement_result" {
			call := localCall{req.WorkspacePath, make(chan string, 1)}
			p.calls <- call
			select {
			case name := <-call.write:
				if err := os.WriteFile(filepath.Join(call.dir, name), []byte(name), 0o644); err != nil {
					return runtime.ExecuteResult{}, err
				}
			case <-ctx.Done():
				return runtime.ExecuteResult{}, ctx.Err()
			}
		}
		return (&runtime.MockExecutor{}).Execute(ctx, req)
	}}
	p.eng = workflow.NewEngine(store, executor, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	p.eng.WorktreeRoot = t.TempDir()
	t.Cleanup(func() { p.eng.StopAllRuns(5 * time.Second) })
	return p
}

// Start through both lock-exempt stages. No repo keys approves the drafted plan through its human gate.
func (p *localPilot) start(t *testing.T, title string, repoKeys ...string) domain.Run {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	created, err := p.eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID: p.proj.ID, Title: title, BusinessSymptom: title, WorkspaceMode: domain.WorkspaceModeLocal,
	})
	if err != nil {
		t.Fatal(err)
	}
	run := created.Run
	if _, err := p.eng.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.eng.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	events, unsub := p.eng.Hub().Subscribe(run.ID)
	t.Cleanup(unsub)
	p.events[run.ID] = events
	if len(repoKeys) > 0 {
		plan := &domain.ExecutionPlan{Version: 1}
		for _, repoKey := range repoKeys {
			spec := domain.PlanNodeSpec{ID: "write-" + repoKey, Title: title, SOPKey: repoKey, RepoKey: repoKey, Objective: title}
			if repoKey == "frontend" {
				spec.ForEach = &domain.PlanForEachSpec{Items: []any{"one"}}
			}
			plan.Nodes = append(plan.Nodes, spec)
		}
		if _, err := p.eng.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: run.ID, NodeKey: "plan", ExecutionPlan: plan, Async: true}); err != nil {
			t.Fatal(err)
		}
	} else {
		gates, err := p.store.ListHumanGatesByRun(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, gate := range gates {
			if gate.NodeKey == "plan" && gate.Status == domain.HumanGatePending {
				if _, err := p.eng.ResolveHumanGate(ctx, workflow.ResolveHumanGateInput{GateID: gate.ID}); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := p.eng.StartNodeAsync(workflow.ExecuteNodeInput{RunID: run.ID, NodeKey: "implement"}); err != nil {
			t.Fatal(err)
		}
	}
	return run
}

func untilLocal(t *testing.T, ready func() bool) {
	t.Helper()
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
		if ready() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for run state")
}

func (p *localPilot) queued(t *testing.T, run, holder domain.Run) {
	t.Helper()
	requireQueueEvents(t, p.events[run.ID], "workspace_queued")
	ws := p.eng.WorkspaceWaitState(run.ID)
	live, err := p.store.GetRun(t.Context(), run.ID)
	if err != nil || live.Status != domain.RunStatusRunning || ws == nil || ws.Position != 1 || ws.HolderRunID != holder.ID || ws.HolderTaskID != holder.TaskID {
		t.Fatalf("queued run: status=%s wait=%+v err=%v", live.Status, ws, err)
	}
}

func (p *localPilot) finished(t *testing.T, run domain.Run) domain.Run {
	t.Helper()
	p.eng.WaitForRun(t, run.ID, 8*time.Second)
	run, err := p.store.GetRun(t.Context(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("unexpected final status: %s", run.Status)
	}
	return run
}

func TestLocalDirectoryQueueDirtyBaselineAndStageExemption(t *testing.T) {
	t.Parallel()
	p := newLocalPilot(t, false)
	a := p.start(t, "first")
	ac := receive(t, p.calls)
	b := p.start(t, "second") // clarify and plan finish while A is holding the directory.
	p.queued(t, b, a)
	ac.write <- "first.txt"
	requireQueueEvents(t, p.events[b.ID], "workspace_acquired", "workspace_dirty_notice")
	bc := receive(t, p.calls)
	snap, err := runtime.SnapshotWorkspace(t.Context(), bc.dir)
	if err != nil || !snap.Dirty {
		t.Fatalf("expected dirty baseline: %+v %v", snap, err)
	}
	bc.write <- "second.txt"
	b = p.finished(t, b)
	if b.BaseCommit != snap.Token || !strings.Contains(b.BaseCommit, ":") {
		t.Fatalf("baseline %q, want %q", b.BaseCommit, snap.Token)
	}
	diff := runtime.ComputeRunDiff(t.Context(), bc.dir, b.BaseCommit)
	if len(diff.Files) != 1 || diff.Files[0].Path != "second.txt" {
		t.Fatalf("misattributed changes: %+v", diff.Files)
	}
}

func requireQueueEvents(t *testing.T, events <-chan domain.AttemptEvent, names ...string) {
	t.Helper()
	for _, want := range names {
		for {
			ev := receive(t, events)
			var payload struct{ Event string }
			if json.Unmarshal([]byte(ev.PayloadJSON), &payload) == nil && payload.Event == want {
				break
			}
		}
	}
}

func TestLocalDirectoryPeerTakeoverWarning(t *testing.T) {
	t.Parallel()
	p := newLocalPilot(t, false)
	a := p.start(t, "human editing")
	receive(t, p.calls).write <- "first.txt"
	a = p.finished(t, a)
	if _, err := p.eng.TakeoverRun(t.Context(), workflow.TakeoverRunInput{RunID: a.ID}); err != nil {
		t.Fatal(err)
	}
	// Pin the peer by a repo workspace, not its primary path.
	a, _ = p.store.GetRun(t.Context(), a.ID)
	a.RepoWorkspaces = map[string]domain.RepoWorkspace{"secondary": {WorkspacePath: a.WorkspacePath}}
	a.WorkspacePath = t.TempDir()
	if err := p.store.UpdateRun(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	b := p.start(t, "peer")
	receive(t, p.calls).write <- "second.txt"
	requireQueueEvents(t, p.events[b.ID], "workspace_takeover_warning")
	p.finished(t, b)
}

func TestSwitchQueuedRunAndStop(t *testing.T) {
	t.Parallel()
	p := newLocalPilot(t, false)
	a := p.start(t, "holder")
	ac := receive(t, p.calls)
	b := p.start(t, "switch")
	p.queued(t, b, a)
	if run, err := p.eng.SwitchQueuedRunToWorktree(t.Context(), b.ID); err != nil || run.WorkspaceMode != domain.WorkspaceModeNewWorktree {
		t.Fatalf("switch: %+v %v", run, err)
	}
	bc := receive(t, p.calls)
	if bc.dir == ac.dir || p.eng.WorkspaceWaitState(b.ID) != nil {
		t.Fatalf("not isolated: %s / %s", bc.dir, ac.dir)
	}
	bc.write <- "isolated.txt"
	p.finished(t, b)
	requireQueueEvents(t, p.events[b.ID], "workspace_switched_to_worktree")

	c := p.start(t, "stop")
	p.queued(t, c, a)
	if stopped, err := p.eng.StopRunWait(t.Context(), c.ID); err != nil || !stopped {
		t.Fatalf("stop: %v, %v", stopped, err)
	}
	live, _ := p.store.GetRun(t.Context(), c.ID)
	if live.Status != domain.RunStatusCancelled || p.eng.WorkspaceWaitState(c.ID) != nil {
		t.Fatalf("cancelled run: %+v", live)
	}
	ac.write <- "first.txt"
	p.finished(t, a)
}

func TestLocalDirectoryMultiRepoDAG(t *testing.T) {
	t.Parallel()
	p := newLocalPilot(t, true)
	a := p.start(t, "hold backend", "backend")
	ac := receive(t, p.calls)
	b := p.start(t, "hold frontend", "frontend")
	bc := receive(t, p.calls)
	if ac.dir == bc.dir {
		t.Fatal("distinct repo nodes dispatched to same directory")
	}

	c := p.start(t, "wait frontend", "frontend")
	p.queued(t, c, b)
	bc.write <- "frontend-first.txt"
	cc := receive(t, p.calls)
	receipts, err := p.store.ListDeliveryReceiptsByTask(t.Context(), b.TaskID)
	if err != nil || len(receipts) != 1 || receipts[0].RepoSnapshots["frontend"] == "" {
		t.Fatalf("shared frontend workspace handed to next writer before receipt: receipts=%+v err=%v", receipts, err)
	}
	if cc.dir != bc.dir {
		t.Fatalf("wrong repo after handoff: %s", cc.dir)
	}
	cc.write <- "frontend-second.txt"
	c = p.finished(t, c)
	rw := c.RepoWorkspaces["frontend"]
	diff := runtime.ComputeRunDiff(t.Context(), rw.WorkspacePath, rw.BaseCommit)
	if !strings.Contains(rw.BaseCommit, ":") || len(diff.Files) != 1 || diff.Files[0].Path != "frontend-second.txt" {
		t.Fatalf("incorrect repo baseline: %+v %+v", rw, diff.Files)
	}
	ac.write <- "backend.txt"
	p.finished(t, a)
	p.finished(t, b)
}

func TestSwitchQueuedDAGReplaysCompletedLocalSibling(t *testing.T) {
	t.Parallel()
	p := newLocalPilot(t, true)
	a := p.start(t, "hold backend", "backend")
	ac := receive(t, p.calls)
	b := p.start(t, "both repos", "backend", "frontend")
	p.queued(t, b, a)
	frontend := receive(t, p.calls)
	frontend.write <- "old-local.txt"
	untilLocal(t, func() bool {
		nodes, _ := p.store.ListStagePlanNodesByRun(t.Context(), b.ID)
		for _, n := range nodes {
			if n.NodeKey == "write-frontend" && n.Status == domain.PlanNodeStatusSucceeded {
				return true
			}
		}
		return false
	})
	// The completed frontend remains owned by B while B waits for the backend.
	c := p.start(t, "competing frontend", "frontend")
	requireQueueEvents(t, p.events[c.ID], "workspace_queued")
	if ws := p.eng.WorkspaceWaitState(c.ID); ws == nil || ws.HolderRunID != b.ID {
		t.Fatalf("frontend released before receipt: %+v", ws)
	}
	if stopped, err := p.eng.StopRunWait(t.Context(), c.ID); err != nil || !stopped {
		t.Fatalf("stop competing frontend: %v %v", stopped, err)
	}
	if _, err := p.eng.SwitchQueuedRunToWorktree(t.Context(), b.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		call := receive(t, p.calls)
		if call.dir == frontend.dir || call.dir == ac.dir {
			t.Fatalf("replayed in local directory %s", call.dir)
		}
		call.write <- "new.txt"
	}
	b = p.finished(t, b)
	for _, repoKey := range []string{"backend", "frontend"} {
		if _, err := os.Stat(filepath.Join(b.RepoWorkspaces[repoKey].WorkspacePath, "new.txt")); err != nil {
			t.Fatalf("%s missing replayed output: %v", repoKey, err)
		}
	}
	ac.write <- "holder.txt"
	p.finished(t, a)
}

func TestLocalWorkspaceCycleCanRetry(t *testing.T) {
	t.Parallel()
	var locker workflow.WorkspaceLocker
	x, y := t.TempDir(), t.TempDir()
	a, b := workflow.WorkspaceLockHolder{RunID: "A"}, workflow.WorkspaceLockHolder{RunID: "B"}
	releaseA, _, err := locker.Acquire(t.Context(), x, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseA()
	releaseB, _, err := locker.Acquire(t.Context(), y, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseB()
	queued := make(chan bool, 1)
	done := make(chan error, 1)
	go func() {
		release, _, err := locker.Acquire(t.Context(), y, a, func(workflow.WorkspaceWaitState) { queued <- true })
		if err == nil {
			release()
		}
		done <- err
	}()
	receive(t, queued)
	_, _, err = locker.Acquire(t.Context(), x, b, nil)
	if !errors.Is(err, workflow.ErrWorkspaceBusy) {
		t.Fatalf("cycle error: %v", err)
	}
	releaseB()
	if err := receive(t, done); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceLockerScopesSameDirectoryToRunner(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var locker workflow.WorkspaceLocker
	for _, id := range []string{"first", "second"} {
		release, waited, err := locker.Acquire(ctx, "/project/src", workflow.WorkspaceLockHolder{RunID: id, RunnerID: id}, nil)
		if err != nil || waited {
			t.Fatalf("runner %s waited=%v, %v", id, waited, err)
		}
		defer release()
	}
}
