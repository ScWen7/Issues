package harness_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/harness"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
)

func TestHarnessResolutionArchiveAndImportSecurity(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	svc := harness.NewService(store)
	now := time.Now().UTC()
	for _, id := range []string{"p1", "p2"} {
		if err := store.CreateProject(ctx, domain.Project{
			ID: id, Name: id, RepoPath: t.TempDir(),
			DefaultWorkflowID: domain.TemplateIDStandardDelivery, DefaultModelAlias: "implementer",
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	teamRule, err := svc.CreateAsset(ctx, harness.CreateAssetInput{
		Kind: domain.HarnessKindRule, Slug: "api-compat", Name: "Team Rule", Content: "# Team v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := svc.PublishAsset(ctx, teamRule.ID, "v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateBinding(ctx, harness.CreateBindingInput{AssetID: teamRule.ID, StageKey: domain.StageImplement}); err != nil {
		t.Fatal(err)
	}

	// Draft edits must not leak into published resolution, and clarify NoCodeAccess stays isolated.
	updatedBody := "# Draft v2"
	if _, err := svc.UpdateDraft(ctx, harness.UpdateDraftInput{AssetID: teamRule.ID, Content: &updatedBody}); err != nil {
		t.Fatal(err)
	}
	snap, err := svc.ResolveForScope(ctx, harness.ResolveInput{ProjectID: "p2", StageKey: domain.StageImplement, StepKey: "implement"})
	if err != nil || len(snap.Items) != 1 || len(snap.Conflicts) != 0 {
		t.Fatalf("unexpected p2 resolution: %+v err=%v", snap, err)
	}
	if rules, err := svc.LoadStepRules(ctx, &snap); err != nil || len(rules) != 1 || rules[0].Body != "# Team v1" {
		t.Fatalf("draft leaked into published rules: %+v err=%v", rules, err)
	}
	clarifySnap, err := svc.ResolveForScope(ctx, harness.ResolveInput{ProjectID: "p1", StageKey: domain.StageClarify, StepKey: "clarify", NoCodeAccess: true})
	if err != nil || len(clarifySnap.Items) != 0 {
		t.Fatalf("implement rule leaked into clarify NoCodeAccess: %+v err=%v", clarifySnap, err)
	}

	// Explicit ReplacesAssetID resolves slug conflicts and blocks cross-project replacement.
	projRule, err := svc.CreateAsset(ctx, harness.CreateAssetInput{
		ProjectID: "p1", Kind: domain.HarnessKindRule, Slug: "api-compat", Name: "P1 Rule", Content: "# P1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateBinding(ctx, harness.CreateBindingInput{ProjectID: "p2", AssetID: teamRule.ID, ReplacesAssetID: projRule.ID}); !errors.Is(err, harness.ErrInvalid) {
		t.Fatalf("expected cross-project replace error, got %v", err)
	}
	if _, _, _, err := svc.PublishAsset(ctx, projRule.ID, "p1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateBinding(ctx, harness.CreateBindingInput{ProjectID: "p1", AssetID: projRule.ID, StageKey: domain.StageImplement, ReplacesAssetID: teamRule.ID}); err != nil {
		t.Fatal(err)
	}
	resolvedP1, err := svc.ResolveForScope(ctx, harness.ResolveInput{ProjectID: "p1", StageKey: domain.StageImplement, StepKey: "implement"})
	if err != nil || len(resolvedP1.Items) != 1 || resolvedP1.Items[0].AssetID != projRule.ID {
		t.Fatalf("expected override rule: %+v err=%v", resolvedP1, err)
	}

	// Archived asset allows reusing slug while preserving old archive history.
	if _, err := svc.ArchiveAsset(ctx, projRule.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateAsset(ctx, harness.CreateAssetInput{ProjectID: "p1", Kind: domain.HarnessKindRule, Slug: "api-compat", Name: "Reused", Content: "# New"}); err != nil {
		t.Fatalf("failed to reuse archived slug: %v", err)
	}

	// Batch import rollback + ZIP path traversal rejection.
	bundle := harness.BundleImportDecision{
		Kind: domain.HarnessKindRule, Slug: "batch", Name: "Batch",
		Bundle: domain.HarnessBundle{Files: []domain.HarnessFile{{Path: domain.HarnessRuleEntryFile, Content: "body"}}},
	}
	if assets, err := svc.ApplyBundleImport(ctx, "p2", []harness.BundleImportDecision{bundle, bundle}); !errors.Is(err, harness.ErrConflict) || len(assets) != 0 {
		t.Fatalf("expected atomic rollback on duplicate batch: %+v err=%v", assets, err)
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("../evil.md")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("evil"))
	_ = zw.Close()
	if _, err := svc.PreviewZIPImport(ctx, "p1", "bad.zip", buf.Bytes()); err == nil {
		t.Fatal("expected ZIP traversal rejection")
	}
}
