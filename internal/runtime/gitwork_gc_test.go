package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func TestRunWorktreeCleanup(t *testing.T) {
	ctx := t.Context()
	primary, secondary, root := initDiffRepo(t), initDiffRepo(t), t.TempDir()
	const runID = "1234abcd-77"
	wt, branch, err := EnsureWorktree(ctx, primary, runID, root, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	wt2, branch2, err := EnsureRunRepoWorktree(ctx, secondary, runID, "Web UI", root, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	other, otherBranch, err := EnsureWorktree(ctx, secondary, "other-id", root, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{wt, wt2, other} {
		if err := os.WriteFile(filepath.Join(path, "dirty"), []byte("local edit"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := domain.Run{ID: runID, WorkspacePath: wt, WorktreeBranch: branch,
		RepoWorkspaces: map[string]domain.RepoWorkspace{
			"Web UI": {RepoPath: secondary, WorkspacePath: wt2, Branch: branch2},
			"other":  {RepoPath: secondary, WorkspacePath: other, Branch: otherBranch},
			"source": {RepoPath: primary, WorkspacePath: primary, Branch: branch},
		},
	}
	for _, mode := range []domain.WorkspaceMode{domain.WorkspaceModeLocal, domain.WorkspaceModeExistingWorktree} {
		run.WorkspaceMode = mode
		if err := CleanupRunWorktrees(ctx, run); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{wt, wt2, other} {
			if _, err := os.Stat(filepath.Join(path, "dirty")); err != nil {
				t.Fatalf("%s lost %s: %v", mode, path, err)
			}
		}
	}
	run.WorkspaceMode = domain.WorkspaceModeNewWorktree
	for i := 0; i < 2; i++ {
		if err := CleanupRunWorktrees(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{wt, wt2} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("worktree %s: %v", path, err)
		}
	}
	for _, repo := range []string{primary, secondary} {
		trees, err := ListGitWorktrees(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}
		for _, tree := range trees {
			if tree.Branch == branch || tree.Branch == branch2 {
				t.Errorf("stale entry %v", tree)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(other, "dirty")); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupPreservesMainAndSourceCheckouts(t *testing.T) {
	ctx := t.Context()
	repo := initDiffRepo(t)
	// Give a user-owned main repository the exact name and branch of a managed checkout.
	path := filepath.Join(t.TempDir(), "abc")
	if err := os.Rename(repo, path); err != nil {
		t.Fatal(err)
	}
	gitTest(t, path, "switch", "-c", "ap/abc")
	run := domain.Run{ID: "abc", WorkspacePath: path, WorktreeBranch: "ap/abc", WorkspaceMode: domain.WorkspaceModeNewWorktree}
	if err := CleanupRunWorktrees(ctx, run); err == nil {
		t.Error("expected main checkout to be rejected")
	}
	gitTest(t, path, "rev-parse", "HEAD")
	// Projects can themselves use a linked worktree as their configured source.
	source := filepath.Join(t.TempDir(), "abc-lib")
	gitTest(t, path, "worktree", "add", "-b", "ap/abc-lib", source)
	run.WorkspacePath, run.WorktreeBranch = "", ""
	run.RepoWorkspaces = map[string]domain.RepoWorkspace{"lib": {RepoPath: source, WorkspacePath: source, Branch: "ap/abc-lib"}}
	if err := CleanupRunWorktrees(ctx, run); err != nil {
		t.Fatal(err)
	}
	gitTest(t, source, "rev-parse", "HEAD")
}

func TestEnsureFreshWorktreeAndRecovery(t *testing.T) {
	ctx := t.Context()
	repo, root := initDiffRepo(t), t.TempDir()
	const id = "abcd1234-111"
	base := gitTest(t, repo, "rev-parse", "HEAD")
	wt, branch, err := EnsureWorktree(ctx, repo, id, root, base)
	if err != nil {
		t.Fatal(err)
	}
	gitTest(t, wt, "-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-qm", "run work")
	localHead := gitTest(t, wt, "rev-parse", "HEAD")
	dirty := filepath.Join(wt, "partial")
	if err := os.WriteFile(dirty, []byte("local"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := EnsureWorktree(ctx, repo, id, root, base); err != nil {
		t.Fatal(err)
	}
	if got := gitTest(t, wt, "rev-parse", "HEAD"); got != localHead {
		t.Fatalf("retry reset HEAD to %s", got)
	}
	gitTest(t, repo, "-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-qm", "new base")
	newBase := gitTest(t, repo, "rev-parse", "HEAD")
	if _, _, err := EnsureWorktree(ctx, repo, id, root, newBase); err == nil {
		t.Error("reused a divergent branch")
	}
	if _, _, err := EnsureFreshWorktree(ctx, repo, id, root, "missing-ref"); err == nil {
		t.Error("accepted invalid base")
	}
	if _, err := os.Stat(dirty); err != nil {
		t.Fatalf("lost local work before fresh rebuild: %v", err)
	}
	if _, _, err := EnsureFreshWorktree(ctx, wt, id, root, base); err == nil {
		t.Fatal("rebuilt the source checkout itself")
	}
	if _, _, err := EnsureFreshWorktree(ctx, repo, id, root, newBase); err != nil {
		t.Fatal(err)
	}
	if got := gitTest(t, wt, "rev-parse", "HEAD"); got != newBase {
		t.Fatalf("fresh HEAD %s, want %s", got, newBase)
	}
	if got := gitTest(t, wt, "status", "--porcelain"); got != "" {
		t.Fatalf("fresh tree dirty: %s", got)
	}
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	if _, _, err := EnsureFreshWorktree(ctx, repo, id, root, base); err != nil {
		t.Fatalf("recover prunable registration: %v", err)
	}
	if got := gitTest(t, wt, "rev-parse", "HEAD"); got != base {
		t.Fatalf("stale HEAD %s", got)
	}
	gitTest(t, wt, "switch", "-c", "external")
	if _, _, err := EnsureFreshWorktree(ctx, repo, id, root, base); err == nil {
		t.Fatal("removed another branch")
	}
	gitTest(t, wt, "switch", branch)
	if _, _, err := EnsureFreshWorktree(ctx, initDiffRepo(t), id, root, "HEAD"); err == nil {
		t.Fatal("removed foreign worktree")
	}
	gitTest(t, wt, "rev-parse", "HEAD")
}

func TestWorktreePreservesOfflineCheckout(t *testing.T) {
	repo, root := initDiffRepo(t), t.TempDir()
	offline := filepath.Join(root, "offline")
	gitTest(t, repo, "worktree", "add", "-b", "offline", offline)
	if err := os.Rename(offline, offline+".moved"); err != nil {
		t.Fatal(err)
	}
	wt, branch, err := EnsureWorktree(t.Context(), repo, "new-run", root, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err := CleanupRunWorktrees(t.Context(), domain.Run{ID: "new-run", WorkspacePath: wt, WorktreeBranch: branch}); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(offline+".moved", offline); err != nil {
		t.Fatal(err)
	}
	gitTest(t, offline, "status", "--porcelain")
}
