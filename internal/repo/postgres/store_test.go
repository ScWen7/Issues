package postgres_test

import (
	"errors"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
)

func TestStoreCoreLifecycleAndRollback(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	now := time.Now().UTC().Truncate(time.Microsecond)

	templates, err := store.ListWorkflowTemplates(ctx)
	if err != nil || len(templates) == 0 {
		t.Fatalf("seeded templates missing: len=%d err=%v", len(templates), err)
	}

	proj := domain.Project{
		ID:                "proj-core",
		Name:              "Core Project",
		RepoPath:          "/tmp/proj-core",
		DefaultWorkflowID: templates[0].ID,
		DefaultModelAlias: "fast",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatalf("create project: %v", err)
	}
	gotProj, err := store.GetProject(ctx, proj.ID)
	if err != nil || gotProj.ID != proj.ID {
		t.Fatalf("get project: %+v, %v", gotProj, err)
	}

	task := domain.Task{
		ID:               "task-core",
		ProjectID:        proj.ID,
		Title:            "Pagination fix",
		BusinessSymptom:  "Empty array throws",
		AgreementVersion: 1,
		Agreement: domain.WorkAgreement{
			Version: 1,
			Summary: "Handle empty array",
			ACs: []domain.AcceptanceCriterion{
				{ID: "AC-1", Text: "data=[] works", Source: "original", Confirmed: true, AddedInVersion: 1, UpdatedInVersion: 1},
			},
			UpdatedAt: now,
		},
		Status:    domain.TaskStatusDraft,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.CreateTask(ctx, task); err != nil {
		t.Fatalf("create task: %v", err)
	}
	gotTask, err := store.GetTask(ctx, task.ID)
	if err != nil || gotTask.AgreementVersion != 1 {
		t.Fatalf("get task: %+v, %v", gotTask, err)
	}

	run := domain.Run{
		ID:                 "run-core",
		TaskID:             task.ID,
		ProjectID:          proj.ID,
		RunnerID:           "runner-1",
		WorkflowTemplateID: templates[0].ID,
		TemplateSnapshot:   templates[0],
		WorkspacePath:      proj.RepoPath,
		Status:             domain.RunStatusRunning,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := store.CreateRun(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	gotRun, err := store.GetRun(ctx, run.ID)
	if err != nil || gotRun.RunnerID != "runner-1" {
		t.Fatalf("get run: %+v, %v", gotRun, err)
	}

	seq1, err := store.AppendRunEvent(ctx, domain.AttemptEvent{
		ID:          "ev-1",
		RunID:       run.ID,
		Type:        domain.EventTypeSystem,
		PayloadJSON: `{"msg":"one"}`,
		CreatedAt:   now,
	})
	if err != nil || seq1 != 1 {
		t.Fatalf("append ev-1: seq=%d err=%v", seq1, err)
	}
	seq2, err := store.AppendRunEvent(ctx, domain.AttemptEvent{
		ID:          "ev-2",
		RunID:       run.ID,
		Type:        domain.EventTypeStdout,
		PayloadJSON: `{"msg":"two"}`,
		CreatedAt:   now.Add(time.Millisecond),
	})
	if err != nil || seq2 != 2 {
		t.Fatalf("append ev-2: seq=%d err=%v", seq2, err)
	}
	after, err := store.ListRunEventsAfterID(ctx, run.ID, "ev-1")
	if err != nil || len(after) != 1 || after[0].ID != "ev-2" {
		t.Fatalf("cursor replay failed: %+v, %v", after, err)
	}
	replay, err := store.ListRunEventsAfterID(ctx, run.ID, "missing-cursor")
	if err != nil || len(replay) != 2 {
		t.Fatalf("missing-cursor full replay failed: len=%d err=%v", len(replay), err)
	}

	sentinel := errors.New("abort tx")
	err = store.WithTransaction(ctx, func(tx repo.Store) error {
		if err := tx.CreateProject(ctx, domain.Project{
			ID:                "proj-rollback",
			Name:              "Rollback",
			RepoPath:          "/tmp/proj-rollback",
			DefaultWorkflowID: templates[0].ID,
			DefaultModelAlias: "fast",
			CreatedAt:         now,
			UpdatedAt:         now,
		}); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("WithTransaction err = %v, want %v", err, sentinel)
	}
	if _, err := store.GetProject(ctx, "proj-rollback"); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("rolled-back project persisted: err=%v", err)
	}
}

func TestStoreUserSessionAndRunnerTokenLifecycle(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	now := time.Now().UTC().Truncate(time.Microsecond)

	u := domain.User{
		ID:           "user-1",
		Username:     "Alice",
		DisplayName:  "Alice",
		Role:         domain.UserRoleMember,
		PasswordHash: "pbkdf2:hash",
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := store.CreateUser(ctx, u); err != nil {
		t.Fatalf("create user: %v", err)
	}

	sess := domain.UserSession{
		TokenHash:  "sess-hash-1",
		UserID:     u.ID,
		ExpiresAt:  now.Add(time.Hour),
		CreatedAt:  now,
		LastSeenAt: now,
	}
	if err := store.CreateUserSession(ctx, sess); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if got, err := store.GetUserSession(ctx, sess.TokenHash); err != nil || got.UserID != u.ID {
		t.Fatalf("get session: %+v, %v", got, err)
	}
	if err := store.DeleteUserSession(ctx, sess.TokenHash); err != nil {
		t.Fatalf("delete session: %v", err)
	}
	if _, err := store.GetUserSession(ctx, sess.TokenHash); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("deleted session still present: err=%v", err)
	}

	raw1, tok1, err := domain.NewRunnerToken(u.ID, "laptop")
	if err != nil {
		t.Fatal(err)
	}
	raw2, tok2, err := domain.NewRunnerToken(u.ID, "desktop")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRunnerToken(ctx, tok1); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRunnerToken(ctx, tok2); err != nil {
		t.Fatal(err)
	}
	if list, err := store.ListRunnerTokensByUser(ctx, u.ID); err != nil || len(list) != 2 {
		t.Fatalf("list runner tokens: len=%d err=%v", len(list), err)
	}
	gotU, gotTok, err := store.AuthenticateRunnerToken(ctx, raw1)
	if err != nil || gotU.ID != u.ID || gotTok.TokenPrefix != tok1.TokenPrefix {
		t.Fatalf("authenticate token 1: user=%q tok=%q err=%v", gotU.ID, gotTok.TokenPrefix, err)
	}

	if err := store.RevokeRunnerToken(ctx, u.ID, tok1.TokenPrefix); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AuthenticateRunnerToken(ctx, raw1); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("revoked token 1 still valid: err=%v", err)
	}

	u.Disabled = true
	u.UpdatedAt = now.Add(time.Second)
	if err := store.UpdateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AuthenticateRunnerToken(ctx, raw2); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("disabling user did not revoke token 2: err=%v", err)
	}
	_, tok3, err := domain.NewRunnerToken(u.ID, "blocked")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRunnerToken(ctx, tok3); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("disabled user issued token: err=%v", err)
	}

	u.Disabled = false
	u.UpdatedAt = now.Add(2 * time.Second)
	if err := store.UpdateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AuthenticateRunnerToken(ctx, raw2); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("re-enabling user revived old token 2: err=%v", err)
	}
}

