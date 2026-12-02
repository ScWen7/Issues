package workflow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func TestKnowledgeCatalogReceiptsAndWorkflowFeedback(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		gateOnly, deactivate bool
	}{
		{"mcp_and_gate", false, false}, {"gate_only", true, false}, {"deactivated_after_freeze", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testKnowledgeCatalogReceiptsAndWorkflowFeedback(t, tc.gateOnly, tc.deactivate)
		})
	}
}

func testKnowledgeCatalogReceiptsAndWorkflowFeedback(t *testing.T, gateOnly, deactivate bool) {
	ctx := context.Background()
	store := pgtest.Open(t)
	now := time.Now().UTC()
	project := domain.Project{ID: "knowledge-project", Name: "Knowledge", RepoPath: initTempGitRepo(t), DefaultWorkflowID: domain.TemplateIDStandardDelivery, DefaultModelAlias: "implementer", CreatedAt: now, UpdatedAt: now}
	if err := store.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	svc := knowledge.NewService(store)
	item, err := svc.CreateItem(ctx, domain.KnowledgeItem{ProjectID: project.ID, Kind: domain.KnowledgeKindTechnical, Title: "分页约定", Content: "分页响应使用数组"})
	if err != nil {
		t.Fatal(err)
	}
	executor := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.Knowledge == nil || len(req.Knowledge.Items) != 1 {
			t.Fatalf("missing frozen knowledge: %+v", req.Knowledge)
		}
		if strings.Contains(req.Prompt, item.Title) || strings.Contains(req.Prompt, item.Content) {
			t.Fatal("knowledge pre-injected into prompt")
		}
		server := runtime.NewGateMCPServer("", "")
		server.DisableGateTools = true
		server.Knowledge = req.Knowledge
		server.KnowledgeReceiptPath = filepath.Join(t.TempDir(), "knowledge.jsonl")
		calls := []string{
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_knowledge","arguments":{"query":"分页"}}}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read_knowledge","arguments":{"id":"` + item.ID + `"}}}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"flag_knowledge","arguments":{"id":"` + item.ID + `","reason":"outdated","detail":"接口已更新"}}}`,
			`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read_knowledge","arguments":{"id":"outside"}}}`,
		}
		var output bytes.Buffer
		if err := server.ServeStdio(ctx, strings.NewReader(strings.Join(calls, "\n")+"\n"), &output); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(output.String(), `"isError":true`) {
			t.Fatal("out-of-catalog read accepted")
		}
		events, err := runtime.ReadKnowledgeReceiptsFile(server.KnowledgeReceiptPath)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 3 || events[0].HitCount != 1 || events[1].Version != item.Version {
			t.Fatalf("unexpected receipts: %+v", events)
		}
		payload, _ := json.Marshal(map[string]any{"verdict": "pass", "restatement": "分页需求", "acs": []map[string]any{{"id": "AC-1", "text": "分页可用", "source": "original"}}, "knowledge_feedback": []map[string]any{{"knowledge_item_id": item.ID, "reason": "outdated", "detail": "接口已更新"}}})
		if deactivate {
			if _, err := svc.DeprecateItem(ctx, item.ID); err != nil {
				t.Fatal(err)
			}
		}
		if gateOnly {
			events = nil
		}
		return runtime.ExecuteResult{SessionID: "knowledge-session", KnowledgeEvents: events, GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: now}}, nil
	}}
	engine := workflow.NewEngine(store, executor, svc, runtime.DefaultAliasConfig(), nil)
	knowledgeUpdates := 0
	engine.OnEntityChanged = func(entityType, id, projectID, action string) {
		if entityType == "knowledge" && id == item.ID && projectID == project.ID && action == "updated" {
			knowledgeUpdates++
		}
	}
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: project.ID, Title: "分页", BusinessSymptom: "分页异常", InitialACs: []domain.AcceptanceCriterion{{ID: "AC-1", Text: "分页可用"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{RunID: created.Run.ID, NodeKey: "clarify"}); err != nil {
		t.Fatal(err)
	}
	logs, err := store.ListKnowledgeAccessLogs(ctx, repo.KnowledgeAccessLogFilter{RunID: created.Run.ID})
	wantLogs, wantSearchRead, wantSource, wantActor := 3, 1, "mcp_flag", "workflow"
	if gateOnly {
		wantLogs, wantSearchRead, wantSource, wantActor = 1, 0, "gate_feedback", "workflow_gate"
	}
	if err != nil || len(logs) != wantLogs {
		t.Fatalf("logs=%+v err=%v", logs, err)
	}
	receipts, err := store.ListContextReceiptsByRun(ctx, created.Run.ID)
	if err != nil || len(receipts) != 1 {
		t.Fatalf("receipts=%+v err=%v", receipts, err)
	}
	receipt := receipts[0]
	if len(receipt.InjectedItems) != 0 || len(receipt.SearchedQueries) != wantSearchRead || len(receipt.ReadItems) != wantSearchRead || len(receipt.FlaggedItems) != 1 || receipt.FlaggedItems[0].Source != wantSource {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	for _, log := range logs {
		if log.Actor != wantActor || log.AttemptID != receipt.AttemptID || (log.Action == "flag" && log.KnowledgeVersion != item.Version) {
			t.Fatalf("unexpected log: %+v", log)
		}
	}
	wantFeedback, wantStatus := 1, domain.KnowledgeStatusNeedsReview
	if deactivate {
		wantFeedback, wantStatus = 0, domain.KnowledgeStatusDeprecated
	}
	if knowledgeUpdates != wantFeedback {
		t.Fatalf("knowledge update events = %d", knowledgeUpdates)
	}
	updated, err := svc.GetItem(ctx, item.ID)
	if err != nil || updated.Status != wantStatus || updated.NegativeFeedbackCount != wantFeedback {
		t.Fatalf("feedback not deduplicated: %+v err=%v", updated, err)
	}
	// An empty snapshot still exposes search and records its zero-hit result.
	empty := runtime.NewGateMCPServer("", "")
	empty.DisableGateTools = true
	empty.Knowledge = &runtime.KnowledgeCatalogFile{}
	empty.KnowledgeReceiptPath = filepath.Join(t.TempDir(), "empty.jsonl")
	var output bytes.Buffer
	if err := empty.ServeStdio(ctx, strings.NewReader(callsForEmptyCatalog()), &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "search_knowledge") {
		t.Fatal("empty catalog hides search")
	}
	events, err := runtime.ReadKnowledgeReceiptsFile(empty.KnowledgeReceiptPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].HitCount != 0 {
		t.Fatalf("missing zero-hit receipt: %+v", events)
	}
}

func callsForEmptyCatalog() string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n" + `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search_knowledge","arguments":{"query":"分页"}}}` + "\n"
}
