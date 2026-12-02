package workflow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/checker"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
	"github.com/ScWen7/AgentPlatform/internal/runner"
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

func TestWorkspaceMode_Local_NewWorktree_And_ExistingWorktree(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)
	repoDir := initTempGitRepo(t)
	now := time.Now().UTC()

	// Pre-create one existing secondary worktree in this repo.
	existingWT := filepath.Join(t.TempDir(), "existing-feat")
	cmd := exec.Command("git", "worktree", "add", "-b", "feat/reuse", existingWT)
	cmd.Dir = repoDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, string(out))
	}

	// Also create an unrelated git repo to verify rejection of foreign worktrees.
	foreignRepo := initTempGitRepo(t)

	proj := domain.Project{
		ID:                "proj-ws-mode",
		Name:              "WorkspaceModePilot",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertStageSOP(ctx, domain.StageSOP{
		ProjectID: proj.ID,
		StageKey:  domain.StageImplement,
		SOPKey:    domain.SOPKeyDefault,
		Name:      "Minimal Implement SOP",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码实现", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	var lastImplWorkDir string
	execMock := &runtime.MockExecutor{Handler: func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.GateTool == "submit_implement_result" {
			lastImplWorkDir = req.WorkspacePath
			_ = os.WriteFile(filepath.Join(req.WorkspacePath, "marker.txt"), []byte("ok\n"), 0o644)
			return runtime.ExecuteResult{
				SessionID: "sess-impl",
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "pass",
					Payload:  json.RawMessage(`{"verdict":"pass","summary":"done","changed_files":["marker.txt"]}`),
				},
			}, nil
		}
		return (&runtime.MockExecutor{}).Execute(callCtx, req)
	}}

	engine := workflow.NewEngine(store, execMock, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	// Case 1: WorkspaceModeLocal — runs directly inside repoDir without creating any new worktree.
	resLocal, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "本地项目目录任务",
		BusinessSymptom: "直接改本地目录",
		WorkspaceMode:   domain.WorkspaceModeLocal,
	})
	if err != nil {
		t.Fatalf("CreateTaskAndRun(local): %v", err)
	}
	if resLocal.Run.WorkspaceMode != domain.WorkspaceModeLocal {
		t.Fatalf("expected WorkspaceMode=local, got %q", resLocal.Run.WorkspaceMode)
	}
	driveClarifyAndPlan(t, ctx, engine, resLocal.Run.ID, nil)
	runLocalAfter, _ := store.GetRun(ctx, resLocal.Run.ID)
	if filepath.Clean(runLocalAfter.WorkspacePath) != filepath.Clean(repoDir) {
		t.Fatalf("local mode should stay in repoDir=%q, got %q", repoDir, runLocalAfter.WorkspacePath)
	}
	if filepath.Clean(lastImplWorkDir) != filepath.Clean(repoDir) {
		t.Fatalf("expected agent WorkDir=%q, got %q", repoDir, lastImplWorkDir)
	}
	if strings.HasPrefix(runLocalAfter.WorktreeBranch, "ap/") {
		t.Fatalf("local mode must not create ap/ worktree branch, got %q", runLocalAfter.WorktreeBranch)
	}
	wtsAfterLocal, _ := runtime.ListGitWorktrees(ctx, repoDir)
	if len(wtsAfterLocal) != 2 {
		t.Fatalf("expected still 2 git worktrees after local run, got %d", len(wtsAfterLocal))
	}

	// Case 2: WorkspaceModeExistingWorktree — rejects foreign repo, accepts existingWT without spawning a nested worktree.
	if _, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "非法外部目录",
		BusinessSymptom: "应拒绝不属于本仓的目录",
		WorkspaceMode:   domain.WorkspaceModeExistingWorktree,
		WorkspacePath:   foreignRepo,
	}); err == nil {
		t.Fatalf("expected foreign repo worktree to be rejected")
	}

	resExisting, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "复用已有 worktree 任务",
		BusinessSymptom: "在已有 worktree 中开发",
		WorkspaceMode:   domain.WorkspaceModeExistingWorktree,
		WorkspacePath:   existingWT,
	})
	if err != nil {
		t.Fatalf("CreateTaskAndRun(existing_worktree): %v", err)
	}
	if resExisting.Run.WorktreeBranch != "feat/reuse" {
		t.Fatalf("expected WorktreeBranch=feat/reuse, got %q", resExisting.Run.WorktreeBranch)
	}
	driveClarifyAndPlan(t, ctx, engine, resExisting.Run.ID, nil)
	runExistingAfter, _ := store.GetRun(ctx, resExisting.Run.ID)
	if filepath.Clean(runExistingAfter.WorkspacePath) != filepath.Clean(existingWT) {
		t.Fatalf("existing_worktree should run in %q, got %q", existingWT, runExistingAfter.WorkspacePath)
	}
	if filepath.Clean(lastImplWorkDir) != filepath.Clean(existingWT) {
		t.Fatalf("expected agent WorkDir=%q, got %q", existingWT, lastImplWorkDir)
	}
	wtsAfterExisting, _ := runtime.ListGitWorktrees(ctx, repoDir)
	if len(wtsAfterExisting) != 2 {
		t.Fatalf("existing_worktree must not create a 3rd worktree, got %d", len(wtsAfterExisting))
	}

	// Case 3: Start as local, then switch to new_worktree right at plan confirm!
	resSwitch, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "方案确认时切换新建 worktree",
		BusinessSymptom: "临时需要并行",
		WorkspaceMode:   domain.WorkspaceModeLocal,
	})
	if err != nil {
		t.Fatalf("CreateTaskAndRun(switch): %v", err)
	}
	if _, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{RunID: resSwitch.Run.ID, NodeKey: "clarify", TriggeredBy: "initial"}); err != nil {
		t.Fatalf("clarify: %v", err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: resSwitch.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatalf("confirm clarify: %v", err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:         resSwitch.Run.ID,
		NodeKey:       "plan",
		WorkspaceMode: domain.WorkspaceModeNewWorktree,
		AutoAdvance:   true,
	}); err != nil {
		t.Fatalf("ConfirmStage(switch to new_worktree): %v", err)
	}
	runSwitchAfter, _ := store.GetRun(ctx, resSwitch.Run.ID)
	if runSwitchAfter.WorkspaceMode != domain.WorkspaceModeNewWorktree {
		t.Fatalf("expected WorkspaceMode=new_worktree after switch, got %q", runSwitchAfter.WorkspaceMode)
	}
	if !strings.HasPrefix(runSwitchAfter.WorktreeBranch, "ap/") {
		t.Fatalf("expected ap/ worktree branch after switch, got %q", runSwitchAfter.WorktreeBranch)
	}
	if filepath.Clean(runSwitchAfter.WorkspacePath) == filepath.Clean(repoDir) {
		t.Fatalf("new_worktree must isolate workspace outside repoDir")
	}
	wtsAfterNew, _ := runtime.ListGitWorktrees(ctx, repoDir)
	if len(wtsAfterNew) != 3 {
		t.Fatalf("expected 3 git worktrees after new_worktree run, got %d", len(wtsAfterNew))
	}
}

