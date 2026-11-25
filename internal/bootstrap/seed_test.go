package bootstrap_test

import (
	"context"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/bootstrap"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/sqlite"
)

func TestEnsureDefaultsIdempotent(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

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
	if proj.Name != "ReportHub" || proj.ModelAliases["fast"].Provider != "codebuddy" || proj.ModelAliases["codex-clarify"].Provider != "codex" {
		t.Fatalf("unexpected seeded project config: %+v", proj)
	}

	items, err := store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{ProjectID: proj.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 4 {
		t.Fatalf("expected 4 seeded ReportHub knowledge items, got %d", len(items))
	}
}
