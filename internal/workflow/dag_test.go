package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func seedProjectSubSOPs(t *testing.T, ctx context.Context, store *postgres.Store, repoPath string) domain.Project {
	t.Helper()
	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "proj-dag-" + t.Name(),
		Name:              "DAGProj",
		RepoPath:          repoPath,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	// Clean project ID for valid slugs/file paths
	proj.ID = strings.ReplaceAll(proj.ID, "/", "_")
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	sops := []domain.StageSOP{
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "backend",
			Name: "后端实现模板", WhenToUse: "Go API/Store",
			Steps: []domain.StepSpec{
				{Key: "implement", Name: "后端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
				{Key: "review", Name: "后端自审", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
			},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "frontend",
			Name: "前端实现模板", WhenToUse: "React UI",
			Steps: []domain.StepSpec{
				{Key: "implement", Name: "前端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: domain.SOPKeyFinalGate,
			Name: "最终集成门禁",
			Steps: []domain.StepSpec{
				{Key: "final-check", Name: "最终脚本检查", Kind: domain.StepKindCheck, Commands: []string{"true"}},
			},
			CreatedAt: now, UpdatedAt: now,
		},
	}
	for _, s := range sops {
		if err := store.UpsertStageSOP(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	return proj
}

func driveClarifyAndPlan(t *testing.T, ctx context.Context, engine *workflow.Engine, runID string, planOverride *domain.ExecutionPlan) workflow.ConfirmStageResult {
	t.Helper()
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: runID}); err != nil {
		t.Fatalf("advance clarify: %v", err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:       runID,
		NodeKey:     "clarify",
		AddACs:      []domain.AcceptanceCriterion{{ID: "AC-1", Text: "功能完整可用", Confirmed: true}},
		AutoAdvance: true,
	}); err != nil {
		t.Fatalf("confirm clarify -> plan: %v", err)
	}
	res, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:         runID,
		NodeKey:       "plan",
		ExecutionPlan: planOverride,
	})
	if err != nil {
		t.Fatalf("confirm plan: %v", err)
	}
	return res
}

func TestDAGOrchestrationNeedsWhenCheckpointFinalGateRetryAndRework(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	repoDir := initTempGitRepo(t)
	proj := seedProjectSubSOPs(t, ctx, store, repoDir)

	var implCalls []string
	var sawUpstreamInPrompt bool
	var reviewCalls int

	mockExec := &runtime.MockExecutor{
		Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				// Distinguish package from prompt
				switch {
				case strings.Contains(req.Prompt, "（`api`）"):
					implCalls = append(implCalls, "api")
					payload, _ := json.Marshal(map[string]any{
						"verdict":       "pass",
						"summary":       "API 完成",
						"changed_files": []string{"api.go"},
						"needDocs":      true,
					})
					return runtime.ExecuteResult{
						SessionID:      "s-api",
						GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
					}, nil
				case strings.Contains(req.Prompt, "（`ui`）"):
					implCalls = append(implCalls, "ui")
					if strings.Contains(req.Prompt, "API 完成") {
						sawUpstreamInPrompt = true
					}
					payload, _ := json.Marshal(map[string]any{
						"verdict":       "pass",
						"summary":       "UI 完成",
						"changed_files": []string{"ui.tsx"},
					})
					return runtime.ExecuteResult{
						SessionID:      "s-ui",
						GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
					}, nil
				case strings.Contains(req.Prompt, "（`docs`）"):
					implCalls = append(implCalls, "docs")
					payload, _ := json.Marshal(map[string]any{
						"verdict":       "pass",
						"summary":       "文档更新完成",
						"changed_files": []string{"README.md"},
					})
					return runtime.ExecuteResult{
						SessionID:      "s-docs",
						GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
					}, nil
				}
			}
			if req.GateTool == "submit_review_result" {
				reviewCalls++
				payload, _ := json.Marshal(map[string]any{
					"verdict":        "pass",
					"review_summary": "后端代码审查通过",
					"ac_coverage": []domain.ACVerificationItem{
						{ACID: "AC-1", Text: "功能完整可用", Status: domain.ACStatusVerified, Evidence: "单元测试通过"},
					},
				})
				return runtime.ExecuteResult{
					SessionID:      "s-rev",
					GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
				}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "多模板 DAG 与阶段卡点测试",
		BusinessSymptom: "backend -> checkpoint -> ui & conditional skip/run + final_gate",
	})
	if err != nil {
		t.Fatal(err)
	}

	plan := &domain.ExecutionPlan{
		Version: 1,
		Summary: "后端接口完成后人工确认，再执行前端与文档，跳过 optional_skip",
		Nodes: []domain.PlanNodeSpec{
			{ID: "api", Title: "后端接口", SOPKey: "backend", Objective: "实现 API"},
			{ID: "gate", Title: "接口契约确认", Kind: domain.PlanNodeKindCheckpoint, Needs: []string{"api"}, Checkpoint: &domain.PlanCheckpointSpec{Prompt: "请确认接口定义", Options: []string{"继续", "调整"}}},
			{ID: "ui", Title: "前端联动", SOPKey: "frontend", Needs: []string{"gate"}, Objective: "对接 API"},
			{ID: "docs", Title: "接口文档", SOPKey: "frontend", Needs: []string{"api"}, When: `nodes.api.output.needDocs == true`, Objective: "更新文档"},
			{ID: "skipme", Title: "可选清理", SOPKey: "frontend", Needs: []string{"api"}, When: `nodes.api.output.needDocs == false`, Objective: "条件为假应跳过"},
		},
	}

	// Step 1: confirm clarify + plan -> executes api (+review), docs (when=true), skips skipme, PAUSES on checkpoint `gate`!
	_ = driveClarifyAndPlan(t, ctx, engine, created.Run.ID, plan)

	acts, _ := store.ListNodeActivations(ctx, created.Run.ID)
	var implAct domain.NodeActivation
	for _, a := range acts {
		if a.StageKey == domain.StageImplement {
			implAct = a
		}
	}
	if implAct.Status != domain.NodeStatusWaitingHuman {
		t.Fatalf("expected implement activation paused in waiting_human at checkpoint, got %s", implAct.Status)
	}
	// ZERO receipts should exist before checkpoint completes & _final_gate passes!
	receiptsMid, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receiptsMid) != 0 {
		t.Fatalf("expected 0 receipts while paused at checkpoint, got %d", len(receiptsMid))
	}
	gatePN, _ := store.GetStagePlanNodeByKey(ctx, implAct.ID, "gate")
	skipPN, _ := store.GetStagePlanNodeByKey(ctx, implAct.ID, "skipme")
	if gatePN.Status != domain.PlanNodeStatusWaitingHuman || skipPN.Status != domain.PlanNodeStatusSkipped {
		t.Fatalf("expected gate waiting_human and skipme skipped, got gate=%s skipme=%s", gatePN.Status, skipPN.Status)
	}

	// Step 2: SignalPlanNode(approve) -> resumes ui (seeing api upstream output!) -> runs _final_gate -> publishes ONE unified DeliveryReceipt!
	_, err = engine.SignalPlanNode(ctx, workflow.SignalPlanNodeInput{
		RunID:    created.Run.ID,
		NodeKey:  "gate",
		Decision: "approve",
		Comment:  "契约确认无误",
	})
	if err != nil {
		t.Fatalf("signal approve failed: %v", err)
	}
	if !sawUpstreamInPrompt {
		t.Fatalf("expected ui prompt to receive direct upstream output summary after checkpoint resume")
	}

	fgPN, err := store.GetStagePlanNodeByKey(ctx, implAct.ID, domain.SOPKeyFinalGate)
	if err != nil || fgPN.Status != domain.PlanNodeStatusSucceeded {
		t.Fatalf("expected _final_gate succeeded automatically, got %+v err=%v", fgPN, err)
	}
	receipts, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receipts) != 1 || receipts[0].Stale || len(receipts[0].ACCoverage) != 1 || receipts[0].ACCoverage[0].Status != domain.ACStatusVerified {
		t.Fatalf("expected 1 unified verified DeliveryReceipt, got %+v", receipts)
	}

	// Verify BuildRunProgress projects SOPName snapshots for each PlanNode.
	runSnap, _ := store.GetRun(ctx, created.Run.ID)
	taskSnap, _ := store.GetTask(ctx, created.Task.ID)
	actsSnap, _ := store.ListNodeActivations(ctx, created.Run.ID)
	attsSnap, _ := store.ListNodeAttempts(ctx, created.Run.ID)
	progSnap := engine.BuildRunProgress(ctx, taskSnap, runSnap, actsSnap, attsSnap, nil, receipts)
	sopNames := make(map[string]string)
	for _, st := range progSnap.Stages {
		if st.Key == domain.StageImplement {
			for _, pn := range st.PlanNodes {
				sopNames[pn.NodeKey] = pn.SOPName
			}
		}
	}
	if sopNames["api"] != "后端实现模板" || sopNames["ui"] != "前端实现模板" || sopNames[domain.SOPKeyFinalGate] != "最终集成门禁" {
		t.Fatalf("expected PlanNodeProgress.SOPName projected from snapshots, got %+v", sopNames)
	}

	// Step 3: Local RetryPlanNode("ui") -> MUST NOT re-run api or docs! Only re-runs ui + _final_gate!
	implCountBefore := len(implCalls)
	_, err = engine.RetryPlanNode(ctx, workflow.RetryPlanNodeInput{
		RunID:    created.Run.ID,
		StageKey: domain.StageImplement,
		NodeKey:  "ui",
	})
	if err != nil {
		t.Fatalf("retry plan node ui failed: %v", err)
	}
	if len(implCalls) != implCountBefore+1 || implCalls[len(implCalls)-1] != "ui" {
		t.Fatalf("expected ONLY ui to re-run on RetryPlanNode(ui), calls=%v", implCalls)
	}

	// Step 4: Acceptance reject with ReworkNodeKeys=["docs"] -> preserves api, gate, ui as succeeded; re-runs only docs & _final_gate!
	receipts2, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	var latestRc domain.DeliveryReceipt
	for _, r := range receipts2 {
		if !r.Stale {
			latestRc = r
			break
		}
	}
	_, err = engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: latestRc.ID,
		Outcome:           domain.AcceptanceOutcomeRejected,
		Reason:            "请补充文档样例",
		ReworkNodeKeys:    []string{"docs"},
		AutoStartRework:   false,
	})
	if err != nil {
		t.Fatalf("DecideAcceptance reject with ReworkNodeKeys failed: %v", err)
	}
	implBeforeRework := len(implCalls)
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatalf("advance targeted rework failed: %v", err)
	}
	if len(implCalls) != implBeforeRework+1 || implCalls[len(implCalls)-1] != "docs" {
		t.Fatalf("expected ONLY docs to re-run on targeted acceptance rework, calls=%v", implCalls)
	}
}

