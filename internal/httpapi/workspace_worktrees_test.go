package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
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

func TestSwitchQueuedRunHTTP(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	dir := initHTTPTestGitRepo(t)
	now := time.Now().UTC()
	proj := domain.Project{ID: "queue", Name: "Queue", RepoPath: dir, DefaultWorkflowID: domain.TemplateIDStandardDelivery, CreatedAt: now, UpdatedAt: now}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	started := make(chan string, 2)
	executor := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.GateTool == "submit_implement_result" {
			started <- req.WorkspacePath
			<-ctx.Done()
			return runtime.ExecuteResult{}, ctx.Err()
		}
		return (&runtime.MockExecutor{}).Execute(ctx, req)
	}}
	ks := knowledge.NewService(store)
	eng := workflow.NewEngine(store, executor, ks, runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()
	t.Cleanup(func() { eng.StopAllRuns(5 * time.Second) })
	srv := NewServer(store, eng, ks, nil)
	start := func(title string) domain.Run {
		t.Helper()
		res, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: title, BusinessSymptom: title, WorkspaceMode: domain.WorkspaceModeLocal})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := eng.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: res.Run.ID}); err != nil {
			t.Fatal(err)
		}
		if _, err := eng.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: res.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := eng.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: res.Run.ID, NodeKey: "plan", Async: true}); err != nil {
			t.Fatal(err)
		}
		return res.Run
	}
	nextDir := func() string {
		t.Helper()
		select {
		case path := <-started:
			return path
		case <-time.After(8 * time.Second):
			t.Fatal("implement did not start")
			return ""
		}
	}
	request := func(method, path string, status int, dest any) {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(method, "/api/runs/"+path, nil))
		if rec.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
		}
		if dest != nil {
			if err := json.Unmarshal(rec.Body.Bytes(), dest); err != nil {
				t.Fatal(err)
			}
		}
	}

	a := start("holder")
	if path := nextDir(); path != dir {
		t.Fatalf("holder executing in %s, want %s", path, dir)
	}
	request("POST", a.ID+"/switch-worktree", http.StatusConflict, nil)
	request("POST", "missing/switch-worktree", http.StatusNotFound, nil)
	b := start("waiter")
	for deadline := time.Now().Add(8 * time.Second); eng.WorkspaceWaitState(b.ID) == nil && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	var before struct{ WorkspaceWait *workflow.WorkspaceWaitState }
	request("GET", b.ID, http.StatusOK, &before)
	if ws := before.WorkspaceWait; ws == nil || !ws.Waiting || ws.Position != 1 || ws.HolderRunID != a.ID || ws.HolderTaskTitle != "holder" {
		t.Fatalf("unexpected queue state: %+v", ws)
	}
	var switched struct {
		Accepted bool
		Run      domain.Run
	}
	request("POST", b.ID+"/switch-worktree", http.StatusAccepted, &switched)
	if !switched.Accepted || switched.Run.WorkspaceMode != domain.WorkspaceModeNewWorktree {
		t.Fatalf("unexpected switch response: %+v", switched)
	}
	path := nextDir() // A is still inside Execute.
	var after struct {
		WorkspaceWait *workflow.WorkspaceWaitState
		Run           domain.Run
	}
	request("GET", b.ID, http.StatusOK, &after)
	if path == dir || path != after.Run.WorkspacePath || after.WorkspaceWait != nil || !strings.HasPrefix(after.Run.WorktreeBranch, "ap/") {
		t.Fatalf("expected isolated worktree, path=%s run=%+v", path, after)
	}
}

func TestHTTPListProjectWorktrees(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	repoDir := initHTTPTestGitRepo(t)
	now := time.Now().UTC()

	secondaryWT := filepath.Join(t.TempDir(), "wt-parallel")
	cmd := exec.Command("git", "worktree", "add", "-b", "feat/parallel", secondaryWT)
	cmd.Dir = repoDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, string(out))
	}

	proj := domain.Project{
		ID:                "proj-wt-list",
		Name:              "WTList",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	ks := knowledge.NewService(store)
	eng := workflow.NewEngine(store, &runtime.MockExecutor{}, ks, runtime.DefaultAliasConfig(), nil)
	srv := NewServer(store, eng, ks, nil)

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/projects/"+proj.ID+"/worktrees", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		RepoPath  string                    `json:"repoPath"`
		IsGitRepo bool                      `json:"isGitRepo"`
		Worktrees []runtime.GitWorktreeInfo `json:"worktrees"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.IsGitRepo || len(resp.Worktrees) != 2 {
		t.Fatalf("expected isGitRepo=true and 2 worktrees, got %+v", resp)
	}
	if !resp.Worktrees[0].IsMain || resp.Worktrees[1].Branch != "feat/parallel" {
		t.Fatalf("unexpected worktrees payload: %+v", resp.Worktrees)
	}

	// Reject arbitrary repoPath not configured on the project.
	recBad := httptest.NewRecorder()
	srv.ServeHTTP(recBad, httptest.NewRequest(http.MethodGet, "/api/projects/"+proj.ID+"/worktrees?repoPath="+url.QueryEscape("/tmp/unrelated"), nil))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unconfigured repoPath, got %d: %s", recBad.Code, recBad.Body.String())
	}
}
