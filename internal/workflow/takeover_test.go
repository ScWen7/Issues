package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func setupTakeoverSingleSOPFixture(
	t *testing.T,
	implSteps []domain.StepSpec,
	onExec func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error),
) (*workflow.Engine, *postgres.Store, domain.Task, domain.Run, domain.DeliveryReceipt, *[]runtime.ExecuteRequest) {
	t.Helper()
	ctx := t.Context()
	store := pgtest.Open(t)
	repoPath := initTempGitRepo(t)
	now := time.Now().UTC()

	proj := domain.Project{
		ID:                "proj-to-" + strings.ReplaceAll(t.Name(), "/", "_"),
		Name:              "TakeoverPilot",
		RepoPath:          repoPath,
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
		Name:      "Takeover SOP",
		Steps:     implSteps,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	calls := make([]runtime.ExecuteRequest, 0, 8)
	exec := &runtime.MockExecutor{Handler: func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		mu.Lock()
		calls = append(calls, req)
		mu.Unlock()
		if onExec != nil {
			return onExec(callCtx, req)
		}
		if req.GateTool == "submit_implement_result" {
			_ = os.WriteFile(filepath.Join(req.WorkspacePath, "app.txt"), []byte("v2-by-ai\n"), 0o644)
			return runtime.ExecuteResult{
				SessionID:      "sess-impl",
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","summary":"done","changed_files":["app.txt"]}`)},
			}, nil
		}
		if req.GateTool == "submit_review_result" {
			return runtime.ExecuteResult{
				SessionID:      "sess-rev",
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","review_summary":"ok","ac_coverage":[{"acId":"AC-1","status":"verified","evidence":"passed"}]}`)},
			}, nil
		}
		return (&runtime.MockExecutor{}).Execute(callCtx, req)
	}}

	eng := workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()
	created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "人工接手测试任务",
		BusinessSymptom: "测试接手与交还重审",
	})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, eng, created.Run.ID, nil)

	liveRun, err := store.GetRun(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	receipts, err := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if err != nil || len(receipts) == 0 {
		t.Fatalf("expected delivery receipt after implement, got len=%d err=%v", len(receipts), err)
	}
	return eng, store, created.Task, liveRun, receipts[0], &calls
}

