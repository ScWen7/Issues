package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/chat"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runner"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
	"github.com/google/uuid"
)

func httpCall(t *testing.T, h http.Handler, method, path string, body any, opts ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Reader
	if body != nil {
		if s, ok := body.(string); ok {
			buf = *bytes.NewReader([]byte(s))
		} else {
			b, _ := json.Marshal(body)
			buf = *bytes.NewReader(b)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	for _, opt := range opts {
		opt(req)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func setupAdminAndMember(t *testing.T, srv *Server) (alice domain.User, aliceCookie *http.Cookie, bob domain.User, bobCookie *http.Cookie) {
	t.Helper()
	getCookie := func(rec *httptest.ResponseRecorder) *http.Cookie {
		for _, c := range rec.Result().Cookies() {
			if c.Name == sessionCookieName {
				return c
			}
		}
		t.Fatalf("missing session cookie")
		return nil
	}
	rec := httpCall(t, srv, http.MethodPost, "/api/auth/setup", map[string]any{"username": "alice", "displayName": "Alice", "password": "password123"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	aliceCookie = getCookie(rec)
	var uWrap struct {
		User domain.User `json:"user"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &uWrap)
	alice = uWrap.User

	rec = httpCall(t, srv, http.MethodPost, "/api/users", map[string]any{"username": "bob", "displayName": "Bob", "role": "member", "password": "password123"}, func(r *http.Request) {
		r.AddCookie(aliceCookie)
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create bob: %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &bob)
	if bob.ID == "" {
		_ = json.Unmarshal(rec.Body.Bytes(), &uWrap)
		bob = uWrap.User
	}
	rec = httpCall(t, srv, http.MethodPost, "/api/auth/login", map[string]any{"username": "bob", "password": "password123"})
	bobCookie = getCookie(rec)
	return alice, aliceCookie, bob, bobCookie
}

func TestRunnerTokensHubAndRedaction(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	srv := NewServer(store, nil, nil, nil)
	if err := srv.SetPublicBaseURL("https://ap.example.com"); err != nil {
		t.Fatal(err)
	}
	if rec := httpCall(t, srv, http.MethodGet, "/api/me/runner-tokens", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth runner-tokens expected 401, got %d", rec.Code)
	}
	alice, aliceCookie, _, bobCookie := setupAdminAndMember(t, srv)
	withAlice := func(r *http.Request) { r.AddCookie(aliceCookie) }
	withBob := func(r *http.Request) { r.AddCookie(bobCookie) }

	rec := httpCall(t, srv, http.MethodPost, "/api/me/runner-tokens", map[string]any{"label": "mbp"}, withAlice)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create runner token: %d %s", rec.Code, rec.Body.String())
	}
	var tokResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &tokResp)
	if !strings.HasPrefix(tokResp.Token, "aprun_") {
		t.Fatalf("unexpected token: %+v", tokResp)
	}
	if rec = httpCall(t, srv, http.MethodGet, "/api/me/runner-tokens", nil, withAlice); rec.Code != http.StatusOK {
		t.Fatalf("list runner tokens: %d", rec.Code)
	}

	_ = httpCall(t, srv, http.MethodPost, "/api/me/runner-tokens", map[string]any{"label": "bob-r"}, withBob)
	rec = httpCall(t, srv, http.MethodGet, "/api/me/runner-tokens", nil, withBob)
	var listBob struct {
		Tokens []domain.RunnerToken `json:"tokens"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &listBob)
	if len(listBob.Tokens) != 1 || listBob.Tokens[0].TokenPrefix == "" {
		t.Fatalf("expected 1 bob token, got %+v", listBob)
	}
	if rec = httpCall(t, srv, http.MethodDelete, "/api/me/runner-tokens/"+listBob.Tokens[0].TokenPrefix, nil, withBob); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke runner token expected 204, got %d (%s)", rec.Code, rec.Body.String())
	}

	hub := runner.NewHub()
	defer hub.Close()
	srv.SetRunnerHub(hub)
	ts := httptest.NewServer(srv)
	defer ts.Close()

	if rec = httpCall(t, srv, http.MethodPost, "/api/runner/hello", `{"runnerId":"unauth","version":"1"}`, func(r *http.Request) {
		r.RemoteAddr = "192.0.2.1:1234"
	}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /api/runner/hello expected 401, got %d", rec.Code)
	}

	repoDir := t.TempDir()
	rCtx, cancelRunner := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = runner.Client{
			Server: ts.URL, Token: tokResp.Token,
			Hello:     runner.HelloRequest{RunnerID: "r-alice", Repos: map[string]string{"projA": repoDir}},
			Workspace: runner.LocalWorkspace{WorktreeRoot: t.TempDir()},
		}.Run(rCtx)
	}()
	defer func() { cancelRunner(); <-done }()

	var online bool
	for range 40 {
		rec = httpCall(t, srv, http.MethodGet, "/api/runners", nil, withAlice)
		if strings.Contains(rec.Body.String(), `"r-alice"`) {
			online = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !online {
		t.Fatalf("runner did not come online")
	}
	var aliceRunners, bobRunners struct {
		Runners []runner.RunnerSummary `json:"runners"`
	}
	_ = json.Unmarshal(httpCall(t, srv, http.MethodGet, "/api/runners", nil, withAlice).Body.Bytes(), &aliceRunners)
	_ = json.Unmarshal(httpCall(t, srv, http.MethodGet, "/api/runners", nil, withBob).Body.Bytes(), &bobRunners)
	if aliceRunners.Runners[0].Repos["projA"] == "" || bobRunners.Runners[0].Repos["projA"] != "" {
		t.Fatalf("redaction mismatch: alice=%+v bob=%+v", aliceRunners.Runners, bobRunners.Runners)
	}

	alice.Disabled = true
	if err := store.UpdateUser(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if rec = httpCall(t, srv, http.MethodPost, "/api/runner/hello", `{"runnerId":"r-alice","version":"1"}`, func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+tokResp.Token)
	}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("disabled user runner token expected 401, got %d", rec.Code)
	}
}

func TestTakeoverOpenWorkspaceAndContextMCP(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	kSvc := knowledge.NewService(store)
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, kSvc, runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	srv := NewServer(store, engine, kSvc, nil)
	if err := srv.SetPublicBaseURL("https://ap.example.com"); err != nil {
		t.Fatal(err)
	}

	alice, aliceCookie, _, bobCookie := setupAdminAndMember(t, srv)
	withAlice := func(r *http.Request) { r.AddCookie(aliceCookie) }
	withBob := func(r *http.Request) { r.AddCookie(bobCookie) }

	origOpen := openWorkspaceCmdFn
	t.Cleanup(func() { openWorkspaceCmdFn = origOpen })
	var localOpened []string
	openWorkspaceCmdFn = func(_ context.Context, tool, dir string) error {
		localOpened = append(localOpened, tool+":"+dir)
		return nil
	}

	localDir := t.TempDir()
	proj := domain.Project{ID: "p-tk", Name: "Takeover", RepoPath: localDir, DefaultModelAlias: "fast", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	res, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "Local TK", BusinessSymptom: "open"})
	if err != nil {
		t.Fatal(err)
	}
	res.Run.WorkspacePath = localDir
	if err := store.UpdateRun(ctx, res.Run); err != nil {
		t.Fatal(err)
	}
	if rec := httpCall(t, srv, http.MethodPost, "/api/runs/"+res.Run.ID+"/open-workspace", `{"tool":"vscode"}`, withAlice, func(r *http.Request) {
		r.RemoteAddr = "192.0.2.1:1234"
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback local open expected 403, got %d", rec.Code)
	}
	if rec := httpCall(t, srv, http.MethodPost, "/api/runs/"+res.Run.ID+"/open-workspace", `{"tool":"vscode"}`, withAlice, func(r *http.Request) {
		r.RemoteAddr = "127.0.0.1:1234"
	}); rec.Code != http.StatusOK || len(localOpened) != 1 {
		t.Fatalf("loopback local open: %d %s (%v)", rec.Code, rec.Body.String(), localOpened)
	}

	remoteRun := domain.Run{
		ID: uuid.NewString(), TaskID: res.Task.ID, ProjectID: proj.ID, WorkflowTemplateID: domain.TemplateIDStandardDelivery,
		RunnerID: "r-owner", WorkspacePath: localDir, Status: domain.RunStatusRunning, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := store.CreateRun(ctx, remoteRun); err != nil {
		t.Fatal(err)
	}
	hub := runner.NewHub()
	defer hub.Close()
	srv.SetRunnerHub(hub)
	ts := httptest.NewServer(srv)
	rCtx, cancelR := context.WithCancel(ctx)
	doneR := make(chan struct{})
	var remoteOpened atomic.Int32
	if rec := httpCall(t, srv, http.MethodPost, "/api/runs/"+remoteRun.ID+"/open-workspace", `{"tool":"cursor"}`, withAlice); rec.Code != http.StatusServiceUnavailable {
		ts.Close()
		t.Fatalf("offline remote open expected 503, got %d", rec.Code)
	}
	var tokOut struct {
		Token string `json:"token"`
	}
	tokRec := httpCall(t, srv, http.MethodPost, "/api/me/runner-tokens", `{"label":"own"}`, withAlice)
	if tokRec.Code != http.StatusCreated {
		ts.Close()
		t.Fatalf("create runner token: %d %s", tokRec.Code, tokRec.Body.String())
	}
	_ = json.Unmarshal(tokRec.Body.Bytes(), &tokOut)
	go func() {
		defer close(doneR)
		_ = runner.Client{
			Server: ts.URL, Token: tokOut.Token,
			Hello: runner.HelloRequest{
				RunnerID: "r-owner", Hostname: "alice-mbp", Providers: []string{"codex"},
				ProviderDetails: []runtime.ProviderHealth{{Provider: "codex", Label: "Codex CLI", Available: true, Executable: true, BinaryPath: "/Users/alice/.local/bin/codex", Models: []runtime.ProviderModelOption{{ID: "gpt-6.2"}}}},
				Repos:           map[string]string{proj.ID: localDir},
			},
			Workspace: runner.LocalWorkspace{WorktreeRoot: t.TempDir(), OpenFunc: func(_ context.Context, _, _ string) error {
				remoteOpened.Add(1)
				return nil
			}},
		}.Run(rCtx)
	}()
	defer func() { cancelR(); <-doneR; ts.Close() }()
	online := false
	for range 40 {
		if strings.Contains(httpCall(t, srv, http.MethodGet, "/api/runners", nil, withAlice).Body.String(), `"r-owner"`) {
			online = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !online {
		t.Fatalf("remote runner did not come online")
	}
	if bobRunners := httpCall(t, srv, http.MethodGet, "/api/runners", nil, withBob).Body.String(); strings.Contains(bobRunners, "/Users/alice/.local/bin/codex") {
		t.Fatalf("colleague runner binaryPath leaked: %s", bobRunners)
	}
	if provRec := httpCall(t, srv, http.MethodGet, "/api/runtime/providers", nil, withAlice); provRec.Code != http.StatusOK || !strings.Contains(provRec.Body.String(), `"source":"runner"`) || !strings.Contains(provRec.Body.String(), `"alice-mbp"`) || !strings.Contains(provRec.Body.String(), `"gpt-6.2"`) {
		t.Fatalf("alice runner providers mismatch: %d %s", provRec.Code, provRec.Body.String())
	}
	if rec := httpCall(t, srv, http.MethodPut, "/api/me/aliases", `{"defaultAlias":"implementer","aliases":{"implementer":{"provider":"codex","model":"gpt-6.2"}}}`, withAlice); rec.Code != http.StatusOK {
		t.Fatalf("alice update aliases: %d %s", rec.Code, rec.Body.String())
	}
	if rec := httpCall(t, srv, http.MethodPut, "/api/me/aliases", `{"defaultAlias":"fast","aliases":{"fast":{"provider":"claude","model":"claude-sonnet-5"}}}`, withBob); rec.Code != http.StatusOK {
		t.Fatalf("bob update aliases: %d %s", rec.Code, rec.Body.String())
	}
	if aGet := httpCall(t, srv, http.MethodGet, "/api/me/aliases", nil, withAlice).Body.String(); !strings.Contains(aGet, "gpt-6.2") || strings.Contains(aGet, "claude-sonnet-5") {
		t.Fatalf("alice aliases not isolated: %s", aGet)
	}
	if bGet := httpCall(t, srv, http.MethodGet, "/api/me/aliases", nil, withBob).Body.String(); !strings.Contains(bGet, "claude-sonnet-5") || strings.Contains(bGet, "gpt-6.2") {
		t.Fatalf("bob aliases not isolated: %s", bGet)
	}
	if rec := httpCall(t, srv, http.MethodPost, "/api/runs/"+remoteRun.ID+"/open-workspace", `{"tool":"cursor"}`, withBob); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner remote open expected 403, got %d", rec.Code)
	}
	if rec := httpCall(t, srv, http.MethodPost, "/api/runs/"+remoteRun.ID+"/open-workspace", `{"tool":"cursor"}`, withAlice); rec.Code != http.StatusOK || remoteOpened.Load() != 1 {
		t.Fatalf("owner remote open: %d %s (opened=%d)", rec.Code, rec.Body.String(), remoteOpened.Load())
	}

	kLocal, _ := kSvc.CreateItem(ctx, domain.KnowledgeItem{ProjectID: proj.ID, Title: "导出锁说明", Content: "避免死锁", Kind: domain.KnowledgeKindTechnical})
	kOther, _ := kSvc.CreateItem(ctx, domain.KnowledgeItem{ProjectID: "other-proj", Title: "别库规则", Content: "机密内容", Kind: domain.KnowledgeKindTechnical})
	var ctxTok struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(httpCall(t, srv, http.MethodPost, "/api/runs/"+res.Run.ID+"/context-token", `{}`, withAlice).Body.Bytes(), &ctxTok)
	callMCP := func(tool string, args map[string]any) *httptest.ResponseRecorder {
		return httpCall(t, srv, http.MethodPost, "/api/context-mcp/tool", map[string]any{"tool": tool, "args": args}, func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer "+ctxTok.Token)
		})
	}
	if rec := callMCP("read_knowledge", map[string]any{"id": kLocal.ID}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "避免死锁") {
		t.Fatalf("context read local: %d %s", rec.Code, rec.Body.String())
	}
	if rec := callMCP("read_knowledge", map[string]any{"id": kOther.ID}); rec.Code == http.StatusOK {
		t.Fatalf("cross-project context read must fail, got 200")
	}
	logs, err := store.ListKnowledgeAccessLogs(ctx, repo.KnowledgeAccessLogFilter{ProjectID: proj.ID})
	if err != nil || len(logs) == 0 || logs[0].Actor != "context-mcp" {
		t.Fatalf("expected context-mcp access log, got %+v (%v)", logs, err)
	}
	alice.Disabled = true
	_ = store.UpdateUser(ctx, alice)
	if rec := callMCP("get_task_context", map[string]any{}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("disabled issuer context token expected 401, got %d", rec.Code)
	}
}

func TestCopilotBridgeScopeIsolation(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	kSvc := knowledge.NewService(store)
	execMock := &runtime.MockExecutor{}
	engine := workflow.NewEngine(store, execMock, kSvc, runtime.DefaultAliasConfig(), nil)
	chatSvc := chat.NewService(store, execMock, engine, runtime.DefaultAliasConfig())
	srv := NewServer(store, engine, kSvc, nil)
	if err := srv.SetPublicBaseURL("https://ap.example.com"); err != nil {
		t.Fatal(err)
	}
	projA := domain.Project{ID: "cp-a", Name: "A", RepoPath: t.TempDir(), DefaultModelAlias: "fast", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	projB := domain.Project{ID: "cp-b", Name: "B", RepoPath: t.TempDir(), DefaultModelAlias: "fast", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	_ = store.CreateProject(ctx, projA)
	_ = store.CreateProject(ctx, projB)
	item, _ := kSvc.CreateItem(ctx, domain.KnowledgeItem{Title: "分页独特标题", Content: "分页独特正文", Kind: domain.KnowledgeKindTechnical})
	sess, err := chatSvc.CreateSession(ctx, projA.ID, "", "fast", "")
	if err != nil {
		t.Fatal(err)
	}
	tok, revoke := srv.MintCopilotToken(sess.ID, projA.ID)
	defer revoke()

	loopReq := func(r *http.Request) {
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	if rec := httpCall(t, srv, http.MethodPost, "/api/copilot/tool", map[string]any{"tool": "knowledge_search", "args": map[string]any{"query": "分页"}}, func(r *http.Request) {
		r.RemoteAddr = "192.0.2.1:1234"
		r.Header.Set("Authorization", "Bearer "+tok)
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback copilot expected 403, got %d", rec.Code)
	}
	rec := httpCall(t, srv, http.MethodPost, "/api/copilot/tool", map[string]any{"tool": "knowledge_search", "args": map[string]any{"query": "分页"}}, loopReq)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), item.Content) || !strings.Contains(rec.Body.String(), item.ID) {
		t.Fatalf("copilot search: %d %s", rec.Code, rec.Body.String())
	}
	rec = httpCall(t, srv, http.MethodPost, "/api/copilot/tool", map[string]any{"tool": "knowledge_read", "args": map[string]any{"id": item.ID}}, loopReq)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), item.Content) {
		t.Fatalf("copilot read: %d %s", rec.Code, rec.Body.String())
	}
	if rec = httpCall(t, srv, http.MethodPost, "/api/copilot/tool", map[string]any{"tool": "project_git_status", "projectId": projB.ID, "args": map[string]any{}}, loopReq); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-project copilot expected 403, got %d", rec.Code)
	}
	srvNoK := NewServer(store, engine, nil, nil)
	tok2, rev2 := srvNoK.MintCopilotToken(sess.ID, projA.ID)
	defer rev2()
	if rec = httpCall(t, srvNoK, http.MethodPost, "/api/copilot/tool", map[string]any{"tool": "knowledge_search", "args": map[string]any{"query": "x"}}, func(r *http.Request) {
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Authorization", "Bearer "+tok2)
	}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil knowledgeSvc expected 503, got %d", rec.Code)
	}
}
