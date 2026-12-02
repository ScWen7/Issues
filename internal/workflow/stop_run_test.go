package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/bootstrap"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func seedStopTestProject(t *testing.T, ctx context.Context, store *postgres.Store, repoDir string) domain.Project {
	t.Helper()
	now := time.Now().UTC()
	id := strings.ReplaceAll("proj-stop-"+t.Name(), "/", "_")
	proj := domain.Project{
		ID:                id,
		Name:              "StopRunTestProj",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	return proj
}

func initGitRepoForStopTest(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init", "--template=")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("-c", "user.name=Test", "-c", "user.email=test@agentplatform.local", "commit", "-m", "init")
	return dir
}

func startBlockingClarify(t *testing.T) (*workflow.Engine, *postgres.Store, string, *atomic.Bool) {
	t.Helper()
	ctx := context.Background()
	store := pgtest.Open(t)

	knowledgeSvc := knowledge.NewService(store)
	if err := bootstrap.EnsureDefaults(ctx, store, knowledgeSvc); err != nil {
		t.Fatal(err)
	}

	proj := seedStopTestProject(t, ctx, store, t.TempDir())
	entered := make(chan struct{}, 1)
	var allowComplete atomic.Bool

	mockExec := &runtime.MockExecutor{
		Handler: func(runCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if !allowComplete.Load() {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-runCtx.Done()
				return runtime.ExecuteResult{}, runCtx.Err()
			}
			return (&runtime.MockExecutor{}).Execute(runCtx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledgeSvc, runtime.DefaultAliasConfig(), nil)
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "需求澄清中断测试",
		BusinessSymptom: "test stop clarify and retry",
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := engine.StartNodeAsync(workflow.ExecuteNodeInput{
		RunID:   created.Run.ID,
		NodeKey: "clarify",
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for clarify attempt to enter execution")
	}

	return engine, store, created.Run.ID, &allowComplete
}

func TestStopAllRuns_ReportsServerShutdownNotManualStop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	engine, store, runID, _ := startBlockingClarify(t)
	engine.StopAllRuns(4 * time.Second)

	attempts, err := store.ListNodeAttempts(ctx, runID)
	if err != nil || len(attempts) != 1 {
		t.Fatalf("expected one persisted attempt, got %v, err=%v", attempts, err)
	}
	assertShutdownMessage := func(message string) {
		t.Helper()
		if !strings.Contains(message, "服务重启中断") || strings.Contains(message, "已手动停止") {
			t.Fatalf("incorrect shutdown message %q", message)
		}
	}
	assertShutdownMessage(attempts[0].ErrorMessage)
	events, err := store.ListRunEvents(ctx, runID, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Type != domain.EventTypeSystem {
			continue
		}
		var payload struct{ Event, Message string }
		if err := json.Unmarshal([]byte(event.PayloadJSON), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Event == "stage_stopped" {
			assertShutdownMessage(payload.Message)
			found = true
		}
	}
	if !found {
		t.Fatal("missing stage_stopped system event")
	}
	if err := engine.StartNodeAsync(workflow.ExecuteNodeInput{RunID: runID, NodeKey: "clarify"}); !errors.Is(err, workflow.ErrEngineShuttingDown) {
		t.Fatalf("expected ErrEngineShuttingDown, got %v", err)
	}
}

func TestStopRunWait_ClarifyCancellationAndRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	engine, store, runID, allowComplete := startBlockingClarify(t)

	stopped, err := engine.StopRunWait(ctx, runID)
	if err != nil {
		t.Fatalf("StopRunWait returned error: %v", err)
	}
	if !stopped {
		t.Fatal("expected StopRunWait to return stopped=true")
	}

	runAfter, err := store.GetRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if runAfter.Status != domain.RunStatusCancelled {
		t.Fatalf("expected run status cancelled, got %s", runAfter.Status)
	}
	acts, _ := store.ListNodeActivations(ctx, runID)
	if len(acts) == 0 || acts[0].Status != domain.NodeStatusBlocked {
		t.Fatalf("expected clarify activation status blocked, got %+v", acts)
	}
	atts, _ := store.ListNodeAttempts(ctx, runID)
	if len(atts) == 0 || atts[len(atts)-1].Status != domain.NodeStatusFailed {
		t.Fatalf("expected clarify attempt status failed, got %+v", atts)
	}

	if got := atts[len(atts)-1].ErrorMessage; got != "已手动停止当前执行" {
		t.Fatalf("unexpected manual stop message %q", got)
	}

	// Verify the stopped task can immediately be retried cleanly without ErrRunBusy.
	allowComplete.Store(true)
	att, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: runID})
	if err != nil {
		t.Fatalf("expected AdvanceRun after stop to succeed, got %v", err)
	}
	if att.Status != domain.NodeStatusWaitingHuman && att.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected retried attempt waiting_human or succeeded, got %s", att.Status)
	}
}