func TestDAGForEachStaticAfterAndExprPlusBoundedLoopAndExhausted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	repoDir := initTempGitRepo(t)
	proj := seedProjectSubSOPs(t, ctx, store, repoDir)
	// Remove _final_gate from this test so we isolate forEach/loop cleanly.
	_ = store.DeleteStageSOPByKey(ctx, proj.ID, domain.StageImplement, domain.SOPKeyFinalGate)

	var execOrder []string
	var auditAttempt int
	mockExec := &runtime.MockExecutor{
		Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				switch {
				case strings.Contains(req.Prompt, "索引 #0"):
					execOrder = append(execOrder, "fe[0]")
					payload, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": "schema done"})
					return runtime.ExecuteResult{SessionID: "fe0", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
				case strings.Contains(req.Prompt, "索引 #1"):
					execOrder = append(execOrder, "fe[1]")
					payload, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": "handler done"})
					return runtime.ExecuteResult{SessionID: "fe1", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
				case strings.Contains(req.Prompt, "（`fix`）"):
					execOrder = append(execOrder, "fix")
					payload, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": "fix applied"})
					return runtime.ExecuteResult{SessionID: "fix", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
				}
			}
			if req.GateTool == "submit_review_result" && strings.Contains(req.Prompt, "（`audit`）") {
				auditAttempt++
				verdict := "rework"
				if auditAttempt >= 2 {
					verdict = "pass"
				}
				payload, _ := json.Marshal(map[string]any{
					"verdict":        verdict,
					"review_summary": "audit pass",
				})
				return runtime.ExecuteResult{SessionID: "aud", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: verdict, Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	// 1. Test forEach with item id/after order + empty itemsExpr skip + bounded loop exiting on pass 2!
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "ForEach DAG 与 Bounded Loop 测试",
		BusinessSymptom: "forEach order + loop 2nd pass exit",
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := &domain.ExecutionPlan{
		Version: 1,
		Nodes: []domain.PlanNodeSpec{
			{
				ID: "mods", Title: "处理模块 {{item.id}}", SOPKey: "frontend", Objective: "处理 {{item.id}}",
				ForEach: &domain.PlanForEachSpec{
					Items: []any{
						map[string]any{"id": "handler", "after": []any{"schema"}},
						map[string]any{"id": "schema"},
					},
				},
			},
			{
				ID: "empty_fe", Title: "空列表跳过", ContinueOnFailure: true, SOPKey: "frontend", Needs: []string{"mods"}, Objective: "跳过",
				ForEach: &domain.PlanForEachSpec{
					ItemsExpr: `filter(nodes.mods.results, item.missingFlag == true)`,
				},
			},
			{ID: "fix", Title: "联合修复", SOPKey: "frontend", Needs: []string{"mods", "empty_fe"}, Objective: "修复问题"},
			{
				ID: "audit", Title: "复检闭环", SOPKey: "backend", Needs: []string{"fix"}, Objective: "审核修复",
				Loop: &domain.PlanLoopSpec{BackTo: "fix", Until: `nodes.audit.output.verdict == "pass"`, MaxIterations: 3},
			},
		},
	}
	_ = driveClarifyAndPlan(t, ctx, engine, created.Run.ID, plan)

	if len(execOrder) < 4 || execOrder[0] != "fe[1]" || execOrder[1] != "fe[0]" {
		t.Fatalf("expected schema (fe[1]) before handler (fe[0]) per after[], got execOrder=%v", execOrder)
	}
	acts, _ := store.ListNodeActivations(ctx, created.Run.ID)
	var implActID string
	for _, a := range acts {
		if a.StageKey == domain.StageImplement {
			implActID = a.ID
		}
	}
	emptyPN, _ := store.GetStagePlanNodeByKey(ctx, implActID, "empty_fe")
	if emptyPN.Status != domain.PlanNodeStatusSkipped {
		t.Fatalf("expected empty_fe skipped cleanly, got %s", emptyPN.Status)
	}
	fixPN, _ := store.GetStagePlanNodeByKey(ctx, implActID, "fix")
	auditPN, _ := store.GetStagePlanNodeByKey(ctx, implActID, "audit")
	if fixPN.PassCount != 2 || len(fixPN.PassHistory) != 1 || auditPN.PassCount != 2 || auditPN.Status != domain.PlanNodeStatusSucceeded {
		t.Fatalf("expected loop 2 passes with PassHistory archived, fix={pass:%d hist:%d} audit={pass:%d status:%s}",
			fixPN.PassCount, len(fixPN.PassHistory), auditPN.PassCount, auditPN.Status)
	}
	// Pass-1 attempts for `fix` MUST be marked stale!
	atts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
	staleFixCount := 0
	for _, a := range atts {
		if a.PlanNodeID == fixPN.ID && a.Stale {
			staleFixCount++
		}
	}
	if staleFixCount == 0 {
		t.Fatalf("expected pass-1 attempts of looped node marked stale")
	}

	// Materialized forEach child MUST reject step-level retry synchronously with zero writes.
	if _, feChildErr := engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:       created.Run.ID,
		StageKey:    domain.StageImplement,
		PlanNodeKey: "mods[0]",
		StepKey:     "implement",
		Cascade:     true,
	}); !errors.Is(feChildErr, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ErrInvalidAdvance for materialized forEach child mods[0], got %v", feChildErr)
	}

	// 2. Test loop_exhausted + checkpoint reject.
	exhaustExec := &runtime.MockExecutor{
		Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_review_result" {
				payload, _ := json.Marshal(map[string]any{"verdict": "rework", "review_summary": "still bad"})
				return runtime.ExecuteResult{SessionID: "r-bad", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "rework", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}
	eng2 := workflow.NewEngine(store, exhaustExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	eng2.WorktreeRoot = t.TempDir()
	created2, err := eng2.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "Loop Exhausted Test", BusinessSymptom: "loop_exhausted"})
	if err != nil {
		t.Fatal(err)
	}
	_ = driveClarifyAndPlan(t, ctx, eng2, created2.Run.ID, &domain.ExecutionPlan{
		Version: 1,
		Nodes: []domain.PlanNodeSpec{{
			ID: "badloop", Title: "循环超限测试", SOPKey: "backend", Objective: "不断重试",
			Loop: &domain.PlanLoopSpec{BackTo: "badloop", Until: `nodes.badloop.output.verdict == "pass"`, MaxIterations: 2},
		}},
	})
	pns2, _ := store.ListStagePlanNodesByRun(ctx, created2.Run.ID)
	if len(pns2) != 1 || pns2[0].Status != domain.PlanNodeStatusLoopExhausted {
		t.Fatalf("expected loop_exhausted after MaxIterations=2, got %+v", pns2)
	}

	// 3. Reject _final_gate containing agent step.
	errFG := store.UpsertStageSOP(ctx, domain.StageSOP{
		ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: domain.SOPKeyFinalGate, Name: "bad",
		Steps: []domain.StepSpec{{Key: "agent1", Name: "bad agent", Kind: domain.StepKindAgent}},
	})
	_ = errFG // UpsertStageSOP is low-level store; validation is domain.ValidateAndNormalizeStageSOP
	if valErr := domain.ValidateAndNormalizeStageSOP(&domain.StageSOP{
		ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: domain.SOPKeyFinalGate, Name: "bad",
		Steps: []domain.StepSpec{{Key: "agent1", Name: "bad agent", Kind: domain.StepKindAgent}},
	}); valErr == nil {
		t.Fatalf("expected _final_gate with StepKindAgent rejected by ValidateAndNormalizeStageSOP")
	}

	// Confirm checkpoint reject stops run cleanly without publishing receipt.
	created3, _ := eng2.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "Checkpoint Reject", BusinessSymptom: "reject checkpoint"})
	_ = driveClarifyAndPlan(t, ctx, eng2, created3.Run.ID, &domain.ExecutionPlan{
		Version: 1,
		Nodes: []domain.PlanNodeSpec{
			{ID: "cp", Kind: domain.PlanNodeKindCheckpoint, Title: "暂停点", Checkpoint: &domain.PlanCheckpointSpec{Prompt: "是否放行？"}},
		},
	})
	cpNode, sigErr := eng2.SignalPlanNode(ctx, workflow.SignalPlanNodeInput{
		RunID: created3.Run.ID, NodeKey: "cp", Decision: "reject", Comment: "需修改接口",
	})
	if sigErr != nil || cpNode.Status != domain.PlanNodeStatusFailed {
		t.Fatalf("expected checkpoint reject -> failed, got pn=%+v err=%v", cpNode, sigErr)
	}
	rc3, _ := store.ListDeliveryReceiptsByTask(ctx, created3.Task.ID)
	if len(rc3) != 0 {
		t.Fatalf("expected 0 delivery receipts after checkpoint reject, got %d", len(rc3))
	}
	_ = os.RemoveAll(filepath.Join(repoDir, ".tmp"))
	_ = errors.New
}

