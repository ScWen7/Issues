package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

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
