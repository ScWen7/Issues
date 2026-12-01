package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/chat"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/httpapi"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func initSmokeGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.name", "Smoke Bot")
	runGit("config", "user.email", "smoke@example.com")
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Smoke\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "init")
	return dir
}

func TestHTTPAPIEndToEndSmoke(t *testing.T) {
	store := pgtest.Open(t)

	kSvc := knowledge.NewService(store)
	mockExec := &runtime.MockExecutor{}
	engine := workflow.NewEngine(store, mockExec, kSvc, runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	chatSvc := chat.NewService(store, mockExec, engine, runtime.DefaultAliasConfig())
	srv := httpapi.NewServer(store, engine, kSvc, nil)
	srv.SetChatService(chatSvc)

	// 1. Health check
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health expected 200, got %d", rec.Code)
	}

	// 2. SOP Workflow CRUD (create, update, set project default, delete custom, protect built-in)
	wfBody := `{"name":"自定义四阶段流程","description":"需求澄清到双检查交付","nodes":[{"key":"clarify","name":"需求澄清","kind":"clarify"},{"key":"plan","name":"技术方案","kind":"plan"},{"key":"implement","name":"快速编码","kind":"implement","modelAlias":"implementer"},{"key":"check","name":"确定性检查","kind":"check","commands":["echo ok"]},{"key":"accept","name":"人工验收","kind":"accept"}]}`
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/workflows", bytes.NewBufferString(wfBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create workflow expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var customWF domain.WorkflowTemplate
	_ = json.Unmarshal(rec.Body.Bytes(), &customWF)
	if len(customWF.Edges) != 4 {
		t.Fatalf("expected auto-generated linear edges, got %+v", customWF.Edges)
	}

	// Built-in delete must be rejected
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/workflows/standard-delivery", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected deleting built-in workflow to fail with 400, got %d", rec.Code)
	}

	// 3. Create project bound to a real temp git repo
	repoDir := initSmokeGitRepo(t)
	projBody, _ := json.Marshal(map[string]any{"name": "ReportHub", "repoPath": repoDir})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/projects", bytes.NewReader(projBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create project expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var proj domain.Project
	_ = json.Unmarshal(rec.Body.Bytes(), &proj)

	// 4. Read-only Chatbot session -> message -> 1-click promote to SOP Task!
	chatCreateBody, _ := json.Marshal(map[string]any{"projectId": proj.ID, "modelAlias": "fast"})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/chat/sessions", bytes.NewReader(chatCreateBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create chat session expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var chatSess domain.ChatSession
	_ = json.Unmarshal(rec.Body.Bytes(), &chatSess)

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/chat/sessions/"+chatSess.ID+"/messages", bytes.NewBufferString(`{"content":"分析一下分页问题"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("send chat message expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/chat/sessions/"+chatSess.ID+"/promote", bytes.NewBufferString(`{"autoStart":false}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("promote chat session expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var promoted struct {
		Task domain.Task `json:"task"`
		Run  domain.Run  `json:"run"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &promoted)

	// 5. Mandatory 4-stage spine blocks direct implement before clarify & plan, then clarify -> plan -> implement produces 1 delivery receipt.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/runs/"+promoted.Run.ID+"/nodes/implement/retry", bytes.NewBufferString(`{"mode":"retry_single"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("direct retry implement node before clarify/plan expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	for _, step := range []struct {
		path string
		body string
	}{
		{"/api/runs/" + promoted.Run.ID + "/advance", `{}`},
		{"/api/runs/" + promoted.Run.ID + "/nodes/clarify/confirm", `{"autoAdvance":true}`},
		{"/api/runs/" + promoted.Run.ID + "/nodes/plan/confirm", `{"autoAdvance":true}`},
	} {
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, step.path, bytes.NewBufferString(step.body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s expected 200, got %d: %s", step.path, rec.Code, rec.Body.String())
		}
	}

	// 6. Fetch run detail and verify receipt exists
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/runs/"+promoted.Run.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("get run expected 200, got %d", rec.Code)
	}
	var detail struct {
		DeliveryReceipts []domain.DeliveryReceipt `json:"deliveryReceipts"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &detail)
	if len(detail.DeliveryReceipts) != 1 {
		t.Fatalf("expected 1 delivery receipt, got %d", len(detail.DeliveryReceipts))
	}

	// 7. Bump agreement via API -> old receipt becomes stale -> accept returns 409 Conflict!
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/tasks/"+promoted.Task.ID+"/agreement", bytes.NewBufferString(`{"addAcs":[{"id":"AC-NEW","text":"新增校验"}]}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("update agreement expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	acceptBody, _ := json.Marshal(map[string]any{
		"deliveryReceiptId": detail.DeliveryReceipts[0].ID,
		"outcome":           "accepted",
		"confirmAllAcs":     true,
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/tasks/"+promoted.Task.ID+"/accept", bytes.NewReader(acceptBody)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on stale receipt acceptance, got %d: %s", rec.Code, rec.Body.String())
	}

	// 8. Verify structured Diff, Project Files, Project Git, Runtime Providers, and Task Delete
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/runs/"+promoted.Run.ID+"/diff", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("run diff expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/projects/"+proj.ID+"/files?q=read", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("project files expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/projects/"+proj.ID+"/git", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("project git expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/runtime/providers?projectId="+proj.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("runtime providers expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/tasks/"+promoted.Task.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete task expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 9. Delete custom SOP cleanly
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/workflows/"+customWF.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete custom workflow expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGlobalAndProjectAliasesPersistence(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	kSvc := knowledge.NewService(store)
	mockExec := &runtime.MockExecutor{}
	engine := workflow.NewEngine(store, mockExec, kSvc, runtime.DefaultAliasConfig(), nil)
	chatSvc := chat.NewService(store, mockExec, engine, runtime.DefaultAliasConfig())
	srv := httpapi.NewServer(store, engine, kSvc, nil)
	srv.SetChatService(chatSvc)

	// 1. Update global aliases via PUT /api/aliases
	updateBody := `{
		"defaultAlias": "strong",
		"aliases": {
			"fast": {"provider": "claude", "model": "claude-sonnet-4-5", "thinkingLevel": "low"},
			"strong": {"provider": "devin", "model": "claude-opus-5-5-medium", "thinkingLevel": "high"},
			"architect": {"provider": "codex", "model": "gpt-6.2-sol", "thinkingLevel": "xhigh"}
		}
	}`
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/aliases", bytes.NewBufferString(updateBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/aliases expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify live engine, live chat, GET /api/aliases, and SQLite app_settings are all synced
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/aliases", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/aliases expected 200, got %d", rec.Code)
	}
	var got runtime.AliasConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.DefaultAlias != "strong" || got.Aliases["architect"].Provider != "codex" || got.Aliases["architect"].Model != "gpt-6.2-sol" || got.Aliases["architect"].ThinkingLevel != "xhigh" {
		t.Fatalf("unexpected aliases response: %+v", got)
	}
	if chatSvc.Aliases().Aliases["architect"].Provider != "codex" {
		t.Fatalf("expected chat service aliases to sync, got %+v", chatSvc.Aliases())
	}
	persisted, err := store.GetSetting(ctx, httpapi.SettingKeyGlobalAliases)
	if err != nil || persisted == "" {
		t.Fatalf("expected persisted global aliases in app_settings, err=%v", err)
	}

	// 2. Reject alias entry with missing provider
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/aliases", bytes.NewBufferString(`{"aliases":{"bad":{"provider":""}}}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty provider, got %d", rec.Code)
	}

	// 3. Project-level modelAliases override and clear via PATCH /api/projects/{id}
	projBody, _ := json.Marshal(map[string]any{"name": "AliasProj", "repoPath": t.TempDir()})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/projects", bytes.NewReader(projBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create project expected 201, got %d", rec.Code)
	}
	var proj domain.Project
	_ = json.Unmarshal(rec.Body.Bytes(), &proj)

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/projects/"+proj.ID, bytes.NewBufferString(`{"modelAliases":{"strong":{"provider":"codebuddy","model":"deepseek-v4.1-flash"}}}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH project modelAliases expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var updatedProj domain.Project
	_ = json.Unmarshal(rec.Body.Bytes(), &updatedProj)
	if updatedProj.ModelAliases["strong"].Provider != "codebuddy" {
		t.Fatalf("expected project override strong->codebuddy, got %+v", updatedProj.ModelAliases)
	}

	// Clear override back to empty map (inherit global)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/projects/"+proj.ID, bytes.NewBufferString(`{"modelAliases":{}}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("clear project modelAliases expected 200, got %d", rec.Code)
	}
	var clearedProj domain.Project
	_ = json.Unmarshal(rec.Body.Bytes(), &clearedProj)
	if len(clearedProj.ModelAliases) != 0 {
		t.Fatalf("expected empty project overrides, got %+v", clearedProj.ModelAliases)
	}
	reloaded, err := store.GetProject(ctx, proj.ID)
	if err != nil || len(reloaded.ModelAliases) != 0 {
		t.Fatalf("expected empty persisted project overrides, err=%v aliases=%+v", err, reloaded.ModelAliases)
	}
}

