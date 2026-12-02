package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func TestTwoLayerFlowAndStageSOPArchitecture(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	// 1. Validate that human acceptance stage strictly refuses StageSOP configuration.
	badSOP := domain.StageSOP{
		StageKey: domain.StageAccept,
		Name:     "illegal accept sop",
		Steps: []domain.StepSpec{
			{Key: "auto", Name: "auto", Kind: domain.StepKindCheck, Commands: []string{"echo hi"}},
		},
	}
	if err := domain.ValidateAndNormalizeStageSOP(&badSOP); err == nil {
		t.Fatalf("expected StageAccept SOP validation to fail")
	}

	now := time.Now().UTC()
	repoA := initTempGitRepo(t)
	repoB := initTempGitRepo(t)

	// Project A uses built-in 4-stage flow with default implement SOP (1 step: implement).
	projA := domain.Project{
		ID:                "proj-a",
		Name:              "ProjectA",
		RepoPath:          repoA,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	// Project B uses the EXACT same 4-stage flow, but configures a multi-step L2 implement SOP:
	// implement -> tsc-check -> go-test -> codex-review.
	projB := domain.Project{
		ID:                "proj-b",
		Name:              "ProjectB",
		RepoPath:          repoB,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, projA); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateProject(ctx, projB); err != nil {
		t.Fatal(err)
	}

	sopB := domain.StageSOP{
		ID:        domain.ProjectStageSOPID(projB.ID, domain.StageImplement),
		ProjectID: projB.ID,
		StageKey:  domain.StageImplement,
		Name:      "ProjectB 严选实现 SOP",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码实现", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "tsc-check", Name: "TS 类型检查", Kind: domain.StepKindCheck, Commands: []string{"echo tsc-ok"}},
			{Key: "go-test", Name: "单元测试", Kind: domain.StepKindCheck, Commands: []string{"test -f go_test.ok"}},
			{Key: "codex-review", Name: "异构代码审查", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := domain.ValidateAndNormalizeStageSOP(&sopB); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertStageSOP(ctx, sopB); err != nil {
		t.Fatal(err)
	}

	var implCountA, implCountB, reviewCountB atomic.Int32
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			switch req.GateTool {
			case "submit_clarify_result":
				payload, _ := json.Marshal(map[string]any{"verdict": "pass", "draft_markdown": "### 需求\n对齐需求"})
				return runtime.ExecuteResult{SessionID: "sess-clarify", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_plan_result":
				payload, _ := json.Marshal(map[string]any{"verdict": "pass", "plan_markdown": "### 方案\n按分层 SOP 实现"})
				return runtime.ExecuteResult{SessionID: "sess-plan", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_implement_result":
				if strings.Contains(req.Prompt, "ProjectA") || strings.Contains(req.Prompt, "项目 A") {
					implCountA.Add(1)
					_ = os.WriteFile(filepath.Join(req.WorkspacePath, "a.txt"), []byte("done-a\n"), 0o644)
				} else {
					n := implCountB.Add(1)
					_ = os.WriteFile(filepath.Join(req.WorkspacePath, "b.txt"), []byte(time.Now().String()+"\n"), 0o644)
					if n == 2 {
						_ = os.WriteFile(filepath.Join(req.WorkspacePath, "extra.ok"), []byte("ok\n"), 0o644)
					}
				}
				payload, _ := json.Marshal(map[string]any{
					"verdict":       "pass",
					"summary":       "已完成实现",
					"changed_files": []string{"b.txt"},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-impl",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil

			case "submit_review_result":
				reviewCountB.Add(1)
				if !strings.Contains(req.Prompt, "确定性机器自检") || !strings.Contains(req.Prompt, "TS 类型检查") || !strings.Contains(req.Prompt, "单元测试") {
					t.Errorf("expected aggregated multi-check report inside codex-review prompt, got: %s", req.Prompt)
				}
				payload, _ := json.Marshal(map[string]any{
					"verdict":        "pass",
					"review_summary": "双检查与代码变更核验通过",
					"ac_coverage":    []map[string]any{},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-rev",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	// Scenario 1: Project A runs clarify -> confirm -> plan -> confirm -> implement immediately publishes receipt (1 step only).
	createdA, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       projA.ID,
		Title:           "项目 A 单步实现",
		BusinessSymptom: "项目 A 无需额外检查",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: createdA.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: createdA.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	confA, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: createdA.Run.ID, NodeKey: "plan"})
	if err != nil || confA.Attempt == nil || confA.Attempt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("project A implement failed: res=%+v err=%v", confA, err)
	}
	receiptsA, _ := store.ListDeliveryReceiptsByTask(ctx, createdA.Task.ID)
	if len(receiptsA) != 1 || implCountA.Load() != 1 {
		t.Fatalf("expected 1 receipt for project A, receipts=%d impl=%d", len(receiptsA), implCountA.Load())
	}

	// Scenario 2: Project B runs same 4-stage flow -> clarify -> confirm -> plan -> confirm -> implement -> tsc-check (pass) -> go-test (FAIL).
	createdB, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       projB.ID,
		Title:           "项目 B 多步实现与门禁",
		BusinessSymptom: "验证分层 SOP 顺序与局部重查",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: createdB.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: createdB.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	confB, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: createdB.Run.ID, NodeKey: "plan"})
	if err != nil {
		t.Fatalf("expected blocked stage to return gracefully, got err=%v", err)
	}
	if confB.Attempt == nil || confB.Attempt.EffectiveStepKey() != "go-test" || confB.Attempt.Status != domain.NodeStatusFailed {
		t.Fatalf("expected stop on failed go-test step, got %+v", confB.Attempt)
	}
	if reviewCountB.Load() != 0 {
		t.Fatalf("codex-review must NOT run when go-test failed")
	}
	receiptsB0, _ := store.ListDeliveryReceiptsByTask(ctx, createdB.Task.ID)
	if len(receiptsB0) != 0 {
		t.Fatalf("expected zero receipts when blocked on go-test, got %d", len(receiptsB0))
	}

	// Check L1 + L2 progress while blocked on go-test.
	runB, _ := store.GetRun(ctx, createdB.Run.ID)
	taskB, _ := store.GetTask(ctx, createdB.Task.ID)
	actsB, _ := store.ListNodeActivations(ctx, runB.ID)
	attsB, _ := store.ListNodeAttempts(ctx, runB.ID)
	progBlocked := engine.BuildRunProgress(ctx, taskB, runB, actsB, attsB, nil, nil)
	if progBlocked.ActiveStageKey != domain.StageImplement || progBlocked.ActiveStepKey != "go-test" {
		t.Fatalf("expected active stage=implement step=go-test, got stage=%s step=%s", progBlocked.ActiveStageKey, progBlocked.ActiveStepKey)
	}
	implProgIdx := 2
	if progBlocked.Stages[implProgIdx].Key != domain.StageImplement || progBlocked.Stages[implProgIdx].Status != domain.NodeStatusBlocked || progBlocked.Stages[implProgIdx].Round != 1 {
		t.Fatalf("expected implement stage blocked round 1, got %+v", progBlocked.Stages[implProgIdx])
	}

	// Scenario 3: Fix go-test condition in worktree and RetryStageStep(go-test, cascade=true)
	// MUST NOT re-run implement or tsc-check, MUST stay in StageActivation Round 1, MUST run go-test -> codex-review -> single Receipt!
	if err := os.WriteFile(filepath.Join(runB.WorkspacePath, "go_test.ok"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	revAtt, err := engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:    runB.ID,
		StageKey: domain.StageImplement,
		StepKey:  "go-test",
		Cascade:  true,
	})
	if err != nil || revAtt.EffectiveStepKey() != "codex-review" || revAtt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected cascade retry from go-test to finish codex-review: att=%+v err=%v", revAtt, err)
	}
	if implCountB.Load() != 1 {
		t.Fatalf("implement agent MUST NOT re-run on go-test retry (count=%d)", implCountB.Load())
	}
	if reviewCountB.Load() != 1 {
		t.Fatalf("expected codex-review to run once, got %d", reviewCountB.Load())
	}
	actsAfterRetry, _ := store.ListNodeActivations(ctx, runB.ID)
	implActs := 0
	for _, a := range actsAfterRetry {
		if a.EffectiveStageKey() == domain.StageImplement {
			implActs++
			if a.Round != 1 {
				t.Fatalf("expected retry step to remain inside implement activation round 1, got %+v", a)
			}
		}
	}
	if implActs != 1 {
		t.Fatalf("expected 1 implement activation, got %+v", actsAfterRetry)
	}
	receiptsB1, _ := store.ListDeliveryReceiptsByTask(ctx, createdB.Task.ID)
	if len(receiptsB1) != 1 || receiptsB1[0].Stale || !receiptsB1[0].CheckerPassed {
		t.Fatalf("expected 1 fresh passed receipt, got %+v", receiptsB1)
	}
	var checkerRep domain.CheckerReport
	if err := json.Unmarshal([]byte(receiptsB1[0].CheckerResultsJSON), &checkerRep); err != nil || len(checkerRep.CommandResults) != 2 {
		t.Fatalf("expected receipt CheckerResultsJSON to aggregate 2 check steps, got %+v err=%v", checkerRep.CommandResults, err)
	}

	// Scenario 4: Single-step retry with cascade=false on "implement" marks downstream steps stale
	// and does NOT run them or publish a premature receipt!
	singleAtt, err := engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:    runB.ID,
		StageKey: domain.StageImplement,
		StepKey:  "implement",
		Cascade:  false,
	})
	if err != nil || singleAtt.Status != domain.NodeStatusSucceeded || implCountB.Load() != 2 {
		t.Fatalf("expected non-cascading implement step retry to succeed once: att=%+v count=%d err=%v", singleAtt, implCountB.Load(), err)
	}
	receiptsAfterSingle, _ := store.ListDeliveryReceiptsByTask(ctx, createdB.Task.ID)
	for _, rc := range receiptsAfterSingle {
		if !rc.Stale {
			t.Fatalf("expected prior receipt to become stale and NO premature receipt created on single-step implement retry")
		}
	}
	runBAfterSingle, _ := store.GetRun(ctx, runB.ID)
	attsAfterSingle, _ := store.ListNodeAttempts(ctx, runB.ID)
	actsAfterSingle, _ := store.ListNodeActivations(ctx, runB.ID)
	progAfterSingle := engine.BuildRunProgress(ctx, taskB, runBAfterSingle, actsAfterSingle, attsAfterSingle, nil, receiptsAfterSingle)
	if !progAfterSingle.Stages[implProgIdx].Steps[1].Stale || !progAfterSingle.Stages[implProgIdx].Steps[3].Stale {
		t.Fatalf("expected downstream steps marked stale in BuildRunProgress after non-cascading implement retry: %+v", progAfterSingle.Stages[implProgIdx].Steps)
	}

	// Complete verification steps so we have a fresh receipt for acceptance reject test.
	_, err = engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:    runB.ID,
		StageKey: domain.StageImplement,
		StepKey:  "tsc-check",
		Cascade:  true,
	})
	if err != nil {
		t.Fatalf("complete cascade verification failed: %v", err)
	}
	receiptsFresh, _ := store.ListDeliveryReceiptsByTask(ctx, createdB.Task.ID)
	if len(receiptsFresh) == 0 || receiptsFresh[0].Stale {
		t.Fatalf("expected fresh receipt before acceptance reject, got %+v", receiptsFresh)
	}

	// Scenario 5: Acceptance reject opens Round 2 StageActivation, marks Round 1 receipt stale,
	// AND picks up newly updated Project B StageSOP in Round 2 while keeping Round 1 SOPSnapshot untouched!
	_, err = engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            createdB.Task.ID,
		DeliveryReceiptID: receiptsFresh[0].ID,
		Outcome:           domain.AcceptanceOutcomeRejected,
		Reason:            "补充 Round 2 校验",
		TargetReworkNode:  "implement",
	})
	if err != nil {
		t.Fatalf("acceptance reject failed: %v", err)
	}
	updatedSOPB := domain.StageSOP{
		ID:        domain.ProjectStageSOPID(projB.ID, domain.StageImplement),
		ProjectID: projB.ID,
		StageKey:  domain.StageImplement,
		Name:      "ProjectB Round2 新版 SOP",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码实现", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "extra-lint", Name: "新增Lint检查", Kind: domain.StepKindCheck, Commands: []string{"test -f extra.ok"}},
		},
		CreatedAt: now,
		UpdatedAt: time.Now().UTC(),
	}
	if err := store.UpsertStageSOP(ctx, updatedSOPB); err != nil {
		t.Fatal(err)
	}

	// Round 2 implement
	_ = os.WriteFile(filepath.Join(runB.WorkspacePath, "extra.ok"), []byte("ok\n"), 0o644)
	r2Att, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: runB.ID})
	if err != nil || r2Att.EffectiveStepKey() != "extra-lint" || r2Att.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected Round 2 to run newly updated SOP step extra-lint: att=%+v err=%v", r2Att, err)
	}
	actsFinal, _ := store.ListNodeActivations(ctx, runB.ID)
	var implActsFinal []domain.NodeActivation
	for _, a := range actsFinal {
		if a.EffectiveStageKey() == domain.StageImplement {
			implActsFinal = append(implActsFinal, a)
		}
	}
	if len(implActsFinal) != 2 || implActsFinal[0].Round != 1 || implActsFinal[1].Round != 2 {
		t.Fatalf("expected Round 1 and Round 2 implement activations, got %+v", implActsFinal)
	}
	if len(implActsFinal[0].SOPSnapshot.Steps) != 4 || len(implActsFinal[1].SOPSnapshot.Steps) != 2 || implActsFinal[1].SOPSnapshot.Steps[1].Key != "extra-lint" {
		t.Fatalf("expected Round 1 SOPSnapshot preserved (4 steps) and Round 2 frozen with new SOP (2 steps): r1=%+v r2=%+v", implActsFinal[0].SOPSnapshot, implActsFinal[1].SOPSnapshot)
	}
}

