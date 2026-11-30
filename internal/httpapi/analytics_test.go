package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/httpapi"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
)

func TestAnalyticsEndpointAggregatesNativeUsageAndDelivery(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	project := domain.Project{ID: "p1", Name: "ReportHub", RepoPath: "/tmp/repo", DefaultWorkflowID: "standard-delivery", CreatedAt: now.Add(-72 * time.Hour), UpdatedAt: now}
	if err := store.CreateProject(ctx, project); err != nil {
		t.Fatalf("create project: %v", err)
	}
	tpl := domain.StandardDeliveryTemplate()
	task := domain.Task{ID: "t1", ProjectID: project.ID, Title: "修复分页", Status: domain.TaskStatusAccepted, AgreementVersion: 1, CreatedAt: now.Add(-48 * time.Hour), UpdatedAt: now, AcceptedAt: &now}
	if err := store.CreateTask(ctx, task); err != nil {
		t.Fatalf("create task: %v", err)
	}
	completed := now.Add(-2 * time.Hour)
	run := domain.Run{ID: "r1", TaskID: task.ID, ProjectID: project.ID, WorkflowTemplateID: tpl.ID, TemplateSnapshot: tpl, WorkspacePath: "/tmp/repo", Status: domain.RunStatusCompleted, CreatedAt: now.Add(-4 * time.Hour), UpdatedAt: completed, CompletedAt: &completed}
	if err := store.CreateRun(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	activation := domain.NodeActivation{ID: "a1", RunID: run.ID, NodeKey: "implement", BranchKey: "main", Round: 1, Status: domain.NodeStatusSucceeded, TriggeredBy: "initial", CreatedAt: run.CreatedAt, UpdatedAt: completed}
	if err := store.CreateNodeActivation(ctx, activation); err != nil {
		t.Fatalf("create activation: %v", err)
	}
	attempt := domain.NodeAttempt{
		ID: "att1", ActivationID: activation.ID, RunID: run.ID, TaskID: task.ID, NodeKey: "implement", AttemptNumber: 1, AgreementVersion: 1,
		Status: domain.NodeStatusSucceeded, DurationMS: 90_000, StartedAt: run.CreatedAt, FinishedAt: &completed,
		Usage: map[string]domain.TokenUsage{"glm-5.3-flash": {InputTokens: 100, OutputTokens: 40, CacheReadTokens: 60, CostUSDTicks: 20_000_000}},
	}
	if err := store.CreateNodeAttempt(ctx, attempt); err != nil {
		t.Fatalf("create attempt: %v", err)
	}
	if err := store.AppendAttemptEvent(ctx, domain.AttemptEvent{ID: "e1", AttemptID: attempt.ID, RunID: run.ID, Seq: 1, Type: domain.EventTypeToolResult, PayloadJSON: `{"output":"Exit Code: 0"}`, CreatedAt: run.CreatedAt.Add(time.Minute)}); err != nil {
		t.Fatalf("append event: %v", err)
	}
	if err := store.CreateHumanGate(ctx, domain.HumanGate{ID: "g1", TaskID: task.ID, RunID: run.ID, NodeKey: "clarify", Title: "确认口径", Status: domain.HumanGateResolved, CreatedAt: run.CreatedAt, ResolvedAt: &completed}); err != nil {
		t.Fatalf("create gate: %v", err)
	}
	if err := store.CreateDeliveryReceipt(ctx, domain.DeliveryReceipt{ID: "dr1", TaskID: task.ID, RunID: run.ID, AgreementVersion: 1, CheckerPassed: true, CreatedAt: completed}); err != nil {
		t.Fatalf("create receipt: %v", err)
	}
	if err := store.CreateAcceptanceDecision(ctx, domain.AcceptanceDecision{ID: "ad1", TaskID: task.ID, RunID: run.ID, DeliveryReceiptID: "dr1", AgreementVersion: 1, Outcome: domain.AcceptanceOutcomeAccepted, CreatedAt: now}); err != nil {
		t.Fatalf("create decision: %v", err)
	}

	session := domain.ChatSession{ID: "s1", ProjectID: project.ID, Title: "分页分析", ModelAlias: "fast", PromotedTaskID: task.ID, CreatedAt: now.Add(-5 * time.Hour), UpdatedAt: now}
	if err := store.CreateChatSession(ctx, session); err != nil {
		t.Fatalf("create chat session: %v", err)
	}
	msg := domain.ChatMessage{ID: "m1", SessionID: session.ID, Role: "assistant", Content: "已完成", Status: domain.ChatMessageCompleted, DurationMS: 30_000, CreatedAt: now.Add(-3 * time.Hour), Usage: map[string]domain.TokenUsage{"glm-5.3-flash": {InputTokens: 50, OutputTokens: 20, CacheReadTokens: 30}}}
	if err := store.CreateChatMessage(ctx, msg); err != nil {
		t.Fatalf("create chat message: %v", err)
	}

	srv := httpapi.NewServer(store, nil, nil, nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/analytics?projectId=p1&grain=day", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("analytics expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var got domain.AnalyticsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode analytics: %v", err)
	}
	if got.Summary.TotalRuns != 1 || got.Summary.CompletedRuns != 1 || got.Summary.UniqueTasks != 1 {
		t.Fatalf("summary run counts mismatch: %+v", got.Summary)
	}
	if got.Summary.TotalTokens != 300 || got.Summary.SopTokens != 200 || got.Summary.ChatTokens != 100 {
		t.Fatalf("token totals mismatch: %+v", got.Summary)
	}
	if got.Summary.CostUSDTicks != 20_000_000 {
		t.Fatalf("cost ticks mismatch: %+v", got.Summary)
	}
	if len(got.Trend) != 1 || got.Trend[0].Runs != 1 || got.Trend[0].Tokens != 300 || got.Trend[0].Tasks != 1 {
		t.Fatalf("trend mismatch: %+v", got.Trend)
	}
	if len(got.Workflows) != 1 || got.Workflows[0].Tokens != 200 {
		t.Fatalf("workflow breakdown mismatch: %+v", got.Workflows)
	}
	if len(got.Nodes) != 1 || got.Nodes[0].Tokens != 200 {
		t.Fatalf("node breakdown mismatch: %+v", got.Nodes)
	}
	if got.Chat.Sessions != 1 || got.Chat.PromotedTasks != 1 || got.Chat.Tokens != 100 {
		t.Fatalf("chat stats mismatch: %+v", got.Chat)
	}
	if got.Delivery.TotalTasks != 1 || got.Delivery.TasksWithRuns != 1 || got.Delivery.TasksWithReceipts != 1 || got.Delivery.AcceptedTasks != 1 {
		t.Fatalf("delivery mismatch: %+v", got.Delivery)
	}
	if got.Coverage.RunsWithUsage != 1 || got.Coverage.ChatMessagesWithUsage != 1 || got.Coverage.ToolResultEvents != 1 {
		t.Fatalf("coverage mismatch: %+v", got.Coverage)
	}
}
