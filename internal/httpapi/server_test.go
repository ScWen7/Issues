package httpapi_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/httpapi"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
	"github.com/google/uuid"
)

func initGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init"},
		{"config", "user.name", "Test"},
		{"config", "user.email", "test@example.com"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "README.md"},
		{"commit", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func doJSON(t *testing.T, srv http.Handler, method, path string, body any, opts ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Reader
	if body != nil {
		if s, ok := body.(string); ok {
			buf = *bytes.NewReader([]byte(s))
		} else {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			buf = *bytes.NewReader(b)
		}
	} else {
		buf = *bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, &buf)
	for _, opt := range opts {
		opt(req)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestHTTPAPIEndToEndAndHarness(t *testing.T) {
	store := pgtest.Open(t)
	kSvc := knowledge.NewService(store)
	repoDir := initGitRepo(t)
	var implPrompts []string
	execMock := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.GateTool == "submit_implement_result" {
			implPrompts = append(implPrompts, req.Prompt)
		}
		return (&runtime.MockExecutor{}).Execute(ctx, req)
	}}
	engine := workflow.NewEngine(store, execMock, kSvc, runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	srv := httpapi.NewServer(store, engine, kSvc, nil)

	rec := doJSON(t, srv, http.MethodPost, "/api/projects", map[string]any{
		"name": "Demo", "repoPath": repoDir,
		"defaultWorkflowId": domain.TemplateIDStandardDelivery, "defaultModelAlias": "implementer",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", rec.Code, rec.Body.String())
	}
	var proj domain.Project
	_ = json.Unmarshal(rec.Body.Bytes(), &proj)

	rec = doJSON(t, srv, http.MethodPost, "/api/harness/assets", map[string]any{
		"kind": "rule", "slug": "compat-rule", "name": "兼容守则",
		"content": "HTTP_TEAM_RULE_V1\n禁止破坏结构。",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create asset: %d %s", rec.Code, rec.Body.String())
	}
	var rule domain.HarnessAsset
	_ = json.Unmarshal(rec.Body.Bytes(), &rule)
	if rec = doJSON(t, srv, http.MethodPost, "/api/harness/assets/"+rule.ID+"/publish", map[string]any{"releaseNote": "v1"}); rec.Code != http.StatusOK {
		t.Fatalf("publish: %d %s", rec.Code, rec.Body.String())
	}
	if rec = doJSON(t, srv, http.MethodPut, "/api/harness/assets/"+rule.ID+"/draft", map[string]any{"content": "HTTP_TEAM_RULE_DRAFT_V2"}); rec.Code != http.StatusOK {
		t.Fatalf("update draft: %d %s", rec.Code, rec.Body.String())
	}
	if rec = doJSON(t, srv, http.MethodPost, "/api/harness/bindings", map[string]any{"assetId": rule.ID, "stageKey": "implement"}); rec.Code != http.StatusCreated {
		t.Fatalf("bind: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, srv, http.MethodGet, "/api/harness/resolve?projectId="+proj.ID+"&stageKey=implement&stepKey=implement", nil)
	var snap domain.HarnessStepSnapshot
	_ = json.Unmarshal(rec.Body.Bytes(), &snap)
	if rec.Code != http.StatusOK || len(snap.Items) != 1 || snap.Items[0].VersionNo != 1 {
		t.Fatalf("resolve snapshot: %d %+v", rec.Code, snap)
	}
	if rec = doJSON(t, srv, http.MethodPost, "/api/harness/import/preview", map[string]any{
		"projectId": proj.ID, "items": []map[string]any{{"filename": "err.md", "content": "# Err\nJSON only."}},
	}); rec.Code != http.StatusOK {
		t.Fatalf("import preview: %d %s", rec.Code, rec.Body.String())
	}
	if rec = doJSON(t, srv, http.MethodPost, "/api/harness/import/apply", map[string]any{
		"projectId": proj.ID, "items": []map[string]any{{"filename": "err.md", "content": "# Err\nJSON only.", "action": "create"}},
	}); rec.Code != http.StatusOK {
		t.Fatalf("import apply: %d %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, srv, http.MethodPost, "/api/tasks", map[string]any{
		"projectId": proj.ID, "title": "Smoke Task", "businessSymptom": "验证闭环",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create task: %d %s", rec.Code, rec.Body.String())
	}
	var created workflow.CreateTaskResult
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	for _, step := range []struct {
		path string
		body any
	}{
		{"/api/runs/" + created.Run.ID + "/advance", map[string]any{}},
		{"/api/runs/" + created.Run.ID + "/nodes/clarify/confirm", map[string]any{"autoAdvance": true}},
		{"/api/runs/" + created.Run.ID + "/nodes/plan/confirm", map[string]any{"autoAdvance": true}},
	} {
		if rec = doJSON(t, srv, http.MethodPost, step.path, step.body); rec.Code != http.StatusOK {
			t.Fatalf("POST %s: %d %s", step.path, rec.Code, rec.Body.String())
		}
	}
	if len(implPrompts) != 1 || !strings.Contains(implPrompts[0], "HTTP_TEAM_RULE_V1") || strings.Contains(implPrompts[0], "HTTP_TEAM_RULE_DRAFT_V2") {
		t.Fatalf("unexpected implement prompt rules: %+v", implPrompts)
	}

	rec = doJSON(t, srv, http.MethodGet, "/api/stage-sops", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list platform stage sops: %d %s", rec.Code, rec.Body.String())
	}
	var platSOPs struct {
		StageSOPs []struct {
			StageKey domain.StageKey `json:"stageKey"`
			SOP      domain.StageSOP `json:"sop"`
		} `json:"stageSops"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &platSOPs); err != nil || len(platSOPs.StageSOPs) != len(domain.SOPSupportedStages()) {
		t.Fatalf("unexpected platform stage sops payload: err=%v len=%d body=%s", err, len(platSOPs.StageSOPs), rec.Body.String())
	}
	implSOP := platSOPs.StageSOPs[2].SOP
	for _, item := range platSOPs.StageSOPs {
		if item.StageKey == domain.StageImplement {
			implSOP = item.SOP
			break
		}
	}
	implSOP.Description = "platform sop baseline test"
	if rec = doJSON(t, srv, http.MethodPut, "/api/stage-sops/implement", implSOP); rec.Code != http.StatusOK {
		t.Fatalf("update platform stage sop: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, srv, http.MethodGet, "/api/stage-sops", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "platform sop baseline test") {
		t.Fatalf("expected updated platform sop in GET /api/stage-sops: %d %s", rec.Code, rec.Body.String())
	}
}

func TestRunWorkbenchAndSSEUUIDCursor(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	proj := domain.Project{ID: "p-sse", Name: "SSE", RepoPath: initGitRepo(t), DefaultModelAlias: "fast", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	srv := httpapi.NewServer(store, engine, knowledge.NewService(store), nil)

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "SSE Task", BusinessSymptom: "replay"})
	if err != nil {
		t.Fatal(err)
	}
	if rec := doJSON(t, srv, http.MethodPost, "/api/runs/"+created.Run.ID+"/advance", nil); rec.Code != http.StatusOK {
		t.Fatalf("advance failed: %d %s", rec.Code, rec.Body.String())
	}
	events, err := store.ListRunEvents(ctx, created.Run.ID, 0)
	if err != nil || len(events) == 0 {
		t.Fatalf("events: %+v %v", events, err)
	}
	if len(events) < 2 {
		if _, err := store.AppendRunEvent(ctx, domain.AttemptEvent{
			ID: uuid.NewString(), AttemptID: events[0].AttemptID, RunID: created.Run.ID,
			Type: domain.EventTypeSystem, PayloadJSON: `{"msg":"second"}`, CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
		events, _ = store.ListRunEvents(ctx, created.Run.ID, 0)
	}
	firstID, lastID := events[0].ID, events[len(events)-1].ID

	rec := doJSON(t, srv, http.MethodGet, "/api/runs/"+created.Run.ID+"?view=workbench", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("workbench view: %d %s", rec.Code, rec.Body.String())
	}
	var wb map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &wb)
	if _, ok := wb["eventCursor"]; !ok {
		t.Fatalf("missing eventCursor in workbench response: %v", wb)
	}
	if _, hasEvents := wb["events"]; hasEvents {
		t.Fatalf("workbench should omit events")
	}
	if _, hasWS := wb["workspaceState"]; hasWS {
		t.Fatalf("workbench should omit workspaceState")
	}
	if rec = doJSON(t, srv, http.MethodGet, "/api/runs/"+created.Run.ID+"/events?afterSeq=-1", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for negative afterSeq, got %d", rec.Code)
	}
	if rec = doJSON(t, srv, http.MethodGet, "/api/runs/missing-run/events", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown run, got %d", rec.Code)
	}

	ts := httptest.NewServer(srv)
	defer ts.Close()
	for _, tc := range []struct {
		url, lastHeader string
	}{
		{ts.URL + "/api/runs/" + created.Run.ID + "/events?afterEventId=" + firstID, ""},
		{ts.URL + "/api/runs/" + created.Run.ID + "/events?afterEventId=", firstID},
	} {
		reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, tc.url, nil)
		if tc.lastHeader != "" {
			req.Header.Set("Last-Event-ID", tc.lastHeader)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		sc := bufio.NewScanner(resp.Body)
		var out strings.Builder
		for sc.Scan() {
			out.WriteString(sc.Text() + "\n")
			if strings.Contains(sc.Text(), lastID) {
				break
			}
		}
		resp.Body.Close()
		cancel()
		if !strings.Contains(out.String(), lastID) || strings.Contains(out.String(), firstID) {
			t.Fatalf("unexpected SSE replay (%s): %s", tc.url, out.String())
		}
	}
}

func TestAnalyticsDaysWindowAndCycleTimes(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	srv := httpapi.NewServer(store, nil, nil, nil)
	if rec := doJSON(t, srv, http.MethodGet, "/api/analytics?days=0", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for days=0, got %d", rec.Code)
	}

	now := time.Now().UTC()
	oldAt := now.Add(-30 * 24 * time.Hour)
	createdAt, readyAt, acceptedAt := now.Add(-2*time.Hour), now.Add(-time.Hour), now.Add(-30*time.Minute)
	if err := store.CreateProject(ctx, domain.Project{ID: "p-ana", Name: "Analytics", RepoPath: t.TempDir(), CreatedAt: oldAt, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTask(ctx, domain.Task{ID: "t-old", ProjectID: "p-ana", Title: "Old", Status: domain.TaskStatusDraft, CreatedAt: oldAt, UpdatedAt: oldAt}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRun(ctx, domain.Run{ID: "r-old", TaskID: "t-old", ProjectID: "p-ana", WorkflowTemplateID: domain.TemplateIDStandardDelivery, Status: domain.RunStatusCompleted, CreatedAt: oldAt, UpdatedAt: oldAt}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTask(ctx, domain.Task{
		ID: "t-new", ProjectID: "p-ana", Title: "New", Status: domain.TaskStatusAccepted,
		CreatedAt: createdAt, ReadyForAcceptAt: &readyAt, AcceptedAt: &acceptedAt, UpdatedAt: acceptedAt,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRun(ctx, domain.Run{ID: "r-new", TaskID: "t-new", ProjectID: "p-ana", WorkflowTemplateID: domain.TemplateIDStandardDelivery, Status: domain.RunStatusCompleted, CreatedAt: createdAt, UpdatedAt: acceptedAt}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []domain.BreakpointKind{domain.BreakpointReviewWaived, domain.BreakpointManualHandoff} {
		if err := store.AppendBreakpointEvent(ctx, domain.BreakpointEvent{
			ID: uuid.NewString(), TaskID: "t-new", RunID: "r-new", Kind: kind, Summary: string(kind), CreatedAt: readyAt,
		}); err != nil {
			t.Fatal(err)
		}
	}

	rec := doJSON(t, srv, http.MethodGet, "/api/analytics?projectId=p-ana&days=7", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("analytics: %d %s", rec.Code, rec.Body.String())
	}
	var got domain.AnalyticsResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got.Summary.UniqueTasks != 1 || got.Summary.TotalRuns != 1 || got.Delivery.AcceptedTasks != 1 ||
		got.Delivery.AvgTimeToReadyForAcceptMS <= 0 || got.Delivery.AvgAcceptanceWaitMS <= 0 ||
		got.Delivery.WaiverCount != 1 || got.Delivery.TakeoverCount != 1 ||
		got.Delivery.BreakpointBreakdown[domain.BreakpointReviewWaived] != 1 {
		t.Fatalf("unexpected analytics metrics: summary=%+v delivery=%+v", got.Summary, got.Delivery)
	}
}

func TestKnowledgeExpiryAndHarnessDirGuard(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	kSvc := knowledge.NewService(store)
	srv := httpapi.NewServer(store, nil, kSvc, nil)

	rec := doJSON(t, srv, http.MethodPost, "/api/knowledge", `{"title":"分页规则","kind":"convention","content":"从第一页开始。"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create knowledge: %d %s", rec.Code, rec.Body.String())
	}
	var item domain.KnowledgeItem
	_ = json.Unmarshal(rec.Body.Bytes(), &item)
	if rec = doJSON(t, srv, http.MethodGet, "/api/knowledge/search?q=分页", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), item.ID) {
		t.Fatalf("search failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec = doJSON(t, srv, http.MethodPost, "/api/knowledge/"+item.ID+"/promote-rule", nil); rec.Code != http.StatusOK {
		t.Fatalf("promote failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec = doJSON(t, srv, http.MethodPost, "/api/knowledge/"+item.ID+"/promote-rule", nil); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate promote expected 409, got %d", rec.Code)
	}

	expiredAt := time.Now().UTC().Add(-time.Hour)
	expItem := domain.KnowledgeItem{
		ID: uuid.NewString(), Title: "过期条目", Content: "旧规范", Kind: domain.KnowledgeKindTechnical,
		Status: domain.KnowledgeStatusActive, SourceType: "human", Version: 1, TTLDays: 1,
		ExpiresAt: &expiredAt, CreatedAt: expiredAt.Add(-time.Hour), UpdatedAt: expiredAt.Add(-time.Hour),
	}
	if err := store.CreateKnowledgeItem(ctx, expItem); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, srv, http.MethodGet, "/api/knowledge", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list knowledge: %d", rec.Code)
	}
	gotExp, err := store.GetKnowledgeItem(ctx, expItem.ID)
	if err != nil || gotExp.Status != domain.KnowledgeStatusNeedsReview {
		t.Fatalf("expected expired item needs_review, got %+v (%v)", gotExp, err)
	}
	if rec = doJSON(t, srv, http.MethodPost, "/api/knowledge/"+item.ID+"/feedback", map[string]any{"reason": "outdated", "detail": "stale"}); rec.Code != http.StatusOK {
		t.Fatalf("feedback: %d %s", rec.Code, rec.Body.String())
	}
	logs, err := store.ListKnowledgeAccessLogs(ctx, repo.KnowledgeAccessLogFilter{KnowledgeItemID: item.ID})
	if err != nil || len(logs) != 1 || logs[0].Action != "flag" {
		t.Fatalf("expected flag access log, got %+v (%v)", logs, err)
	}

	localDir := filepath.Join(t.TempDir(), "local-skill")
	_ = os.MkdirAll(localDir, 0o755)
	_ = os.WriteFile(filepath.Join(localDir, "SKILL.md"), []byte("# Local Skill\nBody"), 0o644)
	if rec = doJSON(t, srv, http.MethodPost, "/api/harness/import/dir/preview", map[string]any{"dirPath": localDir}, func(r *http.Request) {
		r.RemoteAddr = "192.0.2.1:1234"
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback dir preview expected 403, got %d", rec.Code)
	}
	if rec = doJSON(t, srv, http.MethodPost, "/api/harness/import/dir/preview", map[string]any{"dirPath": "/etc"}, func(r *http.Request) {
		r.RemoteAddr = "127.0.0.1:1234"
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("/etc dir preview expected 400, got %d", rec.Code)
	}
}
