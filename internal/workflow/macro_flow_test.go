package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func TestUpstreamReworkClearsDownstreamBlockedAndKeepsPlanAligned(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	repoDir := initTempGitRepo(t)
	proj := domain.Project{
		ID:                "proj-rework-sync",
		Name:              "ReworkSync",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	// Configure a check step on implement that fails initially.
	implSOP := domain.StageSOP{
		ID:        domain.ProjectStageSOPID(proj.ID, domain.StageImplement),
		ProjectID: proj.ID,
		StageKey:  domain.StageImplement,
		Name:      "实现与单测",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "unit-test", Name: "自定义单测", Kind: domain.StepKindCheck, Commands: []string{"test -f fixed.ok"}},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.UpsertStageSOP(ctx, implSOP); err != nil {
		t.Fatal(err)
	}

	var planRound atomic.Int32
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			switch req.GateTool {
			case "submit_clarify_result":
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "draft_markdown": "### 目标\n支持导出"})
				return runtime.ExecuteResult{SessionID: "s-c", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_plan_result":
				n := planRound.Add(1)
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "plan_markdown": "### 方案 v" + string(rune('0'+n))})
				return runtime.ExecuteResult{SessionID: "s-p", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_implement_result":
				_ = os.WriteFile(filepath.Join(req.WorkspacePath, "code.txt"), []byte("v1\n"), 0o644)
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": "done", "changed_files": []string{"code.txt"}})
				return runtime.ExecuteResult{SessionID: "s-i", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		BusinessSymptom: "验证上游返工后下游 blocked 不抢焦点",
	})
	if err != nil {
		t.Fatal(err)
	}

	// clarify -> confirm -> plan -> confirm -> implement blocks on custom step "unit-test".
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan", AutoAdvance: true, UseWorktree: true}); err != nil {
		t.Fatal(err)
	}

	// Rework plan stage -> downstream implement custom check "unit-test" must become stale,
	// and BuildRunProgress must highlight StagePlan (waiting_human), NOT stale blocked implement!
	reworkAtt, err := engine.ReworkStage(ctx, workflow.ReworkStageInput{
		RunID:    created.Run.ID,
		StageKey: domain.StagePlan,
		Reason:   "切换实现思路",
	})
	if err != nil {
		t.Fatalf("ReworkStage plan failed: %v", err)
	}
	if reworkAtt.EffectiveStageKey() != domain.StagePlan {
		t.Fatalf("expected plan rework attempt, got %+v", reworkAtt)
	}

	run, _ := store.GetRun(ctx, created.Run.ID)
	task, _ := store.GetTask(ctx, created.Task.ID)
	acts, _ := store.ListNodeActivations(ctx, run.ID)
	atts, _ := store.ListNodeAttempts(ctx, run.ID)
	gates, _ := store.ListHumanGatesByRun(ctx, run.ID)
	receipts, _ := store.ListDeliveryReceiptsByTask(ctx, task.ID)

	prog := engine.BuildRunProgress(ctx, task, run, acts, atts, gates, receipts)
	if prog.ActiveStageKey != domain.StagePlan {
		t.Fatalf("expected ActiveStageKey=plan after plan rework, got %s (stages=%+v)", prog.ActiveStageKey, prog.Stages)
	}
	for _, st := range prog.Stages {
		if st.Key == domain.StageImplement && st.Status == domain.NodeStatusBlocked {
			t.Fatalf("stale downstream implement must NOT show blocked status: %+v", st)
		}
	}
	for _, a := range atts {
		if a.EffectiveStageKey() == domain.StageImplement && a.EffectiveStepKey() == "unit-test" && !a.Stale {
			t.Fatalf("expected custom downstream step unit-test to be marked stale")
		}
	}
	// AdvanceRun while waiting_human on reworked plan must reject cleanly (not bypass into implement).
	if _, advErr := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: run.ID}); !errors.Is(advErr, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ErrInvalidAdvance while reworked plan has pending gate, got %v", advErr)
	}
}