func TestStep5aRunnerDelivery(t *testing.T) {
	ctx := workflow.WithPreferredMemberID(t.Context(), "requester")
	store := pgtest.Open(t)
	proj := seedProjectSubSOPs(t, ctx, store, "")
	sop := domain.StageSOP{ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "remote", Name: "Runner delivery", Steps: []domain.StepSpec{
		{Key: "implement", Name: "Write", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
		{Key: "check", Name: "Verify delivery", Kind: domain.StepKindCheck, Commands: []string{"test -f delivered.ok"}},
	}}
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}
	hostRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repoDir := initSubGitRepo(t, hostRoot, "repo")
	memberRoot := filepath.Join(t.TempDir(), "member-only")
	hub := runner.NewHub(runner.HubOptions{LeaseTimeout: time.Second, SweepInterval: 50 * time.Millisecond})
	defer hub.Close()
	handler := hub.HTTPHandler(func(r *http.Request) (string, bool) {
		return "machine-owner", r.Header.Get("Authorization") == "Bearer test-runner"
	})
	// The center and runner share a test process. Translate its temporary mount at the HTTP boundary
	// so every repository/worktree path seen by the center genuinely does not exist there.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(bytes.ReplaceAll(body, []byte(hostRoot), []byte(memberRoot))))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		w.Write(bytes.ReplaceAll(rec.Body.Bytes(), []byte(memberRoot), []byte(hostRoot)))
	}))
	defer server.Close()

	const runnerID = "member-runner"
	var clarifyCalls, planCalls, implementCalls, distillCalls, checkCalls atomic.Int32
	worktrees := filepath.Join(hostRoot, "worktrees")
	client := runner.Client{
		Server: server.URL,
		Token:  "test-runner",
		Hello: runner.HelloRequest{
			RunnerID: runnerID, ShareNoCode: true,
			Providers: []string{"codex", "codebuddy"},
			Repos:     map[string]string{proj.ID: repoDir},
		},
		Workspace: runner.LocalWorkspace{WorktreeRoot: worktrees},
	}
	client.Workspace.CheckFunc = func(ctx context.Context, dir string, spec runner.CheckSpec, base string, round int) (domain.CheckerReport, string, error) {
		if slices.ContainsFunc(spec.Commands, func(c domain.CheckerCommand) bool { return c.Command == "test -f delivered.ok" }) {
			checkCalls.Add(1)
		}
		return checker.Run(ctx, dir, checker.Spec{ID: spec.ID, Name: spec.Name, Commands: spec.Commands}, base, round)
	}
	client.Executor = &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.PreferredMemberID != "requester" {
			return runtime.ExecuteResult{}, fmt.Errorf("lost preferred member at %s", req.GateTool)
		}
		switch req.GateTool {
		case "submit_clarify_result", "submit_distill_result":
			if !req.NoCodeAccess || req.WorkspacePath != "" || req.RunnerID != "" {
				return runtime.ExecuteResult{}, fmt.Errorf("unexpected code binding at %s", req.GateTool)
			}
			if req.GateTool == "submit_distill_result" {
				distillCalls.Add(1)
				return runtime.ExecuteResult{GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","candidates":[]}`),
				}}, nil
			}
			clarifyCalls.Add(1)
		case "submit_plan_result":
			if req.RunnerID != runnerID || req.WorkspacePath != repoDir || !req.ReadOnly {
				return runtime.ExecuteResult{}, fmt.Errorf("unexpected plan workspace %q", req.WorkspacePath)
			}
			planCalls.Add(1)
		case "submit_implement_result":
			if req.RunnerID != runnerID || !strings.HasPrefix(req.WorkspacePath, worktrees+string(filepath.Separator)) {
				return runtime.ExecuteResult{}, fmt.Errorf("unexpected implementation workspace %q", req.WorkspacePath)
			}
			if err := os.WriteFile(filepath.Join(req.WorkspacePath, "delivered.ok"), []byte("done"), 0600); err != nil {
				return runtime.ExecuteResult{}, err
			}
			implementCalls.Add(1)
		}
		return (&runtime.MockExecutor{}).Execute(ctx, req)
	}}
	waitOnline := func(want bool) {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			if (len(hub.ListOnlineRunners()) > 0) == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("runner online did not become %v", want)
	}
	connect := func() func() {
		cctx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- client.Run(cctx) }()
		stop := sync.OnceFunc(func() {
			cancel()
			if err := receive(t, done); err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("runner: %v", err)
			}
		})
		t.Cleanup(stop)
		waitOnline(true)
		return stop
	}
	disconnect := connect()
	defer disconnect()
	engine := workflow.NewEngine(store, runner.RoutingExecutor{Hub: hub}, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.SetRunnerHub(hub)
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "remote delivery", WorkspaceMode: domain.WorkspaceModeNewWorktree})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	frozen, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true})
	if err != nil || !frozen.NextStarted || frozen.Task.AgreementVersion <= created.Task.AgreementVersion {
		t.Fatalf("freeze and plan: version=%d, %v", frozen.Task.AgreementVersion, err)
	}
	bound, err := store.GetRun(ctx, created.Run.ID)
	if err != nil || bound.RunnerID != runnerID || bound.WorkspacePath != filepath.Join(memberRoot, "repo") {
		t.Fatalf("PG runner binding=%q path=%q, %v", bound.RunnerID, bound.WorkspacePath, err)
	}
	plan := &domain.ExecutionPlan{Version: 1, Nodes: []domain.PlanNodeSpec{
		{ID: "delivery", Title: "Deliver", Objective: "create delivered.ok", SOPKey: "remote"},
	}}
	_, err = engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: bound.ID, NodeKey: "plan", ExecutionPlan: plan})
	if err != nil {
		t.Fatal(err)
	}
	run, err := store.GetRun(ctx, bound.ID)
	if err != nil || run.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("run status %s: %v", run.Status, err)
	}
	if _, err := os.Stat(run.WorkspacePath); !os.IsNotExist(err) {
		t.Fatalf("center can see worktree %q: %v", run.WorkspacePath, err)
	}
	if _, err := os.Stat(filepath.Join(repoDir, "delivered.ok")); !os.IsNotExist(err) {
		t.Fatalf("implementation wrote to primary checkout: %v", err)
	}
	receipts, err := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if err != nil || len(receipts) != 1 || !receipts[0].CheckerPassed || receipts[0].HeadCommit == "" || !slices.Contains(receipts[0].ChangeScope, "delivered.ok") {
		t.Fatalf("delivery receipts: %+v, %v", receipts, err)
	}
	accept := workflow.DecideAcceptanceInput{TaskID: created.Task.ID, DeliveryReceiptID: receipts[0].ID, Outcome: domain.AcceptanceOutcomeAccepted, ConfirmAllACs: true}
	disconnect()
	waitOnline(false)
	if _, err := engine.DecideAcceptance(ctx, accept); !errors.Is(err, runner.ErrRunnerOffline) {
		t.Fatalf("offline acceptance: %v", err)
	}
	// Record the already-tested tree on the runner while it is offline.
	rel, err := filepath.Rel(memberRoot, run.WorkspacePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "delivered.ok"}, {"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "record tested delivery"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = filepath.Join(hostRoot, rel)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
	}
	stop := connect()
	defer stop()
	if _, err := engine.DecideAcceptance(ctx, accept); err != nil {
		t.Fatal(err)
	}
	engine.WaitForRun(t, run.ID, 8*time.Second)
	run, err = store.GetRun(ctx, run.ID)
	if err != nil || run.Status != domain.RunStatusCompleted {
		t.Fatalf("accepted run = %s, %v", run.Status, err)
	}
	attempts, err := store.ListNodeAttempts(ctx, run.ID)
	if err != nil || !slices.ContainsFunc(attempts, func(a domain.NodeAttempt) bool {
		return a.NodeKey == "distill" && a.Status == domain.NodeStatusSucceeded
	}) {
		t.Fatalf("distill not settled: %v", err)
	}
	if clarifyCalls.Load() != 1 || planCalls.Load() != 1 || implementCalls.Load() != 1 || checkCalls.Load() == 0 || distillCalls.Load() != 1 {
		t.Fatalf("remote calls clarify=%d plan=%d implement=%d check=%d distill=%d", clarifyCalls.Load(), planCalls.Load(), implementCalls.Load(), checkCalls.Load(), distillCalls.Load())
	}
}
