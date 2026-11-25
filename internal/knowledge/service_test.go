package knowledge_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/bootstrap"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/sqlite"
)

func TestTriggeredProgressiveKnowledgeRecall(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	svc := knowledge.NewService(store)
	if err := bootstrap.EnsureDefaults(ctx, store, svc); err != nil {
		t.Fatalf("seed defaults: %v", err)
	}

	// Positive 1: Paging / upstream symptom should hit upstream-sample ONLY, not CORS/WASM/Vite.
	b1, err := svc.PrepareTriggeredInjection(ctx, knowledge.InjectionQuery{
		ProjectID: bootstrap.DefaultReportHubProjectID,
		QueryText: "上游风火轮分页接口偶发返回 data 为空数组导致翻页报错",
		NodeKey:   "clarify",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(b1.Items) != 1 || b1.Items[0].ID != "rh-know-upstream-sample" {
		t.Fatalf("expected only rh-know-upstream-sample to trigger, got %+v", b1.Items)
	}
	if strings.Contains(b1.PromptSection, "CORS") || strings.Contains(b1.PromptSection, "Vite") {
		t.Fatalf("unrelated pitfalls leaked into prompt: %s", b1.PromptSection)
	}

	// Positive 2: Changed path in reporthub-table/package.json should trigger Vite 7.x compatibility.
	b2, err := svc.PrepareTriggeredInjection(ctx, knowledge.InjectionQuery{
		ProjectID:    bootstrap.DefaultReportHubProjectID,
		QueryText:    "升级前端构建依赖",
		ChangedPaths: []string{"reportHub-manage/reporthub-table/package.json"},
		NodeKey:      "implement",
	})
	if err != nil {
		t.Fatal(err)
	}
	foundVite := false
	for _, it := range b2.Items {
		if it.ID == "rh-know-vite7" {
			foundVite = true
		}
	}
	if !foundVite {
		t.Fatalf("expected rh-know-vite7 on reporthub-table/package.json change, got %+v", b2.Items)
	}

	// Negative: Unrelated typo task must inject ZERO items and produce empty prompt section!
	bNeg, err := svc.PrepareTriggeredInjection(ctx, knowledge.InjectionQuery{
		ProjectID: bootstrap.DefaultReportHubProjectID,
		QueryText: "修正登录按钮文案中的错别字",
		NodeKey:   "clarify",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(bNeg.Items) != 0 || bNeg.PromptSection != "" {
		t.Fatalf("expected 0 injected items for unrelated task, got %d: %s", len(bNeg.Items), bNeg.PromptSection)
	}
}

func TestTriggeredInjectionRespectsItemAndRuneBudgetsAndTTL(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	if err := store.CreateProject(ctx, domain.Project{
		ID:                "p1",
		Name:              "Demo",
		RepoPath:          "/tmp/demo",
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "fast",
		CreatedAt:         now,
		UpdatedAt:         now,
	}); err != nil {
		t.Fatal(err)
	}

	svc := knowledge.NewService(store)
	for i := 0; i < 8; i++ {
		_, err := svc.CreateItem(ctx, domain.KnowledgeItem{
			ProjectID:      "p1",
			Kind:           domain.KnowledgeKindPitfall,
			Tags:           []string{"paging"},
			Title:          fmt.Sprintf("分页约束 #%d", i+1),
			Content:        strings.Repeat("这是一段较长的经验说明内容用于验证上下文预算上限控制。", 12),
			EvidenceAnchor: fmt.Sprintf("commit:%06d", i+1),
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Add one expired item and verify lazy expiration excludes it.
	expiredAt := now.Add(-24 * time.Hour)
	if err := store.CreateKnowledgeItem(ctx, domain.KnowledgeItem{
		ID:        "expired-1",
		ProjectID: "p1",
		Kind:      domain.KnowledgeKindPitfall,
		Tags:      []string{"paging"},
		Title:     "已过期分页条目",
		Content:   "过期内容",
		Status:    domain.KnowledgeStatusActive,
		TTLDays:   1,
		ExpiresAt: &expiredAt,
		Version:   1,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	bundle, err := svc.PrepareTriggeredInjection(ctx, knowledge.InjectionQuery{
		ProjectID: "p1",
		QueryText: "paging issue",
		MaxItems:  3,
		MaxRunes:  500,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Items) > 3 {
		t.Fatalf("expected <=3 items, got %d", len(bundle.Items))
	}
	if len([]rune(bundle.PromptSection)) > 500 {
		t.Fatalf("expected prompt section <=500 runes, got %d", len([]rune(bundle.PromptSection)))
	}
	expiredItem, _ := store.GetKnowledgeItem(ctx, "expired-1")
	if expiredItem.Status != domain.KnowledgeStatusNeedsReview {
		t.Fatalf("expected expired item lazily marked needs_review, got %s", expiredItem.Status)
	}
}
