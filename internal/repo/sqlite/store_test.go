package sqlite_test

import (
	"context"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/sqlite"
)

func TestStoreFullLifecycle(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer store.Close()

	// Built-in templates seeded automatically.
	tpls, err := store.ListWorkflowTemplates(ctx)
	if err != nil {
		t.Fatalf("list templates: %v", err)
	}
	if len(tpls) < 2 {
		t.Fatalf("expected >=2 built-in templates, got %d", len(tpls))
	}

	now := time.Now().UTC()
	proj := domain.Project{
		ID:                 "proj-reporthub",
		Name:               "ReportHub",
		RepoPath:           "/Users/scwen/ReportExcel/reportHub-api",
		DefaultWorkflowID:  domain.TemplateIDStandardDelivery,
		DefaultModelAlias:  "implementer",
		PreviewURLTemplate: "http://localhost:8080/preview",
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatalf("create project: %v", err)
	}
	gotProj, err := store.GetProject(ctx, proj.ID)
	if err != nil || gotProj.Name != "ReportHub" {
		t.Fatalf("get project mismatch: %+v err=%v", gotProj, err)
	}

	readyAt := now.Add(5 * time.Minute)
	acceptedAt := now.Add(10 * time.Minute)
	task := domain.Task{
		ID:               "task-1",
		ProjectID:        proj.ID,
		Title:            "修复分页空数组异常",
		BusinessSymptom:  "上游返回 data:[] 时前端翻页报错",
		AgreementVersion: 1,
		Agreement: domain.WorkAgreement{
			Version: 1,
			Summary: "兼容 data:[] 返回",
			ACs: []domain.AcceptanceCriterion{
				{ID: "AC-1", Text: "data=[] 不抛异常", Source: "original", Confirmed: true, AddedInVersion: 1, UpdatedInVersion: 1},
			},
			UpdatedAt: now,
		},
		Status:           domain.TaskStatusDraft,
		CreatedAt:        now,
		ReadyForAcceptAt: &readyAt,
		AcceptedAt:       &acceptedAt,
		UpdatedAt:        now,
	}
	if err := store.CreateTask(ctx, task); err != nil {
		t.Fatalf("create task: %v", err)
	}
	gotTask, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	if gotTask.AgreementVersion != 1 || gotTask.ReadyForAcceptAt == nil || gotTask.AcceptedAt == nil {
		t.Fatalf("task timestamps/version not persisted: %+v", gotTask)
	}

	// Run + NodeActivation(branchKey) + NodeAttempt(agreementVersion, headCommit)
	tpl := domain.StandardDeliveryTemplate()
	run := domain.Run{
		ID:                 "run-1",
		TaskID:             task.ID,
		ProjectID:          proj.ID,
		WorkflowTemplateID: tpl.ID,
		TemplateSnapshot:   tpl,
		WorkspacePath:      proj.RepoPath,
		CurrentHeadCommit:  "abc12345",
		Status:             domain.RunStatusRunning,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := store.CreateRun(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}

	act := domain.NodeActivation{
		ID:            "act-1",
		RunID:         run.ID,
		NodeKey:       "implement",
		BranchKey:     "backend-api",
		WorkspacePath: proj.RepoPath,
		Round:         1,
		Status:        domain.NodeStatusRunning,
		TriggeredBy:   "initial",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := store.CreateNodeActivation(ctx, act); err != nil {
		t.Fatalf("create activation: %v", err)
	}

	attempt := domain.NodeAttempt{
		ID:               "att-1",
		ActivationID:     act.ID,
		RunID:            run.ID,
		TaskID:           task.ID,
		NodeKey:          "implement",
		AttemptNumber:    1,
		AgreementVersion: 1,
		HeadCommit:       "abc12345",
		ModelAlias:       "implementer",
		ResolvedProvider: "codebuddy",
		ResolvedModel:    "glm-5.3",
		Status:           domain.NodeStatusSucceeded,
		StartedAt:        now,
	}
	if err := store.CreateNodeAttempt(ctx, attempt); err != nil {
		t.Fatalf("create attempt: %v", err)
	}

	// KnowledgeItem & ContextReceipt
	kItem := domain.KnowledgeItem{
		ID:             "know-1",
		ProjectID:      proj.ID,
		Repo:           "reportHub-api",
		Tags:           []string{"cors", "nginx"},
		Kind:           domain.KnowledgeKindPitfall,
		Title:          "CORS 由 nginx 统一处理",
		Content:        "后端服务不要重复添加 CorsConfig，避免重复头冲突",
		EvidenceAnchor: "commit:ab58ca3",
		Confidence:     0.95,
		TTLDays:        180,
		Status:         domain.KnowledgeStatusActive,
		Version:        1,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := store.CreateKnowledgeItem(ctx, kItem); err != nil {
		t.Fatalf("create knowledge: %v", err)
	}
	items, err := store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{ProjectID: proj.ID, Tags: []string{"cors"}})
	if err != nil || len(items) != 1 {
		t.Fatalf("list knowledge failed: len=%d err=%v", len(items), err)
	}

	cr := domain.ContextReceipt{
		ID:        "cr-1",
		TaskID:    task.ID,
		RunID:     run.ID,
		AttemptID: attempt.ID,
		NodeKey:   "clarify",
		InjectedItems: []domain.InjectedKnowledgeRef{
			{KnowledgeItemID: kItem.ID, Version: 1, Title: kItem.Title, Kind: kItem.Kind},
		},
		CreatedAt: now,
	}
	if err := store.CreateContextReceipt(ctx, cr); err != nil {
		t.Fatalf("create context receipt: %v", err)
	}
	crs, err := store.ListContextReceiptsByRun(ctx, run.ID)
	if err != nil || len(crs) != 1 || len(crs[0].InjectedItems) != 1 {
		t.Fatalf("list context receipts mismatch: %+v err=%v", crs, err)
	}

	// BreakpointEvent
	if err := store.AppendBreakpointEvent(ctx, domain.BreakpointEvent{
		ID:        "bp-1",
		TaskID:    task.ID,
		RunID:     run.ID,
		NodeKey:   "clarify",
		Kind:      domain.BreakpointWaitingHuman,
		Summary:   "等待上游样例确认",
		CreatedAt: now,
	}); err != nil {
		t.Fatalf("append breakpoint: %v", err)
	}
	bps, err := store.ListBreakpointEvents(ctx, task.ID)
	if err != nil || len(bps) != 1 {
		t.Fatalf("list breakpoints mismatch: %+v err=%v", bps, err)
	}
}