func TestDAGStepLevelRetryMultiPackageCascadeSingleAndIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	repoDir := initTempGitRepo(t)
	proj := seedProjectSubSOPs(t, ctx, store, repoDir)

	// Override backend SOP to include implement -> cmd-check -> review;
	// keep independent SOP ("indep") and _final_gate with 2 steps ("fg-1", "fg-2").
	now := time.Now().UTC()
	backendSOP := domain.StageSOP{
		ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "backend",
		Name: "后端开发全流程",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "后端编码实现", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "cmd-check", Name: "后端构建校验", Kind: domain.StepKindCheck, Commands: []string{"test -f check_pass.ok"}},
			{Key: "review", Name: "后端代码独立审查", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
		},
		CreatedAt: now, UpdatedAt: now,
	}
	fgSOP := domain.StageSOP{
		ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: domain.SOPKeyFinalGate,
		Name: "项目最终门禁",
		Steps: []domain.StepSpec{
			{Key: "fg-1", Name: "门禁脚本一", Kind: domain.StepKindCheck, Commands: []string{"true"}},
			{Key: "fg-2", Name: "门禁脚本二", Kind: domain.StepKindCheck, Commands: []string{"true"}},
		},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := store.UpsertStageSOP(ctx, backendSOP); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertStageSOP(ctx, fgSOP); err != nil {
		t.Fatal(err)
	}

	var implPkgA, implPkgB, implPkgC, reviewPkgA, fgCount atomic.Int32
	var pkgASawFixPrompt atomic.Bool
	var pkgBSawFixPrompt atomic.Bool

	mockExec := &runtime.MockExecutor{
		Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				switch {
				case strings.Contains(req.Prompt, "（`pkg-a`）"):
					implPkgA.Add(1)
					if strings.Contains(req.Prompt, "FIX_CHECK_REPORT_ONLY_FOR_A") {
						pkgASawFixPrompt.Store(true)
					}
					payload, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": "pkg-a encoded"})
					return runtime.ExecuteResult{SessionID: fmt.Sprintf("a-%d", implPkgA.Load()), GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
				case strings.Contains(req.Prompt, "（`pkg-b`）"):
					implPkgB.Add(1)
					if strings.Contains(req.Prompt, "FIX_CHECK_REPORT_ONLY_FOR_A") {
						pkgBSawFixPrompt.Store(true)
					}
					payload, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": "pkg-b encoded"})
					return runtime.ExecuteResult{SessionID: fmt.Sprintf("b-%d", implPkgB.Load()), GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
				case strings.Contains(req.Prompt, "（`pkg-c`）"):
					implPkgC.Add(1)
					payload, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": "pkg-c encoded"})
					return runtime.ExecuteResult{SessionID: fmt.Sprintf("c-%d", implPkgC.Load()), GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
				}
			}
			if req.GateTool == "submit_review_result" {
				if strings.Contains(req.Prompt, "（`pkg-a`）") {
					reviewPkgA.Add(1)
				}
				payload, _ := json.Marshal(map[string]any{"verdict": "pass", "review_summary": "review ok"})
				return runtime.ExecuteResult{SessionID: "rev-ok", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}
	_ = &fgCount

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	// Test 1: pkg-a (backend: implement -> cmd-check -> review) -> pkg-b (frontend); plus unrelated pkg-c (frontend).
	// Run starts -> pkg-a.cmd-check fails because check_pass.ok is absent, pkg-b stays pending, pkg-c succeeds!
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "DAG 包内步骤重试测试",
		BusinessSymptom: "multi-package step retry",
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := &domain.ExecutionPlan{
		Version: 1,
		Nodes: []domain.PlanNodeSpec{
			{ID: "pkg-c", Title: "独立包 C", SOPKey: "frontend", Objective: "独立任务 C"},
			{ID: "pkg-a", Title: "后端包 A", SOPKey: "backend", Objective: "实现 A"},
			{ID: "pkg-b", Title: "前端包 B", SOPKey: "frontend", Needs: []string{"pkg-a"}, Objective: "联动 B"},
		},
	}
	_ = driveClarifyAndPlan(t, ctx, engine, created.Run.ID, plan)

	acts, _ := store.ListNodeActivations(ctx, created.Run.ID)
	var implAct domain.NodeActivation
	for _, a := range acts {
		if a.StageKey == domain.StageImplement {
			implAct = a
		}
	}
	pnA, _ := store.GetStagePlanNodeByKey(ctx, implAct.ID, "pkg-a")
	pnB, _ := store.GetStagePlanNodeByKey(ctx, implAct.ID, "pkg-b")
	pnC, _ := store.GetStagePlanNodeByKey(ctx, implAct.ID, "pkg-c")
	if pnA.Status != domain.PlanNodeStatusFailed || pnB.Status != domain.PlanNodeStatusPending || pnC.Status != domain.PlanNodeStatusSucceeded {
		t.Fatalf("expected pkg-a failed, pkg-b pending, pkg-c succeeded; got a=%s b=%s c=%s", pnA.Status, pnB.Status, pnC.Status)
	}

	// Missing PlanNodeKey on multi-package DAG MUST be rejected synchronously without mutating state.
	if err := engine.StartRetryStageStepAsync(ctx, workflow.RetryStageStepInput{
		RunID:    created.Run.ID,
		StageKey: domain.StageImplement,
		StepKey:  "implement",
		Cascade:  true,
	}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ErrInvalidAdvance when omitting PlanNodeKey on multi-package DAG, got %v", err)
	}
	pnAAfterReject, _ := store.GetStagePlanNodeByKey(ctx, implAct.ID, "pkg-a")
	if pnAAfterReject.Status != domain.PlanNodeStatusFailed {
		t.Fatalf("expected pkg-a untouched on rejected retry, got %s", pnAAfterReject.Status)
	}

	// Fix condition in run worktree, then call RetryStageStep(PlanNodeKey="pkg-a", StepKey="implement", Cascade=true, PromptOverride="FIX_CHECK_REPORT_ONLY_FOR_A")
	runNow, _ := store.GetRun(ctx, created.Run.ID)
	if err := os.WriteFile(filepath.Join(runNow.WorkspacePath, "check_pass.ok"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:          created.Run.ID,
		StageKey:       domain.StageImplement,
		PlanNodeKey:    "pkg-a",
		StepKey:        "implement",
		Cascade:        true,
		PromptOverride: "FIX_CHECK_REPORT_ONLY_FOR_A",
	})
	if err != nil {
		t.Fatalf("cascade step retry on pkg-a failed: %v", err)
	}
	if implPkgA.Load() != 2 || !pkgASawFixPrompt.Load() {
		t.Fatalf("expected pkg-a implement re-run with fix prompt, count=%d saw=%v", implPkgA.Load(), pkgASawFixPrompt.Load())
	}
	if implPkgB.Load() != 1 || pkgBSawFixPrompt.Load() {
		t.Fatalf("expected pkg-b run once cleanly without pkg-a prompt leak, count=%d saw=%v", implPkgB.Load(), pkgBSawFixPrompt.Load())
	}
	if implPkgC.Load() != 1 {
		t.Fatalf("expected unrelated pkg-c NOT re-run (count=%d)", implPkgC.Load())
	}
	rcs1, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	freshCount1 := 0
	for _, r := range rcs1 {
		if !r.Stale {
			freshCount1++
		}
	}
	if freshCount1 != 1 {
		t.Fatalf("expected exactly 1 fresh DeliveryReceipt after cascade fix, got %+v", rcs1)
	}

	// Test 2: Retry pkg-a from "cmd-check" (cascade=true) MUST keep pkg-a's "implement" attempt intact!
	attsBeforeCheckRetry, _ := store.ListNodeAttempts(ctx, created.Run.ID)
	var latestPkgAImpl domain.NodeAttempt
	for i := len(attsBeforeCheckRetry) - 1; i >= 0; i-- {
		a := attsBeforeCheckRetry[i]
		if a.PlanNodeID == pnA.ID && a.EffectiveStepKey() == "implement" && !a.Stale {
			latestPkgAImpl = a
			break
		}
	}
	if latestPkgAImpl.ID == "" {
		t.Fatalf("missing fresh implement attempt for pkg-a")
	}
	if _, err := engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:       created.Run.ID,
		StageKey:    domain.StageImplement,
		PlanNodeKey: "pkg-a",
		StepKey:     "cmd-check",
		Cascade:     true,
	}); err != nil {
		t.Fatalf("retry cmd-check on pkg-a failed: %v", err)
	}
	if implPkgA.Load() != 2 || implPkgC.Load() != 1 || implPkgB.Load() != 2 || reviewPkgA.Load() != 2 {
		t.Fatalf("expected pkg-a.implement=2 (unchanged), pkg-c=1 (unchanged), pkg-a.review=2, pkg-b=2; got aImpl=%d c=%d revA=%d b=%d",
			implPkgA.Load(), implPkgC.Load(), reviewPkgA.Load(), implPkgB.Load())
	}
	attsAfterCheckRetry, _ := store.ListNodeAttempts(ctx, created.Run.ID)
	for _, a := range attsAfterCheckRetry {
		if a.ID == latestPkgAImpl.ID && a.Stale {
			t.Fatalf("expected pkg-a.implement attempt %s NOT marked stale on cmd-check retry", a.ID)
		}
	}

	// Test 3: _final_gate step-level retry (single step non-last vs last step)
	// First single-step retry fg-1 (Cascade=false): stale old receipt, DO NOT emit new receipt!
	if _, err := engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:       created.Run.ID,
		StageKey:    domain.StageImplement,
		PlanNodeKey: domain.SOPKeyFinalGate,
		StepKey:     "fg-1",
		Cascade:     false,
	}); err != nil {
		t.Fatalf("single-step _final_gate fg-1 failed: %v", err)
	}
	rcsMidGate, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	for _, r := range rcsMidGate {
		if !r.Stale {
			t.Fatalf("expected NO fresh receipt after partial single-step _final_gate fg-1 retry, got %+v", rcsMidGate)
		}
	}
	// Complete last step fg-2 (Cascade=false) -> all gate steps satisfied -> publishes ONE fresh receipt without re-running pkg-a/pkg-b/pkg-c!
	if _, err := engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:       created.Run.ID,
		StageKey:    domain.StageImplement,
		PlanNodeKey: domain.SOPKeyFinalGate,
		StepKey:     "fg-2",
		Cascade:     false,
	}); err != nil {
		t.Fatalf("single-step _final_gate fg-2 failed: %v", err)
	}
	if implPkgA.Load() != 2 || implPkgB.Load() != 2 || implPkgC.Load() != 1 {
		t.Fatalf("expected _final_gate step retries not to re-run regular packages")
	}
	rcsAfterGate, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	freshGate := 0
	for _, r := range rcsAfterGate {
		if !r.Stale {
			freshGate++
		}
	}
	if freshGate != 1 {
		t.Fatalf("expected 1 fresh receipt after completing _final_gate steps, got %+v", rcsAfterGate)
	}
}