func TestHumanTakeoverGuardsAndHandbackResubmitWithVerification(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	implSteps := []domain.StepSpec{
		{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
		{Key: "check", Name: "命令检查", Kind: domain.StepKindCheck, Commands: []string{"test -f app.txt"}},
		{Key: "review", Name: "代码审查", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
	}
	eng, store, task, run, origReceipt, calls := setupTakeoverSingleSOPFixture(t, implSteps, nil)
	if run.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("expected ready_for_accept, got %s", run.Status)
	}
	callsBeforeTakeover := len(*calls)

	// 1. Human takes over from ready_for_accept.
	toRes, err := eng.TakeoverRun(ctx, workflow.TakeoverRunInput{
		RunID:  run.ID,
		Reason: "手动微调文案",
	})
	if err != nil {
		t.Fatalf("TakeoverRun failed: %v", err)
	}
	if !toRes.Run.IsHumanTakeoverActive() || toRes.Run.Status != domain.RunStatusWaitingHuman {
		t.Fatalf("expected active takeover + waiting_human, got %+v", toRes.Run)
	}
	if len(toRes.Takeover.PreSnapshots) == 0 {
		t.Fatalf("expected PreSnapshots captured on takeover")
	}

	// 2. While takeover is active, state-mutating workflow entries must reject with ErrHumanTakeoverActive.
	if _, err := eng.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: run.ID}); !errors.Is(err, workflow.ErrHumanTakeoverActive) {
		t.Fatalf("expected ErrHumanTakeoverActive on AdvanceRun, got %v", err)
	}
	if _, err := eng.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID: task.ID, DeliveryReceiptID: origReceipt.ID, Outcome: domain.AcceptanceOutcomeAccepted,
	}); !errors.Is(err, workflow.ErrHumanTakeoverActive) {
		t.Fatalf("expected ErrHumanTakeoverActive on DecideAcceptance, got %v", err)
	}
	if _, err := eng.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID: run.ID, StageKey: domain.StageImplement, StepKey: "check",
	}); !errors.Is(err, workflow.ErrHumanTakeoverActive) {
		t.Fatalf("expected ErrHumanTakeoverActive on RetryStageStep, got %v", err)
	}
	if _, err := eng.ReworkStage(ctx, workflow.ReworkStageInput{
		RunID: run.ID, StageKey: domain.StageImplement,
	}); !errors.Is(err, workflow.ErrHumanTakeoverActive) {
		t.Fatalf("expected ErrHumanTakeoverActive on ReworkStage, got %v", err)
	}

	held, err := store.GetTask(ctx, task.ID)
	if err != nil || held.Status != domain.TaskStatusWaitingHuman {
		t.Fatalf("takeover task=%+v err=%v", held, err)
	}
	events, err := store.ListBreakpointEvents(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Kind == domain.BreakpointManualHandoff && event.RunID == run.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("missing manual handoff breakpoint")
	}
	if _, err := eng.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: run.ID, NodeKey: "plan"}); !errors.Is(err, workflow.ErrHumanTakeoverActive) {
		t.Fatalf("confirm during takeover: %v", err)
	}
	// 3. Human edits code in the local workspace.
	if err := os.WriteFile(filepath.Join(run.WorkspacePath, "app.txt"), []byte("v3-by-human\n"), 0o644); err != nil {
		t.Fatalf("manual edit failed: %v", err)
	}

	// 4. Hand back with mode=resubmit: must invalidate old receipt, skip implement agent step, and run check + review!
	hbRes, err := eng.HandbackRun(ctx, workflow.HandbackRunInput{
		RunID: run.ID,
		Mode:  workflow.HandbackModeResubmit,
		Note:  "已手动修正 app.txt 文案",
	})
	if err != nil {
		t.Fatalf("HandbackRun failed: %v", err)
	}
	if hbRes.Action != "rerun_verify" || hbRes.TargetStep != "check" {
		t.Fatalf("expected rerun_verify at check, got action=%s step=%s", hbRes.Action, hbRes.TargetStep)
	}
	if len(hbRes.ChangedRepos) == 0 {
		t.Fatalf("expected changedRepos non-empty after manual edit")
	}
	if hbRes.Run.IsHumanTakeoverActive() {
		t.Fatalf("expected takeover cleared after handback")
	}
	if hbRes.Run.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("expected ready_for_accept after handback resubmit, got %s", hbRes.Run.Status)
	}

	// Confirm the agent `implement` step was NOT re-run (only `review` ran via executor).
	newCalls := (*calls)[callsBeforeTakeover:]
	if len(newCalls) != 1 || newCalls[0].GateTool != "submit_review_result" {
		t.Fatalf("expected only review step executed on resubmit, got %d calls: %+v", len(newCalls), newCalls)
	}

	// Old receipt must be stale; new receipt must be fresh and acceptable!
	receipts, err := store.ListDeliveryReceiptsByTask(ctx, task.ID)
	if err != nil || len(receipts) < 2 {
		t.Fatalf("expected >= 2 receipts after handback, got %d err=%v", len(receipts), err)
	}
	var oldRC, newRC *domain.DeliveryReceipt
	for i := range receipts {
		if receipts[i].ID == origReceipt.ID {
			oldRC = &receipts[i]
		} else if !receipts[i].Stale {
			newRC = &receipts[i]
		}
	}
	if oldRC == nil || !oldRC.Stale {
		t.Fatalf("expected original receipt marked stale, got %+v", oldRC)
	}
	if newRC == nil || newRC.HeadCommit == origReceipt.HeadCommit {
		t.Fatalf("expected fresh receipt with updated snapshot, old=%s new=%+v", origReceipt.HeadCommit, newRC)
	}

	// Human can now accept the fresh receipt cleanly.
	if _, err := eng.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            task.ID,
		DeliveryReceiptID: newRC.ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
		ConfirmAllACs:     true,
	}); err != nil {
		t.Fatalf("expected DecideAcceptance to succeed on refreshed receipt, got %v", err)
	}
	eng.WaitForRun(t, run.ID, 8*time.Second)
}

