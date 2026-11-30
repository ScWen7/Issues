package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
)

func TestStageSOPPersistenceAndActivationStale(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	// 1. Platform default StageSOPs are automatically seeded for clarify/plan/implement.
	defaults, err := store.ListStageSOPs(ctx, "")
	if err != nil {
		t.Fatalf("list default stage sops: %v", err)
	}
	if len(defaults) != 3 {
		t.Fatalf("expected 3 seeded default stage SOPs, got %d: %+v", len(defaults), defaults)
	}

	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "proj-sop",
		Name:              "StageSOPTest",
		RepoPath:          t.TempDir(),
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	// 2. Project override CRUD + global default delete guard.
	override := domain.StageSOP{
		ID:        domain.ProjectStageSOPID(proj.ID, domain.StageImplement),
		ProjectID: proj.ID,
		StageKey:  domain.StageImplement,
		Name:      "定制实现 SOP",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "go-test", Name: "Go 单测", Kind: domain.StepKindCheck, Commands: []string{"go test ./..."}},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.UpsertStageSOP(ctx, override); err != nil {
		t.Fatalf("upsert stage sop: %v", err)
	}
	got, err := store.GetStageSOP(ctx, proj.ID, domain.StageImplement)
	if err != nil || len(got.Steps) != 2 || got.Steps[1].Key != "go-test" {
		t.Fatalf("get project stage sop mismatch: %+v err=%v", got, err)
	}
	listForProj, err := store.ListStageSOPs(ctx, proj.ID)
	if err != nil || len(listForProj) != 4 || listForProj[0].ProjectID != proj.ID {
		t.Fatalf("expected project override first + 3 defaults, got %+v err=%v", listForProj, err)
	}
	if err := store.DeleteStageSOP(ctx, "", domain.StageImplement); err == nil {
		t.Fatalf("expected deleting global default stage SOP to fail")
	}

	// 3. FlowSnapshot, Activation.SOPSnapshot, Attempt stage/step fields, and MarkAttemptsStaleByActivation.
	task := domain.Task{
		ID:               "task-sop",
		ProjectID:        proj.ID,
		Title:            "测试分层持久化",
		AgreementVersion: 1,
		Agreement:        domain.WorkAgreement{Version: 1, UpdatedAt: now},
		Status:           domain.TaskStatusImplementing,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := store.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	flow, _ := domain.DeliveryFlowByID(domain.TemplateIDStandardDelivery)
	tpl := domain.StandardDeliveryTemplate()
	run := domain.Run{
		ID:                 "run-sop",
		TaskID:             task.ID,
		ProjectID:          proj.ID,
		WorkflowTemplateID: tpl.ID,
		TemplateSnapshot:   tpl,
		FlowSnapshot:       &flow,
		WorkspacePath:      proj.RepoPath,
		Status:             domain.RunStatusRunning,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := store.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	gotRun, err := store.GetRun(ctx, run.ID)
	if err != nil || gotRun.FlowSnapshot == nil || len(gotRun.FlowSnapshot.Stages) != 4 || !gotRun.FlowSnapshot.DistillAfterAccept {
		t.Fatalf("expected FlowSnapshot persisted cleanly, got %+v err=%v", gotRun.FlowSnapshot, err)
	}

	act := domain.NodeActivation{
		ID:            "act-impl-1",
		RunID:         run.ID,
		NodeKey:       "implement",
		StageKey:      domain.StageImplement,
		SOPSnapshot:   &override,
		BranchKey:     "main",
		WorkspacePath: proj.RepoPath,
		Round:         1,
		Status:        domain.NodeStatusRunning,
		TriggeredBy:   "edge",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := store.CreateNodeActivation(ctx, act); err != nil {
		t.Fatal(err)
	}
	gotAct, err := store.GetNodeActivation(ctx, act.ID)
	if err != nil || gotAct.StageKey != domain.StageImplement || gotAct.SOPSnapshot == nil || len(gotAct.SOPSnapshot.Steps) != 2 {
		t.Fatalf("expected StageActivation with SOPSnapshot, got %+v err=%v", gotAct, err)
	}

	att1 := domain.NodeAttempt{
		ID: "att-step1", ActivationID: act.ID, RunID: run.ID, TaskID: task.ID,
		NodeKey: "implement", StageKey: domain.StageImplement, StepKey: "implement", StepKind: domain.StepKindAgent,
		AttemptNumber: 1, AgreementVersion: 1, Status: domain.NodeStatusSucceeded, StartedAt: now,
	}
	att2 := domain.NodeAttempt{
		ID: "att-step2", ActivationID: act.ID, RunID: run.ID, TaskID: task.ID,
		NodeKey: "go-test", StageKey: domain.StageImplement, StepKey: "go-test", StepKind: domain.StepKindCheck,
		AttemptNumber: 1, AgreementVersion: 1, Status: domain.NodeStatusSucceeded, StartedAt: now.Add(time.Second),
	}
	if err := store.CreateNodeAttempt(ctx, att1); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateNodeAttempt(ctx, att2); err != nil {
		t.Fatal(err)
	}

	if err := store.MarkAttemptsStaleByActivation(ctx, act.ID, []string{"go-test"}, "上游步骤重跑"); err != nil {
		t.Fatal(err)
	}
	gotAtt1, _ := store.GetNodeAttempt(ctx, att1.ID)
	gotAtt2, _ := store.GetNodeAttempt(ctx, att2.ID)
	if gotAtt1.Stale || !gotAtt2.Stale || gotAtt2.StaleReason != "上游步骤重跑" {
		t.Fatalf("expected only go-test attempt stale inside activation: att1.Stale=%v att2.Stale=%v reason=%q", gotAtt1.Stale, gotAtt2.Stale, gotAtt2.StaleReason)
	}
	// Calling MarkAttemptsStaleByActivation with a newer reason must refresh already-stale reason without touching fresh steps.
	if err := store.MarkAttemptsStaleByActivation(ctx, act.ID, []string{"go-test"}, "整阶段重置"); err != nil {
		t.Fatal(err)
	}
	gotAtt1, _ = store.GetNodeAttempt(ctx, att1.ID)
	gotAtt2, _ = store.GetNodeAttempt(ctx, att2.ID)
	if gotAtt1.Stale || !gotAtt2.Stale || gotAtt2.StaleReason != "整阶段重置" {
		t.Fatalf("expected stale reason refreshed for go-test and att1 still fresh: att1.Stale=%v att2.Stale=%v reason=%q", gotAtt1.Stale, gotAtt2.Stale, gotAtt2.StaleReason)
	}

	if err := store.DeleteStageSOP(ctx, proj.ID, domain.StageImplement); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetStageSOP(ctx, proj.ID, domain.StageImplement); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete override, got %v", err)
	}
}

func TestStageSOPDefaultKeyMultiSubSOPAndPlanNodes(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	proj := domain.Project{
		ID:                   "proj-m2",
		Name:                 "MultiSubSOP",
		RepoPath:             t.TempDir(),
		DefaultWorkflowID:    domain.TemplateIDStandardDelivery,
		DefaultModelAlias:    "implementer",
		ImplementMaxParallel: 3,
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	gotProj, err := store.GetProject(ctx, proj.ID)
	if err != nil || gotProj.EffectiveImplementMaxParallel() != 3 {
		t.Fatalf("expected ImplementMaxParallel=3 persisted, got %+v err=%v", gotProj, err)
	}

	if err := store.UpsertStageSOP(ctx, domain.StageSOP{
		ID: "sop-legacy-proj-implement", ProjectID: proj.ID, StageKey: domain.StageImplement,
		Name: "Legacy Implement", Description: "old row",
		Steps:     []domain.StepSpec{{Key: "implement", Name: "编码", Kind: domain.StepKindAgent}},
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	legacyRow, err := store.GetStageSOP(ctx, proj.ID, domain.StageImplement)
	if err != nil || legacyRow.EffectiveSOPKey() != domain.SOPKeyDefault || legacyRow.Name != "Legacy Implement" {
		t.Fatalf("expected default SOP row with sop_key=default, got %+v err=%v", legacyRow, err)
	}

	// 3. Upsert named sub-SOP + _final_gate alongside default; DeleteStageSOP preserves named sub-SOPs.
	backendSOP := domain.StageSOP{
		ProjectID:  proj.ID,
		StageKey:   domain.StageImplement,
		SOPKey:     "backend",
		WhenToUse:  "Go API 修改",
		TargetRepo: "backend",
		Name:       "后端开发模板",
		Steps:      []domain.StepSpec{{Key: "implement", Name: "后端编码", Kind: domain.StepKindAgent, GateTool: "submit_implement_result"}},
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	finalGate := domain.StageSOP{
		ProjectID: proj.ID,
		StageKey:  domain.StageImplement,
		SOPKey:    domain.SOPKeyFinalGate,
		Name:      "最终集成门禁",
		Steps:     []domain.StepSpec{{Key: "e2e", Name: "集成检查", Kind: domain.StepKindCheck, Commands: []string{"true"}}},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.UpsertStageSOP(ctx, backendSOP); err != nil {
		t.Fatalf("upsert backend sub-SOP: %v", err)
	}
	if err := store.UpsertStageSOP(ctx, finalGate); err != nil {
		t.Fatalf("upsert _final_gate: %v", err)
	}

	stageList, err := store.ListStageSOPsByStage(ctx, proj.ID, domain.StageImplement)
	if err != nil || len(stageList) != 3 {
		t.Fatalf("expected 3 implement SOPs (default, backend, _final_gate), got %d: %+v err=%v", len(stageList), stageList, err)
	}

	// Delete default only -> backend & _final_gate must survive.
	if err := store.DeleteStageSOP(ctx, proj.ID, domain.StageImplement); err != nil {
		t.Fatal(err)
	}
	gotBackend, err := store.GetStageSOPByKey(ctx, proj.ID, domain.StageImplement, "backend")
	if err != nil || gotBackend.TargetRepo != "backend" || gotBackend.WhenToUse != "Go API 修改" {
		t.Fatalf("expected backend sub-SOP preserved after DeleteStageSOP default, got %+v err=%v", gotBackend, err)
	}

	// 4. ExecutionPlan snapshot, StagePlanNode CRUD, MarkAttemptsStaleByPlanNode, and cascade delete.
	task := domain.Task{
		ID: "task-m2", ProjectID: proj.ID, Title: "DAG Persistence", AgreementVersion: 1,
		Agreement: domain.WorkAgreement{Version: 1, UpdatedAt: now}, Status: domain.TaskStatusImplementing,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := store.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	tpl := domain.StandardDeliveryTemplate()
	flow, _ := domain.DeliveryFlowByID(domain.TemplateIDStandardDelivery)
	run := domain.Run{
		ID: "run-m2", TaskID: task.ID, ProjectID: proj.ID, WorkflowTemplateID: tpl.ID,
		TemplateSnapshot: tpl, FlowSnapshot: &flow, WorkspacePath: proj.RepoPath,
		RepoWorkspaces: map[string]domain.RepoWorkspace{
			"backend": {RepoKey: "backend", RepoPath: proj.RepoPath, WorkspacePath: proj.RepoPath, Branch: "main"},
		},
		Status: domain.RunStatusRunning, CreatedAt: now, UpdatedAt: now,
	}
	if err := store.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	plan := &domain.ExecutionPlan{
		Version: 1,
		Summary: "DAG 测试",
		Nodes:   []domain.PlanNodeSpec{{ID: "be", Title: "后端", SOPKey: "backend", Objective: "实现接口"}},
	}
	act := domain.NodeActivation{
		ID: "act-m2", RunID: run.ID, NodeKey: "implement", StageKey: domain.StageImplement,
		ExecutionPlan:   plan,
		SubSOPSnapshots: map[string]domain.StageSOP{"backend": gotBackend},
		BranchKey:       "main", WorkspacePath: proj.RepoPath, Round: 1,
		Status: domain.NodeStatusRunning, TriggeredBy: "edge", CreatedAt: now, UpdatedAt: now,
	}
	if err := store.CreateNodeActivation(ctx, act); err != nil {
		t.Fatal(err)
	}

	pn1 := domain.StagePlanNode{
		ID: "pn-be", ActivationID: act.ID, RunID: run.ID, StageKey: domain.StageImplement,
		NodeKey: "be", Spec: plan.Nodes[0], BatchIndex: 0, Status: domain.PlanNodeStatusPending,
		CreatedAt: now, UpdatedAt: now,
	}
	pn2 := domain.StagePlanNode{
		ID: "pn-fe", ActivationID: act.ID, RunID: run.ID, StageKey: domain.StageImplement,
		NodeKey: "fe", Spec: domain.PlanNodeSpec{ID: "fe", Title: "前端", SOPKey: "default"}, BatchIndex: 0,
		Status: domain.PlanNodeStatusSucceeded, CreatedAt: now, UpdatedAt: now,
	}
	if err := store.CreateStagePlanNode(ctx, pn1); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateStagePlanNode(ctx, pn2); err != nil {
		t.Fatal(err)
	}
	pn1.Status = domain.PlanNodeStatusSucceeded
	pn1.PassCount = 1
	pn1.PassHistory = []domain.NodePassRecord{{Pass: 1, Status: domain.PlanNodeStatusSucceeded, StartedAt: now, EndedAt: now}}
	pn1.OutputJSON = `{"verdict":"pass"}`
	if err := store.UpdateStagePlanNode(ctx, pn1); err != nil {
		t.Fatal(err)
	}

	// PlanNodeID isolation for stale marking: marking pn-be must NOT mark pn-fe attempts stale.
	attBe := domain.NodeAttempt{
		ID: "att-be", ActivationID: act.ID, RunID: run.ID, TaskID: task.ID,
		NodeKey: "implement", StageKey: domain.StageImplement, PlanNodeID: pn1.ID,
		StepKey: "implement", StepKind: domain.StepKindAgent, AttemptNumber: 1, AgreementVersion: 1,
		Status: domain.NodeStatusSucceeded, StartedAt: now,
	}
	attFe := domain.NodeAttempt{
		ID: "att-fe", ActivationID: act.ID, RunID: run.ID, TaskID: task.ID,
		NodeKey: "implement", StageKey: domain.StageImplement, PlanNodeID: pn2.ID,
		StepKey: "implement", StepKind: domain.StepKindAgent, AttemptNumber: 1, AgreementVersion: 1,
		Status: domain.NodeStatusSucceeded, StartedAt: now,
	}
	if err := store.CreateNodeAttempt(ctx, attBe); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateNodeAttempt(ctx, attFe); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkAttemptsStaleByPlanNode(ctx, act.ID, pn1.ID, "loop pass 2"); err != nil {
		t.Fatal(err)
	}
	gotAttBe, _ := store.GetNodeAttempt(ctx, attBe.ID)
	gotAttFe, _ := store.GetNodeAttempt(ctx, attFe.ID)
	if !gotAttBe.Stale || gotAttBe.StaleReason != "loop pass 2" || gotAttFe.Stale {
		t.Fatalf("expected only pn-be attempt marked stale: be=%v (%q) fe=%v", gotAttBe.Stale, gotAttBe.StaleReason, gotAttFe.Stale)
	}
	// Re-marking an already-stale plan node must refresh its stale_reason without touching pn-fe.
	if err := store.MarkAttemptsStaleByPlanNode(ctx, act.ID, pn1.ID, "局部重试工作包 pn-be"); err != nil {
		t.Fatal(err)
	}
	gotAttBe, _ = store.GetNodeAttempt(ctx, attBe.ID)
	gotAttFe, _ = store.GetNodeAttempt(ctx, attFe.ID)
	if !gotAttBe.Stale || gotAttBe.StaleReason != "局部重试工作包 pn-be" || gotAttFe.Stale {
		t.Fatalf("expected pn-be stale_reason refreshed without marking pn-fe stale: be=%v (%q) fe=%v", gotAttBe.Stale, gotAttBe.StaleReason, gotAttFe.Stale)
	}

	receipt := domain.DeliveryReceipt{
		ID:               "rcpt-batch-1",
		TaskID:           task.ID,
		RunID:            run.ID,
		AttemptID:        attBe.ID,
		AgreementVersion: 1,
		ReviewSummary:    "含人工放行记录",
		CheckerPassed:    true,
		WaivedReviews: []domain.WaivedReviewRecord{{
			PlanNodeKey:    "be",
			StepKey:        "review",
			Reason:         "单测全绿，P2转下期",
			WaivedBy:       "scwen",
			WaivedAt:       now,
			BlockingIssues: []string{"[P2] 日志补充"},
		}},
		CreatedAt: now,
	}
	if err := store.CreateDeliveryReceipt(ctx, receipt); err != nil {
		t.Fatal(err)
	}

	batchData, err := store.ListRunProgressInputs(ctx, []string{run.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(batchData[run.ID].PlanNodes) != 2 || len(batchData[run.ID].Activations[0].SubSOPSnapshots) != 1 || len(batchData[run.ID].Receipts) != 1 || len(batchData[run.ID].Receipts[0].WaivedReviews) != 1 {
		t.Fatalf("expected batch progress inputs with 2 PlanNodes, SubSOPSnapshots, and 1 receipt with WaivedReviews, got %+v", batchData[run.ID])
	}

	// DeleteTaskCascade must delete stage_plan_nodes cleanly too.
	if err := store.DeleteTaskCascade(ctx, task.ID); err != nil {
		t.Fatalf("cascade delete failed: %v", err)
	}
	leftNodes, err := store.ListStagePlanNodesByRun(ctx, run.ID)
	if err != nil || len(leftNodes) != 0 {
		t.Fatalf("expected 0 plan nodes after cascade delete, got %d err=%v", len(leftNodes), err)
	}
}
