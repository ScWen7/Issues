package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func gitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitRun(t.Context(), dir, nil, args...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

func initDiffRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitTest(t, dir, "init", "-q")
	gitTest(t, dir, "-c", "user.name=test", "-c", "user.email=t@example.org", "commit", "--allow-empty", "-qm", "base")
	return dir
}

func TestRunDiffRenameAndUTF8(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping git integration test in -short mode")
	}
	repo := initDiffRepo(t)
	old, newName := "旧 文件.txt", "新 名称.txt"
	if err := os.WriteFile(filepath.Join(repo, old), []byte("same contents"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, repo, "add", "--", old)
	gitTest(t, repo, "-c", "user.name=test", "-c", "user.email=t@example.org", "commit", "-qm", "old")
	if err := os.Rename(filepath.Join(repo, old), filepath.Join(repo, newName)); err != nil {
		t.Fatal(err)
	}
	// Three prefix lengths force a byte limit to land inside a UTF-8 character.
	for _, prefix := range []string{"", "a", "ab"} {
		if err := os.WriteFile(filepath.Join(repo, "内容"+prefix), []byte(prefix+strings.Repeat("文", maxDiffPatchBytes/3+20)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	diff := ComputeRunDiff(t.Context(), repo, "HEAD")
	if diff.Reason != "" || len(diff.Files) != 4 {
		t.Fatalf("files=%d reason=%q", len(diff.Files), diff.Reason)
	}
	for _, f := range diff.Files {
		if f.Path == newName {
			if f.Status != "renamed" || !strings.Contains(f.Patch, "rename from "+old) || !strings.Contains(f.Patch, "rename to "+newName) || f.Additions != 0 || f.Deletions != 0 {
				t.Fatalf("incorrect rename: %+v", f)
			}
		} else if !strings.HasPrefix(f.Path, "内容") || !f.Truncated || !utf8.ValidString(f.Patch) || f.Additions != 1 || f.Status != "added" {
			t.Fatalf("incorrect added file %q status=%q truncated=%t", f.Path, f.Status, f.Truncated)
		}
	}
}

func TestEnsureAndRemoveWorktree(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping git integration test in -short mode")
	}
	repo, root := initDiffRepo(t), t.TempDir()
	ensure := func(repo string) (string, string, error) {
		return EnsureWorktree(context.Background(), repo, "runabcde", root, "HEAD")
	}
	wt, branch, err := ensure(repo)
	if err != nil {
		t.Fatal(err)
	}
	if again, _, err := ensure(repo); err != nil || again != wt {
		t.Fatalf("reuse: %s %v", again, err)
	}
	other := initDiffRepo(t)
	if _, _, err := ensure(other); err == nil {
		t.Fatal("accepted a foreign repo")
	}
	gitTest(t, wt, "switch", "-qc", "other")
	if _, _, err := ensure(repo); err == nil {
		t.Fatal("accepted wrong branch")
	}
	gitTest(t, wt, "switch", "-q", branch)
	if err := os.WriteFile(filepath.Join(wt, "work.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveWorktree(t.Context(), repo, wt); err == nil {
		t.Fatal("removed dirty worktree")
	}
	if err := os.Remove(filepath.Join(wt, "work.txt")); err != nil {
		t.Fatal(err)
	}
	if err := RemoveWorktree(t.Context(), repo, wt); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("worktree still present: %v", err)
	}
	if _, _, err := ensure(repo); err != nil {
		t.Fatal(err)
	}
	// Simulate a previously removed checkout whose registration remains.
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ensure(repo); err != nil {
		t.Fatalf("stale registration: %v", err)
	}
}

func TestCleanupPreservesMainAndSourceCheckouts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping multi-repo git worktree test in -short mode")
	}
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

func TestWorkspaceOpenCommand(t *testing.T) {
	emptyPath, cliPath := t.TempDir(), t.TempDir()
	for _, name := range []string{"code", "cursor", "x-terminal-emulator"} {
		if err := os.WriteFile(filepath.Join(cliPath, name), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const dir = "/work/project with spaces"
	for _, tc := range []struct {
		platform, tool, path string
		want                 []string
	}{
		{"darwin", "vscode", cliPath, []string{"code", dir}},
		{"darwin", "cursor", cliPath, []string{"cursor", dir}},
		{"darwin", "vscode", emptyPath, []string{"open", "-a", "Visual Studio Code", dir}},
		{"darwin", "cursor", emptyPath, []string{"open", "-a", "Cursor", dir}},
		{"darwin", "terminal", emptyPath, []string{"open", "-a", "Terminal", dir}},
		{"darwin", "finder", emptyPath, []string{"open", dir}},
		{"linux", "vscode", cliPath, []string{"code", dir}},
		{"linux", "cursor", cliPath, []string{"cursor", dir}},
		{"linux", "finder", emptyPath, []string{"xdg-open", dir}},
		{"linux", "terminal", cliPath, []string{"x-terminal-emulator", "--working-directory", dir}},
		{"linux", "terminal", emptyPath, []string{"xdg-open", dir}},
	} {
		t.Run(tc.platform+"/"+tc.tool+"/"+tc.want[0], func(t *testing.T) {
			t.Setenv("PATH", tc.path)
			cmd, err := workspaceOpenCommand(t.Context(), tc.platform, tc.tool, dir)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cmd.Args, tc.want) {
				t.Fatalf("got %q, want %q", cmd.Args, tc.want)
			}
		})
	}
}

func TestOpenWorkspaceInToolRejectsInvalidRequests(t *testing.T) {
	dir := t.TempDir()
	if err := OpenWorkspaceInTool(t.Context(), "unsupported", dir); err == nil {
		t.Fatal("unknown tool accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := OpenWorkspaceInTool(ctx, "finder", dir); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context cancellation", err)
	}
}
