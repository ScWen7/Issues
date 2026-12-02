package bootstrap_test

import (
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/bootstrap"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
)

func TestEnsureDefaultsIdempotentAndPreservesCustomAliases(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	kSvc := knowledge.NewService(store)

	if err := bootstrap.EnsureDefaults(ctx, store, kSvc); err != nil {
		t.Fatalf("first EnsureDefaults failed: %v", err)
	}
	if err := bootstrap.EnsureDefaults(ctx, store, kSvc); err != nil {
		t.Fatalf("second EnsureDefaults failed: %v", err)
	}

	proj, err := store.GetProject(ctx, bootstrap.DefaultReportHubProjectID)
	if err != nil || proj.Name != "ReportHub" {
		t.Fatalf("expected seeded ReportHub project, got %+v err=%v", proj, err)
	}
	items, err := store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{ProjectID: proj.ID})
	if err != nil || len(items) != 4 {
		t.Fatalf("expected 4 seeded knowledge items (idempotent), got %d err=%v", len(items), err)
	}

	proj.ModelAliases = map[string]domain.ModelSpec{"strong": {Provider: "codex", Model: "gpt-6.2"}}
	proj.UpdatedAt = time.Now().UTC()
	if err := store.UpdateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	if err := bootstrap.EnsureDefaults(ctx, store, kSvc); err != nil {
		t.Fatal(err)
	}
	reloaded, err := store.GetProject(ctx, bootstrap.DefaultReportHubProjectID)
	if err != nil || reloaded.ModelAliases["strong"].Model != "gpt-6.2" {
		t.Fatalf("expected custom aliases preserved: %+v err=%v", reloaded.ModelAliases, err)
	}
}