func TestPlanStageWithHeterogeneousReviewAndNoPrematureReceipt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	repoDir := initTempGitRepo(t)
	proj := domain.Project{
		ID:                "proj-plan-rev",
		Name:              "PlanReviewProj",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "strong",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	// Configure multi-step L2 StageSOP on `plan`: [plan -> plan-review].
	planSOP := domain.StageSOP{
		ID:        domain.ProjectStageSOPID(proj.ID, domain.StagePlan),
		ProjectID: proj.ID,
		StageKey:  domain.StagePlan,
		Name:      "双模型方案评审 SOP",
		Steps: []domain.StepSpec{
			{Key: "plan", Name: "编写技术方案", Kind: domain.StepKindAgent, ModelAlias: "strong", GateTool: "submit_plan_result"},
			{Key: "plan-review", Name: "方案架构评审", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := domain.ValidateAndNormalizeStageSOP(&planSOP); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertStageSOP(ctx, planSOP); err != nil {
		t.Fatal(err)
	}

	var planReviewCount atomic.Int32
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			switch req.GateTool {
			case "submit_clarify_result":
				payload, _ := json.Marshal(map[string]any{
					"verdict":        "pass",
					"draft_markdown": "### 需求\n完成需求澄清",
				})
				return runtime.ExecuteResult{
					SessionID: "sess-clarify",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			case "submit_plan_result":
				payload, _ := json.Marshal(map[string]any{
					"verdict":         "need_human",
					"assistant_reply": "方案草案已生成",
					"plan_markdown":   "### 方案概述\n支持分层 SOP 执行引擎",
				})
				return runtime.ExecuteResult{
					SessionID: "sess-plan",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "need_human", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			case "submit_review_result":
				n := planReviewCount.Add(1)
				if n == 1 {
					payload, _ := json.Marshal(map[string]any{
						"verdict":         "rework",
						"review_summary":  "方案缺少回滚策略说明",
						"blocking_issues": []string{"补充回滚方案"},
						"ac_coverage":     []map[string]any{},
					})
					return runtime.ExecuteResult{
						SessionID: "sess-prev",
						GateSubmission: &runtime.GateSubmission{
							ToolName: req.GateTool, Verdict: "rework", Payload: payload, SubmittedAt: time.Now().UTC(),
						},
					}, nil
				}
				payload, _ := json.Marshal(map[string]any{
					"verdict":        "pass",
					"review_summary": "方案评审通过",
					"ac_coverage":    []map[string]any{},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-prev",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			case "submit_implement_result":
				_ = os.WriteFile(filepath.Join(req.WorkspacePath, "impl.txt"), []byte("ok\n"), 0o644)
				payload, _ := json.Marshal(map[string]any{
					"verdict":       "pass",
					"summary":       "编码完成",
					"changed_files": []string{"impl.txt"},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-impl",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "验证方案阶段评审不会误发交付回执",
		BusinessSymptom: "plan stage review must pause in waiting_human without delivery receipt",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 0. Run clarify -> confirm clarify -> enter plan.
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify"}); err != nil {
		t.Fatal(err)
	}

	// 1. First run blocks on plan-review verdict="rework".
	att1, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID})
	if err != nil || att1.EffectiveStepKey() != "plan-review" || att1.Status != domain.NodeStatusFailed {
		t.Fatalf("expected block on plan-review rework: att=%+v err=%v", att1, err)
	}
	gates0, _ := store.ListHumanGatesByRun(ctx, created.Run.ID)
	for _, g := range gates0 {
		if g.NodeKey == "plan" || g.Status == domain.HumanGatePending {
			t.Fatalf("expected no plan or pending HumanGate while plan-review rejected, got %+v", gates0)
		}
	}
	// R1 Guard: ConfirmStage("plan") MUST reject while configured plan-review step failed!
	if _, blockConfirmErr := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan"}); !errors.Is(blockConfirmErr, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ConfirmStage(plan) to reject failed plan-review with ErrInvalidAdvance, got %v", blockConfirmErr)
	}

	// 2. Cascade retry from "plan" -> plan-review passes -> pauses in waiting_human with HumanGate and ZERO premature receipts!
	att2, err := engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:          created.Run.ID,
		StageKey:       domain.StagePlan,
		StepKey:        "plan",
		Cascade:        true,
		PromptOverride: "已补充回滚策略",
	})
	if err != nil || att2.EffectiveStepKey() != "plan-review" || att2.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected plan cascade retry to pass plan-review: att=%+v err=%v", att2, err)
	}
	receiptsAfterPlan, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receiptsAfterPlan) != 0 {
		t.Fatalf("BUG REGRESSION: plan-review pass must NEVER publish premature DeliveryReceipt! got %+v", receiptsAfterPlan)
	}
	gates1, _ := store.ListHumanGatesByRun(ctx, created.Run.ID)
	var pendingPlanGates []domain.HumanGate
	for _, g := range gates1 {
		if g.Status == domain.HumanGatePending || g.NodeKey == "plan" {
			pendingPlanGates = append(pendingPlanGates, g)
		}
	}
	if len(pendingPlanGates) != 1 || pendingPlanGates[0].Status != domain.HumanGatePending || pendingPlanGates[0].NodeKey != "plan" {
		t.Fatalf("expected 1 pending HumanGate on plan stage, got %+v (all=%+v)", pendingPlanGates, gates1)
	}

	// 3. Confirming plan approves draft and proceeds cleanly to implement -> publishes 1 DeliveryReceipt!
	confirmRes, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:   created.Run.ID,
		NodeKey: "plan",
	})
	if err != nil || confirmRes.Attempt == nil || confirmRes.Attempt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("confirm plan into implement failed: res=%+v err=%v", confirmRes, err)
	}
	receiptsFinal, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receiptsFinal) != 1 {
		t.Fatalf("expected 1 DeliveryReceipt after implement completes, got %d", len(receiptsFinal))
	}
}

