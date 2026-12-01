package httpapi

import (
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
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func initHTTPTestGitRepo(t *testing.T) string {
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
	runGit("config", "user.name", "HTTP Bot")
	runGit("config", "user.email", "http@example.com")
	_ = os.WriteFile(filepath.Join(dir, "app.go"), []byte("package main\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "init")
	return dir
}

func setupHTTPImplementRun(t *testing.T) (*Server, *workflow.Engine, *knowledge.Service, domain.Project, domain.Task, domain.Run, string) {
	t.Helper()
	ctx := t.Context()
	store := pgtest.Open(t)
	repoDir := initHTTPTestGitRepo(t)
	now := time.Now().UTC()

	proj := domain.Project{
		ID:                "proj-http-to",
		Name:              "HTTPTakeover",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertStageSOP(ctx, domain.StageSOP{
		ProjectID: proj.ID,
		StageKey:  domain.StageImplement,
		SOPKey:    domain.SOPKeyDefault,
		Name:      "HTTP Takeover SOP",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "check", Name: "检查", Kind: domain.StepKindCheck, Commands: []string{"test -f app.go"}},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	kSvc := knowledge.NewService(store)
	exec := &runtime.MockExecutor{Handler: func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.GateTool == "submit_implement_result" {
			_ = os.WriteFile(filepath.Join(req.WorkspacePath, "app.go"), []byte("package main\n// ai\n"), 0o644)
			return runtime.ExecuteResult{
				SessionID:      "sess-http",
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","summary":"done","changed_files":["app.go"]}`)},
			}, nil
		}
		return (&runtime.MockExecutor{}).Execute(callCtx, req)
	}}
	eng := workflow.NewEngine(store, exec, kSvc, runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()
	srv := NewServer(store, eng, kSvc, nil)

	created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "HTTP 接手与只读 MCP 测试",
		BusinessSymptom: "测试接口、权限与只读 MCP",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	liveRun, err := store.GetRun(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	receipts, err := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if err != nil || len(receipts) == 0 {
		t.Fatalf("expected receipt, got len=%d err=%v", len(receipts), err)
	}
	return srv, eng, kSvc, proj, created.Task, liveRun, receipts[0].ID
}

func TestHTTPTakeoverHandbackSteerAndOpenWorkspaceSecurity(t *testing.T) {
	srv, _, _, _, _, run, _ := setupHTTPImplementRun(t)

	// Stub local launcher so tests never spawn real apps.
	origLauncher := openWorkspaceCmdFn
	var openedTool, openedDir string
	openWorkspaceCmdFn = func(tool, dir string) error {
		openedTool, openedDir = tool, dir
		return nil
	}
	defer func() { openWorkspaceCmdFn = origLauncher }()

	// 1. Non-loopback open-workspace must be rejected with 403.
	req := httptest.NewRequest(http.MethodPost, "/api/runs/"+run.ID+"/open-workspace", strings.NewReader(`{"tool":"vscode"}`))
	req.RemoteAddr = "192.168.1.50:54321"
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback open-workspace, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Cross-origin browser request must be rejected with 403.
	req = httptest.NewRequest(http.MethodPost, "/api/runs/"+run.ID+"/open-workspace", strings.NewReader(`{"tool":"vscode"}`))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:8090"
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin open-workspace, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Disallowed tool must be rejected with 400.
	req = httptest.NewRequest(http.MethodPost, "/api/runs/"+run.ID+"/open-workspace", strings.NewReader(`{"tool":"bash"}`))
	req.RemoteAddr = "127.0.0.1:54321"
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for disallowed tool, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Valid loopback open-workspace succeeds with real run workspace directory.
	req = httptest.NewRequest(http.MethodPost, "/api/runs/"+run.ID+"/open-workspace", strings.NewReader(`{"tool":"vscode"}`))
	req.RemoteAddr = "127.0.0.1:54321"
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid open-workspace, got %d: %s", rec.Code, rec.Body.String())
	}
	if openedTool != "vscode" || openedDir == "" {
		t.Fatalf("unexpected open-workspace invocation: tool=%q dir=%q", openedTool, openedDir)
	}

	// 5. Takeover -> Advance returns 409 Conflict -> Manual edit -> Sync Handback -> Sync Steer!
	req = httptest.NewRequest(http.MethodPost, "/api/runs/"+run.ID+"/takeover", strings.NewReader(`{"reason":"手改逻辑"}`))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("takeover failed %d: %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/api/runs/"+run.ID+"/advance", strings.NewReader(`{}`))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 during takeover, got %d: %s", rec.Code, rec.Body.String())
	}

	_ = os.WriteFile(filepath.Join(run.WorkspacePath, "app.go"), []byte("package main\n// human\n"), 0o644)

	req = httptest.NewRequest(http.MethodPost, "/api/runs/"+run.ID+"/handback", strings.NewReader(`{"mode":"resubmit","note":"已手改","async":false}`))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("handback failed %d: %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/api/runs/"+run.ID+"/steer", strings.NewReader(`{"instruction":"补充错误处理","async":false}`))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("steer failed %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHTTPTakeoverUsesAuthenticatedMember(t *testing.T) {
	srv, _, _, _, _, run, _ := setupHTTPImplementRun(t)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/auth/setup", strings.NewReader(
		`{"username":"developer","displayName":"研发接手人","password":"test-password"}`)))
	if rec.Code != http.StatusCreated || len(rec.Result().Cookies()) != 1 {
		t.Fatalf("setup status %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/runs/"+run.ID+"/takeover", strings.NewReader(`{}`))
	req.AddCookie(rec.Result().Cookies()[0])
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var result workflow.TakeoverRunResult
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.Takeover.TakenOverBy != "研发接手人" {
		t.Fatalf("takeover status %d, member %q", rec.Code, result.Takeover.TakenOverBy)
	}
}

func TestContextMCPReadOnlyIsolationAndRevocation(t *testing.T) {
	srv, _, kSvc, proj, task, run, receiptID := setupHTTPImplementRun(t)
	ctx := t.Context()

	// Seed one knowledge item in this project and one in another project.
	kLocal, err := kSvc.CreateItem(ctx, domain.KnowledgeItem{
		ProjectID: proj.ID,
		Kind:      domain.KnowledgeKindPitfall,
		Title:     "ReportHub 导出锁顺序",
		Content:   "必须先校验权限再加导出锁，避免死锁。",
		Status:    domain.KnowledgeStatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	kOther, err := kSvc.CreateItem(ctx, domain.KnowledgeItem{
		ProjectID: "proj-other-secret",
		Kind:      domain.KnowledgeKindPitfall,
		Title:     "绝密跨项目知识",
		Content:   "不应被其他项目读到。",
		Status:    domain.KnowledgeStatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(srv)
	defer ts.Close()

	// 1. Mint Run-scoped context token.
	resp, err := http.Post(ts.URL+"/api/runs/"+run.ID+"/context-token", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mint context token failed: %d", resp.StatusCode)
	}
	var tokResp struct {
		Token         string `json:"token"`
		MaskedToken   string `json:"maskedToken"`
		MCPConfigJSON string `json:"mcpConfigJson"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tokResp); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tokResp.Token, "apctx_") || tokResp.MaskedToken == tokResp.Token {
		t.Fatalf("unexpected token/mask: %+v", tokResp)
	}

	// 2. Drive the actual stdio ContextMCPServer over JSON-RPC 2.0 against httptest.Server!
	mcpSrv := runtime.NewContextMCPServer(ts.URL, tokResp.Token)
	rpcIn := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_task_context","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_latest_feedback","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"search_knowledge","arguments":{"query":"导出锁"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"read_knowledge","arguments":{"id":"` + kLocal.ID + `"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"read_knowledge","arguments":{"id":"` + kOther.ID + `"}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"flag_knowledge","arguments":{"id":"` + kLocal.ID + `"}}}`,
	}, "\n") + "\n"

	var rpcOut bytes.Buffer
	if err := mcpSrv.ServeStdio(ctx, strings.NewReader(rpcIn), &rpcOut); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(rpcOut.String()), "\n")
	if len(lines) != 8 {
		t.Fatalf("expected 8 JSON-RPC responses, got %d:\n%s", len(lines), rpcOut.String())
	}
	// Verify tools/list exposes ONLY the 4 read-only tools.
	if !strings.Contains(lines[1], "get_task_context") || !strings.Contains(lines[1], "read_knowledge") || strings.Contains(lines[1], "flag_knowledge") {
		t.Fatalf("unexpected tools/list: %s", lines[1])
	}
	if !strings.Contains(lines[2], task.Title) {
		t.Fatalf("expected task title in get_task_context, got: %s", lines[2])
	}
	if !strings.Contains(lines[4], kLocal.ID) || strings.Contains(lines[4], kOther.ID) {
		t.Fatalf("search_knowledge leaked cross-project or missed local: %s", lines[4])
	}
	if !strings.Contains(lines[5], "避免死锁") {
		t.Fatalf("read_knowledge did not return local content: %s", lines[5])
	}
	if !strings.Contains(lines[6], `"isError":true`) {
		t.Fatalf("cross-project read_knowledge must fail: %s", lines[6])
	}
	if !strings.Contains(lines[7], `"isError":true`) {
		t.Fatalf("mutating flag_knowledge must be rejected in read-only context-mcp: %s", lines[7])
	}

	// 3. Accepting the task must immediately revoke the context token!
	acceptBody, _ := json.Marshal(map[string]any{
		"deliveryReceiptId": receiptID,
		"outcome":           "accepted",
		"confirmAllAcs":     true,
	})
	accResp, err := http.Post(ts.URL+"/api/tasks/"+task.ID+"/accept", "application/json", bytes.NewReader(acceptBody))
	if err != nil {
		t.Fatal(err)
	}
	accResp.Body.Close()
	if accResp.StatusCode != http.StatusOK {
		t.Fatalf("accept failed: %d", accResp.StatusCode)
	}

	toolReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/context-mcp/tool", strings.NewReader(`{"tool":"get_task_context","args":{}}`))
	toolReq.Header.Set("Authorization", "Bearer "+tokResp.Token)
	toolResp, err := http.DefaultClient.Do(toolReq)
	if err != nil {
		t.Fatal(err)
	}
	toolResp.Body.Close()
	if toolResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after task acceptance revoked token, got %d", toolResp.StatusCode)
	}
}