func TestDAGSingleStepRetryHardStopContinueOnFailureAndReturnIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	repoDir := initTempGitRepo(t)
	proj := seedProjectSubSOPs(t, ctx, store, repoDir)
	now := time.Now().UTC()
	failMarker := filepath.Join(t.TempDir(), "fail_a")
	backendSOP := domain.StageSOP{
		ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "backend",
		Name: "后端多步流程",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "cmd-check", Name: "命令检查", Kind: domain.StepKindCheck, Commands: []string{fmt.Sprintf("if [ -f %q ]; then echo '[ERROR] UNIQUE_PKG_A_CHECK_ERR' && exit 1; fi", failMarker)}},
			{Key: "review", Name: "审查", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
		},
		CreatedAt: now, UpdatedAt: now,
	}
	backendFailSOP := domain.StageSOP{
		ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "backend-b",
		Name: "后端B流程",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码B", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "cmd-check", Name: "命令检查B", Kind: domain.StepKindCheck, Commands: []string{"echo 'UNIQUE_PKG_B_CHECK_REPORT' && exit 1"}},
		},
		CreatedAt: now, UpdatedAt: now,
	}
	_ = store.UpsertStageSOP(ctx, backendSOP)
	_ = store.UpsertStageSOP(ctx, backendFailSOP)
	// Remove _final_gate to isolate ContinueOnFailure + single-step stops cleanly.
	_ = store.DeleteStageSOPByKey(ctx, proj.ID, domain.StageImplement, domain.SOPKeyFinalGate)

	var implDCounter atomic.Int32
	var pkgASawPrompt string
	mockExec := &runtime.MockExecutor{
		Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				if strings.Contains(req.Prompt, "（`indep`）") {
					implDCounter.Add(1)
				}
				if strings.Contains(req.Prompt, "（`pkg-a`）") {
					pkgASawPrompt = req.Prompt
				}
				payload, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": "done"})
				return runtime.ExecuteResult{SessionID: "imp", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
			}
			if req.GateTool == "submit_review_result" {
				payload, _ := json.Marshal(map[string]any{"verdict": "pass", "review_summary": "ok"})
				return runtime.ExecuteResult{SessionID: "rev", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	// Scenario A: pkg-a has ContinueOnFailure=true -> single-step cmd-check retry MUST hard-stop without letting pkg-b or ready indep run!
	created1, _ := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "SingleStep ContinueOnFailure", BusinessSymptom: "hard stop"})
	_ = driveClarifyAndPlan(t, ctx, engine, created1.Run.ID, &domain.ExecutionPlan{
		Version: 1,
		Nodes: []domain.PlanNodeSpec{
			{ID: "pkg-a", Title: "包A", SOPKey: "backend", ContinueOnFailure: true, Objective: "A"},
			{ID: "pkg-b", Title: "下游B", SOPKey: "frontend", Needs: []string{"pkg-a"}, Objective: "B"},
			{ID: "indep", Title: "独立包D", SOPKey: "frontend", Needs: []string{"pkg-b"}, Objective: "D"},
		},
	})
	rcsPre, _ := store.ListDeliveryReceiptsByTask(ctx, created1.Task.ID)
	if len(rcsPre) != 1 || rcsPre[0].Stale {
		t.Fatalf("expected 1 fresh receipt before single-step retry, got %+v", rcsPre)
	}
	indepBefore := implDCounter.Load()

	// Cascade=false on pkg-a.cmd-check: succeeds, review becomes stale, pkg-a stays pending (not succeeded/failed), pkg-b & indep do NOT run, receipt becomes stale!
	attCheck, err := engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:       created1.Run.ID,
		StageKey:    domain.StageImplement,
		PlanNodeKey: "pkg-a",
		StepKey:     "cmd-check",
		Cascade:     false,
	})
	if err != nil || attCheck.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected single-step cmd-check succeeded, got att=%+v err=%v", attCheck, err)
	}
	acts1, _ := store.ListNodeActivations(ctx, created1.Run.ID)
	var act1ID string
	for _, a := range acts1 {
		if a.StageKey == domain.StageImplement {
			act1ID = a.ID
		}
	}
	pnA1, _ := store.GetStagePlanNodeByKey(ctx, act1ID, "pkg-a")
	pnB1, _ := store.GetStagePlanNodeByKey(ctx, act1ID, "pkg-b")
	pendingRun, err := store.GetRun(ctx, created1.Run.ID)
	if err != nil || pendingRun.Status != domain.RunStatusPending {
		t.Fatalf("single step run=%s err=%v", pendingRun.Status, err)
	}
	if pnA1.Status != domain.PlanNodeStatusPending || pnB1.Status != domain.PlanNodeStatusPending {
		t.Fatalf("expected pkg-a=pending and pkg-b=pending after non-final single-step retry, got a=%s b=%s", pnA1.Status, pnB1.Status)
	}
	if implDCounter.Load() != indepBefore {
		t.Fatalf("expected indep NOT re-run during single-step retry on pkg-a")
	}
	rcsMid, _ := store.ListDeliveryReceiptsByTask(ctx, created1.Task.ID)
	for _, r := range rcsMid {
		if !r.Stale {
			t.Fatalf("expected prior receipt stale after single-step check retry, got %+v", rcsMid)
		}
	}

	// Retry last step (review) with Cascade=false: pkg-a becomes succeeded, pkg-b remains pending, NO premature receipt!
	attRev, err := engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:       created1.Run.ID,
		StageKey:    domain.StageImplement,
		PlanNodeKey: "pkg-a",
		StepKey:     "review",
		Cascade:     false,
	})
	if err != nil || attRev.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected single-step review succeeded, got att=%+v err=%v", attRev, err)
	}
	pnA2, _ := store.GetStagePlanNodeByKey(ctx, act1ID, "pkg-a")
	pnB2, _ := store.GetStagePlanNodeByKey(ctx, act1ID, "pkg-b")
	if pnA2.Status != domain.PlanNodeStatusSucceeded || pnB2.Status != domain.PlanNodeStatusPending {
		t.Fatalf("expected pkg-a=succeeded and pkg-b=pending after single-step last step retry, got a=%s b=%s", pnA2.Status, pnB2.Status)
	}
	rcsPostRev, _ := store.ListDeliveryReceiptsByTask(ctx, created1.Task.ID)
	for _, r := range rcsPostRev {
		if !r.Stale {
			t.Fatalf("expected NO fresh receipt while downstream pkg-b still pending, got %+v", rcsPostRev)
		}
	}

	// Scenario B: ReturnCheckToImplement isolates checker report by PlanNodeKey even when another package failed later;
	// and forEach child node step retry is rejected synchronously.
	created2, _ := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "ReturnReportIsolation + ForEach Reject", BusinessSymptom: "isolation"})
	// Trigger CLARIFY -> PLAN -> create marker before implement so both pkg-a and pkg-b fail check.
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created2.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID: created2.Run.ID, NodeKey: "clarify", AutoAdvance: true,
	}); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(failMarker, []byte("1"), 0o644)
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID: created2.Run.ID, NodeKey: "plan",
		ExecutionPlan: &domain.ExecutionPlan{
			Version: 1,
			Nodes: []domain.PlanNodeSpec{
				{ID: "pkg-a", Title: "包A", SOPKey: "backend", ContinueOnFailure: true, Objective: "A"},
				{ID: "pkg-c", Title: "前置成功包C", SOPKey: "frontend", Objective: "C"},
				{ID: "pkg-b", Title: "包B", SOPKey: "backend-b", Needs: []string{"pkg-a"}, Objective: "B"},
				{ID: "fe", Title: "扇出组", SOPKey: "frontend", Needs: []string{"pkg-c"}, ForEach: &domain.PlanForEachSpec{Items: []any{map[string]any{"id": "x"}}}, Objective: "fe {{item.id}}"},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(failMarker)

	// Clear failMarker? Put failMarker back after verifying check, or test single-step cmd-check on pkg-a when indep `fe` is pending & ready!
	// First confirm fe is pending & ready, and single-step RetryStageStep on pkg-a.cmd-check (Cascade=false) does NOT run fe even though pkg-a has ContinueOnFailure=true!
	acts2, _ := store.ListNodeActivations(ctx, created2.Run.ID)
	var act2ID string
	for _, a := range acts2 {
		if a.StageKey == domain.StageImplement {
			act2ID = a.ID
		}
	}
	feBefore, _ := store.GetStagePlanNodeByKey(ctx, act2ID, "fe")
	if feBefore.Status != domain.PlanNodeStatusPending {
		t.Fatalf("expected fe pending after pkg-b stopDispatch, got %s", feBefore.Status)
	}
	if _, err := engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:       created2.Run.ID,
		StageKey:    domain.StageImplement,
		PlanNodeKey: "pkg-a",
		StepKey:     "cmd-check",
		Cascade:     false,
	}); err != nil {
		t.Fatalf("single-step cmd-check retry with ready pending fe failed: %v", err)
	}
	feAfter, _ := store.GetStagePlanNodeByKey(ctx, act2ID, "fe")
	if feAfter.Status != domain.PlanNodeStatusPending || feAfter.PassCount != 0 {
		t.Fatalf("expected ready independent fe NOT executed during Cascade=false retry, got %+v", feAfter)
	}
	// Re-fail pkg-a check once so ReturnCheckToImplement has a fresh failed pkg-a check report to inject.
	_ = os.WriteFile(failMarker, []byte("1"), 0o644)
	_, _ = engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:       created2.Run.ID,
		StageKey:    domain.StageImplement,
		PlanNodeKey: "pkg-a",
		StepKey:     "cmd-check",
		Cascade:     false,
	})
	_ = os.Remove(failMarker)

	// Reject forEach parent node step retry cleanly without mutating DB state.
	if _, feErr := engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:       created2.Run.ID,
		StageKey:    domain.StageImplement,
		PlanNodeKey: "fe",
		StepKey:     "implement",
		Cascade:     true,
	}); !errors.Is(feErr, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ErrInvalidAdvance for forEach parent step retry, got %v", feErr)
	}

	// ReturnCheckToImplement on pkg-a MUST pick pkg-a's check report, NOT pkg-b's later report!
	pkgASawPrompt = ""
	if _, retErr := engine.ReturnCheckToImplement(ctx, workflow.ReturnToImplementInput{
		RunID:       created2.Run.ID,
		PlanNodeKey: "pkg-a",
	}); retErr != nil {
		// Expect downstream pkg-b check fail unless ContinueOnFailure stops, which is fine — pkg-a already ran its implement step!
		_ = retErr
	}
	if !strings.Contains(pkgASawPrompt, "UNIQUE_PKG_A_CHECK_ERR") || strings.Contains(pkgASawPrompt, "UNIQUE_PKG_B_CHECK_REPORT") {
		t.Fatalf("expected ReturnCheckToImplement(pkg-a) to inject ONLY pkg-a checker report, got prompt:\n%s", pkgASawPrompt)
	}
	_ = os.RemoveAll(filepath.Join(repoDir, ".tmp"))
}

