package knowledge_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
)

func TestKnowledgeLifecycleIsolationSearchAndExpiry(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	svc := knowledge.NewService(store)
	now := time.Now().UTC()
	for _, id := range []string{"p1", "p2"} {
		if err := store.CreateProject(ctx, domain.Project{ID: id, Name: id, RepoPath: "/tmp/" + id, DefaultWorkflowID: domain.TemplateIDStandardDelivery, DefaultModelAlias: "fast", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	makeItem := func(projectID, source string) domain.KnowledgeItem {
		t.Helper()
		item, err := svc.CreateItem(ctx, domain.KnowledgeItem{ProjectID: projectID, Kind: "architecture", Title: "分页接口", Content: "支持导出与跨域", SourceType: source})
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	team := makeItem("", "human")
	project := makeItem("p1", "human")
	other := makeItem("p2", "human")
	candidate := makeItem("p1", "distill")
	if team.Kind != domain.KnowledgeKindTechnical || candidate.Status != domain.KnowledgeStatusCandidate {
		t.Fatal("normalization or candidate policy failed")
	}
	for _, query := range []string{"分页", "导出", "跨域"} {
		items, err := svc.SearchEffective(ctx, "p1", query, "", 20)
		if err != nil || len(items) != 2 || items[0].ID != project.ID {
			t.Fatalf("query %s: %+v %v", query, items, err)
		}
	}
	if _, err := svc.ReadEffective(ctx, "p1", other.ID); !errors.Is(err, knowledge.ErrNotAccessible) {
		t.Fatalf("cross project read: %v", err)
	}
	if _, err := svc.DeprecateItem(ctx, candidate.ID); !errors.Is(err, knowledge.ErrInvalidState) {
		t.Fatalf("candidate deprecate: %v", err)
	}
	title := "分页接口修订"
	adopted, err := svc.AdoptCandidate(ctx, candidate.ID, knowledge.Patch{Title: &title})
	if err != nil || adopted.Version != 2 || adopted.ReviewedAt == nil {
		t.Fatalf("adopt: %+v %v", adopted, err)
	}
	if _, err := svc.AdoptCandidate(ctx, candidate.ID); !errors.Is(err, knowledge.ErrInvalidState) {
		t.Fatalf("repeated adopt: %v", err)
	}
	flagged, err := svc.ApplyFeedback(ctx, domain.KnowledgeFeedback{KnowledgeItemID: candidate.ID, Reason: "outdated", Detail: "接口已升级"})
	if err != nil || flagged.Status != domain.KnowledgeStatusNeedsReview || flagged.FlagReason == "" {
		t.Fatalf("feedback: %+v %v", flagged, err)
	}
	confirmed, err := svc.ConfirmReview(ctx, candidate.ID, knowledge.Patch{})
	if err != nil || confirmed.NegativeFeedbackCount != 0 || confirmed.FlagReason != "" {
		t.Fatalf("confirm: %+v %v", confirmed, err)
	}
	if _, err := svc.DeprecateItem(ctx, candidate.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReactivateItem(ctx, candidate.ID); err != nil {
		t.Fatal(err)
	}
	rejected := makeItem("p1", "copilot")
	if _, err := svc.RejectCandidate(ctx, rejected.ID, "重复"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReactivateItem(ctx, rejected.ID); err != nil {
		t.Fatal(err)
	}
	expired := now.Add(-time.Hour)
	team.ExpiresAt = &expired
	if err := store.UpdateKnowledgeItem(ctx, team); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ReadEffective(ctx, "p1", team.ID); !errors.Is(err, knowledge.ErrNotAccessible) {
		t.Fatalf("expired read: %v", err)
	}
	stored, err := store.GetKnowledgeItem(ctx, team.ID)
	if err != nil || stored.Status != domain.KnowledgeStatusNeedsReview || stored.FlagReason != "超过有效期，待人工复核" {
		t.Fatalf("lazy expiry: %+v %v", stored, err)
	}
	project.ExpiresAt = &expired
	if err := store.UpdateKnowledgeItem(ctx, project); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EffectiveItems(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	stored, _ = store.GetKnowledgeItem(ctx, project.ID)
	if stored.Status != domain.KnowledgeStatusNeedsReview {
		t.Fatal("effective list did not expire item")
	}
	concurrent := makeItem("p1", "human")
	const feedbackCount = 8
	start := make(chan struct{})
	results := make(chan error, feedbackCount)
	for i := 0; i < feedbackCount; i++ {
		go func() {
			<-start
			_, err := svc.ApplyFeedback(ctx, domain.KnowledgeFeedback{KnowledgeItemID: concurrent.ID, Reason: "irrelevant"})
			results <- err
		}()
	}
	close(start)
	for i := 0; i < feedbackCount; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	stored, err = store.GetKnowledgeItem(ctx, concurrent.ID)
	if err != nil || stored.NegativeFeedbackCount != feedbackCount || stored.Status != domain.KnowledgeStatusNeedsReview {
		t.Fatalf("concurrent feedback lost updates: %+v %v", stored, err)
	}

}

func TestChineseQuestionSearch(t *testing.T) {
	const title = "CORS 职责由 nginx 统一处理"
	items := []domain.KnowledgeItem{
		{ID: "cors", Title: title, Status: domain.KnowledgeStatusActive, Tags: []string{"跨域"}},
		{ID: "other", Title: "版本管理", Content: "处理跨域问题", Status: domain.KnowledgeStatusActive},
	}
	for _, query := range []string{"跨域", "如何处理跨域问题", "如何配置 NGINX"} {
		got := knowledge.SearchCatalog(items, "", query, "", 10)
		if len(got) == 0 || got[0].Title != title || (query != "跨域" && len(got) != 1) {
			t.Errorf("query %q: %+v", query, got)
		}
	}
	if got := knowledge.SearchCatalog(items, "", "如何处理请假问题", "", 10); len(got) != 0 {
		t.Errorf("unrelated question: %+v", got)
	}
}
