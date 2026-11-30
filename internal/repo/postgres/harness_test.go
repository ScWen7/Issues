package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
)

func TestHarnessPersistencePublishAndActivationSnapshot(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	bundleV1, shaV1, err := domain.CanonicalizeHarnessBundle(domain.HarnessKindRule, domain.HarnessBundle{
		Files: []domain.HarnessFile{{Path: domain.HarnessRuleEntryFile, Content: "# Auth Rule\nMust validate tenant scope.\n"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	asset := domain.HarnessAsset{
		ID:          "ha-1",
		ProjectID:   "",
		Kind:        domain.HarnessKindRule,
		Slug:        "auth-tenant-rule",
		Name:        "多租户鉴权规范",
		Description: "强制校验租户边界",
		DraftBundle: bundleV1,
		DraftSHA256: shaV1,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := store.CreateHarnessAsset(ctx, asset); err != nil {
		t.Fatalf("create harness asset: %v", err)
	}

	// Publish v1 -> creates version 1.
	pubAsset, ver1, created, err := store.PublishHarnessAsset(ctx, asset.ID, "initial release", "hv-1", now.UnixNano())
	if err != nil {
		t.Fatalf("publish v1: %v", err)
	}
	if !created || ver1.VersionNo != 1 || pubAsset.PublishedVersionNo != 1 || pubAsset.HasUnpublishedChanges {
		t.Fatalf("unexpected v1 publish result: created=%v ver=%+v asset=%+v", created, ver1, pubAsset)
	}

	// Idempotent re-publish with unchanged draft must NOT bump version.
	sameAsset, sameVer, created2, err := store.PublishHarnessAsset(ctx, asset.ID, "noop", "hv-noop", now.Add(time.Second).UnixNano())
	if err != nil {
		t.Fatalf("idempotent publish: %v", err)
	}
	if created2 || sameVer.ID != ver1.ID || sameAsset.PublishedVersionNo != 1 {
		t.Fatalf("expected idempotent publish to keep v1, got created=%v ver=%+v", created2, sameVer)
	}

	// Update draft only -> v1 remains immutable in harness_versions while HasUnpublishedChanges becomes true.
	bundleV2, shaV2, err := domain.CanonicalizeHarnessBundle(domain.HarnessKindRule, domain.HarnessBundle{
		Files: []domain.HarnessFile{{Path: domain.HarnessRuleEntryFile, Content: "# Auth Rule v2\nUpdated policy.\n"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	pubAsset.DraftBundle = bundleV2
	pubAsset.DraftSHA256 = shaV2
	pubAsset.UpdatedAt = now.Add(2 * time.Second)
	if err := store.UpdateHarnessAsset(ctx, pubAsset); err != nil {
		t.Fatalf("update draft: %v", err)
	}
	reloaded, err := store.GetHarnessAsset(ctx, asset.ID)
	if err != nil || !reloaded.HasUnpublishedChanges || reloaded.PublishedSHA256 != shaV1 {
		t.Fatalf("expected unpublished draft flag while published remains v1, got %+v err=%v", reloaded, err)
	}
	gotV1, err := store.GetHarnessVersion(ctx, ver1.ID)
	if err != nil || gotV1.ContentSHA256 != shaV1 {
		t.Fatalf("expected v1 immutable, got %+v err=%v", gotV1, err)
	}

	// Binding persistence.
	binding := domain.HarnessBinding{
		ID:        "hb-1",
		ProjectID: "",
		AssetID:   asset.ID,
		StageKey:  domain.StageImplement,
		Mode:      domain.HarnessModeDefault,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.CreateHarnessBinding(ctx, binding); err != nil {
		t.Fatalf("create binding: %v", err)
	}
	listedBindings, err := store.ListHarnessBindings(ctx, repo.HarnessBindingFilter{ProjectID: "proj-x", IncludeTeamDefaults: true})
	if err != nil || len(listedBindings) != 1 || listedBindings[0].ID != binding.ID {
		t.Fatalf("expected 1 team default binding visible for proj-x, got %+v err=%v", listedBindings, err)
	}

	// NodeActivation HarnessSnapshot persistence (GetNodeActivation + ListRunProgressInputs).
	proj := domain.Project{ID: "p-harness", Name: "P", RepoPath: t.TempDir(), DefaultWorkflowID: domain.TemplateIDStandardDelivery, DefaultModelAlias: "implementer", CreatedAt: now, UpdatedAt: now}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	task := domain.Task{ID: "t-h", ProjectID: proj.ID, Title: "T", Status: domain.TaskStatusImplementing, AgreementVersion: 1, CreatedAt: now, UpdatedAt: now}
	if err := store.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := domain.Run{ID: "r-h", TaskID: task.ID, ProjectID: proj.ID, WorkflowTemplateID: domain.TemplateIDStandardDelivery, Status: domain.RunStatusRunning, CreatedAt: now, UpdatedAt: now}
	if err := store.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	snap := &domain.HarnessSnapshot{
		FrozenAt: now,
		Steps: map[string]domain.HarnessStepSnapshot{
			domain.HarnessStepSnapshotKey("", "implement"): {
				StepKey: "implement",
				Items: []domain.HarnessResolvedItem{{
					AssetID:       asset.ID,
					VersionID:     ver1.ID,
					VersionNo:     1,
					Kind:          domain.HarnessKindRule,
					Slug:          asset.Slug,
					Name:          asset.Name,
					ContentSHA256: shaV1,
					Mode:          domain.HarnessModeDefault,
					BindingIDs:    []string{binding.ID},
					SourceLabels:  []string{"团队默认"},
				}},
			},
		},
	}
	act := domain.NodeActivation{
		ID:              "act-h",
		RunID:           run.ID,
		NodeKey:         "implement",
		StageKey:        domain.StageImplement,
		HarnessSnapshot: snap,
		BranchKey:       "main",
		Round:           1,
		Status:          domain.NodeStatusRunning,
		TriggeredBy:     "initial",
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := store.CreateNodeActivation(ctx, act); err != nil {
		t.Fatalf("create node activation with harness snapshot: %v", err)
	}
	gotAct, err := store.GetNodeActivation(ctx, act.ID)
	if err != nil || gotAct.HarnessSnapshot == nil || gotAct.HarnessSnapshot.VersionDigest() != snap.VersionDigest() {
		t.Fatalf("expected HarnessSnapshot roundtrip, got %+v err=%v", gotAct, err)
	}
	batch, err := store.ListRunProgressInputs(ctx, []string{run.ID})
	if err != nil || len(batch[run.ID].Activations) != 1 || batch[run.ID].Activations[0].HarnessSnapshot == nil {
		t.Fatalf("expected ListRunProgressInputs to preserve HarnessSnapshot, got %+v err=%v", batch, err)
	}
}
