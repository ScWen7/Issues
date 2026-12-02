package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
