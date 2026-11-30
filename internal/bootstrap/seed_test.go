package bootstrap_test

import (
	"context"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/bootstrap"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
)

func TestEnsureDefaultsIdempotent(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	kSvc := knowledge.NewService(store)

	// Run twice to ensure idempotency.
	if err := bootstrap.EnsureDefaults(ctx, store, kSvc); err != nil {
		t.Fatalf("first EnsureDefaults failed: %v", err)
	}
	if err := bootstrap.EnsureDefaults(ctx, store, kSvc); err != nil {
		t.Fatalf("second EnsureDefaults failed: %v", err)
	}

	proj, err := store.GetProject(ctx, bootstrap.DefaultReportHubProjectID)
	if err != nil {
		t.Fatalf("expected ReportHub project seeded: %v", err)
	}
	if proj.Name != "ReportHub" || len(proj.ModelAliases) != 0 {
		t.Fatalf("unexpected seeded project config (expected inherited global aliases, no project overrides): %+v", proj)
	}

	items, err := store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{ProjectID: proj.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 4 {
		t.Fatalf("expected 4 seeded ReportHub knowledge items, got %d", len(items))
	}
}

func TestEnsureDefaultsMigratesLegacyReportHubAliases(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	kSvc := knowledge.NewService(store)
	now := time.Now().UTC()

	// Case A: Untouched legacy 5 seeded overrides are cleared automatically so Global Aliases take effect.
	if err := store.CreateProject(ctx, domain.Project{
		ID:                bootstrap.DefaultReportHubProjectID,
		Name:              "ReportHub",
		RepoPath:          t.TempDir(),
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "fast",
		ModelAliases: map[string]domain.ModelSpec{
			"fast":          {Provider: "codebuddy", Model: "glm-5.3-flash"},
			"strong":        {Provider: "codebuddy", Model: "glm-5.3"},
			"implementer":   {Provider: "codebuddy", Model: "glm-5.3"},
			"codex-clarify": {Provider: "codex", Model: "", SandboxMode: "read-only"},
			"reviewer":      {Provider: "codex", Model: "", SandboxMode: "read-only"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	if err := bootstrap.EnsureDefaults(ctx, store, kSvc); err != nil {
		t.Fatalf("EnsureDefaults migration failed: %v", err)
	}
	reloaded, err := store.GetProject(ctx, bootstrap.DefaultReportHubProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.ModelAliases) != 0 {
		t.Fatalf("expected legacy seeded ModelAliases to be cleared, got %+v", reloaded.ModelAliases)
	}

	// Case B: User-customized project overrides are strictly preserved.
	customAliases := map[string]domain.ModelSpec{
		"fast":          {Provider: "codebuddy", Model: "glm-5.3-flash"},
		"strong":        {Provider: "codex", Model: "gpt-6.2-sol"},
		"implementer":   {Provider: "codebuddy", Model: "glm-5.3"},
		"codex-clarify": {Provider: "codex", Model: "", SandboxMode: "read-only"},
		"reviewer":      {Provider: "codex", Model: "", SandboxMode: "read-only"},
	}
	reloaded.ModelAliases = customAliases
	reloaded.UpdatedAt = time.Now().UTC()
	if err := store.UpdateProject(ctx, reloaded); err != nil {
		t.Fatal(err)
	}

	if err := bootstrap.EnsureDefaults(ctx, store, kSvc); err != nil {
		t.Fatalf("EnsureDefaults with custom overrides failed: %v", err)
	}
	preserved, err := store.GetProject(ctx, bootstrap.DefaultReportHubProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if len(preserved.ModelAliases) != 5 || preserved.ModelAliases["strong"].Provider != "codex" || preserved.ModelAliases["strong"].Model != "gpt-6.2-sol" {
		t.Fatalf("expected custom project overrides preserved verbatim, got %+v", preserved.ModelAliases)
	}
}