func TestStopRunWait_CheckCommandProcessGroupCancellation(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	knowledgeSvc := knowledge.NewService(store)
	if err := bootstrap.EnsureDefaults(ctx, store, knowledgeSvc); err != nil {
		t.Fatal(err)
	}

	repoDir := initGitRepoForStopTest(t)
	proj := seedStopTestProject(t, ctx, store, repoDir)
	now := time.Now().UTC()

	// Configure implement stage SOP with a quick agent step followed by a long-running check step.
	if err := store.UpsertStageSOP(ctx, domain.StageSOP{
		ID:        "sop-stop-check",
		ProjectID: proj.ID,
		StageKey:  domain.StageImplement,
		SOPKey:    domain.SOPKeyDefault,
		Name:      "测试检查中断 SOP",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result", OnFail: domain.StepOnFailBlock},
			{Key: "check", Name: "慢检查", Kind: domain.StepKindCheck, Commands: []string{"sleep 30"}, OnFail: domain.StepOnFailBlock},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, knowledgeSvc, runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "检查步骤进程组终止测试",
		BusinessSymptom: "kill sleep 30 check process group quickly",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:       created.Run.ID,
		NodeKey:     "clarify",
		AddACs:      []domain.AcceptanceCriterion{{ID: "AC-1", Text: "快速停止检查进程组", Confirmed: true}},
		AutoAdvance: true,
	}); err != nil {
		t.Fatal(err)
	}

	plan := &domain.ExecutionPlan{
		Version: 1,
		Nodes: []domain.PlanNodeSpec{
			{ID: "pkg1", Title: "慢检查工作包", SOPKey: domain.SOPKeyDefault, Objective: "run slow check"},
		},
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:           created.Run.ID,
		NodeKey:         "plan",
		ExecutionPlan:   plan,
		DisableWorktree: true,
		Async:           true,
	}); err != nil {
		t.Fatal(err)
	}

	// Wait until the check attempt enters running state.
	deadline := time.Now().Add(5 * time.Second)
	enteredCheck := false
	for time.Now().Before(deadline) {
		atts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
		for _, a := range atts {
			if a.StepKind == domain.StepKindCheck && a.Status == domain.NodeStatusRunning {
				enteredCheck = true
				break
			}
		}
		if enteredCheck {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !enteredCheck {
		t.Fatal("timed out waiting for check step to enter running")
	}

	stopStart := time.Now()
	stopped, err := engine.StopRunWait(ctx, created.Run.ID)
	if err != nil {
		t.Fatalf("StopRunWait returned error: %v", err)
	}
	if !stopped {
		t.Fatal("expected stopped=true")
	}
	if elapsed := time.Since(stopStart); elapsed > 4*time.Second {
		t.Fatalf("expected process group kill to finish quickly, took %s", elapsed)
	}

	runAfter, _ := store.GetRun(ctx, created.Run.ID)
	if runAfter.Status != domain.RunStatusCancelled {
		t.Fatalf("expected run status cancelled, got %s", runAfter.Status)
	}
	atts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
	for _, a := range atts {
		if a.Status == domain.NodeStatusRunning {
			t.Fatalf("attempt %s (%s) still stuck in running", a.ID, a.StepKey)
		}
	}
	// Ensure no spurious CheckerFail breakpoint was persisted for cancellation.
	bps, _ := store.ListBreakpointEvents(ctx, created.Task.ID)
	for _, bp := range bps {
		if bp.Kind == domain.BreakpointCheckerFail {
			t.Fatalf("unexpected BreakpointCheckerFail recorded on cancellation: %+v", bp)
		}
	}
}

func TestStopRunWait_And_ReconcileOrphanedRuns_AfterRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	knowledgeSvc := knowledge.NewService(store)
	if err := bootstrap.EnsureDefaults(ctx, store, knowledgeSvc); err != nil {
		t.Fatal(err)
	}

	proj := seedStopTestProject(t, ctx, store, t.TempDir())
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, knowledgeSvc, runtime.DefaultAliasConfig(), nil)

	seedStuckRun := func(title string) domain.Run {
		created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
			ProjectID:       proj.ID,
			Title:           title,
			BusinessSymptom: title,
		})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		r := created.Run
		r.Status = domain.RunStatusRunning
		r.UpdatedAt = now
		if err := store.UpdateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		act := domain.NodeActivation{
			ID:          "act-" + r.ID,
			RunID:       r.ID,
			NodeKey:     string(domain.StageImplement),
			StageKey:    domain.StageImplement,
			BranchKey:   "main",
			Round:       1,
			Status:      domain.NodeStatusRunning,
			TriggeredBy: "edge",
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := store.CreateNodeActivation(ctx, act); err != nil {
			t.Fatal(err)
		}
		pn := domain.StagePlanNode{
			ID:           "pn-" + r.ID,
			ActivationID: act.ID,
			RunID:        r.ID,
			StageKey:     domain.StageImplement,
			NodeKey:      "pkg-a",
			Spec:         domain.PlanNodeSpec{ID: "pkg-a", Title: "孤儿工作包", Objective: "test"},
			Status:       domain.PlanNodeStatusRunning,
			StartedAt:    &now,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := store.CreateStagePlanNode(ctx, pn); err != nil {
			t.Fatal(err)
		}
		att := domain.NodeAttempt{
			ID:            "att-" + r.ID,
			ActivationID:  act.ID,
			RunID:         r.ID,
			TaskID:        created.Task.ID,
			NodeKey:       "implement",
			StageKey:      domain.StageImplement,
			PlanNodeID:    pn.ID,
			StepKey:       "implement",
			StepKind:      domain.StepKindAgent,
			AttemptNumber: 1,
			Status:        domain.NodeStatusRunning,
			StartedAt:     now,
		}
		if err := store.CreateNodeAttempt(ctx, att); err != nil {
			t.Fatal(err)
		}
		return r
	}

	// Case A: Manual StopRunWait cleans orphaned running state with no in-memory goroutine.
	runA := seedStuckRun("孤儿任务 A")
	stopped, err := engine.StopRunWait(ctx, runA.ID)
	if err != nil {
		t.Fatalf("StopRunWait orphan failed: %v", err)
	}
	if !stopped {
		t.Fatal("expected StopRunWait to reconcile orphan run and return stopped=true")
	}
	taskA, err := store.GetTask(ctx, runA.TaskID)
	if err != nil || taskA.Status != domain.TaskStatusCancelled {
		t.Fatalf("orphan task=%s err=%v", taskA.Status, err)
	}
	// Second call is idempotent -> false.
	stoppedAgain, err := engine.StopRunWait(ctx, runA.ID)
	if err != nil || stoppedAgain {
		t.Fatalf("expected second StopRunWait on stopped run to return false, got stopped=%v err=%v", stoppedAgain, err)
	}

	runAGot, _ := store.GetRun(ctx, runA.ID)
	if runAGot.Status != domain.RunStatusCancelled {
		t.Fatalf("expected cancelled, got %s", runAGot.Status)
	}

	// Case B: ReconcileOrphanedRuns recovers stuck run B on simulated server startup.
	runB := seedStuckRun("孤儿任务 B")
	// A newer run of the same task must not hide the orphan or lose its task status.
	newer := runB
	newer.ID += "-newer"
	newer.CreatedAt = newer.CreatedAt.Add(time.Minute)
	newer.Status = domain.RunStatusPending
	if err := store.CreateRun(ctx, newer); err != nil {
		t.Fatal(err)
	}
	taskBefore, err := store.GetTask(ctx, newer.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	count := engine.ReconcileOrphanedRuns(ctx)
	if count != 1 {
		t.Fatalf("expected ReconcileOrphanedRuns=1, got %d", count)
	}
	taskAfter, err := store.GetTask(ctx, newer.TaskID)
	if err != nil || taskAfter.Status != taskBefore.Status {
		t.Fatalf("historical recovery changed current task: %+v err=%v", taskAfter, err)
	}
	runBGot, _ := store.GetRun(ctx, runB.ID)
	if runBGot.Status != domain.RunStatusCancelled {
		t.Fatalf("expected runB cancelled, got %s", runBGot.Status)
	}
	pnsB, _ := store.ListStagePlanNodesByRun(ctx, runB.ID)
	if len(pnsB) != 1 || pnsB[0].Status != domain.PlanNodeStatusFailed {
		t.Fatalf("expected plan node failed, got %+v", pnsB)
	}
	attsB, _ := store.ListNodeAttempts(ctx, runB.ID)
	if len(attsB) != 1 || attsB[0].Status != domain.NodeStatusFailed {
		t.Fatalf("expected attempt failed, got %+v", attsB)
	}
}

type fakeCancelBackend struct {
	calls atomic.Int32
}

func (b *fakeCancelBackend) Execute(ctx context.Context, provider, prompt string, opts runtime.BackendExecOptions) (*runtime.BackendSession, error) {
	b.calls.Add(1)
	msgCh := make(chan runtime.BackendMessage, 1)
	resCh := make(chan runtime.BackendResult, 1)
	go func() {
		<-ctx.Done()
		close(msgCh)
		resCh <- runtime.BackendResult{
			Status:    "aborted",
			Error:     "execution cancelled",
			SessionID: opts.ResumeSessionID,
		}
		close(resCh)
	}()
	return &runtime.BackendSession{Messages: msgCh, Result: resCh}, nil
}

func TestGateEnforcingExecutor_CancelPreservedNoFreshFallback(t *testing.T) {
	backend := &fakeCancelBackend{}
	exec := runtime.NewGateEnforcingExecutor(backend, "")

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(40*time.Millisecond, cancel)

	_, err := exec.Execute(ctx, runtime.ExecuteRequest{
		AttemptID:     "att-cancel",
		ProjectID:     "proj-1",
		WorkspacePath: t.TempDir(),
		Model:         domain.ModelSpec{Provider: "codebuddy", Model: "glm-5.3"},
		Prompt:        "clarify turn",
		GateTool:      "submit_clarify_result",
		ResumeSession: "prev-sess-123",
	})
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected errors.Is(err, context.Canceled), got %v", err)
	}
	if calls := backend.calls.Load(); calls != 1 {
		t.Fatalf("expected exactly 1 backend call without fresh-session retry on cancel, got %d", calls)
	}
}

var _ = json.Marshal