func TestMandatoryFourStagesRejectsSkipBypassAndSOPReResolve(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	repoDir := initTempGitRepo(t)
	proj := domain.Project{
		ID:                "proj-mandatory-4stage",
		Name:              "MandatoryFourStage",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	var implCalls atomic.Int32
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			switch req.GateTool {
			case "submit_clarify_result":
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "draft_markdown": "### 口径\n明确"})
				return runtime.ExecuteResult{SessionID: "s-c", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_plan_result":
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "plan_markdown": "### 方案\n完整施工方案"})
				return runtime.ExecuteResult{SessionID: "s-p", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_implement_result":
				implCalls.Add(1)
				_ = os.WriteFile(filepath.Join(req.WorkspacePath, "ok.txt"), []byte("ok\n"), 0o644)
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": "done", "changed_files": []string{"ok.txt"}})
				return runtime.ExecuteResult{SessionID: "s-i", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	// 1. Explicit deprecated workflow creation is rejected.
	if _, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:          proj.ID,
		BusinessSymptom:    "不可绕过",
		WorkflowTemplateID: domain.TemplateIDQuickFix,
	}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ErrInvalidAdvance creating quick-fix task, got %v", err)
	}

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		BusinessSymptom: "测试四阶段强约束与拦截全部绕过入口",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 2. Switching workflow to tech-plan / quick-fix is rejected.
	if _, err := engine.SwitchRunWorkflow(ctx, created.Run.ID, domain.TemplateIDTechPlan); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected SwitchRunWorkflow tech-plan to fail, got %v", err)
	}
	if _, err := engine.SwitchRunWorkflow(ctx, created.Run.ID, domain.TemplateIDQuickFix); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected SwitchRunWorkflow quick-fix to fail, got %v", err)
	}

	// 3. SkipStage on clarify and plan must fail with ErrInvalidAdvance.
	if _, err := engine.SkipStage(ctx, workflow.SkipStageInput{RunID: created.Run.ID, StageKey: domain.StageClarify}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected SkipStage clarify to fail, got %v", err)
	}
	if _, err := engine.SkipStage(ctx, workflow.SkipStageInput{RunID: created.Run.ID, StageKey: domain.StagePlan}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected SkipStage plan to fail, got %v", err)
	}

	// 4. Direct ExecuteNode / ReworkStage into plan or implement before clarify/plan approval MUST fail WITHOUT creating worktrees!
	if _, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{RunID: created.Run.ID, NodeKey: "plan"}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ExecuteNode(plan) before clarify freeze to fail with ErrInvalidAdvance, got %v", err)
	}
	if _, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{RunID: created.Run.ID, NodeKey: "implement"}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ExecuteNode(implement) before clarify/plan to fail with ErrInvalidAdvance, got %v", err)
	}
	if _, err := engine.ReworkStage(ctx, workflow.ReworkStageInput{RunID: created.Run.ID, StageKey: domain.StageImplement, Reason: "bypass"}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ReworkStage(implement) before plan approval to fail, got %v", err)
	}
	runBefore, _ := store.GetRun(ctx, created.Run.ID)
	if runBefore.WorktreeBranch != "" || implCalls.Load() != 0 {
		t.Fatalf("blocked implement entry must NOT create worktree or invoke executor: branch=%q calls=%d", runBefore.WorktreeBranch, implCalls.Load())
	}

	// 5. Walk clarify -> confirm -> plan -> verify ResolveHumanGate on plan passes,
	// AND pre-frozen pending implement activation is NOT silently overwritten when project SOP changes!
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	// Still blocked from direct implement while plan gate is pending!
	if _, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{RunID: created.Run.ID, NodeKey: "implement"}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ExecuteNode(implement) while plan pending approval to fail, got %v", err)
	}
	gates, _ := store.ListHumanGatesByRun(ctx, created.Run.ID)
	var planGate domain.HumanGate
	for _, g := range gates {
		if g.NodeKey == "plan" && g.Status == domain.HumanGatePending {
			planGate = g
		}
	}
	if planGate.ID == "" {
		t.Fatalf("expected pending plan human gate")
	}
	if _, err := engine.ResolveHumanGate(ctx, workflow.ResolveHumanGateInput{GateID: planGate.ID}); err != nil {
		t.Fatalf("ResolveHumanGate on valid plan failed: %v", err)
	}

	// Gate approval freezes the implement activation before any execution begins.
	approved, err := store.ListNodeActivations(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	impl := approved[len(approved)-1]
	if impl.StageKey != domain.StageImplement || impl.ExecutionPlan == nil || len(impl.ExecutionPlan.Nodes) == 0 || len(impl.SubSOPSnapshots) == 0 {
		t.Fatalf("gate did not freeze plan: %+v", impl)
	}
	mutatedSOP := domain.StageSOP{
		ID:        domain.ProjectStageSOPID(proj.ID, domain.StageImplement),
		ProjectID: proj.ID,
		StageKey:  domain.StageImplement,
		Name:      "后改SOP不应污染已冻结激活",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "must-not-run", Name: "不应被注入的检查", Kind: domain.StepKindCheck, Commands: []string{"false"}},
		},
		CreatedAt: now,
		UpdatedAt: time.Now().UTC(),
	}
	if err := store.UpsertStageSOP(ctx, mutatedSOP); err != nil {
		t.Fatal(err)
	}
	implAtt, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID})
	if err != nil || implAtt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected frozen pending implement activation to ignore post-freeze project SOP edits: att=%+v err=%v", implAtt, err)
	}
}