func TestHandbackRefreshReceiptAndSteerWhileRunning(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	startedCh := make(chan struct{}, 1)
	var mu sync.Mutex
	implCount := 0
	var steerPromptSeen string

	implSteps := []domain.StepSpec{
		{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
	}
	eng, _, _, run, _, _ := setupTakeoverSingleSOPFixture(t, implSteps, func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.GateTool != "submit_implement_result" {
			return (&runtime.MockExecutor{}).Execute(callCtx, req)
		}
		mu.Lock()
		implCount++
		n := implCount
		mu.Unlock()
		if n == 2 {
			select {
			case startedCh <- struct{}{}:
			default:
			}
			<-callCtx.Done()
			return runtime.ExecuteResult{}, callCtx.Err()
		}
		if n == 3 {
			mu.Lock()
			steerPromptSeen = req.Prompt
			mu.Unlock()
		}
		_ = os.WriteFile(filepath.Join(req.WorkspacePath, "app.txt"), []byte("updated\n"), 0o644)
		return runtime.ExecuteResult{
			SessionID:      "sess-steer",
			GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","summary":"steered done"}`)},
		}, nil
	})

	// Start async retry so impl call #2 blocks waiting for mid-flight steer.
	if err := eng.StartRetryStageStepAsync(ctx, workflow.RetryStageStepInput{
		RunID:    run.ID,
		StageKey: domain.StageImplement,
		StepKey:  "implement",
		Cascade:  true,
		Async:    true,
	}); err != nil {
		t.Fatalf("StartRetryStageStepAsync failed: %v", err)
	}
	select {
	case <-startedCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for running implement step")
	}

	// Steer mid-flight! Must stop call #2 cleanly and immediately re-run call #3 with instruction.
	steerRes, err := eng.SteerRun(ctx, workflow.SteerRunInput{
		RunID:       run.ID,
		Instruction: "改成返回 400 错误码并补充单测",
	})
	if err != nil {
		t.Fatalf("SteerRun failed: %v", err)
	}
	if !steerRes.WasRunning {
		t.Fatalf("expected WasRunning=true when steering active run")
	}
	if steerRes.TargetStep != "implement" {
		t.Fatalf("expected targetStep=implement, got %q", steerRes.TargetStep)
	}
	mu.Lock()
	seen := steerPromptSeen
	mu.Unlock()
	if !strings.Contains(seen, "[人工中途纠偏] 改成返回 400 错误码并补充单测") {
		t.Fatalf("expected steer instruction in prompt, got:\n%s", seen)
	}

	// Now take over, edit file, and hand back with resubmit on a no-verify SOP -> refresh_receipt directly.
	if _, err := eng.TakeoverRun(ctx, workflow.TakeoverRunInput{RunID: run.ID}); err != nil {
		t.Fatalf("TakeoverRun failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(run.WorkspacePath, "manual.txt"), []byte("manual fix\n"), 0o644); err != nil {
		t.Fatalf("write manual.txt: %v", err)
	}
	hbRes, err := eng.HandbackRun(ctx, workflow.HandbackRunInput{
		RunID: run.ID,
		Mode:  workflow.HandbackModeResubmit,
		Note:  "手动补了一个文件",
	})
	if err != nil {
		t.Fatalf("HandbackRun refresh_receipt failed: %v", err)
	}
	if hbRes.Action != "refresh_receipt" {
		t.Fatalf("expected refresh_receipt action, got %s", hbRes.Action)
	}
	if hbRes.Run.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("expected ready_for_accept, got %s", hbRes.Run.Status)
	}
}