func TestStoreHarnessAndStageSOP(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	now := time.Now().UTC().Truncate(time.Microsecond)

	proj := domain.Project{
		ID:                "proj-hs",
		Name:              "Harness & SOP",
		RepoPath:          "/tmp/proj-hs",
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "fast",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	bundle, sha, err := domain.CanonicalizeHarnessBundle(domain.HarnessKindSkill, domain.HarnessBundle{
		Files: []domain.HarnessFile{{Path: domain.HarnessSkillEntryFile, Content: "# Go Check\nRun go test."}},
	})
	if err != nil {
		t.Fatal(err)
	}
	asset := domain.HarnessAsset{
		ID:          "asset-1",
		ProjectID:   proj.ID,
		Kind:        domain.HarnessKindSkill,
		Slug:        "go-check",
		Name:        "Go Check",
		DraftBundle: bundle,
		DraftSHA256: sha,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := store.CreateHarnessAsset(ctx, asset); err != nil {
		t.Fatal(err)
	}
	pub, ver, changed, err := store.PublishHarnessAsset(ctx, asset.ID, "initial", "ver-1", now.UnixNano())
	if err != nil || !changed || pub.PublishedVersionID != "ver-1" || ver.VersionNo != 1 {
		t.Fatalf("publish asset: pub=%+v ver=%+v changed=%v err=%v", pub, ver, changed, err)
	}
	if gotVer, err := store.GetHarnessVersion(ctx, ver.ID); err != nil || gotVer.ContentSHA256 != sha {
		t.Fatalf("get harness version: %+v, %v", gotVer, err)
	}
	binding := domain.HarnessBinding{
		ID:        "bind-1",
		ProjectID: proj.ID,
		AssetID:   asset.ID,
		StageKey:  domain.StageImplement,
		Mode:      domain.HarnessModePinned,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.CreateHarnessBinding(ctx, binding); err != nil {
		t.Fatal(err)
	}
	if bindings, err := store.ListHarnessBindings(ctx, repo.HarnessBindingFilter{ProjectID: proj.ID, IncludeTeamDefaults: true}); err != nil || len(bindings) != 1 || bindings[0].ID != binding.ID {
		t.Fatalf("list harness bindings: %+v, %v", bindings, err)
	}
	if err := store.DeleteHarnessBinding(ctx, binding.ID); err != nil {
		t.Fatal(err)
	}

	sop := domain.StageSOP{
		ID:        domain.ProjectStageSOPID(proj.ID, domain.StageImplement),
		ProjectID: proj.ID,
		StageKey:  domain.StageImplement,
		SOPKey:    domain.SOPKeyDefault,
		Name:      "Project Impl",
		Steps:     []domain.StepSpec{{Key: "impl", Name: "Impl", Kind: domain.StepKindAgent}},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}
	if gotSOP, err := store.GetStageSOP(ctx, proj.ID, domain.StageImplement); err != nil || gotSOP.Name != "Project Impl" {
		t.Fatalf("get stage sop: %+v, %v", gotSOP, err)
	}
	if err := store.DeleteStageSOP(ctx, proj.ID, domain.StageImplement); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetStageSOP(ctx, proj.ID, domain.StageImplement); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("deleted stage sop still returned: err=%v", err)
	}
}