func TestPostAcceptDistillAndCustomFlowUsesDefaultSOPChecks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	repoDir := initTempGitRepo(t)
	proj := domain.Project{
		ID:                "proj-distill-flow",
		Name:              "DistillFlow",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	// Non-4-stage DeliveryFlow (missing clarify/plan) must be rejected cleanly.
	invalidTwoStageFlow := domain.DeliveryFlow{
		ID:                 "flow-invalid-2stage",
		ProjectID:          proj.ID,
		Name:               "非法两阶段流程",
		DistillAfterAccept: true,
		Stages: []domain.StageSpec{
			{Key: domain.StageImplement, Name: "开发实现"},
			{Key: domain.StageAccept, Name: "人工验收"},
		},
	}
	if err := domain.ValidateAndNormalizeDeliveryFlow(&invalidTwoStageFlow); err == nil {
		t.Fatalf("expected ValidateAndNormalizeDeliveryFlow to reject flow missing clarify/plan")
	}

	// Custom 4-stage L1 DeliveryFlow with DistillAfterAccept=true.
	customFlow := domain.DeliveryFlow{
		ID:                 "flow-4stage-distill",
		ProjectID:          proj.ID,
		Name:               "定制四阶段带沉淀",
		DistillAfterAccept: true,
		Stages: []domain.StageSpec{
			{Key: domain.StageClarify, Name: "需求澄清", CanSkip: true},
			{Key: domain.StagePlan, Name: "技术方案", CanSkip: true},
			{Key: domain.StageImplement, Name: "开发实现"},
			{Key: domain.StageAccept, Name: "人工验收"},
		},
	}
	if err := domain.ValidateAndNormalizeDeliveryFlow(&customFlow); err != nil {
		t.Fatal(err)
	}
	if customFlow.Stages[0].CanSkip || customFlow.Stages[1].CanSkip {
		t.Fatalf("expected ValidateAndNormalizeDeliveryFlow to force CanSkip=false, got %+v", customFlow.Stages)
	}
	if err := store.UpsertWorkflowTemplate(ctx, domain.WorkflowTemplateFromDeliveryFlow(customFlow)); err != nil {
		t.Fatal(err)
	}

	// Set a platform default implement SOP with a check step -> custom DeliveryFlow MUST run it (not shadowed!).
	platImplSOP := domain.StageSOP{
		ID:       domain.DefaultStageSOPID(domain.StageImplement),
		StageKey: domain.StageImplement,
		Name:     "平台默认实现+检查",
		BuiltIn:  true,
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "plat-check", Name: "平台默认检查", Kind: domain.StepKindCheck, Commands: []string{"test -f delivered.ok"}},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.UpsertStageSOP(ctx, platImplSOP); err != nil {
		t.Fatal(err)
	}

	var distillCalls atomic.Int32
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			switch req.GateTool {
			case "submit_clarify_result":
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "draft_markdown": "### 目标\n验证四阶段+沉淀"})
				return runtime.ExecuteResult{SessionID: "s-clarify", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_plan_result":
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "plan_markdown": "### 方案\n写入 delivered.ok"})
				return runtime.ExecuteResult{SessionID: "s-plan", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_implement_result":
				_ = os.WriteFile(filepath.Join(req.WorkspacePath, "delivered.ok"), []byte("ok\n"), 0o644)
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": "实现完成", "changed_files": []string{"delivered.ok"}})
				return runtime.ExecuteResult{SessionID: "s-impl", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_distill_result":
				n := distillCalls.Add(1)
				if n == 1 {
					return runtime.ExecuteResult{}, errors.New("simulated distill transient error")
				}
				p, _ := json.Marshal(map[string]any{
					"verdict": "pass",
					"candidates": []map[string]any{
						{
							"kind":            "pitfall",
							"title":           "交付前必须验证 delivered.ok",
							"content":         "所有交付都应包含文件检查。",
							"evidence_anchor": "delivered.ok",
						},
					},
				})
				return runtime.ExecuteResult{SessionID: "s-distill", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	kSvc := knowledge.NewService(store)
	engine := workflow.NewEngine(store, mockExec, kSvc, runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:          proj.ID,
		BusinessSymptom:    "验证自定义四阶段流程使用默认检查+异步沉淀",
		WorkflowTemplateID: customFlow.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	confPlan, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan"})
	if err != nil || confPlan.Attempt == nil || confPlan.Attempt.EffectiveStepKey() != "plat-check" || confPlan.Attempt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected custom DeliveryFlow to run platform check step plat-check, got res=%+v err=%v", confPlan, err)
	}

	receipts, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receipts) == 0 {
		t.Fatalf("expected delivery receipt")
	}

	// Accept -> triggers background distill #1 (which fails), MUST keep task accepted & run completed!
	dec, err := engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: receipts[0].ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
		ConfirmAllACs:     true,
	})
	if err != nil || dec.Outcome != domain.AcceptanceOutcomeAccepted {
		t.Fatalf("DecideAcceptance failed: dec=%+v err=%v", dec, err)
	}

	engine.WaitForRun(t, created.Run.ID, 4*time.Second)
	atts, err := store.ListNodeAttempts(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundFailed := false
	for _, a := range atts {
		if a.NodeKey == "distill" && a.Status == domain.NodeStatusFailed {
			foundFailed = true
			break
		}
	}
	if !foundFailed {
		t.Fatal("missing failed background distill attempt")
	}

	taskAfterFail, _ := store.GetTask(ctx, created.Task.ID)
	runAfterFail, _ := store.GetRun(ctx, created.Run.ID)
	if taskAfterFail.Status != domain.TaskStatusAccepted || runAfterFail.Status != domain.RunStatusCompleted {
		t.Fatalf("distill failure must NEVER alter accepted/completed state: task=%s run=%s", taskAfterFail.Status, runAfterFail.Status)
	}

	// Retry distill synchronously -> succeeds and writes candidate KnowledgeItem!
	res, err := engine.TriggerDistill(ctx, created.Run.ID, false)
	if err != nil || res.Status != "succeeded" || res.CandidateCount != 1 {
		t.Fatalf("expected distill retry to succeed with 1 candidate, got res=%+v err=%v", res, err)
	}
	items, err := store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{
		ProjectID: proj.ID,
		Statuses:  []domain.KnowledgeStatus{domain.KnowledgeStatusCandidate},
	})
	if err != nil || len(items) != 1 || items[0].Status != domain.KnowledgeStatusCandidate {
		t.Fatalf("expected 1 persisted candidate knowledge item, got %+v err=%v", items, err)
	}
	// Idempotent call when already succeeded returns AlreadySucceeded=true without creating duplicate.
	again, err := engine.TriggerDistill(ctx, created.Run.ID, false)
	if err != nil || !again.AlreadySucceeded || again.CandidateCount != 1 {
		t.Fatalf("expected idempotent distill response, got %+v err=%v", again, err)
	}
}

