package httpapi_test

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/httpapi"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
)

func TestKnowledgeTrialHealthAndRuleDraft(t *testing.T) {
	store := pgtest.Open(t)
	server := httpapi.NewServer(store, nil, knowledge.NewService(store), nil)
	streamServer := httptest.NewServer(server)
	defer streamServer.Close()
	client := &http.Client{Timeout: 10 * time.Second}
	stream, err := client.Get(streamServer.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	scanner := bufio.NewScanner(stream.Body)
	if !scanner.Scan() || scanner.Text() != "event: ready" {
		t.Fatal("SSE stream did not become ready")
	}
	assertEvent := func(entityType, id, projectID, action string) {
		t.Helper()
		for scanner.Scan() {
			if scanner.Text() != "event: entity.changed" {
				continue
			}
			if !scanner.Scan() {
				t.Fatal("missing SSE payload")
			}
			var event httpapi.AppEntityEvent
			if err := json.Unmarshal([]byte(strings.TrimPrefix(scanner.Text(), "data: ")), &event); err != nil {
				t.Fatal(err)
			}
			if event.EntityType != entityType || event.ID != id || event.ProjectID != projectID || event.Action != action {
				t.Fatalf("unexpected SSE event: %+v", event)
			}
			return
		}
		t.Fatalf("missing SSE event: %v", scanner.Err())
	}
	request := func(method, path, body string, want int, dst any) {
		t.Helper()
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		if rec.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, rec.Code, want, rec.Body)
		}
		if dst != nil {
			if err := json.Unmarshal(rec.Body.Bytes(), dst); err != nil {
				t.Fatal(err)
			}
		}
	}

	var source domain.KnowledgeItem
	request("POST", "/api/knowledge", `{"title":"分页规则","kind":"convention","content":"客户端从第一页开始请求。","sourceType":"distill","status":"candidate"}`, 201, &source)
	if source.SourceType != "human" || source.Status != domain.KnowledgeStatusActive {
		t.Fatal(source)
	}
	assertEvent("knowledge", source.ID, "", "created")
	var search struct{ Items []knowledge.SearchResult }
	request("GET", "/api/knowledge/search?projectId=one&q=分页", "", 200, &search)
	if len(search.Items) != 1 || search.Items[0].ID != source.ID || len(search.Items[0].MatchedFields) != 1 || search.Items[0].MatchedFields[0] != "title" {
		t.Fatal(search)
	}

	var promoted struct {
		Item      domain.KnowledgeItem
		RuleAsset domain.HarnessAsset
	}
	request("POST", "/api/knowledge/"+source.ID+"/promote-rule", "", 200, &promoted)
	if promoted.Item.Status != domain.KnowledgeStatusActive || promoted.RuleAsset.ID == "" || promoted.Item.PromotedRuleAssetID != promoted.RuleAsset.ID || promoted.RuleAsset.PublishedVersionID != "" || promoted.RuleAsset.Kind != domain.HarnessKindRule || len(promoted.RuleAsset.DraftBundle.Files) != 1 || promoted.RuleAsset.DraftBundle.Files[0].Content != source.Content {
		t.Fatal(promoted)
	}
	assertEvent("knowledge", source.ID, "", "updated")
	assertEvent("harness", promoted.RuleAsset.ID, "", "created")
	request("POST", "/api/knowledge/"+source.ID+"/promote-rule", "", 409, nil)
	var health knowledge.HealthSummary
	request("GET", "/api/knowledge/health?projectId=one", "", 200, &health)
	if health.Counts.Total != 1 || health.Counts.Active != 1 || health.Counts.PromotedToRuleCount != 1 || health.Usage.SearchCount != 0 || health.Usage.ReadCount != 0 {
		t.Fatal(health)
	}
	var logs struct{ Logs []domain.KnowledgeAccessLog }
	request("GET", "/api/knowledge/access-logs", "", 200, &logs)
	if logs.Logs == nil || len(logs.Logs) != 0 {
		t.Fatal(logs)
	}

	request("PUT", "/api/knowledge/"+source.ID, `{"title":"分页约定"}`, 200, &source)
	assertEvent("knowledge", source.ID, "", "updated")
	request("POST", "/api/knowledge/"+source.ID+"/deprecate", "", 200, &source)
	assertEvent("knowledge", source.ID, "", "updated")
	request("POST", "/api/knowledge/"+source.ID+"/reactivate", "", 200, &source)
	assertEvent("knowledge", source.ID, "", "updated")

	for _, query := range []string{
		"status=active&status=needs_review&kind=convention&kind=technical",
		"status=active,needs_review&kind=convention,technical",
	} {
		var listed struct{ Items []domain.KnowledgeItem }
		request("GET", "/api/knowledge?"+query, "", 200, &listed)
		if len(listed.Items) != 1 || listed.Items[0].ID != source.ID {
			t.Fatal(listed)
		}
	}
	var overridden domain.KnowledgeItem
	request("POST", "/api/knowledge", `{"projectId":"one","title":"项目经验","kind":"technical","content":"原正文"}`, 201, &overridden)
	assertEvent("knowledge", overridden.ID, "one", "created")
	request("POST", "/api/knowledge/"+overridden.ID+"/promote-rule", `{"projectId":"","name":"团队规范","slug":"team-rule","description":"规则说明","content":"修订正文","deprecateSource":true}`, 200, &promoted)
	if promoted.Item.Status != domain.KnowledgeStatusDeprecated || promoted.Item.ProjectID != "one" || promoted.RuleAsset.ProjectID != "" || promoted.RuleAsset.Name != "团队规范" || promoted.RuleAsset.Slug != "team-rule" || promoted.RuleAsset.Description != "规则说明" || promoted.RuleAsset.DraftBundle.Files[0].Content != "修订正文" {
		t.Fatal(promoted)
	}
	assertEvent("knowledge", overridden.ID, "one", "updated")
	assertEvent("harness", promoted.RuleAsset.ID, "", "created")

	var expired domain.KnowledgeItem
	request("POST", "/api/knowledge", `{"title":"过期经验","kind":"technical","content":"旧正文"}`, 201, &expired)
	assertEvent("knowledge", expired.ID, "", "created")
	past := time.Now().UTC().Add(-time.Hour)
	expired.ExpiresAt = &past
	if err := store.UpdateKnowledgeItem(t.Context(), expired); err != nil {
		t.Fatal(err)
	}
	request("POST", "/api/knowledge/"+expired.ID+"/promote-rule", "", 409, nil)
	assertEvent("knowledge", expired.ID, "", "updated")
	expired, err = store.GetKnowledgeItem(t.Context(), expired.ID)
	if err != nil || expired.Status != domain.KnowledgeStatusNeedsReview || expired.FlagReason != "超过有效期，待人工复核" || expired.PromotedRuleAssetID != "" {
		t.Fatalf("expired promotion: %+v %v", expired, err)
	}

	now := time.Now().UTC()
	if err := store.CreateKnowledgeAccessLogs(t.Context(), []domain.KnowledgeAccessLog{
		{ID: "miss", ProjectID: "one", Actor: "workflow", Action: "search", Query: "缺页", CreatedAt: now},
		{ID: "hit", ProjectID: "one", Actor: "workflow", Action: "search", Query: "分页", HitCount: 1, CreatedAt: now},
		{ID: "read", ProjectID: "one", Actor: "workflow", Action: "read", KnowledgeItemID: source.ID, KnowledgeVersion: source.Version, CreatedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	request("GET", "/api/knowledge/health", "", 200, &health)
	if health.Usage.ZeroHitRate != 0.5 || health.Usage.DistinctItemsRead != 1 || len(health.TopReadItems) != 1 || health.TopReadItems[0].Title != source.Title || len(health.TopZeroHitQueries) != 1 || health.TopZeroHitQueries[0].Query != "缺页" {
		t.Fatal(health)
	}
}