func TestRetryPlanNodeRefreshesDownstreamStaleReason(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	repoDir := initTempGitRepo(t)
	proj := seedProjectSubSOPs(t, ctx, store, repoDir)
	now := time.Now().UTC()
	backendSOP := domain.StageSOP{
		ProjectID: proj.ID,
		StageKey:  domain.StageImplement,
		SOPKey:    "backend",
		Name:      "后端三步流程",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "后端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "cmd-check", Name: "后端构建校验", Kind: domain.StepKindCheck, Commands: []string{"true"}},
			{Key: "review", Name: "后端独立审查", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.UpsertStageSOP(ctx, backendSOP); err != nil {
		t.Fatal(err)
	}
	_ = store.DeleteStageSOPByKey(ctx, proj.ID, domain.StageImplement, domain.SOPKeyFinalGate)

	var implCalls atomic.Int32
	mockExec := &runtime.MockExecutor{
		Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				n := implCalls.Add(1)
				if n >= 3 {
					return runtime.ExecuteResult{SessionID: fmt.Sprintf("imp-%d", n)}, errors.New("simulated failure on whole-package retry")
				}
				payload, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": fmt.Sprintf("impl-%d", n)})
				return runtime.ExecuteResult{
					SessionID:      fmt.Sprintf("imp-%d", n),
					GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
				}, nil
			}
			if req.GateTool == "submit_review_result" {
				payload, _ := json.Marshal(map[string]any{"verdict": "pass", "review_summary": "ok"})
				return runtime.ExecuteResult{
					SessionID:      "rev-1",
					GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
				}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "Refresh Stale Reason On Whole Package Retry",
		BusinessSymptom: "stale reason check",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = driveClarifyAndPlan(t, ctx, engine, created.Run.ID, &domain.ExecutionPlan{
		Version: 1,
		Nodes: []domain.PlanNodeSpec{
			{ID: "pkg-a", Title: "包A", SOPKey: "backend", Objective: "A"},
		},
	})

	// 1. Trigger single-step retry on implement (Cascade=false): downstream cmd-check/review are marked stale with step-level reason.
	if _, err := engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:       created.Run.ID,
		StageKey:    domain.StageImplement,
		PlanNodeKey: "pkg-a",
		StepKey:     "implement",
		Cascade:     false,
	}); err != nil {
		t.Fatalf("single-step implement retry failed: %v", err)
	}

	attsMid, _ := store.ListNodeAttempts(ctx, created.Run.ID)
	sawStepReason := 0
	for _, a := range attsMid {
		sk := a.EffectiveStepKey()
		if a.StageKey == domain.StageImplement && (sk == "cmd-check" || sk == "review") {
			if !a.Stale || !strings.Contains(a.StaleReason, "前置步骤 implement 已重新执行") {
				t.Fatalf("expected step-level stale_reason on %s, got stale=%v reason=%q", sk, a.Stale, a.StaleReason)
			}
			sawStepReason++
		}
	}
	if sawStepReason != 2 {
		t.Fatalf("expected 2 downstream attempts with step-level stale_reason, got %d", sawStepReason)
	}

	// 2. Retry whole work package pkg-a: downstream cmd-check/review stale_reason MUST refresh to whole-package retry reason.
	_, _ = engine.RetryPlanNode(ctx, workflow.RetryPlanNodeInput{
		RunID:    created.Run.ID,
		StageKey: domain.StageImplement,
		NodeKey:  "pkg-a",
	})

	expectedReason := "局部重试工作包 pkg-a，重置其及下游证据"
	attsAfter, _ := store.ListNodeAttempts(ctx, created.Run.ID)
	checkedDownstream := 0
	for _, a := range attsAfter {
		sk := a.EffectiveStepKey()
		if a.StageKey == domain.StageImplement && (sk == "cmd-check" || sk == "review") {
			checkedDownstream++
			if !a.Stale {
				t.Fatalf("expected downstream %s attempt to stay stale, got %+v", sk, a)
			}
			if a.StaleReason != expectedReason {
				t.Fatalf("expected downstream %s stale_reason refreshed to %q, got %q", sk, expectedReason, a.StaleReason)
			}
		}
	}
	if checkedDownstream != 2 {
		t.Fatalf("expected 2 downstream attempts checked after RetryPlanNode, got %d", checkedDownstream)
	}

	taskAfter, _ := store.GetTask(ctx, created.Task.ID)
	runAfter, _ := store.GetRun(ctx, created.Run.ID)
	actsAfter, _ := store.ListNodeActivations(ctx, created.Run.ID)
	rcsAfter, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	prog := engine.BuildRunProgress(ctx, taskAfter, runAfter, actsAfter, attsAfter, nil, rcsAfter)
	var pkgAProg *domain.PlanNodeProgress
	for _, st := range prog.Stages {
		if st.Key == domain.StageImplement {
			for i := range st.PlanNodes {
				if st.PlanNodes[i].NodeKey == "pkg-a" {
					pkgAProg = &st.PlanNodes[i]
				}
			}
		}
	}
	if pkgAProg == nil {
		t.Fatalf("missing pkg-a in BuildRunProgress")
	}
	for _, st := range pkgAProg.Steps {
		if st.Key == "cmd-check" || st.Key == "review" {
			if !st.Stale || st.StaleReason != expectedReason {
				t.Fatalf("expected progress step %s stale=true reason=%q, got stale=%v reason=%q", st.Key, expectedReason, st.Stale, st.StaleReason)
			}
		}
	}
}

func TestBuildRunProgressPrioritizesRunningNodeAndStep(t *testing.T) {
	now := time.Now().UTC()
	backendSOP := domain.StageSOP{
		ID:       "sop-b",
		StageKey: domain.StageImplement,
		SOPKey:   "backend",
		Name:     "后端",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码", Kind: domain.StepKindAgent},
			{Key: "review", Name: "审查", Kind: domain.StepKindReview},
		},
	}
	task := domain.Task{ID: "task-1", Status: domain.TaskStatusImplementing}
	flow, _ := domain.DeliveryFlowByID(domain.TemplateIDStandardDelivery)
	run := domain.Run{ID: "run-1", TaskID: task.ID, FlowSnapshot: &flow}
	act := domain.NodeActivation{
		ID:              "act-impl",
		RunID:           run.ID,
		NodeKey:         string(domain.StageImplement),
		StageKey:        domain.StageImplement,
		Round:           1,
		Status:          domain.NodeStatusRunning,
		SubSOPSnapshots: map[string]domain.StageSOP{"backend": backendSOP},
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	planNodes := []domain.StagePlanNode{
		{
			ID:           "pn-w1",
			ActivationID: act.ID,
			RunID:        run.ID,
			StageKey:     domain.StageImplement,
			NodeKey:      "w1",
			Spec:         domain.PlanNodeSpec{ID: "w1", Title: "W1", SOPKey: "backend"},
			Status:       domain.PlanNodeStatusFailed,
			CreatedAt:    now,
			UpdatedAt:    now,
		},
		{
			ID:           "pn-w2",
			ActivationID: act.ID,
			RunID:        run.ID,
			StageKey:     domain.StageImplement,
			NodeKey:      "w2",
			Spec:         domain.PlanNodeSpec{ID: "w2", Title: "W2", SOPKey: "backend"},
			Status:       domain.PlanNodeStatusRunning,
			CreatedAt:    now.Add(time.Second),
			UpdatedAt:    now.Add(time.Second),
		},
	}
	// Earlier implement failed while review is running inside W2 -> ActiveStepKey must be "review".
	atts := []domain.NodeAttempt{
		{
			ID:            "att-1",
			ActivationID:  act.ID,
			RunID:         run.ID,
			TaskID:        task.ID,
			NodeKey:       "implement",
			StageKey:      domain.StageImplement,
			PlanNodeID:    "pn-w2",
			StepKey:       "implement",
			StepKind:      domain.StepKindAgent,
			AttemptNumber: 1,
			Status:        domain.NodeStatusFailed,
			StartedAt:     now,
		},
		{
			ID:            "att-2",
			ActivationID:  act.ID,
			RunID:         run.ID,
			TaskID:        task.ID,
			NodeKey:       "review",
			StageKey:      domain.StageImplement,
			PlanNodeID:    "pn-w2",
			StepKey:       "review",
			StepKind:      domain.StepKindReview,
			AttemptNumber: 1,
			Status:        domain.NodeStatusRunning,
			StartedAt:     now.Add(time.Second),
		},
	}
	prog := workflow.BuildRunProgressWithPlanNodes(
		task,
		run,
		[]domain.NodeActivation{act},
		atts,
		nil,
		nil,
		planNodes,
		func(sk domain.StageKey, _ *domain.NodeActivation) domain.StageSOP {
			if sk == domain.StageImplement {
				return backendSOP
			}
			return domain.StageSOP{StageKey: sk}
		},
	)
	if prog.ActiveStageKey != domain.StageImplement || prog.ActiveStepKey != "review" {
		t.Fatalf("expected active implement/review (running step over failed sibling/package), got %s/%s", prog.ActiveStageKey, prog.ActiveStepKey)
	}
}

func TestForEachChildRetryWaiverAndParentExpansion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)
	proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
	mock := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.GateTool == "submit_review_result" && strings.Contains(req.Prompt, "packages[0]") {
			payload := json.RawMessage(`{"verdict":"rework","review_summary":"manual review","blocking_issues":["arbitrate"]}`)
			return runtime.ExecuteResult{GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "rework", Payload: payload}}, nil
		}
		return (&runtime.MockExecutor{}).Execute(ctx, req)
	}}
	engine := workflow.NewEngine(store, mock, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "packages", BusinessSymptom: "arbitration", WorkspaceMode: domain.WorkspaceModeLocal})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, engine, created.Run.ID, &domain.ExecutionPlan{Version: 1, Nodes: []domain.PlanNodeSpec{{ID: "packages", Title: "packages", SOPKey: "backend", Objective: "work", ForEach: &domain.PlanForEachSpec{Items: []any{"one"}}}}})
	retried, err := engine.RetryStageStep(ctx, workflow.RetryStageStepInput{RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: "packages[0]", StepKey: "review"})
	if err != nil || retried.Status != domain.NodeStatusWaitingHuman {
		t.Fatalf("child retry: %+v err=%v", retried, err)
	}
	res, err := engine.WaiveStageStep(ctx, workflow.WaiveStageStepInput{RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: "packages[0]", StepKey: "review", ExpectedAttemptID: retried.ID, Reason: "approved"})
	if err != nil || !res.Continued {
		t.Fatalf("child waiver: %+v err=%v", res, err)
	}
	live, err := store.GetRun(ctx, created.Run.ID)
	if err != nil || live.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("after waiver: %s err=%v", live.Status, err)
	}
	if _, err = engine.RetryPlanNode(ctx, workflow.RetryPlanNodeInput{RunID: live.ID, NodeKey: "packages"}); err != nil {
		t.Fatal(err)
	}
	child, err := store.GetStagePlanNodeByKey(ctx, retried.ActivationID, "packages[0]")
	if err != nil || child.ID == retried.PlanNodeID || child.Status != domain.PlanNodeStatusFailed {
		t.Fatalf("freshly expanded child: %+v err=%v", child, err)
	}
}

func TestOptionalFailedCheckCanPublishAndReworkFrozenPlan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)
	proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
	sop := domain.StageSOP{ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "optional", Name: "optional", Steps: []domain.StepSpec{{Key: "implement", Name: "code", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"}, {Key: "check", Name: "optional check", Kind: domain.StepKindCheck, Commands: []string{"false"}}}}
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}
	engine := workflow.NewEngine(store, nil, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "optional check", BusinessSymptom: "receipt", WorkspaceMode: domain.WorkspaceModeLocal})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, engine, created.Run.ID, &domain.ExecutionPlan{Version: 1, Nodes: []domain.PlanNodeSpec{{ID: "optional", Title: "optional", SOPKey: "optional", Objective: "inspect", ContinueOnFailure: true}}})
	first, err := store.GetTask(ctx, created.Task.ID)
	if err != nil || first.ReadyForAcceptAt == nil || first.FirstReadyForAcceptAt == nil || !first.FirstReadyForAcceptAt.Equal(*first.ReadyForAcceptAt) {
		t.Fatalf("first delivery: %+v err=%v", first, err)
	}
	sop.Steps = sop.Steps[:1]
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ReworkStage(ctx, workflow.ReworkStageInput{RunID: created.Run.ID, StageKey: domain.StageImplement}); err != nil {
		t.Fatal(err)
	}
	acts, err := store.ListNodeActivations(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	rework := acts[len(acts)-1]
	if rework.ExecutionPlan == nil || rework.ExecutionPlan.Nodes[0].ID != "optional" || len(rework.SubSOPSnapshots["optional"].Steps) != 2 {
		t.Fatalf("lost frozen package: %+v", rework)
	}
	receipts, err := store.ListDeliveryReceiptsByTask(ctx, first.ID)
	if err != nil || len(receipts) != 2 || receipts[0].Stale || !receipts[0].CheckerPassed || !strings.Contains(strings.Join(receipts[0].ManualConfirmItems, " "), "optional") {
		t.Fatalf("receipts=%+v err=%v", receipts, err)
	}
	latest, err := store.GetTask(ctx, first.ID)
	if err != nil || latest.FirstReadyForAcceptAt == nil || !latest.FirstReadyForAcceptAt.Equal(*first.ReadyForAcceptAt) || latest.ReadyForAcceptAt == nil || !latest.ReadyForAcceptAt.After(*first.ReadyForAcceptAt) {
		t.Fatalf("unexpected first or latest ready timestamp: %+v err=%v", latest, err)
	}
}

type failRequiredReviewStore struct {
	repo.Store
	writeErr error
	injected bool
}

func (s *failRequiredReviewStore) UpdateStagePlanNode(ctx context.Context, n domain.StagePlanNode) error {
	if !s.injected && n.NodeKey == "required" && n.Status == domain.PlanNodeStatusFailed {
		s.injected = true
		return s.writeErr
	}
	return s.Store.UpdateStagePlanNode(ctx, n)
}

func TestRequiredPackageReviewWriteFailureStopsDelivery(t *testing.T) {
	ctx := t.Context()
	db := pgtest.Open(t)
	proj := seedProjectSubSOPs(t, ctx, db, initTempGitRepo(t))
	store := &failRequiredReviewStore{Store: db, writeErr: errors.New("injected work package write failure")}
	executor := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.GateTool == "submit_review_result" {
			return runtime.ExecuteResult{GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "rework", Payload: json.RawMessage(`{"verdict":"rework","review_summary":"fix implementation","blocking_issues":["missing change"]}`)}}, nil
		}
		return (&runtime.MockExecutor{}).Execute(ctx, req)
	}}
	engine := workflow.NewEngine(store, executor, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "required review", WorkspaceMode: domain.WorkspaceModeLocal})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	plan := &domain.ExecutionPlan{Version: 1, Nodes: []domain.PlanNodeSpec{
		{ID: "required", Title: "required", SOPKey: "backend", Objective: "fix"},
	}}
	_, err = engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan", ExecutionPlan: plan})
	if !errors.Is(err, store.writeErr) || !store.injected {
		t.Fatalf("review persistence: %v", err)
	}
	run, err := db.GetRun(ctx, created.Run.ID)
	if err != nil || run.Status != domain.RunStatusFailed {
		t.Fatalf("run=%s, %v", run.Status, err)
	}
	receipts, err := db.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if err != nil || len(receipts) != 0 {
		t.Fatalf("receipts=%+v, %v", receipts, err)
	}
	nodes, err := db.ListStagePlanNodesByRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		if n.NodeKey == domain.SOPKeyFinalGate && n.StartedAt != nil {
			t.Fatalf("final gate dispatched after failed write: %+v", n)
		}
	}
}