func TestLegacyPreR1FlowSnapshotCanFinishAndIsReadOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	repoDir := initTempGitRepo(t)
	// Legacy project still pointing to deprecated DefaultWorkflowID="quick-fix" falls back gracefully on new Tasks!
	proj := domain.Project{
		ID:                "proj-legacy-compat",
		Name:              "LegacyCompat",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDQuickFix,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				_ = os.WriteFile(filepath.Join(req.WorkspacePath, "legacy.txt"), []byte("ok\n"), 0o644)
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": "done", "changed_files": []string{"legacy.txt"}})
				return runtime.ExecuteResult{SessionID: "s-i", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	// 1. New Task inheriting legacy quick-fix default falls back automatically to mandatory 4-stage flow!
	newTaskRes, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		BusinessSymptom: "继承旧配置项目的新任务",
	})
	if err != nil {
		t.Fatal(err)
	}
	if newTaskRes.Run.WorkflowTemplateID != domain.TemplateIDStandardDelivery || len(newTaskRes.Run.EffectiveFlow().Stages) != 4 {
		t.Fatalf("expected new task from legacy project default to fall back to 4-stage standard-delivery, got %+v", newTaskRes.Run)
	}

	// 2. Historical in-flight quick-fix Run created BEFORE R1 can finish gracefully using its frozen FlowSnapshot.
	histTask := domain.Task{
		ID:               uuid.NewString(),
		ProjectID:        proj.ID,
		Title:            "历史在途快速修复单",
		BusinessSymptom:  "上线前创建的旧 Run",
		AgreementVersion: 1,
		Status:           domain.TaskStatusDraft,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := store.CreateTask(ctx, histTask); err != nil {
		t.Fatal(err)
	}
	legacyTpl := domain.QuickFixTemplate()
	histFlow := domain.DeliveryFlowFromTemplate(legacyTpl)
	histRun := domain.Run{
		ID:                 uuid.NewString(),
		TaskID:             histTask.ID,
		ProjectID:          proj.ID,
		WorkflowTemplateID: domain.TemplateIDQuickFix,
		TemplateSnapshot:   legacyTpl,
		FlowSnapshot:       &histFlow,
		WorkspacePath:      repoDir,
		Status:             domain.RunStatusPending,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := store.CreateRun(ctx, histRun); err != nil {
		t.Fatal(err)
	}
	att, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: histRun.ID})
	if err != nil || att.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected in-flight pre-R1 quick-fix Run to finish gracefully under frozen FlowSnapshot: att=%+v err=%v", att, err)
	}

	// 3. Historical skipped clarify state remains readable in BuildRunProgress while CanSkip stays false.
	skippedAct := domain.NodeActivation{
		ID:          uuid.NewString(),
		RunID:       newTaskRes.Run.ID,
		NodeKey:     "clarify",
		StageKey:    domain.StageClarify,
		Round:       1,
		Status:      domain.NodeStatusSkipped,
		TriggeredBy: "skip",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := store.CreateNodeActivation(ctx, skippedAct); err != nil {
		t.Fatal(err)
	}
	prog := engine.BuildRunProgress(ctx, newTaskRes.Task, newTaskRes.Run, []domain.NodeActivation{skippedAct}, nil, nil, nil)
	if prog.Stages[0].Status != domain.NodeStatusSkipped || prog.Stages[0].CanSkip || prog.Stages[1].CanSkip {
		t.Fatalf("expected historical skipped stage readable and CanSkip=false, got %+v", prog.Stages)
	}
}