func TestMultiRepoDAGTakeoverHandbackReverifiesOnlyEditedRepo(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)
	apiRepo := initTempGitRepo(t)
	webRepo := initTempGitRepo(t)
	now := time.Now().UTC()

	proj := domain.Project{
		ID:                "proj-to-dag",
		Name:              "MultiRepoTakeover",
		RepoPath:          apiRepo,
		Repos:             []domain.ProjectRepo{{Name: "api", Path: apiRepo}, {Name: "web", Path: webRepo}},
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	for _, s := range []domain.StageSOP{
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "backend", Name: "后端模板", TargetRepo: "api",
			Steps: []domain.StepSpec{
				{Key: "implement", Name: "后端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
				{Key: "check", Name: "后端自检", Kind: domain.StepKindCheck, Commands: []string{"true"}},
			},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "frontend", Name: "前端模板", TargetRepo: "web",
			Steps: []domain.StepSpec{
				{Key: "implement", Name: "前端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
				{Key: "check", Name: "前端自检", Kind: domain.StepKindCheck, Commands: []string{"true"}},
			},
			CreatedAt: now, UpdatedAt: now,
		},
	} {
		if err := store.UpsertStageSOP(ctx, s); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	var execPrompts []string
	exec := &runtime.MockExecutor{Handler: func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		mu.Lock()
		execPrompts = append(execPrompts, req.GateTool+":"+req.WorkspacePath)
		mu.Unlock()
		switch req.GateTool {
		case "submit_plan_result":
			return runtime.ExecuteResult{
				SessionID:      "sess-plan",
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"plan_markdown":"双仓协同方案","verdict":"pass"}`)},
			}, nil
		case "submit_implement_result":
			_ = os.WriteFile(filepath.Join(req.WorkspacePath, "done.txt"), []byte("v1\n"), 0o644)
			return runtime.ExecuteResult{
				SessionID:      "sess-impl",
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","summary":"done","changed_files":["done.txt"]}`)},
			}, nil
		default:
			return (&runtime.MockExecutor{}).Execute(callCtx, req)
		}
	}}

	eng := workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()
	created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "双仓人工接手验证",
		BusinessSymptom: "只改 web 仓后交还重审",
	})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, eng, created.Run.ID, &domain.ExecutionPlan{
		Version: 1,
		Nodes: []domain.PlanNodeSpec{
			{ID: "api-pkg", Title: "后端接口", SOPKey: "backend", RepoKey: "api", Objective: "实现后端"},
			{ID: "web-pkg", Title: "前端页面", SOPKey: "frontend", RepoKey: "web", Objective: "实现前端"},
		},
	})

	liveRun, err := store.GetRun(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if liveRun.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("expected ready_for_accept, got %s", liveRun.Status)
	}
	webDir := liveRun.RepoWorkspaces["web"].WorkspacePath
	if webDir == "" {
		t.Fatalf("expected web repo workspace initialized")
	}

	// Takeover, edit ONLY web repo, and hand back!
	if _, err := eng.TakeoverRun(ctx, workflow.TakeoverRunInput{RunID: liveRun.ID, Reason: "微调前端样式"}); err != nil {
		t.Fatalf("TakeoverRun failed: %v", err)
	}
	// Ambiguous continue_agent without planNodeKey when both packages exist should be rejected cleanly.
	if err := os.WriteFile(filepath.Join(webDir, "style.css"), []byte("body{}\n"), 0o644); err != nil {
		t.Fatalf("edit web repo: %v", err)
	}

	callsBeforeHandback := len(execPrompts)
	hbRes, err := eng.HandbackRun(ctx, workflow.HandbackRunInput{
		RunID: liveRun.ID,
		Mode:  workflow.HandbackModeResubmit,
		Note:  "已调整 web 样式",
	})
	if err != nil {
		t.Fatalf("DAG HandbackRun failed: %v", err)
	}
	if len(hbRes.ChangedRepos) != 1 || hbRes.ChangedRepos[0] != "web" {
		t.Fatalf("expected only web repo changed, got %v", hbRes.ChangedRepos)
	}
	if hbRes.TargetNode != "web-pkg" || hbRes.TargetStep != "check" {
		t.Fatalf("expected web-pkg check re-verified, got node=%s step=%s", hbRes.TargetNode, hbRes.TargetStep)
	}
	if hbRes.Run.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("expected ready_for_accept after multi-repo handback, got %s", hbRes.Run.Status)
	}
	// No AI agent steps should have been re-executed (only deterministic check on web-pkg!).
	if len(execPrompts) != callsBeforeHandback {
		t.Fatalf("expected zero AI calls during deterministic resubmit, got extra calls: %v", execPrompts[callsBeforeHandback:])
	}

	// Verify api-pkg attempts remained untouched (not stale), while web-pkg has a new check attempt!
	attempts, err := store.ListNodeAttempts(ctx, liveRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	pns, err := store.ListStagePlanNodesByRun(ctx, liveRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	pnIDByKey := map[string]string{}
	for _, pn := range pns {
		pnIDByKey[pn.NodeKey] = pn.ID
	}
	webCheckCount := 0
	for _, a := range attempts {
		if a.PlanNodeID == pnIDByKey["api-pkg"] && a.Stale {
			t.Fatalf("api-pkg attempt %s should NOT be marked stale when only web repo was edited", a.ID)
		}
		if a.PlanNodeID == pnIDByKey["web-pkg"] && a.EffectiveStepKey() == "check" {
			webCheckCount++
		}
	}
	if webCheckCount < 2 {
		t.Fatalf("expected web-pkg check re-run (count >= 2), got %d", webCheckCount)
	}
}

func TestSteerDuringReviewRedirectsToPrecedingCodingAgent(t *testing.T) {
	ctx := t.Context()

	// 1. Verify StageSOP.SteerAgentStepKey on _final_gate (check/review only) and multi-agent SOPs.
	finalGateSOP := domain.StageSOP{
		SOPKey: domain.SOPKeyFinalGate,
		Steps: []domain.StepSpec{
			{Key: "check", Name: "集成校验", Kind: domain.StepKindCheck, Commands: []string{"true"}},
			{Key: "review", Name: "终审", Kind: domain.StepKindReview, ModelAlias: "reviewer"},
		},
	}
	if got := finalGateSOP.SteerAgentStepKey("review"); got != "" {
		t.Fatalf("expected empty steer target on final_gate SOP, got %q", got)
	}
	multiAgentSOP := domain.StageSOP{
		Steps: []domain.StepSpec{
			{Key: "design", Name: "模块设计", Kind: domain.StepKindAgent},
			{Key: "code", Name: "编码实现", Kind: domain.StepKindAgent},
			{Key: "check", Name: "构建检查", Kind: domain.StepKindCheck},
			{Key: "review", Name: "独立审查", Kind: domain.StepKindReview},
		},
	}
	if got := multiAgentSOP.SteerAgentStepKey("review"); got != "code" {
		t.Fatalf("expected review to redirect to nearest preceding agent 'code', got %q", got)
	}
	if got := multiAgentSOP.SteerAgentStepKey("check"); got != "code" {
		t.Fatalf("expected check to redirect to nearest preceding agent 'code', got %q", got)
	}
	if got := multiAgentSOP.SteerAgentStepKey("design"); got != "design" {
		t.Fatalf("expected design agent step to stay 'design', got %q", got)
	}

	// 2. Full workflow integration: design -> code -> check -> review; block while review #2 runs, then SteerRun!
	reviewStartedCh := make(chan struct{}, 1)
	var mu sync.Mutex
	reviewCount := 0
	type steerCall struct {
		attemptID string
		gateTool  string
		prompt    string
	}
	var callsAfterSteer []steerCall
	steered := false

	implSteps := []domain.StepSpec{
		{Key: "design", Name: "模块设计", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
		{Key: "code", Name: "编码实现", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
		{Key: "check", Name: "构建检查", Kind: domain.StepKindCheck, Commands: []string{"test -f app.txt"}},
		{Key: "review", Name: "独立审查", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
	}

	eng, store, _, run, _, _ := setupTakeoverSingleSOPFixture(t, implSteps, func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		switch req.GateTool {
		case "submit_implement_result":
			mu.Lock()
			if steered {
				callsAfterSteer = append(callsAfterSteer, steerCall{attemptID: req.AttemptID, gateTool: req.GateTool, prompt: req.Prompt})
			}
			mu.Unlock()
			_ = os.WriteFile(filepath.Join(req.WorkspacePath, "app.txt"), []byte("code-ok\n"), 0o644)
			return runtime.ExecuteResult{
				SessionID:      "sess-" + req.AttemptID,
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","summary":"implemented","changed_files":["app.txt"]}`)},
			}, nil
		case "submit_review_result":
			mu.Lock()
			reviewCount++
			n := reviewCount
			if steered {
				callsAfterSteer = append(callsAfterSteer, steerCall{attemptID: req.AttemptID, gateTool: req.GateTool, prompt: req.Prompt})
			}
			mu.Unlock()
			if n == 2 {
				select {
				case reviewStartedCh <- struct{}{}:
				default:
				}
				<-callCtx.Done()
				return runtime.ExecuteResult{}, callCtx.Err()
			}
			return runtime.ExecuteResult{
				SessionID:      "sess-rev",
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","review_summary":"ok"}`)},
			}, nil
		default:
			return (&runtime.MockExecutor{}).Execute(callCtx, req)
		}
	})

	// Start async retry directly at review so review call #2 blocks waiting for mid-flight steer.
	if err := eng.StartRetryStageStepAsync(ctx, workflow.RetryStageStepInput{
		RunID:    run.ID,
		StageKey: domain.StageImplement,
		StepKey:  "review",
		Cascade:  true,
		Async:    true,
	}); err != nil {
		t.Fatalf("StartRetryStageStepAsync review failed: %v", err)
	}
	select {
	case <-reviewStartedCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for running review step")
	}

	mu.Lock()
	steered = true
	mu.Unlock()

	// Steer mid-flight while review is running (StepKey omitted, as older clients might omit it).
	steerRes, err := eng.SteerRun(ctx, workflow.SteerRunInput{
		RunID:       run.ID,
		Instruction: "补上越权错误提示文案",
	})
	if err != nil {
		t.Fatalf("SteerRun while review running failed: %v", err)
	}
	if !steerRes.WasRunning {
		t.Fatalf("expected WasRunning=true")
	}
	if steerRes.TargetStep != "code" {
		t.Fatalf("expected steer TargetStep='code' (not 'review' or 'design'), got %q", steerRes.TargetStep)
	}

	attempts, err := store.ListNodeAttempts(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	stepByAttemptID := make(map[string]string, len(attempts))
	for _, a := range attempts {
		stepByAttemptID[a.ID] = a.EffectiveStepKey()
	}

	mu.Lock()
	recorded := append([]steerCall(nil), callsAfterSteer...)
	mu.Unlock()

	var seq []string
	var codePrompts []string
	for _, c := range recorded {
		sk := stepByAttemptID[c.attemptID]
		seq = append(seq, sk)
		if c.gateTool == "submit_implement_result" {
			codePrompts = append(codePrompts, c.prompt)
		} else if strings.Contains(c.prompt, "[人工中途纠偏]") {
			t.Fatalf("steer instruction must NOT be sent directly to %s prompt, got:\n%s", sk, c.prompt)
		}
	}

	if len(codePrompts) != 1 || !strings.Contains(codePrompts[0], "[人工中途纠偏] 补上越权错误提示文案") {
		t.Fatalf("expected exactly 1 steered code prompt containing instruction, got %+v", codePrompts)
	}
	if len(seq) != 2 || seq[0] != "code" || seq[1] != "review" {
		t.Fatalf("expected cascade AI sequence [code, review], got %v", seq)
	}

	// Explicit StepKey: "review" must also redirect cleanly to "code".
	resExplicit, err := eng.SteerRun(ctx, workflow.SteerRunInput{
		RunID:       run.ID,
		StepKey:     "review",
		Instruction: "确认日志脱敏",
	})
	if err != nil {
		t.Fatalf("SteerRun with explicit review stepKey failed: %v", err)
	}
	if resExplicit.TargetStep != "code" {
		t.Fatalf("expected explicit review stepKey to redirect to 'code', got %q", resExplicit.TargetStep)
	}
}

func TestMultiRepoHandbackRerunsChangedAgentOnlyPackage(t *testing.T) {
	p := newLocalPilot(t, true)
	run := p.start(t, "recover edited package", "backend", "frontend")
	for range 2 {
		receive(t, p.calls).write <- "initial.txt"
	}
	requireQueueEvents(t, p.events[run.ID], "delivery_receipt_ready")
	p.eng.WaitForRun(t, run.ID, 8*time.Second)
	if _, err := p.eng.TakeoverRun(t.Context(), workflow.TakeoverRunInput{RunID: run.ID}); err != nil {
		t.Fatal(err)
	}
	web, _ := p.proj.FindRepo("frontend")
	if err := os.WriteFile(filepath.Join(web.Path, "human.txt"), []byte("human"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := p.eng.StartHandbackRunAsync(t.Context(), workflow.HandbackRunInput{RunID: run.ID, Mode: workflow.HandbackModeResubmit}); err != nil {
		t.Fatal(err)
	}
	work := receive(t, p.calls)
	if work.dir != web.Path {
		t.Fatalf("reran %s, want edited directory %s", work.dir, web.Path)
	}
	work.write <- "handback.txt"
	requireQueueEvents(t, p.events[run.ID], "delivery_receipt_ready")
	snap, err := runtime.SnapshotWorkspace(t.Context(), web.Path)
	if err != nil {
		t.Fatal(err)
	}
	receipts, err := p.store.ListDeliveryReceiptsByTask(t.Context(), run.TaskID)
	if err != nil || len(receipts) != 2 || receipts[0].RepoSnapshots["frontend"] != snap.Token || receipts[0].Stale {
		t.Fatalf("changed repo not revalidated: %+v %v", receipts, err)
	}
}

func TestAcceptanceRollsBackOnRunWriteFailure(t *testing.T) {
	steps := []domain.StepSpec{{Key: "implement", Name: "code", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"}}
	_, store, task, run, receipt, _ := setupTakeoverSingleSOPFixture(t, steps, nil)
	engine := workflow.NewEngine(&approvalFailStore{Store: store, failure: "run"}, nil, nil, runtime.DefaultAliasConfig(), nil)
	for _, outcome := range []domain.AcceptanceOutcome{domain.AcceptanceOutcomeAccepted, domain.AcceptanceOutcomeRejected} {
		_, err := engine.DecideAcceptance(t.Context(), workflow.DecideAcceptanceInput{TaskID: task.ID, DeliveryReceiptID: receipt.ID, Outcome: outcome, Reason: "verify rollback", ConfirmAllACs: true})
		if err == nil || !strings.Contains(err.Error(), "injected run update failure") {
			t.Fatalf("%s: unexpected error %v", outcome, err)
		}
		decisions, err := store.ListAcceptanceDecisionsByTask(t.Context(), task.ID)
		if err != nil || len(decisions) != 0 {
			t.Fatalf("%s: decisions=%v err=%v", outcome, decisions, err)
		}
		current, err := store.GetTask(t.Context(), task.ID)
		if err != nil || current.Status != domain.TaskStatusAccept {
			t.Fatalf("task=%s err=%v", current.Status, err)
		}
		persisted, err := store.GetDeliveryReceipt(t.Context(), receipt.ID)
		if err != nil || persisted.Stale || persisted.RunID != run.ID {
			t.Fatalf("receipt=%+v err=%v", persisted, err)
		}
	}
}