func TestTwoLayerFlowAndStageSOPHTTPAPI(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	kSvc := knowledge.NewService(store)
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				_ = os.WriteFile(filepath.Join(req.WorkspacePath, "ok.flag"), []byte("done\n"), 0o644)
				payload, _ := json.Marshal(map[string]any{
					"verdict":       "pass",
					"summary":       "已完成修复",
					"changed_files": []string{"ok.flag"},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-impl",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}
	engine := workflow.NewEngine(store, mockExec, kSvc, runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	srv := httpapi.NewServer(store, engine, kSvc, nil)

	// 1. GET /api/flows returns built-in L1 flows.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/flows", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/flows expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var flowsResp struct {
		Flows []domain.DeliveryFlow `json:"flows"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &flowsResp)
	if len(flowsResp.Flows) != 1 || flowsResp.Flows[0].ID != domain.TemplateIDStandardDelivery {
		t.Fatalf("expected 1 mandatory 4-stage built-in flow, got %+v", flowsResp.Flows)
	}

	// 2. Create project + verify Stage SOP routes.
	repoDir := initSmokeGitRepo(t)
	projBody, _ := json.Marshal(map[string]any{
		"name":              "TwoLayerProj",
		"repoPath":          repoDir,
		"defaultWorkflowId": domain.TemplateIDStandardDelivery,
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/projects", bytes.NewReader(projBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create project expected 201, got %d", rec.Code)
	}
	var proj domain.Project
	_ = json.Unmarshal(rec.Body.Bytes(), &proj)

	// Reject StageAccept SOP via HTTP 400.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/projects/"+proj.ID+"/stage-sops/accept", bytes.NewBufferString(`{"steps":[{"key":"a","name":"a","kind":"check","commands":["echo hi"]}]}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting accept stage SOP, got %d", rec.Code)
	}

	// List default Stage SOPs (all isOverride=false initially).
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/projects/"+proj.ID+"/stage-sops", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET stage-sops expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var sopListResp struct {
		StageSOPs []struct {
			StageKey   domain.StageKey `json:"stageKey"`
			IsOverride bool            `json:"isOverride"`
		} `json:"stageSops"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &sopListResp)
	if len(sopListResp.StageSOPs) != 3 || sopListResp.StageSOPs[0].IsOverride {
		t.Fatalf("expected 3 inherited defaults, got %+v", sopListResp)
	}

	// Put project implement StageSOP with failing-then-passing check.
	sopBody := `{"name":"定制开发SOP","steps":[{"key":"implement","name":"编码","kind":"agent","modelAlias":"implementer"},{"key":"unit-check","name":"验证标记","kind":"check","commands":["test -f ready.marker"]}]}`
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/projects/"+proj.ID+"/stage-sops/implement", bytes.NewBufferString(sopBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT stage-sop expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Create task -> clarify -> confirm -> plan -> confirm -> blocks on unit-check -> GET run includes 2-layer progress!
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		BusinessSymptom: "测试 HTTP 分层接口",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Skip stage route must return 400 Bad Request under mandatory 4-stage spine.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/runs/"+created.Run.ID+"/stages/clarify/skip", bytes.NewBufferString(`{"autoAdvance":true}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /skip clarify expected 400 under mandatory 4-stage spine, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/runs/"+created.Run.ID+"/advance", bytes.NewBufferString(`{}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /advance clarify expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/runs/"+created.Run.ID+"/nodes/clarify/confirm", bytes.NewBufferString(`{"autoAdvance":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST clarify confirm expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/runs/"+created.Run.ID+"/nodes/plan/confirm", bytes.NewBufferString(`{}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST plan confirm expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/runs/"+created.Run.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /runs/{id} expected 200, got %d", rec.Code)
	}
	var runResp struct {
		Run      domain.Run         `json:"run"`
		Progress domain.RunProgress `json:"progress"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &runResp)
	if runResp.Progress.ActiveStageKey != domain.StageImplement || runResp.Progress.ActiveStepKey != "unit-check" {
		t.Fatalf("expected 2-layer progress on implement/unit-check, got %+v", runResp.Progress)
	}

	// An explicit latest-command retry must never fall back to the frozen command.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/runs/"+created.Run.ID+"/stages/implement/steps/unit-check/retry-latest-check", bytes.NewBufferString(`{"cascade":true}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("latest check without confirmed commands: got %d", rec.Code)
	}

	// Fix marker file and retry unit-check step via POST /stages/implement/steps/unit-check/retry -> publishes receipt!
	_ = os.WriteFile(filepath.Join(runResp.Run.WorkspacePath, "ready.marker"), []byte("1"), 0o644)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/runs/"+created.Run.ID+"/stages/implement/steps/unit-check/retry", bytes.NewBufferString(`{"cascade":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST stage step retry expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Rework implement stage via POST /stages/implement/rework -> creates round 2 activation!
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/runs/"+created.Run.ID+"/stages/implement/rework", bytes.NewBufferString(`{"reason":"需要额外调整"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST stage rework expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	acts, _ := store.ListNodeActivations(ctx, created.Run.ID)
	if len(acts) != 4 || acts[3].StageKey != domain.StageImplement || acts[3].Round != 2 {
		t.Fatalf("expected round 2 implement activation after stage rework (following clarify & plan), got %+v", acts)
	}

	// Delete override reverts cleanly to inherited default.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/projects/"+proj.ID+"/stage-sops/implement", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE stage-sop expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestCustomDeliveryFlowsSkipDistillAndTaskListProjection(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	repoPath := initSmokeGitRepo(t)
	proj := domain.Project{
		ID:                "proj-macro-http",
		Name:              "MacroHTTP",
		RepoPath:          repoPath,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	kSvc := knowledge.NewService(store)
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_distill_result" {
				p, _ := json.Marshal(map[string]any{
					"verdict": "pass",
					"candidates": []map[string]any{
						{
							"kind":            "architecture",
							"title":           "流程快照隔离规则",
							"content":         "L1 自定义流程通过 kind=delivery_flow 区分 legacy 模板。",
							"evidence_anchor": "internal/domain/stage_sop.go",
						},
					},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-d",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}
	engine := workflow.NewEngine(store, mockExec, kSvc, runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	srv := httpapi.NewServer(store, engine, kSvc, nil)

	// 1. Custom DeliveryFlow CRUD + guardrails.
	// Built-in immutable:
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/flows/standard-delivery", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 deleting built-in flow, got %d", rec.Code)
	}

	// Incomplete 3-stage flow must be rejected with 400 Bad Request!
	badFlowBody := `{"projectId":"proj-macro-http","name":"缺方案流程","distillAfterAccept":true,"stages":[{"key":"clarify","name":"需求澄清"},{"key":"implement","name":"开发实现"},{"key":"accept","name":"人工验收"}]}`
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/flows", bytes.NewBufferString(badFlowBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting flow without plan, got %d: %s", rec.Code, rec.Body.String())
	}

	// Create valid 4-stage custom flow (even with canSkip=true requested, backend normalizes CanSkip=false).
	flowBody := `{"projectId":"proj-macro-http","name":"精选四阶段沉淀流程","description":"完整四阶段并开启沉淀","distillAfterAccept":true,"stages":[{"key":"clarify","name":"需求澄清","canSkip":true},{"key":"plan","name":"技术方案","canSkip":true},{"key":"implement","name":"开发实现"},{"key":"accept","name":"人工验收"}]}`
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/flows", bytes.NewBufferString(flowBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/flows expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var createdFlow domain.DeliveryFlow
	_ = json.Unmarshal(rec.Body.Bytes(), &createdFlow)
	if createdFlow.ID == "" || len(createdFlow.Stages) != 4 || createdFlow.Stages[0].CanSkip || createdFlow.Stages[1].CanSkip || !createdFlow.DistillAfterAccept {
		t.Fatalf("unexpected created flow: %+v", createdFlow)
	}

	// Set as project default -> DELETE must fail with 409 Conflict!
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/projects/"+proj.ID, bytes.NewBufferString(`{"defaultWorkflowId":"`+createdFlow.ID+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH project defaultWorkflowId expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/flows/"+createdFlow.ID, nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 deleting project default flow, got %d: %s", rec.Code, rec.Body.String())
	}

	// Configure a failing check step on implement to verify GET /api/tasks batch projection shows blockedStepName!
	sopBody := `{"name":"含单测实现SOP","steps":[{"key":"implement","name":"编码","kind":"agent","modelAlias":"implementer"},{"key":"go-test","name":"Go 单测","kind":"check","commands":["test -f pass.ok"]}]}`
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/projects/"+proj.ID+"/stage-sops/implement", bytes.NewBufferString(sopBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT stage-sop expected 200, got %d", rec.Code)
	}

	// Create task -> clarify -> confirm -> plan -> confirm -> blocks on Go 单测!
	createdTask, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		BusinessSymptom: "测试任务列表批量投影与四阶段流转",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: createdTask.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: createdTask.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: createdTask.Run.ID, NodeKey: "plan"}); err != nil {
		t.Fatal(err)
	}

	// GET /api/tasks must report activeStageKey=implement, activeStageStatus=blocked, blockedStepName="Go 单测", flowName="精选四阶段沉淀流程"!
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/tasks?projectId="+proj.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/tasks expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var tasksResp struct {
		Tasks []struct {
			ID                string `json:"id"`
			FlowName          string `json:"flowName"`
			ActiveStageKey    string `json:"activeStageKey"`
			ActiveStageStatus string `json:"activeStageStatus"`
			BlockedStepName   string `json:"blockedStepName"`
			DistillStatus     string `json:"distillStatus"`
			DistillCandidates int    `json:"distillCandidateCount"`
		} `json:"tasks"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &tasksResp)
	if len(tasksResp.Tasks) != 1 {
		t.Fatalf("expected 1 task, got %+v", tasksResp)
	}
	ti := tasksResp.Tasks[0]
	if ti.ActiveStageKey != "implement" || ti.ActiveStageStatus != "blocked" || ti.BlockedStepName != "Go 单测" || ti.FlowName != "精选四阶段沉淀流程" {
		t.Fatalf("unexpected enriched task projection: %+v", ti)
	}

	// Fix marker -> retry check -> accept -> manual/sync distill -> verify GET /api/tasks reports distillCandidateCount=1!
	runNow, _ := store.GetRun(ctx, createdTask.Run.ID)
	_ = os.WriteFile(filepath.Join(runNow.WorkspacePath, "pass.ok"), []byte("1"), 0o644)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/runs/"+createdTask.Run.ID+"/stages/implement/steps/go-test/retry", bytes.NewBufferString(`{"cascade":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST retry step expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	receipts, _ := store.ListDeliveryReceiptsByTask(ctx, createdTask.Task.ID)
	if len(receipts) == 0 {
		t.Fatalf("expected delivery receipt after retry")
	}
	if _, err := engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            createdTask.Task.ID,
		DeliveryReceiptID: receipts[0].ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
		ConfirmAllACs:     true,
	}); err != nil {
		t.Fatal(err)
	}
	// Trigger/inspect distill synchronously via POST /api/runs/{id}/distill (may return 202 if background still active, poll briefly for 200).
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/runs/"+createdTask.Run.ID+"/distill", bytes.NewBufferString(`{"async":false}`)))
		if rec.Code == http.StatusOK {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected POST /distill to settle to 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/tasks?projectId="+proj.ID, nil))
	_ = json.Unmarshal(rec.Body.Bytes(), &tasksResp)
	if tasksResp.Tasks[0].DistillStatus != "succeeded" || tasksResp.Tasks[0].DistillCandidates != 1 {
		t.Fatalf("expected task list distillStatus=succeeded count=1, got %+v", tasksResp.Tasks[0])
	}

	// Switch project default back and verify DELETE custom flow succeeds.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/projects/"+proj.ID, bytes.NewBufferString(`{"defaultWorkflowId":"standard-delivery"}`)))
	if rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/flows/"+createdFlow.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE custom flow expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestMultiSubSOPAndExecutionPlanHTTPAPI(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	repoDir := initSmokeGitRepo(t)
	proj := domain.Project{
		ID:                "proj-multisop-http",
		Name:              "MultiSOPHTTP",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	mockExec := &runtime.MockExecutor{
		Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_plan_result" {
				payload, _ := json.Marshal(map[string]any{
					"verdict":       "pass",
					"plan_markdown": "### 拆分方案\n1. api -> checkpoint -> ui",
					"execution_plan": map[string]any{
						"version": 1,
						"summary": "两步分工",
						"nodes": []map[string]any{
							{"id": "step1", "title": "第一段", "sopKey": "backend", "objective": "执行 backend"},
							{"id": "cp1", "title": "中段人工确认", "kind": "checkpoint", "needs": []string{"step1"}, "checkpoint": map[string]any{"prompt": "是否继续第二段？"}},
							{"id": "step2", "title": "第二段", "sopKey": "default", "needs": []string{"cp1"}, "objective": "执行 default"},
						},
					},
				})
				return runtime.ExecuteResult{
					SessionID:      "s-plan",
					GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
				}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	srv := httpapi.NewServer(store, engine, knowledge.NewService(store), nil)

	// 1. Sub-SOP CRUD + reject invalid _final_gate with agent step + PATCH implementMaxParallel
	badFG := `{"name":"非法门禁","steps":[{"key":"a","name":"agent","kind":"agent"}]}`
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/projects/"+proj.ID+"/stage-sops/implement/_final_gate", bytes.NewBufferString(badFG)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting agent step in _final_gate, got %d: %s", rec.Code, rec.Body.String())
	}

	backendBody := `{"name":"后端模板","whenToUse":"后端改动","steps":[{"key":"implement","name":"后端编码","kind":"agent","modelAlias":"implementer","gateTool":"submit_implement_result"}]}`
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/projects/"+proj.ID+"/stage-sops/implement/backend", bytes.NewBufferString(backendBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT sub-SOP expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/projects/"+proj.ID, bytes.NewBufferString(`{"implementMaxParallel":3}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH project maxParallel expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Drive clarify -> plan -> confirm plan (with tweak) -> pauses on cp1 -> signal approve -> receipt -> plan-node retry!
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID: proj.ID, Title: "HTTP DAG EndToEnd", BusinessSymptom: "sub-sop + signal + retry",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ url, body string }{
		{"/api/runs/" + created.Run.ID + "/advance", `{}`},
		{"/api/runs/" + created.Run.ID + "/nodes/clarify/confirm", `{"autoAdvance":true}`},
		{"/api/runs/" + created.Run.ID + "/nodes/plan/confirm", `{}`},
	} {
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, step.url, bytes.NewBufferString(step.body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s expected 200, got %d: %s", step.url, rec.Code, rec.Body.String())
		}
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/runs/"+created.Run.ID+"/plan-nodes/cp1/signal", bytes.NewBufferString(`{"decision":"approve","comment":"放行"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST signal plan node expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/runs/"+created.Run.ID+"/stages/implement/plan-nodes/step2/retry", bytes.NewBufferString(`{"promptOverride":"补充边界校验"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST retry plan node expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/runs/"+created.Run.ID, nil))
	var runResp struct {
		PlanNodes []domain.StagePlanNode   `json:"planNodes"`
		Receipts  []domain.DeliveryReceipt `json:"deliveryReceipts"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &runResp)
	if len(runResp.PlanNodes) != 3 {
		t.Fatalf("expected 3 planNodes returned in GET /api/runs/{id}, got %d", len(runResp.PlanNodes))
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/projects/"+proj.ID+"/stage-sops/implement/backend", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE sub-SOP expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestCopilotStageSOPToolsAndWorkflowGuard(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	kSvc := knowledge.NewService(store)
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, kSvc, runtime.DefaultAliasConfig(), nil)
	srv := httpapi.NewServer(store, engine, kSvc, nil)

	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "proj-copilot-sop",
		Name:              "CopilotSubSOPProj",
		RepoPath:          initSmokeGitRepo(t),
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	tok, revoke := srv.MintCopilotToken("sess-copilot", proj.ID)
	defer revoke()

	callTool := func(tool string, args map[string]any) (int, string, map[string]any) {
		body, _ := json.Marshal(map[string]any{
			"tool":      tool,
			"args":      args,
			"projectId": proj.ID,
			"sessionId": "sess-copilot",
		})
		req := httptest.NewRequest(http.MethodPost, "/api/copilot/tool", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var decoded map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &decoded)
		return rec.Code, rec.Body.String(), decoded
	}

	// 1. Copilot creates domain sub-SOP without clarify/plan/accept via stage_sop_upsert.
	code, raw, resp := callTool("stage_sop_upsert", map[string]any{
		"stageKey":   "implement",
		"sopKey":     "backend-dev",
		"name":       "后端开发阶段（子 SOP）",
		"whenToUse":  "后端 Maven 服务改动",
		"targetRepo": "reportHub-api",
		"steps": []map[string]any{
			{"key": "implement", "name": "后端编码实现", "kind": "agent", "modelAlias": "implementer"},
			{"key": "check", "name": "后端构建校验", "kind": "check", "commands": []string{"mvn -U clean package"}},
			{"key": "review", "name": "后端代码独立审查", "kind": "review", "modelAlias": "reviewer"},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("stage_sop_upsert expected 200, got %d: %s", code, raw)
	}
	actObj, _ := resp["action"].(map[string]any)
	if actObj == nil || actObj["entityType"] != "stage_sop" || actObj["linkTarget"] != "stage-sop:implement:backend-dev" {
		t.Fatalf("unexpected stage_sop_upsert PlatformAction: %+v", resp["action"])
	}

	// 2. WorkflowsView endpoint GET /api/projects/{id}/stage-sops immediately shows backend-dev.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/projects/"+proj.ID+"/stage-sops", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET stage-sops expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var stageSOPListResp struct {
		StageSOPs []struct {
			StageKey  domain.StageKey   `json:"stageKey"`
			Templates []domain.StageSOP `json:"templates"`
		} `json:"stageSops"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &stageSOPListResp); err != nil {
		t.Fatal(err)
	}
	foundInCatalog := false
	for _, item := range stageSOPListResp.StageSOPs {
		if item.StageKey != domain.StageImplement {
			continue
		}
		for _, tpl := range item.Templates {
			if tpl.EffectiveSOPKey() == "backend-dev" && tpl.TargetRepo == "reportHub-api" && len(tpl.Steps) == 3 {
				foundInCatalog = true
			}
		}
	}
	if !foundInCatalog {
		t.Fatalf("expected backend-dev visible in GET /api/projects/{id}/stage-sops, got %s", rec.Body.String())
	}

	// 3. stage_sop_list reports backend-dev cleanly.
	code, raw, resp = callTool("stage_sop_list", map[string]any{"stageKey": "implement"})
	if code != http.StatusOK || !strings.Contains(fmt.Sprint(resp["text"]), "backend-dev") {
		t.Fatalf("stage_sop_list expected backend-dev, got %d: %s", code, raw)
	}

	// 4. Both workflow_create and workflow_update consistently reject <4-stage workflows & guide to stage_sop_upsert.
	code, raw, _ = callTool("workflow_create", map[string]any{
		"id":   "bad-sub-wf",
		"name": "裁剪子流程",
		"nodes": []map[string]any{
			{"key": "implement", "name": "编码", "kind": "implement"},
			{"key": "check", "name": "检查", "kind": "check", "commands": []string{"true"}},
		},
	})
	if code != http.StatusBadRequest || !strings.Contains(raw, "stage_sop_upsert") {
		t.Fatalf("expected workflow_create <4 stages rejected with stage_sop_upsert hint, got %d: %s", code, raw)
	}

	code, raw, _ = callTool("workflow_create", map[string]any{
		"id":   "valid-4stage-wf",
		"name": "合法四阶段流程",
		"nodes": []map[string]any{
			{"key": "clarify", "name": "需求澄清", "kind": "clarify"},
			{"key": "plan", "name": "技术方案", "kind": "plan"},
			{"key": "implement", "name": "开发实现", "kind": "implement"},
			{"key": "accept", "name": "人工验收", "kind": "accept"},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("expected valid 4-stage workflow_create 200, got %d: %s", code, raw)
	}

	code, raw, _ = callTool("workflow_update", map[string]any{
		"workflowId": "valid-4stage-wf",
		"nodes": []map[string]any{
			{"key": "implement", "name": "开发实现", "kind": "implement"},
		},
	})
	if code != http.StatusBadRequest || !strings.Contains(raw, "stage_sop_upsert") {
		t.Fatalf("expected workflow_update <4 stages rejected with stage_sop_upsert hint, got %d: %s", code, raw)
	}

	// 5. stage_sop_delete cleanly deletes custom sub-SOP.
	code, raw, _ = callTool("stage_sop_delete", map[string]any{
		"stageKey": "implement",
		"sopKey":   "backend-dev",
	})
	if code != http.StatusOK {
		t.Fatalf("stage_sop_delete expected 200, got %d: %s", code, raw)
	}
}

func TestHTTPWaiveStageStepEndpoint(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	repoDir := initSmokeGitRepo(t)
	proj := domain.Project{
		ID:                "proj-waive-http",
		Name:              "WaiveHTTP",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	sops := []domain.StageSOP{
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "backend",
			Name: "后端实现",
			Steps: []domain.StepSpec{
				{Key: "implement", Name: "后端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
				{Key: "check", Name: "后端自检", Kind: domain.StepKindCheck, Commands: []string{"true"}},
				{Key: "review", Name: "后端审查", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
			},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "frontend",
			Name: "前端实现",
			Steps: []domain.StepSpec{
				{Key: "implement", Name: "前端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: domain.SOPKeyFinalGate,
			Name: "最终门禁",
			Steps: []domain.StepSpec{
				{Key: "final-check", Name: "终检脚本", Kind: domain.StepKindCheck, Commands: []string{"true"}},
				{Key: "final-review", Name: "终检审查", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
			},
			CreatedAt: now, UpdatedAt: now,
		},
	}
	for _, s := range sops {
		if err := store.UpsertStageSOP(ctx, s); err != nil {
			t.Fatal(err)
		}
	}

	mockExec := &runtime.MockExecutor{
		Handler: func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			switch req.GateTool {
			case "submit_plan_result":
				payload, _ := json.Marshal(map[string]any{
					"verdict":       "pass",
					"plan_markdown": "### 拆分\n1. empty-data-api -> empty-state-frontend",
					"execution_plan": map[string]any{
						"version": 1,
						"nodes": []domain.PlanNodeSpec{
							{ID: "empty-data-api", Title: "后端空数据接口", SOPKey: "backend", Objective: "修复空数据"},
							{ID: "empty-state-frontend", Title: "前端空状态展示", SOPKey: "frontend", Needs: []string{"empty-data-api"}, Objective: "适配空态"},
						},
					},
				})
				return runtime.ExecuteResult{
					SessionID:      "sess-plan-http",
					GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload},
				}, nil
			case "submit_implement_result":
				fname := "backend_ok.txt"
				if strings.Contains(req.Prompt, "empty-state-frontend") {
					fname = "frontend_ok.txt"
				}
				_ = os.WriteFile(filepath.Join(req.WorkspacePath, fname), []byte("ok\n"), 0o644)
				return runtime.ExecuteResult{
					SessionID:      "sess-impl-http",
					GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(fmt.Sprintf(`{"summary":"done %s","verdict":"pass","changed_files":[%q]}`, fname, fname))},
				}, nil
			case "submit_review_result":
				if strings.Contains(req.Prompt, domain.SOPKeyFinalGate) || strings.Contains(req.Prompt, "终检审查") {
					return runtime.ExecuteResult{
						SessionID:      "sess-fg-http",
						GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","review_summary":"终检通过","ac_coverage":[]}`)},
					}, nil
				}
				return runtime.ExecuteResult{
					SessionID: "sess-rev-http",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool,
						Verdict:  "rework",
						Payload:  json.RawMessage(`{"verdict":"rework","review_summary":"仅剩2条P2边缘意见","ac_coverage":[],"prior_issues_check":[{"issue":"旧问题1","status":"resolved","evidence":"已修复"}],"blocking_issues":["[P2] 鉴权拒绝原文流入日志","[P2] 畸形输入分支"]}`),
					},
				}, nil
			default:
				return (&runtime.MockExecutor{}).Execute(callCtx, req)
			}
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	srv := httpapi.NewServer(store, engine, knowledge.NewService(store), nil)

	type runDetailResp struct {
		Run              domain.Run               `json:"run"`
		Progress         *domain.RunProgress      `json:"progress"`
		DeliveryReceipts []domain.DeliveryReceipt `json:"deliveryReceipts"`
	}

	var sessionCookie *http.Cookie
	fetchRunDetail := func(runID string) runDetailResp {
		t.Helper()
		rec := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/runs/"+runID, nil)
		if sessionCookie != nil {
			request.AddCookie(sessionCookie)
		}
		srv.ServeHTTP(rec, request)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/runs/%s expected 200, got %d: %s", runID, rec.Code, rec.Body.String())
		}
		var out runDetailResp
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal run detail: %v", err)
		}
		return out
	}

	createBlockedRun := func(title string) (string, string) {
		t.Helper()
		created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
			ProjectID:       proj.ID,
			Title:           title,
			BusinessSymptom: "review waive http smoke",
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, step := range []struct {
			path string
			body string
		}{
			{"/api/runs/" + created.Run.ID + "/advance", `{}`},
			{"/api/runs/" + created.Run.ID + "/nodes/clarify/confirm", `{"autoAdvance":true}`},
			{"/api/runs/" + created.Run.ID + "/nodes/plan/confirm", `{}`},
		} {
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, step.path, bytes.NewBufferString(step.body)))
			if rec.Code != http.StatusOK {
				t.Fatalf("POST %s expected 200, got %d: %s", step.path, rec.Code, rec.Body.String())
			}
		}
		// Advance into implement; backend review rework blocks the run.
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/runs/"+created.Run.ID+"/advance", bytes.NewBufferString(`{}`)))

		detail := fetchRunDetail(created.Run.ID)
		if detail.Run.Status != domain.RunStatusFailed {
			t.Fatalf("expected run failed/blocked on review rework (advance=%d %s), got status=%s", rec.Code, rec.Body.String(), detail.Run.Status)
		}
		if detail.Progress == nil {
			t.Fatalf("expected progress on GET /api/runs/%s", created.Run.ID)
		}
		for _, st := range detail.Progress.Stages {
			if st.Key != domain.StageImplement {
				continue
			}
			if st.Status != domain.NodeStatusBlocked {
				t.Fatalf("expected implement stage status=blocked on rework, got %s", st.Status)
			}
			for _, pn := range st.PlanNodes {
				if pn.NodeKey != "empty-data-api" {
					continue
				}
				for _, sp := range pn.Steps {
					if sp.Key == "review" {
						if !sp.CanWaive || sp.LatestAttemptID == "" {
							t.Fatalf("expected waivable review step with attemptId, got %+v", sp)
						}
						return created.Run.ID, sp.LatestAttemptID
					}
				}
			}
		}
		t.Fatalf("failed to find empty-data-api review step in progress")
		return "", ""
	}

	postWaive := func(runID string, payload map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		b, _ := json.Marshal(payload)
		rec := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/api/runs/"+runID+"/stages/implement/steps/review/waive", bytes.NewReader(b))
		if sessionCookie != nil {
			request.AddCookie(sessionCookie)
		}
		srv.ServeHTTP(rec, request)
		return rec
	}

	// 1-3: synchronous validation (400 / 409) and synchronous waive completion (200).
	runID1, attemptID1 := createBlockedRun("HTTP Waive Sync")

	rec := postWaive(runID1, map[string]any{
		"planNodeKey":       "empty-data-api",
		"expectedAttemptId": attemptID1,
		"reason":            "   ",
		"async":             false,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty reason expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = postWaive(runID1, map[string]any{
		"planNodeKey":       "empty-data-api",
		"expectedAttemptId": "att-mismatch",
		"reason":            "人工确认接受P2",
		"async":             false,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("wrong expectedAttemptId expected 409, got %d: %s", rec.Code, rec.Body.String())
	}

	const syncReason = "上轮阻塞项均已关闭，单测通过，2项P2意见转后续治理"
	rec = postWaive(runID1, map[string]any{
		"planNodeKey":       "empty-data-api",
		"expectedAttemptId": attemptID1,
		"reason":            syncReason,
		"waivedBy":          "scwen",
		"async":             false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("sync waive expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var syncRes workflow.WaiveStageStepResult
	if err := json.Unmarshal(rec.Body.Bytes(), &syncRes); err != nil {
		t.Fatalf("unmarshal sync waive response: %v", err)
	}
	if syncRes.Attempt.GateVerdict != "waived" || !syncRes.Continued {
		t.Fatalf("unexpected sync waive result: %+v", syncRes)
	}

	detail1 := fetchRunDetail(runID1)
	if detail1.Run.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("expected run1 ready_for_accept after sync waive, got %s", detail1.Run.Status)
	}
	if len(detail1.DeliveryReceipts) != 1 || len(detail1.DeliveryReceipts[0].WaivedReviews) != 1 {
		t.Fatalf("expected 1 receipt with 1 waivedReview, got receipts=%+v", detail1.DeliveryReceipts)
	}
	if detail1.DeliveryReceipts[0].WaivedReviews[0].Reason != syncReason || detail1.DeliveryReceipts[0].WaivedReviews[0].WaivedBy != "scwen" {
		t.Fatalf("expected waived reason %q, got %+v", syncReason, detail1.DeliveryReceipts[0].WaivedReviews[0])
	}

	// 4: async waive returns 202 Accepted and completes DAG receipt in background.
	runID2, attemptID2 := createBlockedRun("HTTP Waive Async")
	member, cookie := authSetup(t, srv)
	sessionCookie = cookie
	events, unsubscribe := engine.Hub().Subscribe(runID2)
	defer unsubscribe()
	rec = postWaive(runID2, map[string]any{
		"planNodeKey":       "empty-data-api",
		"expectedAttemptId": attemptID2,
		"reason":            "异步放行继续前端交付",
		"waivedBy":          "scwen",
		"async":             true,
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("async waive expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	var asyncRes workflow.WaiveStageStepResult
	if err := json.Unmarshal(rec.Body.Bytes(), &asyncRes); err != nil {
		t.Fatalf("unmarshal async waive response: %v", err)
	}
	if asyncRes.Attempt.GateVerdict != "waived" || !asyncRes.Continued {
		t.Fatalf("unexpected async waive result: %+v", asyncRes)
	}

	// The old failed status remains visible until the async continuation starts.
	// Wait for publication before requesting the Git-backed run detail.
	timeout := time.After(30 * time.Second)
waitForReceipt:
	for {
		select {
		case ev := <-events:
			var payload struct {
				Event string `json:"event"`
			}
			if json.Unmarshal([]byte(ev.PayloadJSON), &payload) == nil && payload.Event == "delivery_receipt_ready" {
				break waitForReceipt
			}
		case <-timeout:
			run, err := store.GetRun(ctx, runID2)
			t.Fatalf("async waiver did not publish a receipt: status=%s err=%v", run.Status, err)
		}
	}
	detail2 := fetchRunDetail(runID2)
	if detail2.Run.Status != domain.RunStatusReadyForAccept || len(detail2.DeliveryReceipts) != 1 || len(detail2.DeliveryReceipts[0].WaivedReviews) != 1 {
		t.Fatalf("missing accepted waiver in run detail: %+v", detail2)
	}
	if got := detail2.DeliveryReceipts[0].WaivedReviews[0].WaivedBy; got != member.Label() {
		t.Fatalf("waiver actor %q, want signed-in member %q", got, member.Label())
	}

}