func TestReplyStageClearsResumeSessionWhenAliasModelChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "proj-reply-model-switch",
		Name:              "ReplyModelSwitchProj",
		RepoPath:          initTempGitRepo(t),
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	var calls []runtime.ExecuteRequest
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			calls = append(calls, req)
			payload, _ := json.Marshal(map[string]any{
				"verdict":         "need_human",
				"assistant_reply": "已收到，草案更新如下",
				"draft_markdown":  "### 核心目标\n测试模型切换后不复用旧会话",
			})
			return runtime.ExecuteResult{
				SessionID: "sess-" + req.Model.Model,
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool, Verdict: "need_human", Payload: payload, SubmittedAt: time.Now().UTC(),
				},
			}, nil
		},
	}

	aliases := runtime.DefaultAliasConfig()
	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), aliases, nil)

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "验证切换全局别名模型后不复用旧 CLI 会话",
		BusinessSymptom: "clarify reply after alias model edit must open fresh CLI session",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Turn 1: fast -> codebuddy / glm-5.3-flash
	att1, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID})
	if err != nil || att1.ResolvedModel != "glm-5.3-flash" {
		t.Fatalf("turn 1 unexpected: att=%+v err=%v", att1, err)
	}

	// Turn 2: same model -> MUST resume prior SessionID
	if _, err := engine.ReplyStage(ctx, workflow.ReplyStageInput{
		RunID:   created.Run.ID,
		NodeKey: "clarify",
		Message: "补充第一条细节",
	}); err != nil {
		t.Fatalf("turn 2 reply failed: %v", err)
	}
	if calls[1].ResumeSession != "sess-glm-5.3-flash" {
		t.Fatalf("expected same-model reply to resume sess-glm-5.3-flash, got %q", calls[1].ResumeSession)
	}

	// Update global alias `fast` from glm-5.3-flash -> hy4flash-free
	updated := aliases.Clone()
	updated.Aliases["fast"] = domain.ModelSpec{
		Provider:       "codebuddy",
		Model:          "hy4flash-free",
		PermissionMode: "acceptEdits",
	}
	engine.UpdateAliases(updated)

	// Turn 3: fast now resolves to hy4flash-free -> MUST NOT pass old glm-5.3-flash SessionID!
	att3, err := engine.ReplyStage(ctx, workflow.ReplyStageInput{
		RunID:   created.Run.ID,
		NodeKey: "clarify",
		Message: "切换模型后补充第二条细节",
	})
	if err != nil {
		t.Fatalf("turn 3 reply failed: %v", err)
	}
	if att3.ResolvedModel != "hy4flash-free" || calls[2].Model.Model != "hy4flash-free" {
		t.Fatalf("expected resolved model hy4flash-free, got attempt=%q req=%q", att3.ResolvedModel, calls[2].Model.Model)
	}
	if calls[2].ResumeSession != "" {
		t.Fatalf("expected model change to clear ResumeSession, got %q", calls[2].ResumeSession)
	}
	if !strings.Contains(calls[2].Prompt, "补充第一条细节") {
		t.Fatalf("expected fresh session prompt to carry conversation context, got: %s", calls[2].Prompt)
	}
}
