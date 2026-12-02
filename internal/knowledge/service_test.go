package knowledge_test

import (
	"errors"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/harness"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
)

func TestKnowledgeLifecycleDedupSearchAndExpiry(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	svc, rules := knowledge.NewService(store), harness.NewService(store)
	now := time.Now().UTC()
	for _, id := range []string{"p1", "p2"} {
		if err := store.CreateProject(ctx, domain.Project{ID: id, Name: id, RepoPath: "/tmp/" + id, DefaultWorkflowID: domain.TemplateIDStandardDelivery, DefaultModelAlias: "fast", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}

	// Project-scoped search + cross-project isolation + literal ILIKE escaping.
	p1Item, err := svc.CreateItem(ctx, domain.KnowledgeItem{ProjectID: "p1", Kind: "architecture", Title: "分页接口", Content: "支持导出", EvidenceAnchor: "docs/keepalive_100%.md", Tags: []string{"网关"}})
	if err != nil || p1Item.Kind != domain.KnowledgeKindTechnical {
		t.Fatalf("create p1 item: %+v err=%v", p1Item, err)
	}
	p2Item, err := svc.CreateItem(ctx, domain.KnowledgeItem{ProjectID: "p2", Kind: domain.KnowledgeKindTechnical, Title: "私密", Content: "隔离"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReadEffective(ctx, "p1", p2Item.ID); !errors.Is(err, knowledge.ErrNotAccessible) {
		t.Fatalf("cross project read: %v", err)
	}
	for _, q := range []string{"%", "_"} {
		hits, err := store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{Query: q})
		if err != nil || len(hits) != 1 || hits[0].ID != p1Item.ID {
			t.Fatalf("literal %q query = %+v, %v", q, hits, err)
		}
	}

	// Candidate deduplication, adoption, stale-feedback ErrInvalidState, and archived rule promotion unlock.
	cand, created, err := svc.CreateCandidateWithStatus(ctx, domain.KnowledgeItem{SourceType: "distill", Kind: domain.KnowledgeKindTechnical, Title: " Nginx  配置 ", Content: "details"})
	if err != nil || !created || cand.Status != domain.KnowledgeStatusCandidate {
		t.Fatalf("first candidate: %+v created=%t err=%v", cand, created, err)
	}
	dup, created2, err := svc.CreateCandidateWithStatus(ctx, domain.KnowledgeItem{SourceType: "copilot", Kind: domain.KnowledgeKindTechnical, Title: "nginx 配置", Content: "other details"})
	if err != nil || created2 || dup.ID != cand.ID {
		t.Fatalf("duplicate candidate not reused: %+v created=%t err=%v", dup, created2, err)
	}
	if _, err := svc.AdoptCandidate(ctx, cand.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApplyFeedback(ctx, domain.KnowledgeFeedback{KnowledgeItemID: cand.ID, Reason: "outdated"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DeprecateItem(ctx, cand.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApplyFeedback(ctx, domain.KnowledgeFeedback{KnowledgeItemID: cand.ID, Reason: "outdated"}); !errors.Is(err, knowledge.ErrInvalidState) {
		t.Fatalf("expected ErrInvalidState on deprecated feedback, got %v", err)
	}

	rule, err := rules.CreateAsset(ctx, harness.CreateAssetInput{Kind: domain.HarnessKindRule, Name: "r", Content: "rule"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.MarkPromotedRule(ctx, cand.ID, rule.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := rules.ArchiveAsset(ctx, rule.ID); err != nil {
		t.Fatal(err)
	}
	if items, err := store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{Scope: "team"}); err != nil || len(items) == 0 || items[0].PromotedRuleAssetID != "" {
		t.Fatalf("archived rule still linked: %+v err=%v", items, err)
	}

	// Expiry moves overdue items into needs_review.
	past := now.Add(-time.Hour)
	p1Item.ExpiresAt = &past
	if err := store.UpdateKnowledgeItem(ctx, p1Item); err != nil {
		t.Fatal(err)
	}
	if err := svc.ExpireStaleItems(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	reloaded, err := store.GetKnowledgeItem(ctx, p1Item.ID)
	if err != nil || reloaded.Status != domain.KnowledgeStatusNeedsReview {
		t.Fatalf("expected expired item -> needs_review, got %+v err=%v", reloaded, err)
	}
}