type failDistillStore struct {
	repo.Store
	fail   bool
	writes int
}

var errSecondDistillInsert = errors.New("second candidate insert failed")

func (s *failDistillStore) WithTransaction(ctx context.Context, fn func(repo.Store) error) error {
	return s.Store.WithTransaction(ctx, func(tx repo.Store) error {
		return fn(&failDistillStore{Store: tx, fail: s.fail})
	})
}
func (s *failDistillStore) CreateKnowledgeItem(ctx context.Context, item domain.KnowledgeItem) error {
	s.writes++
	if s.fail && s.writes == 2 {
		return errSecondDistillInsert
	}
	return s.Store.CreateKnowledgeItem(ctx, item)
}

func TestDistillBatchRollbackAndAdmission(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	now := time.Now().UTC()
	project := domain.Project{ID: "distill", Name: "distill", RepoPath: t.TempDir(), DefaultModelAlias: "implementer", CreatedAt: now, UpdatedAt: now}
	if err := store.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	task := domain.Task{ID: "distill", ProjectID: project.ID, Status: domain.TaskStatusDraft, CreatedAt: now, UpdatedAt: now}
	if err := store.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := domain.Run{ID: "distill", TaskID: task.ID, ProjectID: project.ID, Status: domain.RunStatusCompleted, CreatedAt: now, UpdatedAt: now,
		TemplateSnapshot: domain.WorkflowTemplate{Nodes: []domain.WorkflowNodeSpec{{Key: "distill", Kind: "distill", ModelAlias: "implementer", GateTool: "submit_distill_result"}}}}
	if err := store.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	candidate := map[string]any{"kind": "pitfall", "title": "valid", "content": "content", "evidence_anchor": "anchor"}
	invalid := map[string]any{"kind": "invalid", "title": "invalid", "content": "content", "evidence_anchor": "anchor"}
	candidates := []map[string]any{candidate, invalid}
	executor := &runtime.MockExecutor{Handler: func(context.Context, runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		payload, _ := json.Marshal(map[string]any{"verdict": "pass", "candidates": candidates})
		return runtime.ExecuteResult{GateSubmission: &runtime.GateSubmission{Verdict: "pass", Payload: payload}}, nil
	}}
	wrapped := &failDistillStore{Store: store}
	engine := workflow.NewEngine(wrapped, executor, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	execute := func() error {
		_, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{RunID: run.ID, NodeKey: "distill"})
		return err
	}
	if err := execute(); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("unaccepted distill: %v", err)
	}
	task.Status = domain.TaskStatusAccepted
	if err := store.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	assertEmpty := func() {
		t.Helper()
		items, err := store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{ProjectID: project.ID})
		if err != nil || len(items) != 0 {
			t.Fatalf("partial candidates: %+v (%v)", items, err)
		}
	}
	if err := execute(); err == nil {
		t.Fatal("invalid candidate accepted")
	}
	assertEmpty()
	// Distinct titles reach both inserts even with candidate deduplication.
	candidates = []map[string]any{
		candidate,
		{"kind": "pitfall", "title": "second", "content": "content", "evidence_anchor": "anchor"},
	}
	wrapped.fail = true
	if err := execute(); !errors.Is(err, errSecondDistillInsert) {
		t.Fatalf("expected second candidate insert failure, got %v", err)
	}
	assertEmpty()
	wrapped.fail = false
	if err := execute(); err != nil {
		t.Fatal(err)
	}
	if err := execute(); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("successful distill repeated: %v", err)
	}
	if _, err := engine.RetryNode(ctx, workflow.RetryNodeInput{RunID: run.ID, NodeKey: "distill"}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("successful distill retried: %v", err)
	}
	items, _ := store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{ProjectID: project.ID})
	if len(items) != 2 {
		t.Fatalf("retry wrote duplicate candidates: %d", len(items))
	}

	// Subsequent runs reuse prior candidates and active knowledge. Only fresh IDs belong in their receipts.
	newCandidate := map[string]any{"kind": "pitfall", "title": "unique this run", "content": "content", "evidence_anchor": "anchor"}
	if _, err := knowledge.NewService(store).CreateItem(ctx, domain.KnowledgeItem{ProjectID: project.ID, Kind: "pitfall", Title: "adopted", Content: "existing", EvidenceAnchor: "original"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id    string
		items []map[string]any
		want  int
	}{
		{"duplicate", []map[string]any{newCandidate, newCandidate}, 1},
		{"existing", []map[string]any{candidate, {"kind": "pitfall", "title": "adopted", "content": "content", "evidence_anchor": "anchor"}}, 0},
	} {
		next := run
		next.ID = tc.id
		if err := store.CreateRun(ctx, next); err != nil {
			t.Fatal(err)
		}
		candidates = tc.items
		att, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{RunID: next.ID, NodeKey: "distill"})
		if err != nil {
			t.Fatal(err)
		}
		var receipt struct {
			CandidateCount int
			CandidateIDs   []string
		}
		if err := json.Unmarshal([]byte(att.ArtifactsJSON), &receipt); err != nil {
			t.Fatal(err)
		}
		if receipt.CandidateCount != tc.want || len(receipt.CandidateIDs) != tc.want {
			t.Fatalf("%s: %s", tc.id, att.ArtifactsJSON)
		}
		for _, id := range receipt.CandidateIDs {
			item, err := store.GetKnowledgeItem(ctx, id)
			if err != nil || item.SourceRunID != next.ID || item.Status != domain.KnowledgeStatusCandidate {
				t.Fatalf("candidate %+v, %v", item, err)
			}
		}
	}

	if err := store.CreateNodeActivation(ctx, domain.NodeActivation{ID: "running", RunID: run.ID, NodeKey: "distill", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateNodeAttempt(ctx, domain.NodeAttempt{ID: "running", ActivationID: "running", RunID: run.ID, TaskID: task.ID, NodeKey: "distill", Status: domain.NodeStatusRunning, StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := execute(); !errors.Is(err, workflow.ErrRunBusy) {
		t.Fatalf("running distill repeated: %v", err)
	}
}
