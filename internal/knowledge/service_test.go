package knowledge_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/harness"
	"github.com/ScWen7/AgentPlatform/internal/httpapi"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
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
		item, err := svc.CreateItem(ctx, domain.KnowledgeItem{ProjectID: projectID, Kind: "architecture", Title: "分页接口 " + source, Content: "支持导出与跨域", SourceType: source})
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
	if err != nil || confirmed.Confidence != .8 || confirmed.NegativeFeedbackCount != 0 || confirmed.FlagReason != "" {
		t.Fatalf("confirm: %+v %v", confirmed, err)
	}
	if _, err := svc.ApplyFeedback(ctx, domain.KnowledgeFeedback{KnowledgeItemID: candidate.ID, Reason: "irrelevant"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DeprecateItem(ctx, candidate.ID); err != nil {
		t.Fatal(err)
	}
	if restored, err := svc.ReactivateItem(ctx, candidate.ID); err != nil || restored.Confidence != .8 || restored.NegativeFeedbackCount != 0 {
		t.Fatalf("reactivate: %+v %v", restored, err)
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
	other.ExpiresAt = &expired
	if err := store.UpdateKnowledgeItem(ctx, other); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		project string
		status  domain.KnowledgeStatus
	}{{"p1", domain.KnowledgeStatusActive}, {"", domain.KnowledgeStatusNeedsReview}} {
		if err := svc.ExpireStaleItems(ctx, tc.project); err != nil {
			t.Fatal(err)
		}
		stored, err := store.GetKnowledgeItem(ctx, other.ID)
		if err != nil || stored.Status != tc.status {
			t.Fatalf("refresh scope %q: got %s, want %s, err=%v", tc.project, stored.Status, tc.status, err)
		}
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

type existingItemError struct{ item domain.KnowledgeItem }

func (e existingItemError) Error() string                               { return "duplicate item" }
func (e existingItemError) ExistingKnowledgeItem() domain.KnowledgeItem { return e.item }

type candidateStore struct {
	repo.Store
	createErr error
}

func (s candidateStore) CreateKnowledgeItem(context.Context, domain.KnowledgeItem) error {
	return s.createErr
}

func TestCandidateCreationStoreResult(t *testing.T) {
	ctx := t.Context()
	input := domain.KnowledgeItem{Kind: domain.KnowledgeKindTechnical, Title: "API limit", Content: "new candidate"}
	item, created, err := knowledge.NewService(candidateStore{}).CreateCandidateWithStatus(ctx, input)
	if err != nil || !created || item.ID == "" || item.Status != domain.KnowledgeStatusCandidate {
		t.Fatalf("new candidate: %+v, created=%t, err=%v", item, created, err)
	}

	prior := domain.KnowledgeItem{ID: "prior", Title: input.Title, Content: "reviewed text", Status: domain.KnowledgeStatusActive}
	svc := knowledge.NewService(candidateStore{createErr: fmt.Errorf("insert: %w", existingItemError{prior})})
	item, created, err = svc.CreateCandidateWithStatus(ctx, input)
	if err != nil || created || item.ID != prior.ID || item.Status != prior.Status || item.Content != prior.Content {
		t.Fatalf("existing item: %+v, created=%t, err=%v", item, created, err)
	}
	item, err = svc.CreateCandidate(ctx, input)
	if err != nil || item.ID != prior.ID {
		t.Fatalf("existing item through CreateCandidate: %+v, err=%v", item, err)
	}
	failure := errors.New("store unavailable")
	_, created, err = knowledge.NewService(candidateStore{createErr: failure}).CreateCandidateWithStatus(ctx, input)
	if created || !errors.Is(err, failure) {
		t.Fatalf("store failure: created=%t, err=%v", created, err)
	}
}

func TestConcurrentKnowledgeCandidateCreation(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	type result struct {
		item    domain.KnowledgeItem
		created bool
		err     error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, title := range []string{" API  Limit ", "api\tlimit"} {
		go func() {
			<-start
			item, created, err := knowledge.NewService(store).CreateCandidateWithStatus(ctx, domain.KnowledgeItem{
				Kind: domain.KnowledgeKindTechnical, Title: title, Content: "details",
			})
			results <- result{item, created, err}
		}()
	}
	close(start)
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.created == b.created || a.item.ID == "" || a.item.ID != b.item.ID || a.item.Status != domain.KnowledgeStatusCandidate {
		t.Fatalf("concurrent creation: %+v %+v", a, b)
	}
	items, err := store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{})
	if err != nil || len(items) != 1 {
		t.Fatalf("persisted %d items: %v", len(items), err)
	}
}

func TestKnowledgeCandidateIdentityAndArchivedPromotion(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	svc, rules := knowledge.NewService(store), harness.NewService(store)
	input := domain.KnowledgeItem{SourceType: "distill", Kind: domain.KnowledgeKindTechnical, Title: " Nginx  配置 ", Content: "details"}
	candidate, err := svc.CreateItem(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	input.Title, input.SourceType = "nginx 配置", "copilot"
	for _, adopt := range []bool{false, true} {
		if adopt {
			if _, err := svc.AdoptCandidate(ctx, candidate.ID); err != nil {
				t.Fatal(err)
			}
		}
		prior, created, err := svc.CreateCandidateWithStatus(ctx, input)
		if err != nil || created || prior.ID != candidate.ID {
			t.Fatalf("duplicate candidate: %+v %v", prior, err)
		}
	}
	input.ProjectID = "separate-project"
	projectItem, err := svc.CreateItem(ctx, input)
	if err != nil || projectItem.ID == candidate.ID {
		t.Fatalf("cross-project merge: %+v %v", projectItem, err)
	}
	input.ProjectID, input.Kind = "", domain.KnowledgeKindConvention
	otherKind, err := svc.CreateItem(ctx, input)
	if err != nil || otherKind.ID == candidate.ID {
		t.Fatalf("cross-kind merge: %+v %v", otherKind, err)
	}
	createRule := func(name string) domain.HarnessAsset {
		t.Helper()
		a, err := rules.CreateAsset(ctx, harness.CreateAssetInput{Kind: domain.HarnessKindRule, Name: name, Content: "rule"})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	first, second := createRule("first"), createRule("second")
	if _, err := svc.MarkPromotedRule(ctx, candidate.ID, first.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.MarkPromotedRule(ctx, candidate.ID, second.ID, true); !errors.Is(err, knowledge.ErrInvalidState) {
		t.Fatalf("repeated promotion: %v", err)
	}
	if _, err := rules.ArchiveAsset(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	visible, err := store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{Scope: "team"})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range visible {
		if item.ID == candidate.ID && item.PromotedRuleAssetID != "" {
			t.Fatalf("archived rule still blocks promotion in the catalog: %+v", item)
		}
	}
	server := httpapi.NewServer(store, nil, svc, nil)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/knowledge/"+candidate.ID+"/promote-rule", nil))
	var promoted struct {
		Item      domain.KnowledgeItem
		RuleAsset domain.HarnessAsset
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &promoted) != nil || promoted.RuleAsset.ID == "" ||
		promoted.Item.PromotedRuleAssetID != promoted.RuleAsset.ID || promoted.RuleAsset.ID == first.ID {
		t.Fatalf("HTTP promotion after archive: %d %s", response.Code, response.Body.String())
	}
}

func TestKnowledgeTeamUsageAcrossProjects(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	now := time.Now().UTC()
	for _, item := range []domain.KnowledgeItem{
		{ID: "team", Title: "Team"},
		{ID: "local", Title: "Private", ProjectID: "p1"},
	} {
		item.Status, item.Kind = domain.KnowledgeStatusActive, domain.KnowledgeKindTechnical
		item.CreatedAt, item.UpdatedAt = now.AddDate(0, 0, -21), now
		if err := store.CreateKnowledgeItem(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CreateKnowledgeAccessLogs(ctx, []domain.KnowledgeAccessLog{
		{ID: "team-read", ProjectID: "p2", Action: "read", KnowledgeItemID: "team", CreatedAt: now},
		{ID: "other-search", ProjectID: "p2", Action: "search", Query: "other project query", CreatedAt: now},
		{ID: "historic-read", ProjectID: "p1", Action: "read", KnowledgeItemID: "historical-item", CreatedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	report, err := knowledge.NewService(store).HealthSummary(ctx, "p1", 30)
	if err != nil {
		t.Fatal(err)
	}
	if report.Usage.UnusedActiveCount != 1 || len(report.Actionable.UnusedActive) != 1 || report.Actionable.UnusedActive[0].ID != "local" {
		t.Fatalf("cross-project heat: %+v", report)
	}
	if report.Usage.ReadCount != 1 || report.Usage.SearchCount != 0 || len(report.TopZeroHitQueries) != 0 ||
		len(report.TopReadItems) != 1 || report.TopReadItems[0].Title != "historical-item" {
		t.Fatalf("project usage: %+v", report)
	}
}

func TestKnowledgeMixedSearchAndLiteralStoreFilter(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	svc := knowledge.NewService(store)
	create := func(item domain.KnowledgeItem) {
		t.Helper()
		item.Kind, item.Content = domain.KnowledgeKindTechnical, "指南"
		if _, err := svc.CreateItem(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	create(domain.KnowledgeItem{ID: "noisy", Title: "超时超时网关"})
	create(domain.KnowledgeItem{ID: "title", Title: "NGINX"})
	for _, query := range []string{"%", "_"} {
		hits, err := store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{Query: query})
		if err != nil || len(hits) != 0 {
			t.Fatalf("before adding anchor, literal %q matched %+v, err=%v", query, hits, err)
		}
	}
	create(domain.KnowledgeItem{ID: "anchor", Title: "连接", EvidenceAnchor: "docs/keepalive_100%.md", Tags: []string{"网关"}})
	for query, wantField := range map[string]string{"排查KEEPALIVE证据": "evidenceAnchor", "如何调整网关超时": "tags", "文档/keepalive_100%.md": "evidenceAnchor"} {
		got, err := svc.TrialSearch(ctx, "", query, "", 5)
		if err != nil || len(got) == 0 || got[0].ID != "anchor" || !slices.Contains(got[0].MatchedFields, wantField) {
			t.Errorf("%s: %+v %v", query, got, err)
		}
	}
	got, err := svc.TrialSearch(ctx, "", "如何NGINX超时", "", 5)
	if err != nil || len(got) == 0 || got[0].ID != "title" {
		t.Fatalf("mixed title: %+v %v", got, err)
	}
	for query, want := range map[string]string{"nGiNx": "title", "网关": "", "_": "anchor", "%": "anchor"} {
		hits, err := store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{Query: query})
		if err != nil {
			t.Fatal(err)
		}
		if want == "" {
			if len(hits) != 2 {
				t.Errorf("tag/title %q matched %+v", query, hits)
			}
		} else if len(hits) != 1 || hits[0].ID != want {
			t.Errorf("%q matched %+v", query, hits)
		}
	}
}
