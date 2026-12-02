package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
)

func TestStoreFullLifecycle(t *testing.T) {
	ctx := context.Background()
	store := pgtest.OpenIsolated(t)

	// Built-in templates seeded automatically.
	tpls, err := store.ListWorkflowTemplates(ctx)
	if err != nil {
		t.Fatalf("list templates: %v", err)
	}
	if len(tpls) < 2 {
		t.Fatalf("expected >=2 built-in templates, got %d", len(tpls))
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	proj := domain.Project{
		ID:                 "proj-reporthub",
		Name:               "ReportHub",
		RepoPath:           t.TempDir(),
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

	if gotTask.FirstReadyForAcceptAt == nil || !gotTask.FirstReadyForAcceptAt.Equal(readyAt) {
		t.Fatal("first ready timestamp missing after task creation")
	}
	later := readyAt.Add(time.Hour)
	task.ReadyForAcceptAt = &later
	if err := store.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	gotTask, err = store.GetTask(ctx, task.ID)
	if err != nil || gotTask.FirstReadyForAcceptAt == nil || !gotTask.FirstReadyForAcceptAt.Equal(readyAt) ||
		gotTask.ReadyForAcceptAt == nil || !gotTask.ReadyForAcceptAt.Equal(later) {
		t.Fatalf("first ready timestamp changed on rework: %v", err)
	}

	// Before the first-ready column existed, handoff history survived a second delivery.
	if err := store.CreateTaskAssignmentEvent(ctx, domain.TaskAssignmentEvent{
		ID: "first-handoff", TaskID: task.ID, Reason: domain.AssignReasonReadyForAccept, CreatedAt: readyAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool().Exec(ctx, "ALTER TABLE tasks DROP COLUMN first_ready_for_accept_at"); err != nil {
		t.Fatal(err)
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

	// Upgrade a pre-runner schema with an existing local run.
	if _, err := store.Pool().Exec(ctx, "ALTER TABLE runs DROP COLUMN runner_id"); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	gotTask, err = store.GetTask(ctx, task.ID)
	if err != nil || gotTask.FirstReadyForAcceptAt == nil || !gotTask.FirstReadyForAcceptAt.Equal(readyAt) {
		t.Fatalf("historical handoff missing after upgrade: %v", err)
	}
	gotRun, err := store.GetRun(ctx, run.ID)
	if err != nil || gotRun.RunnerID != "" {
		t.Fatalf("local run runner = %q, %v", gotRun.RunnerID, err)
	}
	run.ID, run.RunnerID, run.CreatedAt = "remote-run", "runner-1", now.Add(time.Second)
	if err := store.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	gotRun, err = store.GetRun(ctx, run.ID)
	if err != nil || gotRun.RunnerID != run.RunnerID {
		t.Fatalf("created runner = %q, %v", gotRun.RunnerID, err)
	}
	run.RunnerID = "runner-2"
	if err := store.UpdateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	for _, projectID := range []string{proj.ID, ""} {
		latest, err := store.ListLatestRunsByProject(ctx, projectID)
		if err != nil || latest[task.ID].RunnerID != run.RunnerID {
			t.Fatalf("latest runner = %q, %v", latest[task.ID].RunnerID, err)
		}
	}
	runs, err := store.ListRunsByTask(ctx, task.ID)
	if err != nil || len(runs) != 2 || runs[0].RunnerID != run.RunnerID || runs[1].RunnerID != "" {
		t.Fatalf("list runs = %+v, %v", runs, err)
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

	gate := domain.HumanGate{ID: "gate", RunID: run.ID, TaskID: task.ID, AttemptID: attempt.ID, Status: domain.HumanGatePending, CreatedAt: now}
	if err := store.CreateHumanGate(ctx, gate); err != nil {
		t.Fatal(err)
	}
	progress, err := store.ListRunProgressInputs(ctx, []string{run.ID})
	if err != nil || len(progress[run.ID].HumanGates) != 1 || progress[run.ID].HumanGates[0].ID != gate.ID {
		t.Fatalf("pending gate missing from run progress: %v", err)
	}
	gate.ResolvedBy, gate.ResolvedAt, gate.Status = "reviewer", &now, domain.HumanGateResolved
	if err := store.UpdateHumanGate(ctx, gate); err != nil {
		t.Fatal(err)
	}
	resolved, err := store.GetHumanGate(ctx, gate.ID)
	if err != nil || resolved.ResolvedBy != gate.ResolvedBy {
		t.Fatalf("gate resolver missing: %v", err)
	}

	// KnowledgeItem & ContextReceipt
	kItem := domain.KnowledgeItem{
		ID:             "know-1",
		ProjectID:      proj.ID,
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

	items, err = store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{Query: "COMMIT:AB58CA3"})
	if err != nil || len(items) != 1 || items[0].ID != kItem.ID {
		t.Fatalf("evidence anchor search = %d, %v", len(items), err)
	}
	candidate := kItem
	candidate.ID, candidate.Status, candidate.Title = "duplicate", domain.KnowledgeStatusCandidate, " cors   由 NGINX 统一处理 "
	var existing interface{ ExistingKnowledgeItem() domain.KnowledgeItem }
	err = store.CreateKnowledgeItem(ctx, candidate)
	if !errors.As(err, &existing) || existing.ExistingKnowledgeItem().ID != kItem.ID {
		t.Fatalf("expected the matching active knowledge item: %v", err)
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

func TestDistillSourceBackfill(t *testing.T) {
	ctx := context.Background()
	store := pgtest.OpenIsolated(t)
	now := time.Now().UTC()
	if err := store.CreateProject(ctx, domain.Project{ID: "project", Name: "project", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTask(ctx, domain.Task{ID: "task", ProjectID: "project", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRun(ctx, domain.Run{ID: "run", ProjectID: "project", TaskID: "task", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateNodeActivation(ctx, domain.NodeActivation{ID: "activation", RunID: "run", NodeKey: "distill", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}

	for i, artifacts := range []string{`not JSON "candidateIds"`, `[]`, `{"candidateIds":{}}`, `{"candidateIds":["candidate",{},null]}`} {
		err := store.CreateNodeAttempt(ctx, domain.NodeAttempt{ID: fmt.Sprint(i), ActivationID: "activation", TaskID: "task", RunID: "run", NodeKey: "distill", Status: domain.NodeStatusSucceeded, ArtifactsJSON: artifacts, StartedAt: time.Now().UTC()})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CreateKnowledgeItem(ctx, domain.KnowledgeItem{ID: "candidate", Kind: domain.KnowledgeKindPitfall, Status: domain.KnowledgeStatusCandidate, Title: "candidate", Content: "content", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	// Recreate the upgrade boundary after inserting legacy rows into the fresh test schema.
	if _, err := store.Pool().Exec(ctx, "DELETE FROM schema_backfills WHERE name='knowledge_provenance_v1'"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		item, err := store.GetKnowledgeItem(ctx, "candidate")
		if err != nil || item.SourceTaskID != "task" || item.SourceRunID != "run" || item.SourceType != "distill" {
			t.Fatalf("backfill %+v: %v", item, err)
		}
	}
}

func TestMigrateRetiresUnusedProjectSchema(t *testing.T) {
	store := pgtest.OpenIsolated(t)
	ctx := t.Context()
	_, err := store.Pool().Exec(ctx, `ALTER TABLE projects ADD COLUMN checker_profile_ref TEXT;
		CREATE TABLE harness_sync_files (id TEXT PRIMARY KEY);
		INSERT INTO harness_sync_files VALUES ('legacy')`)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		var retired bool
		if err := store.Pool().QueryRow(ctx, `SELECT
			NOT EXISTS (SELECT FROM information_schema.columns WHERE table_schema=current_schema()
				AND table_name='projects' AND column_name='checker_profile_ref')
			AND to_regclass(current_schema() || '.harness_sync_files') IS NULL`).Scan(&retired); err != nil || !retired {
			t.Fatalf("obsolete schema remains: retired=%v, err=%v", retired, err)
		}
	}
}

func TestRunEventCursorUpgradeAndAtomicAppend(t *testing.T) {
	ctx := t.Context()
	store := pgtest.OpenIsolated(t)
	now := time.Now().UTC()
	if err := store.CreateProject(ctx, domain.Project{ID: "p", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTask(ctx, domain.Task{ID: "task", ProjectID: "p", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRun(ctx, domain.Run{ID: "r", TaskID: "task", ProjectID: "p", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool().Exec(ctx, `ALTER TABLE runs DROP COLUMN last_event_seq;
		INSERT INTO attempt_events(id, run_id, seq, type, created_at) VALUES ('old', 'r', 32, 'system', now())`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	event := domain.AttemptEvent{ID: "old", RunID: "r", Type: domain.EventTypeSystem, CreatedAt: now.Add(time.Hour)}
	if _, err := store.AppendRunEvent(ctx, event); err == nil {
		t.Fatal("duplicate event committed")
	}
	event.ID = "new"
	seq, err := store.AppendRunEvent(ctx, event)
	if err != nil || seq != 33 {
		t.Fatalf("next sequence = %d, %v", seq, err)
	}
	run, err := store.GetRun(ctx, event.RunID)
	if err != nil || run.LastEventSeq != seq {
		t.Fatalf("stored sequence = %d, %v", run.LastEventSeq, err)
	}
	replay, err := store.ListRunEventsAfterID(ctx, event.RunID, "old")
	if err != nil || len(replay) != 1 || replay[0].ID != event.ID || replay[0].AttemptID != "" {
		t.Fatalf("expected the run-level event during UUID replay, got %v, %v", replay, err)
	}
}

func TestUserRunnerTokenLifecycle(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	now := time.Now().UTC()
	owner := domain.User{ID: "owner", Username: "owner", DisplayName: "Runner owner", Role: domain.UserRoleAdmin, CreatedAt: now, UpdatedAt: now}
	other := domain.User{ID: "other", Username: "other", Role: domain.UserRoleMember, CreatedAt: now, UpdatedAt: now}
	for _, u := range []domain.User{owner, other} {
		if err := store.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	issue := func(u domain.User, label string) (string, domain.RunnerToken) {
		t.Helper()
		raw, tok, err := domain.NewRunnerToken(u.ID, label)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.CreateRunnerToken(ctx, tok); err != nil {
			t.Fatal(err)
		}
		return raw, tok
	}
	raw, tok := issue(owner, "first")
	otherRaw, _ := issue(other, "other")
	u, auth, err := store.AuthenticateRunnerToken(ctx, raw)
	if err != nil || u.ID != owner.ID || u.Role != owner.Role || u.DisplayName != owner.DisplayName ||
		auth.UserID != owner.ID || auth.TokenSHA256 != tok.TokenSHA256 || auth.Label != tok.Label {
		t.Fatalf("incorrect runner identity: %v", err)
	}
	for _, invalid := range []string{"", tok.TokenPrefix, tok.TokenSHA256} {
		if _, _, err := store.AuthenticateRunnerToken(ctx, invalid); !errors.Is(err, repo.ErrNotFound) {
			t.Fatalf("display metadata authenticated: %v", err)
		}
	}
	for _, key := range []string{tok.TokenPrefix, tok.TokenSHA256} {
		if err := store.RevokeRunnerToken(ctx, other.ID, key); !errors.Is(err, repo.ErrNotFound) {
			t.Fatalf("cross-user revocation: %v", err)
		}
	}
	if err := store.RevokeRunnerToken(ctx, owner.ID, tok.TokenPrefix); err != nil {
		t.Fatal(err)
	}
	secondRaw, second := issue(owner, "second")
	if err := store.RevokeRunnerToken(ctx, owner.ID, second.TokenSHA256); err != nil {
		t.Fatal(err)
	}
	thirdRaw, _ := issue(owner, "third")
	owner.Disabled = true
	if err := store.UpdateUser(ctx, owner); err != nil {
		t.Fatal(err)
	}
	_, disabledToken, err := domain.NewRunnerToken(owner.ID, "disabled")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRunnerToken(ctx, disabledToken); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("disabled user issued a token: %v", err)
	}
	if _, _, err := store.AuthenticateRunnerToken(ctx, thirdRaw); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("disabled user authenticated: %v", err)
	}
	owner.Disabled = false
	if err := store.UpdateUser(ctx, owner); err != nil {
		t.Fatal(err)
	}
	for _, revoked := range []string{raw, secondRaw, thirdRaw} {
		if _, _, err := store.AuthenticateRunnerToken(ctx, revoked); !errors.Is(err, repo.ErrNotFound) {
			t.Fatalf("revoked token authenticated: %v", err)
		}
	}
	list, err := store.ListRunnerTokensByUser(ctx, owner.ID)
	if err != nil || len(list) != 3 {
		t.Fatalf("owner token count = %d, %v", len(list), err)
	}
	for _, entry := range list {
		if entry.UserID != owner.ID || entry.RevokedAt == nil {
			t.Fatal("incorrect token owner or revocation state")
		}
	}
	if _, _, err := store.AuthenticateRunnerToken(ctx, otherRaw); err != nil {
		t.Fatalf("other user's token revoked: %v", err)
	}
}
