package harness_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/harness"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
)

func setupHarnessTestSvc(t *testing.T) (*harness.Service, *postgres.Store) {
	t.Helper()
	ctx := context.Background()
	store := pgtest.Open(t)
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
	return harness.NewService(store), store
}

func TestHarnessResolutionReplacesConflictsAndClarifyIsolation(t *testing.T) {
	ctx := context.Background()
	svc, _ := setupHarnessTestSvc(t)

	// 1. Create and publish Team Rule + unpublished Draft Rule.
	teamRule, err := svc.CreateAsset(ctx, harness.CreateAssetInput{
		Kind: domain.HarnessKindRule, Slug: "api-compat", Name: "团队接口兼容规范",
		Content: "# Team Rule v1\nMust preserve backward compatibility.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := svc.PublishAsset(ctx, teamRule.ID, "v1"); err != nil {
		t.Fatal(err)
	}
	// Team global binding applies to all implement steps.
	if _, err := svc.CreateBinding(ctx, harness.CreateBindingInput{
		ProjectID: "", AssetID: teamRule.ID, StageKey: domain.StageImplement,
	}); err != nil {
		t.Fatal(err)
	}

	// Unpublished draft with a binding must NOT resolve into execution.
	unpub, err := svc.CreateAsset(ctx, harness.CreateAssetInput{
		Kind: domain.HarnessKindRule, Slug: "draft-only", Name: "未发布草稿", Content: "# Draft",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateBinding(ctx, harness.CreateBindingInput{
		ProjectID: "", AssetID: unpub.ID, StageKey: domain.StageImplement,
	}); err != nil {
		t.Fatal(err)
	}

	// Project p2 sees teamRule v1 and NOT unpub.
	snapP2, err := svc.ResolveForScope(ctx, harness.ResolveInput{
		ProjectID: "p2", StageKey: domain.StageImplement, StepKey: "implement",
	})
	if err != nil || len(snapP2.Items) != 1 || snapP2.Items[0].AssetID != teamRule.ID || len(snapP2.Conflicts) != 0 {
		t.Fatalf("unexpected p2 resolution: %+v err=%v", snapP2, err)
	}

	// 2. Edit teamRule draft -> p2 STILL resolves published v1 (draft does not leak!).
	newBody := "# Team Rule draft v2"
	if _, err := svc.UpdateDraft(ctx, harness.UpdateDraftInput{AssetID: teamRule.ID, Content: &newBody}); err != nil {
		t.Fatal(err)
	}
	rulesP2, err := svc.LoadStepRules(ctx, &snapP2)
	if err != nil || len(rulesP2) != 1 || rulesP2[0].Body != "# Team Rule v1\nMust preserve backward compatibility." {
		t.Fatalf("expected immutable v1 body despite draft edit, got %+v err=%v", rulesP2, err)
	}

	// 3. Project p1 creates same-slug project rule WITHOUT replaces -> fail-closed conflict!
	projRule, err := svc.CreateAsset(ctx, harness.CreateAssetInput{
		ProjectID: "p1", Kind: domain.HarnessKindRule, Slug: "api-compat", Name: "项目定制接口规范",
		Content: "# Project Rule v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateBinding(ctx, harness.CreateBindingInput{
		ProjectID: "p2", AssetID: teamRule.ID, ReplacesAssetID: projRule.ID,
	}); !errors.Is(err, harness.ErrInvalid) {
		t.Fatalf("cross-project replacement: %v", err)
	}
	if _, _, _, err := svc.PublishAsset(ctx, projRule.ID, "p1 v1"); err != nil {
		t.Fatal(err)
	}
	bConflict, err := svc.CreateBinding(ctx, harness.CreateBindingInput{
		ProjectID: "p1", AssetID: projRule.ID, StageKey: domain.StageImplement,
	})
	if err != nil {
		t.Fatal(err)
	}
	conflictSnap, err := svc.ResolveForScope(ctx, harness.ResolveInput{
		ProjectID: "p1", StageKey: domain.StageImplement, StepKey: "implement",
	})
	if err != nil || len(conflictSnap.Conflicts) != 1 {
		t.Fatalf("expected fail-closed slug collision, got %+v err=%v", conflictSnap, err)
	}

	// Replace conflict binding with explicit ReplacesAssetID -> resolves ONLY projRule!
	if err := svc.DeleteBinding(ctx, bConflict.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateBinding(ctx, harness.CreateBindingInput{
		ProjectID: "p1", AssetID: projRule.ID, StageKey: domain.StageImplement, ReplacesAssetID: teamRule.ID,
	}); err != nil {
		t.Fatal(err)
	}
	resolvedP1, err := svc.ResolveForScope(ctx, harness.ResolveInput{
		ProjectID: "p1", StageKey: domain.StageImplement, StepKey: "implement",
	})
	if err != nil || len(resolvedP1.Conflicts) != 0 || len(resolvedP1.Items) != 1 || resolvedP1.Items[0].AssetID != projRule.ID {
		t.Fatalf("expected explicit replaces to cleanly select projRule, got %+v err=%v", resolvedP1, err)
	}

	// 4. Clarify NoCodeAccess isolation: engineering implement rule excluded; explicit clarify rule included!
	clarifyRule, err := svc.CreateAsset(ctx, harness.CreateAssetInput{
		ProjectID: "p1", Kind: domain.HarnessKindRule, Slug: "prd-style", Name: "产品口径规则", Content: "# Product Only",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := svc.PublishAsset(ctx, clarifyRule.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateBinding(ctx, harness.CreateBindingInput{
		ProjectID: "p1", AssetID: clarifyRule.ID, StageKey: domain.StageClarify,
	}); err != nil {
		t.Fatal(err)
	}
	clarifySnap, err := svc.ResolveForScope(ctx, harness.ResolveInput{
		ProjectID: "p1", StageKey: domain.StageClarify, StepKey: "clarify", NoCodeAccess: true,
	})
	if err != nil || len(clarifySnap.Items) != 1 || clarifySnap.Items[0].AssetID != clarifyRule.ID {
		t.Fatalf("expected only clarify-scoped rule under NoCodeAccess, got %+v err=%v", clarifySnap, err)
	}
}

func TestMarkdownImportPreviewAndConflictActions(t *testing.T) {
	ctx := context.Background()
	svc, _ := setupHarnessTestSvc(t)

	items := []harness.MarkdownImportItem{
		{Filename: "security-gate.md", Content: "---\nname: Security Redlines\ndescription: Block leaks\n---\nNever log tokens.\n"},
		{Filename: "my-audit/SKILL.md", Content: "---\nname: Audit Skill\n---\n# Audit Steps\n"},
	}
	previews, err := svc.PreviewMarkdownImport(ctx, "p1", items)
	if err != nil {
		t.Fatal(err)
	}
	if len(previews) != 2 || previews[0].Kind != domain.HarnessKindRule || previews[0].Slug != "security-gate" || previews[1].Kind != domain.HarnessKindSkill || previews[1].Slug != "my-audit" {
		t.Fatalf("unexpected import preview: %+v", previews)
	}

	imported, err := svc.ApplyMarkdownImport(ctx, "p1", []harness.MarkdownImportDecision{
		{MarkdownImportItem: items[0], Action: "create"},
		{MarkdownImportItem: items[1], Action: "create"},
	})
	if err != nil || len(imported) != 2 || imported[0].PublishedVersionID != "" {
		t.Fatalf("expected 2 unpublished drafts after import, got %+v err=%v", imported, err)
	}

	// Re-importing same slug previews Conflict=true; copy creates -2, update_draft updates existing, skip ignores.
	rePreview, err := svc.PreviewMarkdownImport(ctx, "p1", []harness.MarkdownImportItem{
		{Filename: "security-gate.md", Content: "Updated body\n"},
	})
	if err != nil || len(rePreview) != 1 || !rePreview[0].Conflict || rePreview[0].ExistingAssetID != imported[0].ID {
		t.Fatalf("expected conflict detection on re-import, got %+v err=%v", rePreview, err)
	}

	if _, err := svc.ApplyMarkdownImport(ctx, "p1", []harness.MarkdownImportDecision{
		{MarkdownImportItem: harness.MarkdownImportItem{Filename: "security-gate.md", Content: "Should conflict"}, Action: "create"},
	}); !errors.Is(err, harness.ErrConflict) {
		t.Fatalf("expected ErrConflict when creating colliding slug without action, got %v", err)
	}

	copied, err := svc.ApplyMarkdownImport(ctx, "p1", []harness.MarkdownImportDecision{
		{MarkdownImportItem: harness.MarkdownImportItem{Filename: "security-gate.md", Content: "Copy body\n"}, Action: "copy"},
	})
	if err != nil || len(copied) != 1 || copied[0].Slug != "security-gate-2" {
		t.Fatalf("expected copy slug security-gate-2, got %+v err=%v", copied, err)
	}
}

func TestBindingScopeDuplicatesAndArchiveSlugReuse(t *testing.T) {
	ctx := t.Context()
	svc, store := setupHarnessTestSvc(t)
	input := harness.CreateAssetInput{Kind: domain.HarnessKindRule, Name: "Rule", Content: "v1", Slug: strings.Repeat("a", 64)}
	teamA, err := svc.CreateAsset(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	teamB, err := svc.CreateAsset(ctx, harness.CreateAssetInput{Kind: input.Kind, Slug: "other", Name: "Other", Content: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	// A project-only edge must not cause a false cycle in team scope.
	projectBinding := harness.CreateBindingInput{ProjectID: "p2", AssetID: teamA.ID, ReplacesAssetID: teamB.ID}
	if _, err := svc.CreateBinding(ctx, projectBinding); err != nil {
		t.Fatal(err)
	}
	binding, err := svc.CreateBinding(ctx, harness.CreateBindingInput{AssetID: teamB.ID, ReplacesAssetID: teamA.ID})
	if err != nil {
		t.Fatal(err)
	}
	distinct := harness.CreateBindingInput{ProjectID: "p1", AssetID: teamA.ID, RepoKey: "api"}
	if _, err := svc.CreateBinding(ctx, distinct); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateBinding(ctx, distinct); !errors.Is(err, harness.ErrConflict) {
		t.Fatalf("duplicate accepted: %v", err)
	}
	for _, filter := range []repo.HarnessBindingFilter{
		{IncludeTeamDefaults: true}, {IncludeTeamDefaults: true, AssetID: teamA.ID}, {AssetID: teamA.ID},
	} {
		bindings, err := store.ListHarnessBindings(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		if (filter.AssetID == "" && (len(bindings) != 1 || bindings[0].ID != binding.ID)) || (filter.AssetID != "" && len(bindings) != 0) {
			t.Fatalf("unexpected team bindings: %+v", bindings)
		}
	}
	projectBinding.ProjectID = "missing"
	if _, err := svc.CreateBinding(ctx, projectBinding); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("missing project: %v", err)
	}
	archived, err := svc.ArchiveAsset(ctx, teamA.ID)
	if err != nil {
		t.Fatal(err)
	}
	again, err := svc.ArchiveAsset(ctx, teamA.ID)
	if err != nil || again.ArchivedAt == nil || !again.ArchivedAt.Equal(*archived.ArchivedAt) {
		t.Fatalf("repeat archive: %+v %v", again, err)
	}
	if _, err := store.GetHarnessAssetBySlug(ctx, "", input.Kind, input.Slug); !errors.Is(err, repo.ErrNotFound) {
		t.Fatalf("archive still addressable by slug: %v", err)
	}
	if _, err := svc.CreateBinding(ctx, harness.CreateBindingInput{AssetID: teamB.ID, ReplacesAssetID: teamA.ID, ProjectID: "p1"}); !errors.Is(err, harness.ErrConflict) {
		t.Fatalf("archived replacement accepted: %v", err)
	}
	created, err := svc.ApplyMarkdownImport(ctx, "", []harness.MarkdownImportDecision{{MarkdownImportItem: harness.MarkdownImportItem{Slug: input.Slug, Content: "new"}}})
	if err != nil || len(created) != 1 || created[0].ID == teamA.ID {
		t.Fatalf("import archived slug: %+v %v", created, err)
	}
	prior, err := store.GetHarnessAsset(ctx, teamA.ID)
	if err != nil || prior.ArchivedAt == nil || prior.Slug != input.Slug {
		t.Fatalf("archive history lost: %+v %v", prior, err)
	}

	// Simulate an archive written by the original implementation, with its public slug still occupied.
	legacy := teamA
	legacy.ID, legacy.Slug, legacy.ArchivedAt = "legacy", "legacy", archived.ArchivedAt
	if err := store.CreateHarnessAsset(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	input.Slug = legacy.Slug
	if _, err := svc.CreateAsset(ctx, input); err != nil {
		t.Fatalf("reuse legacy slug: %v", err)
	}
}

func TestImportBatchRollsBackWrites(t *testing.T) {
	svc, store := setupHarnessTestSvc(t)
	ctx := t.Context()
	markdown := harness.MarkdownImportDecision{MarkdownImportItem: harness.MarkdownImportItem{Filename: "one.md", Content: "first"}}
	bundle := harness.BundleImportDecision{Kind: domain.HarnessKindRule, Slug: "one", Name: "one", Bundle: domain.HarnessBundle{Files: []domain.HarnessFile{{Path: "RULE.md", Content: "first"}}}}
	for _, run := range []func() ([]domain.HarnessAsset, error){
		func() ([]domain.HarnessAsset, error) {
			return svc.ApplyMarkdownImport(ctx, "p1", []harness.MarkdownImportDecision{markdown, markdown})
		},
		func() ([]domain.HarnessAsset, error) {
			return svc.ApplyBundleImport(ctx, "p1", []harness.BundleImportDecision{bundle, bundle})
		},
	} {
		if assets, err := run(); !errors.Is(err, harness.ErrConflict) || len(assets) != 0 {
			t.Fatalf("expected conflict, got %+v %v", assets, err)
		}
		if _, err := store.GetHarnessAssetBySlug(ctx, "p1", domain.HarnessKindRule, "one"); !errors.Is(err, repo.ErrNotFound) {
			t.Fatalf("first write survived: %v", err)
		}
	}
}
