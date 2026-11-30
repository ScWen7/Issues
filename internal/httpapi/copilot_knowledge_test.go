package httpapi_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/chat"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/httpapi"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func TestCopilotKnowledgeAutonomousRetrieval(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	now := time.Now().UTC()
	proj := domain.Project{ID: "copilot-knowledge", Name: "Knowledge", RepoPath: t.TempDir(), DefaultModelAlias: "fast", CreatedAt: now, UpdatedAt: now}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	svc := knowledge.NewService(store)
	item, err := svc.CreateItem(ctx, domain.KnowledgeItem{Title: "分页知识独特标题", Content: "分页正文独特标记", Kind: domain.KnowledgeKindTechnical})
	if err != nil {
		t.Fatal(err)
	}
	executor := &runtime.MockExecutor{Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if strings.Contains(req.Prompt, item.Title) || strings.Contains(req.Prompt, item.Content) {
			t.Error("chat pre-injected knowledge")
		}
		for _, tool := range []string{"knowledge_search", "knowledge_read", "knowledge_flag", "knowledge_create"} {
			if !strings.Contains(req.Prompt, tool) {
				t.Errorf("missing tool guidance %s", tool)
			}
		}
		return runtime.ExecuteResult{RawOutput: "done"}, nil
	}}
	engine := workflow.NewEngine(store, executor, svc, runtime.DefaultAliasConfig(), nil)
	server := httpapi.NewServer(store, engine, svc, nil)
	chatSvc := chat.NewService(store, executor, engine, runtime.DefaultAliasConfig())
	chatSvc.SetCopilotBridge("http://127.0.0.1", server.MintCopilotToken)
	session, err := chatSvc.CreateSession(ctx, proj.ID, "", "fast", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chatSvc.SendMessage(ctx, chat.SendMessageInput{SessionID: session.ID, Content: "分页"}); err != nil {
		t.Fatal(err)
	}
	token, revoke := server.MintCopilotToken(session.ID, proj.ID)
	defer revoke()
	call := func(tool string, args map[string]any) map[string]json.RawMessage {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"tool": tool, "args": args})
		req := httptest.NewRequest(http.MethodPost, "/api/copilot/tool", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tool, rec.Code, rec.Body.String())
		}
		var result map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	result := call("knowledge_search", map[string]any{"query": "分页"})
	if strings.Contains(string(result["data"]), item.Content) || strings.Contains(string(result["data"]), `"content"`) {
		t.Fatal("search returned full content")
	}
	var hits []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(result["data"], &hits); err != nil || len(hits) != 1 || hits[0].ID != item.ID {
		t.Fatalf("search hits %s", result["data"])
	}
	result = call("knowledge_read", map[string]any{"id": item.ID})
	if !strings.Contains(string(result["data"]), item.Content) {
		t.Fatal("read did not expand content")
	}
	result = call("knowledge_create", map[string]any{"title": "候选", "content": "候选正文", "scope": "team", "kind": "solution"})
	var candidate domain.KnowledgeItem
	if err := json.Unmarshal(result["data"], &candidate); err != nil {
		t.Fatal(err)
	}
	if candidate.Status != domain.KnowledgeStatusCandidate || candidate.SourceType != "copilot" || candidate.ProjectID != "" {
		t.Fatalf("candidate %+v", candidate)
	}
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
	call("knowledge_flag", map[string]any{"id": item.ID, "reason": "outdated", "detail": "已变更"})
	found := false
	for scanner.Scan() {
		if scanner.Text() != "event: entity.changed" {
			continue
		}
		if !scanner.Scan() {
			t.Fatal("missing entity payload")
		}
		var event httpapi.AppEntityEvent
		if err := json.Unmarshal([]byte(strings.TrimPrefix(scanner.Text(), "data: ")), &event); err != nil {
			t.Fatal(err)
		}
		if event.EntityType != "knowledge" || event.ID != item.ID || event.Action != "updated" {
			t.Fatalf("unexpected flag event: %+v", event)
		}
		found = true
		break
	}
	if !found {
		t.Fatalf("missing flag SSE: %v", scanner.Err())
	}
	updated, err := store.GetKnowledgeItem(ctx, item.ID)
	if err != nil || updated.Status != domain.KnowledgeStatusNeedsReview {
		t.Fatalf("feedback item %+v %v", updated, err)
	}
	logs, err := store.ListKnowledgeAccessLogs(ctx, repo.KnowledgeAccessLogFilter{ProjectID: proj.ID})
	if err != nil || len(logs) != 3 {
		t.Fatalf("logs %+v %v", logs, err)
	}
	for _, log := range logs {
		if log.Actor != "copilot" || log.SessionID != session.ID {
			t.Fatalf("log %+v", log)
		}
	}
}
