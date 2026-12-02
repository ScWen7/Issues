package httpapi_test

import (
	"bufio"
	"context"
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
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func withCookie(c *http.Cookie) func(*http.Request) {
	return func(r *http.Request) {
		if c != nil {
			r.AddCookie(c)
		}
	}
}

func sessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == "ap_session" && c.Value != "" {
			return c
		}
	}
	t.Fatalf("missing ap_session cookie in %v", rec.Result().Cookies())
	return nil
}

func TestAuthLifecycleAndMembers(t *testing.T) {
	store := pgtest.Open(t)
	srv := httpapi.NewServer(store, nil, nil, nil)

	rec := doJSON(t, srv, http.MethodGet, "/api/auth/status", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"setupRequired":true`) {
		t.Fatalf("status before setup: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, srv, http.MethodPost, "/api/auth/setup", map[string]any{
		"username": "alice", "displayName": "Alice", "password": "password123",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	aliceCookie := sessionCookie(t, rec)
	var setupResp struct {
		User domain.User `json:"user"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &setupResp)

	if rec = doJSON(t, srv, http.MethodPost, "/api/auth/setup", map[string]any{
		"username": "alice2", "displayName": "A2", "password": "password123",
	}, withCookie(aliceCookie)); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate setup expected 409, got %d", rec.Code)
	}
	if rec = doJSON(t, srv, http.MethodPost, "/api/auth/logout", nil, withCookie(aliceCookie)); rec.Code != http.StatusOK {
		t.Fatalf("logout: %d", rec.Code)
	}
	if rec = doJSON(t, srv, http.MethodGet, "/api/auth/me", nil, withCookie(aliceCookie)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("me after logout expected 401, got %d", rec.Code)
	}
	if rec = doJSON(t, srv, http.MethodPost, "/api/auth/login", map[string]any{"username": "alice", "password": "wrong"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password expected 401, got %d", rec.Code)
	}
	rec = doJSON(t, srv, http.MethodPost, "/api/auth/login", map[string]any{"username": "alice", "password": "password123"})
	if rec.Code != http.StatusOK {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	aliceCookie = sessionCookie(t, rec)

	if rec = doJSON(t, srv, http.MethodPost, "/api/auth/password", map[string]any{
		"currentPassword": "wrong", "newPassword": "newpassword123",
	}, withCookie(aliceCookie)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad currentPassword expected 401, got %d", rec.Code)
	}
	if rec = doJSON(t, srv, http.MethodPost, "/api/auth/password", map[string]any{
		"currentPassword": "password123", "newPassword": "newpassword123",
	}, withCookie(aliceCookie)); rec.Code != http.StatusOK {
		t.Fatalf("change password: %d %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, srv, http.MethodPost, "/api/users", map[string]any{
		"username": "bob", "displayName": "Bob", "role": "member", "password": "password123",
	}, withCookie(aliceCookie))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create bob: %d %s", rec.Code, rec.Body.String())
	}
	var bobUser domain.User
	_ = json.Unmarshal(rec.Body.Bytes(), &bobUser)
	if bobUser.ID == "" {
		var wrap struct {
			User domain.User `json:"user"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &wrap)
		bobUser = wrap.User
	}
	if rec = doJSON(t, srv, http.MethodPost, "/api/users", map[string]any{
		"username": "bob", "displayName": "Bob", "role": "member", "password": "password123",
	}, withCookie(aliceCookie)); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate bob expected 409, got %d", rec.Code)
	}

	rec = doJSON(t, srv, http.MethodPost, "/api/auth/login", map[string]any{"username": "bob", "password": "password123"})
	if rec.Code != http.StatusOK {
		t.Fatalf("bob login: %d %s", rec.Code, rec.Body.String())
	}
	bobCookie := sessionCookie(t, rec)
	if rec = doJSON(t, srv, http.MethodPost, "/api/users", map[string]any{
		"username": "eve", "displayName": "Eve", "password": "password123",
	}, withCookie(bobCookie)); rec.Code != http.StatusForbidden {
		t.Fatalf("member creating user expected 403, got %d", rec.Code)
	}
	if rec = doJSON(t, srv, http.MethodPatch, "/api/users/"+bobUser.ID, map[string]any{"disabled": true}, withCookie(aliceCookie)); rec.Code != http.StatusOK {
		t.Fatalf("disable bob: %d %s", rec.Code, rec.Body.String())
	}
	if rec = doJSON(t, srv, http.MethodGet, "/api/auth/me", nil, withCookie(bobCookie)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("disabled bob session expected 401, got %d", rec.Code)
	}
	if rec = doJSON(t, srv, http.MethodPatch, "/api/users/"+setupResp.User.ID, map[string]any{"disabled": true}, withCookie(aliceCookie)); rec.Code != http.StatusConflict {
		t.Fatalf("disabling last admin expected 409, got %d", rec.Code)
	}
}

func TestCollaborationAssignNotifyAndGuards(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	kSvc := knowledge.NewService(store)
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, kSvc, runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	srv := httpapi.NewServer(store, engine, kSvc, nil)

	rec := doJSON(t, srv, http.MethodPost, "/api/auth/setup", map[string]any{"username": "alice", "displayName": "Alice", "password": "password123"})
	aliceCookie := sessionCookie(t, rec)
	rec = doJSON(t, srv, http.MethodPost, "/api/users", map[string]any{"username": "bob", "displayName": "Bob", "role": "member", "password": "password123"}, withCookie(aliceCookie))
	var bobUser domain.User
	if err := json.Unmarshal(rec.Body.Bytes(), &bobUser); err != nil || bobUser.ID == "" {
		var wrap struct {
			User domain.User `json:"user"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &wrap)
		bobUser = wrap.User
	}
	rec = doJSON(t, srv, http.MethodPost, "/api/auth/login", map[string]any{"username": "bob", "password": "password123"})
	bobCookie := sessionCookie(t, rec)

	proj := domain.Project{ID: "p-collab", Name: "Collab", RepoPath: initGitRepo(t), DefaultWorkflowID: domain.TemplateIDStandardDelivery, DefaultModelAlias: "fast", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "Collab Task", BusinessSymptom: "notify"})
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(srv)
	defer ts.Close()
	sseCtx, cancelSSE := context.WithTimeout(ctx, 5*time.Second)
	defer cancelSSE()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/events", nil)
	sseReq.AddCookie(bobCookie)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sseResp.Body.Close()
	sc := bufio.NewScanner(sseResp.Body)
	if !sc.Scan() || sc.Text() != "event: ready" {
		t.Fatalf("SSE not ready")
	}

	if rec = doJSON(t, srv, http.MethodPost, "/api/tasks/"+created.Task.ID+"/assign", map[string]any{"assigneeId": bobUser.ID, "note": "take over"}, withCookie(aliceCookie)); rec.Code != http.StatusOK {
		t.Fatalf("assign task: %d %s", rec.Code, rec.Body.String())
	}
	gotNotify := false
	for sc.Scan() {
		if sc.Text() == "event: notification.created" {
			gotNotify = true
			break
		}
	}
	if !gotNotify {
		t.Fatalf("expected notification.created SSE event")
	}

	rec = doJSON(t, srv, http.MethodGet, "/api/notifications", nil, withCookie(bobCookie))
	var nResp struct {
		Notifications []domain.Notification `json:"notifications"`
		UnreadCount   int                   `json:"unreadCount"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &nResp)
	if rec.Code != http.StatusOK || len(nResp.Notifications) == 0 || nResp.UnreadCount == 0 {
		t.Fatalf("list notifications: %d %+v", rec.Code, nResp)
	}
	if rec = doJSON(t, srv, http.MethodPost, "/api/notifications/"+nResp.Notifications[0].ID+"/read", nil, withCookie(bobCookie)); rec.Code != http.StatusOK {
		t.Fatalf("read notification: %d %s", rec.Code, rec.Body.String())
	}

	if rec = doJSON(t, srv, http.MethodPost, "/api/tasks", `{}`, withCookie(aliceCookie), func(r *http.Request) {
		r.Header.Set("Origin", "https://evil.example")
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin expected 403, got %d", rec.Code)
	}
	big := strings.Repeat("a", (2<<20)+16)
	if rec = doJSON(t, srv, http.MethodPost, "/api/tasks", big, withCookie(aliceCookie)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body expected 413, got %d", rec.Code)
	}
	if rec = doJSON(t, srv, http.MethodPost, "/api/runs/"+created.Run.ID+"/advance", `{"x":1}{}`, withCookie(aliceCookie)); rec.Code != http.StatusBadRequest {
		t.Fatalf("trailing JSON expected 400, got %d", rec.Code)
	}
}