func seedMultiRepoProject(t *testing.T, ctx context.Context, store *postgres.Store, backendDir, frontendDir string) domain.Project {
	t.Helper()
	now := time.Now().UTC()
	id := strings.ReplaceAll("proj-mr-"+t.Name(), "/", "_")
	proj := domain.Project{
		ID:       id,
		Name:     "MultiRepoProj",
		RepoPath: backendDir,
		Repos: []domain.ProjectRepo{
			{Name: "backend", Path: backendDir, Primary: true},
			{Name: "frontend", Path: frontendDir, Primary: false},
		},
		DefaultWorkflowID:    domain.TemplateIDStandardDelivery,
		DefaultModelAlias:    "implementer",
		ImplementMaxParallel: 2,
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	sops := []domain.StageSOP{
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "backend",
			Name: "后端实现模板", WhenToUse: "Go 后端仓库改动", TargetRepo: "backend",
			Steps: []domain.StepSpec{
				{Key: "implement", Name: "后端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
				{Key: "review", Name: "后端自审", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
			},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "frontend",
			Name: "前端实现模板", WhenToUse: "React 前端仓库改动", TargetRepo: "frontend",
			Steps: []domain.StepSpec{
				{Key: "implement", Name: "前端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			},
			CreatedAt: now, UpdatedAt: now,
		},
	}
	for _, s := range sops {
		if err := store.UpsertStageSOP(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	return proj
}

func TestCrossRepoParallelAndSameRepoSerialMutex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	backendDir := initTempGitRepo(t)
	frontendDir := initTempGitRepo(t)

	beOrigSnap, err := runtime.SnapshotWorkspace(ctx, backendDir)
	if err != nil || !beOrigSnap.IsGitRepo {
		t.Fatalf("snapshot backend orig: %+v err=%v", beOrigSnap, err)
	}
	feOrigSnap, err := runtime.SnapshotWorkspace(ctx, frontendDir)
	if err != nil || !feOrigSnap.IsGitRepo {
		t.Fatalf("snapshot frontend orig: %+v err=%v", feOrigSnap, err)
	}

	proj := seedMultiRepoProject(t, ctx, store, backendDir, frontendDir)

	be1Entered := make(chan struct{})
	fe1Entered := make(chan struct{})
	var be1Once, fe1Once sync.Once
	var backendActive atomic.Int32
	var frontendActive atomic.Int32
	var reviewMu sync.Mutex
	reviewCount := 0

	mockExec := &runtime.MockExecutor{
		Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				switch {
				case strings.Contains(req.Prompt, "（`be1`）"):
					if cur := backendActive.Add(1); cur != 1 {
						return runtime.ExecuteResult{}, fmt.Errorf("expected backend mutual exclusion (active=1), got %d during be1", cur)
					}
					defer func() {
						if cur := backendActive.Add(-1); cur != 0 {
							t.Errorf("expected backend active=0 on be1 exit, got %d", cur)
						}
					}()
					be1Once.Do(func() { close(be1Entered) })
					select {
					case <-fe1Entered:
					case <-time.After(5 * time.Second):
						return runtime.ExecuteResult{}, fmt.Errorf("be1 timed out waiting for fe1 to start concurrently")
					}
					if err := os.WriteFile(filepath.Join(req.WorkspacePath, "be1.txt"), []byte("be1\n"), 0o644); err != nil {
						return runtime.ExecuteResult{}, err
					}
					time.Sleep(25 * time.Millisecond)
					payload, _ := json.Marshal(map[string]any{
						"verdict":            "pass",
						"summary":            "be1 完成",
						"verifiable_version": "api-v1",
						"experience_entry":   "请先登录",
						"changed_files":      []string{"be1.txt"},
					})
					return runtime.ExecuteResult{
						SessionID:      "s-be1",
						GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
					}, nil

				case strings.Contains(req.Prompt, "（`fe1`）"):
					if cur := frontendActive.Add(1); cur != 1 {
						return runtime.ExecuteResult{}, fmt.Errorf("expected frontend active=1 during fe1, got %d", cur)
					}
					defer func() {
						if cur := frontendActive.Add(-1); cur != 0 {
							t.Errorf("expected frontend active=0 on fe1 exit, got %d", cur)
						}
					}()
					fe1Once.Do(func() { close(fe1Entered) })
					select {
					case <-be1Entered:
					case <-time.After(5 * time.Second):
						return runtime.ExecuteResult{}, fmt.Errorf("fe1 timed out waiting for be1 to start concurrently")
					}
					if err := os.WriteFile(filepath.Join(req.WorkspacePath, "fe1.tsx"), []byte("export const fe1 = 1;\n"), 0o644); err != nil {
						return runtime.ExecuteResult{}, err
					}
					payload, _ := json.Marshal(map[string]any{
						"verdict":            "pass",
						"summary":            "fe1 完成",
						"verifiable_version": "ui-v3",
						"experience_entry":   "https://preview.example.com/ui",
						"changed_files":      []string{"fe1.tsx"},
					})
					return runtime.ExecuteResult{
						SessionID:      "s-fe1",
						GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
					}, nil

				case strings.Contains(req.Prompt, "（`be2`）"):
					if cur := backendActive.Add(1); cur != 1 {
						return runtime.ExecuteResult{}, fmt.Errorf("expected same-repo serial mutex (active=1) during be2, got %d", cur)
					}
					defer func() {
						if cur := backendActive.Add(-1); cur != 0 {
							t.Errorf("expected backend active=0 on be2 exit, got %d", cur)
						}
					}()
					if err := os.WriteFile(filepath.Join(req.WorkspacePath, "be2.txt"), []byte("be2\n"), 0o644); err != nil {
						return runtime.ExecuteResult{}, err
					}
					time.Sleep(25 * time.Millisecond)
					payload, _ := json.Marshal(map[string]any{
						"verdict":            "pass",
						"summary":            "be2 完成",
						"verifiable_version": "api-v1",
						"experience_entry":   "https://preview.example.com/api",
						"changed_files":      []string{"be2.txt"},
					})
					return runtime.ExecuteResult{
						SessionID:      "s-be2",
						GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
					}, nil
				}
			}
			if req.GateTool == "submit_review_result" {
				reviewMu.Lock()
				reviewCount++
				reviewMu.Unlock()
				payload, _ := json.Marshal(map[string]any{
					"verdict":        "pass",
					"review_summary": "双仓并发审查通过",
					"ac_coverage": []domain.ACVerificationItem{
						{ACID: "AC-1", Text: "功能完整可用", Status: domain.ACStatusVerified, Evidence: "双仓变更已验证"},
					},
				})
				return runtime.ExecuteResult{
					SessionID:      "s-rev",
					GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
				}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "跨仓库真并发与同仓串行互斥测试",
		BusinessSymptom: "backend & frontend concurrent implement",
	})
	if err != nil {
		t.Fatal(err)
	}

	plan := &domain.ExecutionPlan{
		Version:     1,
		MaxParallel: 2,
		Summary:     "跨仓并发（be1/fe1 并行），同仓互斥（be2 等 be1）",
		Nodes: []domain.PlanNodeSpec{
			{ID: "be1", Title: "后端包1", SOPKey: "backend", RepoKey: "backend", Objective: "实现 be1"},
			{ID: "fe1", Title: "前端包1", SOPKey: "frontend", RepoKey: "frontend", Objective: "实现 fe1"},
			{ID: "be2", Title: "后端包2", SOPKey: "backend", RepoKey: "backend", Objective: "实现 be2"},
		},
	}
	_ = driveClarifyAndPlan(t, ctx, engine, created.Run.ID, plan)

	run, err := store.GetRun(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("expected run status ready_for_accept, got %s", run.Status)
	}
	receipts, err := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Secondary repo worktree must be isolated as a sibling directory, never nested inside primary worktree, and original repos untouched.
	shortID := run.ID
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	feWS, ok := run.RepoWorkspaces["frontend"]
	if !ok {
		t.Fatalf("expected frontend entry in run.RepoWorkspaces, got %+v", run.RepoWorkspaces)
	}
	wantFEPath := filepath.Join(engine.WorktreeRoot, shortID+"-frontend")
	wantFEBranch := "ap/" + shortID + "-frontend"
	if feWS.WorkspacePath != wantFEPath || feWS.Branch != wantFEBranch {
		t.Fatalf("unexpected secondary worktree: got path=%q branch=%q, want path=%q branch=%q", feWS.WorkspacePath, feWS.Branch, wantFEPath, wantFEBranch)
	}
	if strings.HasPrefix(feWS.WorkspacePath, run.WorkspacePath+string(filepath.Separator)) {
		t.Fatalf("secondary worktree %q must not be nested inside primary %q", feWS.WorkspacePath, run.WorkspacePath)
	}

	beOrigAfter, _ := runtime.SnapshotWorkspace(ctx, backendDir)
	feOrigAfter, _ := runtime.SnapshotWorkspace(ctx, frontendDir)
	if beOrigAfter.Dirty || beOrigAfter.Token != beOrigSnap.Token || feOrigAfter.Dirty || feOrigAfter.Token != feOrigSnap.Token {
		t.Fatalf("expected source repos clean & unchanged; be=%+v fe=%+v", beOrigAfter, feOrigAfter)
	}

	// 2. Multi-repo ComputeMultiRepoRunDiff must list both repos and all edited files.
	diff := runtime.ComputeMultiRepoRunDiff(ctx, "backend", run.WorkspacePath, run.BaseCommit, run.RepoWorkspaces)
	if len(diff.Repos) != 2 {
		t.Fatalf("expected 2 repos in multi-repo diff, got %+v", diff.Repos)
	}
	if diff.Repos[0].RepoKey != "backend" || diff.Repos[1].RepoKey != "frontend" {
		t.Fatalf("expected deterministic repo order [backend, frontend], got [%s, %s]", diff.Repos[0].RepoKey, diff.Repos[1].RepoKey)
	}
	bePaths := map[string]bool{}
	for _, f := range diff.Repos[0].Files {
		bePaths[f.Path] = true
	}
	fePaths := map[string]bool{}
	for _, f := range diff.Repos[1].Files {
		fePaths[f.Path] = true
	}
	if !bePaths["be1.txt"] || !bePaths["be2.txt"] || !fePaths["fe1.tsx"] {
		t.Fatalf("missing expected diff files: backend=%v frontend=%v", bePaths, fePaths)
	}

	// 3. Receipt captures per-repo snapshots & InspectWorkspaceState verifies no drift before edits.
	if len(receipts) == 0 {
		t.Fatalf("expected delivery receipt published")
	}
	receipt := receipts[0]
	wantScope := []string{"backend:be1.txt", "backend:be2.txt", "frontend:fe1.tsx"}
	if !slices.Equal(receipt.ChangeScope, wantScope) {
		t.Fatalf("receipt scope = %v, want %v", receipt.ChangeScope, wantScope)
	}
	for _, version := range []string{"api-v1", "ui-v3"} {
		if strings.Count(receipt.VerifiableVersion, version) != 1 {
			t.Fatalf("missing or duplicate version %s in %s", version, receipt.VerifiableVersion)
		}
	}
	if receipt.ExperienceEntry != "https://preview.example.com/ui" ||
		!strings.Contains(receipt.ReviewSummary, "请先登录") ||
		!strings.Contains(receipt.ReviewSummary, "https://preview.example.com/api") {
		t.Fatalf("unexpected experience entries: %q, %q", receipt.ExperienceEntry, receipt.ReviewSummary)
	}
	if receipt.RepoSnapshots["backend"] == "" || receipt.RepoSnapshots["frontend"] == "" {
		t.Fatalf("expected RepoSnapshots for backend & frontend, got %+v", receipt.RepoSnapshots)
	}
	wsState := engine.InspectWorkspaceState(ctx, run, receipts)
	if !wsState.MatchesLatestReceipt || len(wsState.RepoStates) != 2 {
		t.Fatalf("expected clean workspace state with 2 repoStates, got %+v", wsState)
	}

	// An unavailable workspace must not borrow a matching token from the primary.
	missingWorkspace := run
	missingWorkspace.RepoWorkspaces = map[string]domain.RepoWorkspace{"backend": run.RepoWorkspaces["backend"], "frontend": {}}
	missingState := engine.InspectWorkspaceState(ctx, missingWorkspace, receipts)
	if missingState.MatchesLatestReceipt || !strings.Contains(missingState.DriftReason, "frontend") || missingState.RepoStates[1].MatchesLatestReceipt {
		t.Fatalf("expected unreadable frontend evidence to block acceptance in the UI: %+v", missingState)
	}
	delete(missingWorkspace.RepoWorkspaces, "frontend")
	missingState = engine.InspectWorkspaceState(ctx, missingWorkspace, receipts)
	if missingState.MatchesLatestReceipt || !strings.Contains(missingState.DriftReason, "frontend") {
		t.Fatalf("receipt repository missing from run: %+v", missingState)
	}

	// 4. Editing a file in the secondary repo worktree triggers drift detection and ErrStaleReceipt on acceptance.
	if err := os.WriteFile(filepath.Join(feWS.WorkspacePath, "drift.txt"), []byte("unverified edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	driftedState := engine.InspectWorkspaceState(ctx, run, receipts)
	if driftedState.MatchesLatestReceipt || !strings.Contains(driftedState.DriftReason, "frontend") {
		t.Fatalf("expected secondary repo drift detected mentioning frontend, got %+v", driftedState)
	}
	_, accErr := engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: receipt.ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
		ConfirmAllACs:     true,
		DecidedBy:         "tester",
	})
	if !errors.Is(accErr, workflow.ErrStaleReceipt) {
		t.Fatalf("expected ErrStaleReceipt when accepting after secondary repo drift, got %v", accErr)
	}
}

func TestParallelRunCancellationCleansUpInFlightNodes(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	backendDir := initTempGitRepo(t)
	frontendDir := initTempGitRepo(t)
	proj := seedMultiRepoProject(t, ctx, store, backendDir, frontendDir)

	var entered atomic.Int32
	bothStarted := make(chan struct{})
	var bothOnce sync.Once

	mockExec := &runtime.MockExecutor{
		Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				if entered.Add(1) == 2 {
					bothOnce.Do(func() { close(bothStarted) })
				}
				<-ctx.Done()
				return runtime.ExecuteResult{}, ctx.Err()
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	t.Cleanup(func() { engine.StopAllRuns(5 * time.Second) })

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "并行执行取消清理测试",
		BusinessSymptom: "cancel both running cross-repo workers",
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
		AddACs:      []domain.AcceptanceCriterion{{ID: "AC-1", Text: "支持安全取消", Confirmed: true}},
		AutoAdvance: true,
	}); err != nil {
		t.Fatal(err)
	}

	plan := &domain.ExecutionPlan{
		Version:     1,
		MaxParallel: 2,
		Nodes: []domain.PlanNodeSpec{
			{ID: "be1", Title: "后端阻塞", SOPKey: "backend", RepoKey: "backend", Objective: "be1"},
			{ID: "fe1", Title: "前端阻塞", SOPKey: "frontend", RepoKey: "frontend", Objective: "fe1"},
		},
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:         created.Run.ID,
		NodeKey:       "plan",
		ExecutionPlan: plan,
		Async:         true,
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-bothStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for both parallel workers to enter execution")
	}

	if !engine.StopRun(created.Run.ID) {
		t.Fatal("expected StopRun to signal active cancel func")
	}

	engine.WaitForRun(t, created.Run.ID, 5*time.Second)
	runAfter, err := store.GetRun(ctx, created.Run.ID)
	if err != nil || (runAfter.Status != domain.RunStatusCancelled && runAfter.Status != domain.RunStatusFailed) {
		t.Fatalf("run status after cancellation = %s, err = %v", runAfter.Status, err)
	}
	acts, err := store.ListNodeActivations(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range acts {
		if a.StageKey != domain.StageImplement {
			continue
		}
		pns, err := store.ListStagePlanNodes(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, pn := range pns {
			if pn.Status == domain.PlanNodeStatusRunning {
				t.Fatalf("plan node %s still stuck in running after cancellation cleanup", pn.NodeKey)
			}
		}
	}
	atts, err := store.ListNodeAttempts(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, att := range atts {
		if att.Status == domain.NodeStatusRunning {
			t.Fatalf("attempt %s still stuck in running after cancellation cleanup", att.ID)
		}
	}
}

func initSubGitRepo(t *testing.T, parent, name string) string {
	t.Helper()
	dir := filepath.Join(parent, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
		}
	}
	runGit("init", "--template=")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# "+name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("-c", "user.name=Test Bot", "-c", "user.email=test@example.com", "commit", "-m", "chore: initial "+name)
	return dir
}

func TestMultiRepoParentRootWorkspaceLazyAllocation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	// Simulate ReportHub layout: non-git workspace root containing multiple git sub-repositories.
	parentDir := t.TempDir()
	apiDir := initSubGitRepo(t, parentDir, "api")
	webDir := initSubGitRepo(t, parentDir, "web")

	now := time.Now().UTC()
	proj := domain.Project{
		ID:       "proj-parent-root",
		Name:     "ParentRootMultiRepo",
		RepoPath: parentDir,
		Repos: []domain.ProjectRepo{
			{Name: "api", Path: apiDir, Role: "后端 API", Primary: true},
			{Name: "web", Path: webDir, Role: "前端 Web", Primary: false},
		},
		DefaultWorkflowID:    domain.TemplateIDStandardDelivery,
		DefaultModelAlias:    "implementer",
		ImplementMaxParallel: 2,
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertStageSOP(ctx, domain.StageSOP{
		ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "frontend",
		Name: "前端实现模板", WhenToUse: "仅改 web 仓", TargetRepo: "web",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "前端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
		},
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	mockExec := &runtime.MockExecutor{
		Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				if err := os.WriteFile(filepath.Join(req.WorkspacePath, "web-only.tsx"), []byte("export const webOnly = true;\n"), 0o644); err != nil {
					return runtime.ExecuteResult{}, err
				}
				payload, _ := json.Marshal(map[string]any{
					"verdict":       "pass",
					"summary":       "仅修改 web 仓完成",
					"changed_files": []string{"web-only.tsx"},
				})
				return runtime.ExecuteResult{
					SessionID:      "s-web-only",
					GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
				}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	// Creating a task with WorkspacePath="" on a multi-repo project binds to parentDir (cross-repo root).
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "多仓父目录按需分配 Worktree 测试",
		BusinessSymptom: "plan sees parentDir; implement allocates worktree only for web",
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.Run.WorkspacePath != parentDir {
		t.Fatalf("expected run WorkspacePath=%q (parent root), got %q", parentDir, created.Run.WorkspacePath)
	}

	plan := &domain.ExecutionPlan{
		Version: 1,
		Summary: "本次需求仅涉及 web 仓",
		Nodes: []domain.PlanNodeSpec{
			{ID: "web-task", Title: "前端页面开发", SOPKey: "frontend", RepoKey: "web", Objective: "新增 web-only.tsx"},
		},
	}
	_ = driveClarifyAndPlan(t, ctx, engine, created.Run.ID, plan)

	run, err := store.GetRun(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("expected run status ready_for_accept, got %s", run.Status)
	}

	// Only "web" should have a worktree allocated; "api" must NOT be eagerly provisioned.
	if len(run.RepoWorkspaces) != 1 {
		t.Fatalf("expected exactly 1 lazy RepoWorkspace (web only), got %+v", run.RepoWorkspaces)
	}
	webWS, ok := run.RepoWorkspaces["web"]
	if !ok {
		t.Fatalf("expected web entry in run.RepoWorkspaces, got %+v", run.RepoWorkspaces)
	}
	if _, hasAPI := run.RepoWorkspaces["api"]; hasAPI {
		t.Fatalf("expected api not to be eagerly provisioned, got %+v", run.RepoWorkspaces)
	}
	shortID := run.ID
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	wantWebPath := filepath.Join(engine.WorktreeRoot, shortID+"-web")
	if webWS.WorkspacePath != wantWebPath {
		t.Fatalf("expected web worktree %q, got %q", wantWebPath, webWS.WorkspacePath)
	}
	if _, statErr := os.Stat(filepath.Join(engine.WorktreeRoot, shortID)); statErr == nil {
		t.Fatalf("unexpected primary/root worktree created for non-targeted repo")
	}

	// Multi-repo diff must treat this as a valid git diff for "web" without non-git root noise.
	diff := runtime.ComputeMultiRepoRunDiff(ctx, "api", run.WorkspacePath, run.BaseCommit, run.RepoWorkspaces)
	if !diff.IsGitRepo || diff.Reason != "" {
		t.Fatalf("expected IsGitRepo=true and empty Reason, got %+v", diff)
	}
	if len(diff.Repos) != 1 || diff.Repos[0].RepoKey != "web" {
		t.Fatalf("expected 1 repo [web] in diff.Repos, got %+v", diff.Repos)
	}
	if len(diff.Files) != 1 || diff.Files[0].Path != "web-only.tsx" {
		t.Fatalf("expected web-only.tsx in diff.Files, got %+v", diff.Files)
	}

	receipts, err := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if err != nil || len(receipts) == 0 {
		t.Fatalf("expected receipt published, err=%v receipts=%+v", err, receipts)
	}
	wsState := engine.InspectWorkspaceState(ctx, run, receipts)
	if !wsState.IsGitRepo || !wsState.MatchesLatestReceipt || len(wsState.RepoStates) != 1 || wsState.RepoStates[0].RepoKey != "web" {
		t.Fatalf("expected clean workspace state with 1 web RepoState, got %+v", wsState)
	}

	// Modifying web's worktree after receipt must trigger drift detection & ErrStaleReceipt.
	if err := os.WriteFile(filepath.Join(webWS.WorkspacePath, "web-drift.txt"), []byte("unverified\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	drifted := engine.InspectWorkspaceState(ctx, run, receipts)
	if drifted.MatchesLatestReceipt || !strings.Contains(drifted.DriftReason, "web") {
		t.Fatalf("expected web drift detected, got %+v", drifted)
	}
	_, accErr := engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: receipts[0].ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
		ConfirmAllACs:     true,
		DecidedBy:         "tester",
	})
	if !errors.Is(accErr, workflow.ErrStaleReceipt) {
		t.Fatalf("expected ErrStaleReceipt after web worktree drift, got %v", accErr)
	}
}

func TestDecideAcceptanceRequiresAllRecordedWorkspaces(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)
	primary, secondary := initTempGitRepo(t), initTempGitRepo(t)
	proj := seedMultiRepoProject(t, ctx, store, primary, secondary)
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	snapshots := make(map[string]string)
	for key, dir := range map[string]string{"backend": primary, "frontend": secondary} {
		snap, err := runtime.SnapshotWorkspace(ctx, dir)
		if err != nil || snap.Token == "" {
			t.Fatalf("snapshot for %s: %v", key, err)
		}
		snapshots[key] = snap.Token
	}
	for _, scenario := range []string{"unbound-secondary", "unreadable-secondary", "unreadable-primary", "matching"} {
		t.Run(scenario, func(t *testing.T) {
			created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: scenario, BusinessSymptom: scenario})
			if err != nil {
				t.Fatal(err)
			}
			run := created.Run
			flow := run.EffectiveFlow()
			flow.DistillAfterAccept = false
			run.FlowSnapshot = &flow
			run.CurrentHeadCommit = snapshots["backend"]
			run.WorkspacePath = primary
			run.RepoWorkspaces = map[string]domain.RepoWorkspace{
				"backend":  {WorkspacePath: primary, HeadCommit: snapshots["backend"]},
				"frontend": {WorkspacePath: secondary, HeadCommit: snapshots["frontend"]},
			}
			switch scenario {
			case "unbound-secondary":
				delete(run.RepoWorkspaces, "frontend")
			case "unreadable-secondary":
				run.RepoWorkspaces["frontend"] = domain.RepoWorkspace{WorkspacePath: t.TempDir(), HeadCommit: snapshots["frontend"]}
			case "unreadable-primary":
				run.WorkspacePath = t.TempDir()
			}
			if err := store.UpdateRun(ctx, run); err != nil {
				t.Fatal(err)
			}
			rc := domain.DeliveryReceipt{ID: scenario, TaskID: created.Task.ID, RunID: run.ID, HeadCommit: snapshots["backend"], RepoSnapshots: snapshots, CheckerPassed: true, AgreementVersion: created.Task.AgreementVersion}
			if err := store.CreateDeliveryReceipt(ctx, rc); err != nil {
				t.Fatal(err)
			}
			_, err = engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{TaskID: rc.TaskID, DeliveryReceiptID: rc.ID, Outcome: domain.AcceptanceOutcomeAccepted})
			if scenario == "matching" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, workflow.ErrStaleReceipt) || !strings.Contains(err.Error(), "无法读取") {
				t.Fatalf("expected unreadable workspace to block acceptance, got %v", err)
			}
			stale, err := store.GetDeliveryReceipt(ctx, rc.ID)
			if err != nil || !stale.Stale || (strings.HasSuffix(scenario, "secondary") && !strings.Contains(stale.StaleReason, "frontend")) {
				t.Fatalf("incorrect persisted stale reason %q, err=%v", stale.StaleReason, err)
			}
		})
	}
}

func TestFailedPackageRetriesWhileIndependentSiblingRuns(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	proj := seedMultiRepoProject(t, ctx, store, initTempGitRepo(t), initTempGitRepo(t))
	for _, key := range []string{"backend", "frontend"} {
		sop := domain.StageSOP{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: key, Name: key,
			Steps:     []domain.StepSpec{{Key: "implement", Name: "实现", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"}},
			CreatedAt: time.Now(), UpdatedAt: time.Now(),
		}
		if err := store.UpsertStageSOP(ctx, sop); err != nil {
			t.Fatal(err)
		}
	}

	var apiCalls, manageCalls, docCalls, active atomic.Int32
	apiStarted := make(chan struct{}, 2)
	manageStarted := make(chan struct{}, 2)
	releaseFirstAPI := make(chan struct{})
	releaseFirstManage := make(chan struct{})
	releaseRetryAPI := make(chan struct{})
	releaseRetryManage := make(chan struct{})
	mock := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.GateTool != "submit_implement_result" {
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		}
		if n := active.Add(1); n > 2 {
			active.Add(-1)
			return runtime.ExecuteResult{}, fmt.Errorf("parallel workers exceeded configured capacity: %d", n)
		}
		defer active.Add(-1)
		var calls int32
		var release <-chan struct{}
		switch req.InjectionMeta.PlanNodeKey {
		case "api":
			calls = apiCalls.Add(1)
			apiStarted <- struct{}{}
			if calls == 1 {
				release = releaseFirstAPI
			} else {
				release = releaseRetryAPI
			}
		case "manage":
			calls = manageCalls.Add(1)
			manageStarted <- struct{}{}
			if calls == 1 {
				release = releaseFirstManage
			} else {
				release = releaseRetryManage
			}
		case "doc":
			docCalls.Add(1)
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		default:
			return runtime.ExecuteResult{}, fmt.Errorf("unexpected package %q", req.InjectionMeta.PlanNodeKey)
		}
		select {
		case <-release:
		case <-ctx.Done():
			return runtime.ExecuteResult{}, ctx.Err()
		}
		if calls == 1 {
			return runtime.ExecuteResult{}, fmt.Errorf("first attempt failed")
		}
		return (&runtime.MockExecutor{}).Execute(ctx, req)
	}}
	engine := workflow.NewEngine(store, mock, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	t.Cleanup(func() { engine.StopAllRuns(3 * time.Second) })
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "跨仓失败包回修", BusinessSymptom: "两个独立包失败后可并行回修"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AddACs: []domain.AcceptanceCriterion{{ID: "AC-1", Text: "两个包完成后同步文档", Confirmed: true}}, AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	plan := &domain.ExecutionPlan{Version: 1, MaxParallel: 2, Nodes: []domain.PlanNodeSpec{
		{ID: "api", Title: "API", SOPKey: "backend", RepoKey: "backend"},
		{ID: "manage", Title: "Manage", SOPKey: "frontend", RepoKey: "frontend"},
		{ID: "doc", Title: "文档", SOPKey: "frontend", RepoKey: "frontend", Needs: []string{"api", "manage"}},
	}}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan", ExecutionPlan: plan, Async: true}); err != nil {
		t.Fatal(err)
	}
	waitStarted := func(ch <-chan struct{}, label string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s", label)
		}
	}
	waitStatus := func(key string, want domain.PlanNodeStatus) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			nodes, err := store.ListStagePlanNodesByRun(ctx, created.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, node := range nodes {
				if node.NodeKey == key && node.Status == want {
					return
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("package %s did not become %s", key, want)
	}
	retry := func(key string) error {
		return engine.StartRetryStageStepAsync(ctx, workflow.RetryStageStepInput{RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: key, StepKey: "implement", Cascade: true})
	}

	waitStarted(apiStarted, "first API attempt")
	waitStarted(manageStarted, "first manage attempt")
	close(releaseFirstAPI)
	waitStatus("api", domain.PlanNodeStatusFailed)
	if err := retry("api"); err != nil {
		t.Fatalf("failed API package must accept retry while manage is running: %v", err)
	}
	waitStarted(apiStarted, "API retry alongside first manage attempt")
	if err := retry("api"); err == nil {
		t.Fatal("duplicate retry of an executing package must be rejected")
	}
	if manageCalls.Load() != 1 || docCalls.Load() != 0 {
		t.Fatal("retry restarted sibling or dispatched dependent document prematurely")
	}
	close(releaseFirstManage)
	waitStatus("manage", domain.PlanNodeStatusFailed)
	if err := retry("manage"); err != nil {
		t.Fatalf("failed manage package must accept retry while API retry is running: %v", err)
	}
	waitStarted(manageStarted, "manage retry alongside API retry")
	if active.Load() != 2 || apiCalls.Load() != 2 || manageCalls.Load() != 2 || docCalls.Load() != 0 {
		t.Fatal("expected exactly two independent retry workers and no document execution")
	}
	close(releaseRetryAPI)
	waitStatus("api", domain.PlanNodeStatusSucceeded)
	if docCalls.Load() != 0 {
		t.Fatal("document ran before manage retry completed")
	}
	close(releaseRetryManage)
	waitStatus("manage", domain.PlanNodeStatusSucceeded)
	waitStatus("doc", domain.PlanNodeStatusSucceeded)
	waitRetriedRunReady(t, store, created.Run.ID)
	if apiCalls.Load() != 2 || manageCalls.Load() != 2 || docCalls.Load() != 1 {
		t.Fatalf("unexpected call counts: API=%d manage=%d doc=%d", apiCalls.Load(), manageCalls.Load(), docCalls.Load())
	}
}

func TestLatestCheckRetryWhileIndependentPackageRuns(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	project := seedMultiRepoProject(t, ctx, store, initTempGitRepo(t), initTempGitRepo(t))
	backend, err := store.GetStageSOPByKey(ctx, project.ID, domain.StageImplement, "backend")
	if err != nil {
		t.Fatal(err)
	}
	backend.Steps = []domain.StepSpec{
		backend.Steps[0],
		{Key: "check", Name: "后端构建", Kind: domain.StepKindCheck, Commands: []string{"echo frozen-command; false"}},
	}
	if err := store.UpsertStageSOP(ctx, backend); err != nil {
		t.Fatal(err)
	}
	var apiCalls, manageCalls, docCalls atomic.Int32
	manageStarted := make(chan struct{})
	releaseManage := make(chan struct{})
	mock := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.GateTool == "submit_implement_result" {
			switch req.InjectionMeta.PlanNodeKey {
			case "api":
				apiCalls.Add(1)
			case "manage":
				manageCalls.Add(1)
				close(manageStarted)
				select {
				case <-releaseManage:
				case <-ctx.Done():
					return runtime.ExecuteResult{}, ctx.Err()
				}
			case "doc":
				docCalls.Add(1)
			}
		}
		return (&runtime.MockExecutor{}).Execute(ctx, req)
	}}
	engine := workflow.NewEngine(store, mock, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	t.Cleanup(func() { engine.StopAllRuns(3 * time.Second) })
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: project.ID, Title: "并行阶段更新检查命令", BusinessSymptom: "保留编码结果重试新命令"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AddACs: []domain.AcceptanceCriterion{{ID: "AC-1", Text: "两包检查通过后同步文档", Confirmed: true}}, AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	plan := &domain.ExecutionPlan{Version: 1, MaxParallel: 2, Nodes: []domain.PlanNodeSpec{
		{ID: "api", Title: "API", SOPKey: "backend", RepoKey: "backend"},
		{ID: "manage", Title: "Manage", SOPKey: "frontend", RepoKey: "frontend"},
		{ID: "doc", Title: "文档", SOPKey: "frontend", RepoKey: "frontend", Needs: []string{"api", "manage"}},
	}}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan", ExecutionPlan: plan, Async: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-manageStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("manage did not start alongside API")
	}
	waitNode := func(key string, status domain.PlanNodeStatus) domain.StagePlanNode {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			nodes, err := store.ListStagePlanNodesByRun(ctx, created.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, node := range nodes {
				if node.NodeKey == key && node.Status == status {
					return node
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("package %s did not become %s", key, status)
		return domain.StagePlanNode{}
	}
	apiNode := waitNode("api", domain.PlanNodeStatusFailed)
	attempts, err := store.ListNodeAttempts(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var oldCheck domain.NodeAttempt
	for _, attempt := range attempts {
		if attempt.PlanNodeID == apiNode.ID && attempt.EffectiveStepKey() == "check" {
			oldCheck = attempt
		}
	}
	if oldCheck.Status != domain.NodeStatusFailed {
		t.Fatalf("initial API check was not recorded as failed: %+v", oldCheck)
	}
	backend.Steps[1].Commands = []string{"echo latest-command"}
	if err := store.UpsertStageSOP(ctx, backend); err != nil {
		t.Fatal(err)
	}
	if err := engine.StartRetryStageStepAsync(ctx, workflow.RetryStageStepInput{
		RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: "api", StepKey: "check", Cascade: true,
		LatestCheckCommands: []string{"echo latest-command"},
	}); err != nil {
		t.Fatalf("latest-command check retry while manage runs: %v", err)
	}
	waitNode("api", domain.PlanNodeStatusSucceeded)
	waitNode("manage", domain.PlanNodeStatusRunning)
	if apiCalls.Load() != 1 || manageCalls.Load() != 1 || docCalls.Load() != 0 {
		t.Fatal("check retry re-executed coding, interrupted sibling, or dispatched document early")
	}
	attempts, err = store.ListNodeAttempts(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var latestCheck domain.NodeAttempt
	for _, attempt := range attempts {
		if attempt.PlanNodeID == apiNode.ID && attempt.EffectiveStepKey() == "check" && attempt.ID != oldCheck.ID {
			latestCheck = attempt
		}
	}
	var artifacts struct {
		CheckerReport domain.CheckerReport `json:"checkerReport"`
	}
	if err := json.Unmarshal([]byte(latestCheck.ArtifactsJSON), &artifacts); err != nil {
		t.Fatal(err)
	}
	if latestCheck.Status != domain.NodeStatusSucceeded || len(artifacts.CheckerReport.CommandResults) != 1 || artifacts.CheckerReport.CommandResults[0].Command != "echo latest-command" {
		t.Fatalf("retry must record and execute latest check command: %+v", artifacts.CheckerReport)
	}
	preserved, err := store.GetNodeAttempt(ctx, oldCheck.ID)
	if err != nil || preserved.ArtifactsJSON != oldCheck.ArtifactsJSON || preserved.Status != domain.NodeStatusFailed {
		t.Fatalf("original failed report changed: %v", err)
	}
	frozen, err := store.GetNodeActivation(ctx, apiNode.ActivationID)
	if err != nil || frozen.SubSOPSnapshots["backend"].Steps[1].Commands[0] != "echo frozen-command; false" {
		t.Fatalf("frozen SOP changed: %v", err)
	}
	close(releaseManage)
	waitNode("manage", domain.PlanNodeStatusSucceeded)
	waitNode("doc", domain.PlanNodeStatusSucceeded)
	waitRetriedRunReady(t, store, created.Run.ID)
	if apiCalls.Load() != 1 || manageCalls.Load() != 1 || docCalls.Load() != 1 {
		t.Fatal("expected one execution per coding package and document")
	}
}

func waitRetriedRunReady(t *testing.T, store *postgres.Store, runID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		run, err := store.GetRun(t.Context(), runID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status == domain.RunStatusReadyForAccept {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("run did not become ready for acceptance after both package retries completed")
}
