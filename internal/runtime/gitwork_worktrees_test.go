package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestListGitWorktrees_And_GitCommonDir(t *testing.T) {
	ctx := t.Context()
	repoDir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")

	wtDir := filepath.Join(t.TempDir(), "feat-wt")
	runGit("worktree", "add", "-b", "feat/demo", wtDir)

	wts, err := ListGitWorktrees(ctx, repoDir)
	if err != nil {
		t.Fatalf("ListGitWorktrees failed: %v", err)
	}
	if len(wts) != 2 {
		t.Fatalf("expected 2 worktrees, got %d: %+v", len(wts), wts)
	}
	if !wts[0].IsMain {
		t.Fatalf("expected first worktree IsMain=true, got %+v", wts[0])
	}
	if wts[1].IsMain || wts[1].Branch != "feat/demo" {
		t.Fatalf("expected second worktree on feat/demo, got %+v", wts[1])
	}

	cMain, err := GitCommonDir(ctx, repoDir)
	if err != nil {
		t.Fatalf("GitCommonDir(main) failed: %v", err)
	}
	cWt, err := GitCommonDir(ctx, wtDir)
	if err != nil {
		t.Fatalf("GitCommonDir(wt) failed: %v", err)
	}
	if cMain != cWt {
		t.Fatalf("expected shared git common dir, main=%q wt=%q", cMain, cWt)
	}
}
