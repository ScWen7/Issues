package runtime

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// WorkspaceSnapshot captures an exact, tamper-evident snapshot of a git workspace,
// including tracked modifications and untracked non-ignored files, without touching
// the user's real .git/index.
type WorkspaceSnapshot struct {
	IsGitRepo  bool   `json:"isGitRepo"`
	HeadCommit string `json:"headCommit,omitempty"`
	HeadTree   string `json:"headTree,omitempty"`
	TreeOID    string `json:"treeOid,omitempty"`
	Branch     string `json:"branch,omitempty"`
	Dirty      bool   `json:"dirty"`
	Token      string `json:"token,omitempty"`
}

// ParseSnapshotToken splits a snapshot token ("<head>" or "<head>:<tree>") into head and optional tree OID.
func ParseSnapshotToken(token string) (headCommit string, treeOID string) {
	token = strings.TrimSpace(token)
	if idx := strings.IndexByte(token, ':'); idx >= 0 {
		return token[:idx], token[idx+1:]
	}
	return token, ""
}

// FormatSnapshotShort renders a compact human-readable label for a commit or snapshot token.
func FormatSnapshotShort(token string) string {
	head, tree := ParseSnapshotToken(token)
	shortHead := head
	if len(shortHead) > 8 {
		shortHead = shortHead[:8]
	}
	if shortHead == "" {
		return "unknown"
	}
	if tree != "" {
		shortTree := tree
		if len(shortTree) > 7 {
			shortTree = shortTree[:7]
		}
		return fmt.Sprintf("%s+%s", shortHead, shortTree)
	}
	return shortHead
}

// SnapshotWorkspace computes HEAD, branch, and a temporary-index tree OID covering
// tracked files and untracked non-ignored files without mutating the repository index.
func SnapshotWorkspace(ctx context.Context, dir string) (WorkspaceSnapshot, error) {
	if _, err := gitRun(ctx, dir, nil, "rev-parse", "--git-dir"); err != nil {
		return WorkspaceSnapshot{IsGitRepo: false}, nil
	}

	headOut, err := gitRun(ctx, dir, nil, "rev-parse", "HEAD")
	if err != nil {
		return WorkspaceSnapshot{IsGitRepo: true}, fmt.Errorf("resolve HEAD: %w", err)
	}
	headCommit := strings.TrimSpace(headOut)

	headTreeOut, err := gitRun(ctx, dir, nil, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return WorkspaceSnapshot{IsGitRepo: true, HeadCommit: headCommit}, fmt.Errorf("resolve HEAD tree: %w", err)
	}
	headTree := strings.TrimSpace(headTreeOut)

	branchOut, _ := gitRun(ctx, dir, nil, "rev-parse", "--abbrev-ref", "HEAD")
	branch := strings.TrimSpace(branchOut)

	// Build a temporary index file outside the repo so the user's real .git/index is untouched.
	tmpFile, err := os.CreateTemp("", "agentplatform-git-index-*")
	if err != nil {
		return WorkspaceSnapshot{}, fmt.Errorf("create temp git index: %w", err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	_ = os.Remove(tmpPath)
	defer os.Remove(tmpPath)

	env := append(os.Environ(), "GIT_INDEX_FILE="+tmpPath)
	if _, err := gitRun(ctx, dir, env, "read-tree", "HEAD"); err != nil {
		return WorkspaceSnapshot{}, fmt.Errorf("read-tree HEAD: %w", err)
	}
	if _, err := gitRun(ctx, dir, env, "add", "-A"); err != nil {
		return WorkspaceSnapshot{}, fmt.Errorf("stage temp index: %w", err)
	}
	treeOut, err := gitRun(ctx, dir, env, "write-tree")
	if err != nil {
		return WorkspaceSnapshot{}, fmt.Errorf("write-tree: %w", err)
	}
	treeOID := strings.TrimSpace(treeOut)

	dirty := treeOID != headTree
	token := headCommit
	if dirty && treeOID != "" {
		token = headCommit + ":" + treeOID
	}

	return WorkspaceSnapshot{
		IsGitRepo:  true,
		HeadCommit: headCommit,
		HeadTree:   headTree,
		TreeOID:    treeOID,
		Branch:     branch,
		Dirty:      dirty,
		Token:      token,
	}, nil
}

// ResolveTreeOID resolves a snapshot token ("<head>:<tree>"), commit SHA, or ref name into a git tree OID.
func ResolveTreeOID(ctx context.Context, dir, refOrToken string) (string, error) {
	refOrToken = strings.TrimSpace(refOrToken)
	if refOrToken == "" {
		return "", fmt.Errorf("empty git ref or snapshot token")
	}
	head, tree := ParseSnapshotToken(refOrToken)
	if tree != "" {
		out, err := gitRun(ctx, dir, nil, "rev-parse", "--verify", tree+"^{tree}")
		if err == nil {
			return strings.TrimSpace(out), nil
		}
		// Fallback to head^{tree} if temp tree object was GC'd in an older repo.
	}
	out, err := gitRun(ctx, dir, nil, "rev-parse", "--verify", head+"^{tree}")
	if err != nil {
		return "", fmt.Errorf("resolve tree for %q: %w", refOrToken, err)
	}
	return strings.TrimSpace(out), nil
}

// DiffTrees returns the unified -U0 diff and list of changed files between two git tree OIDs.
// Because both trees come from SnapshotWorkspace, untracked non-ignored files are naturally included.
func DiffTrees(ctx context.Context, dir, baseTree, curTree string) (diffText string, changedFiles []string, err error) {
	if baseTree == "" || curTree == "" {
		return "", nil, fmt.Errorf("baseTree and curTree are required")
	}
	if baseTree == curTree {
		return "", nil, nil
	}
	diffOut, err := gitRun(ctx, dir, nil, "diff", "-U0", baseTree, curTree)
	if err != nil {
		return "", nil, fmt.Errorf("git diff %s %s: %w", baseTree, curTree, err)
	}
	namesOut, err := gitRun(ctx, dir, nil, "diff", "--name-only", baseTree, curTree)
	if err != nil {
		return diffOut, nil, fmt.Errorf("git diff --name-only %s %s: %w", baseTree, curTree, err)
	}
	for _, line := range strings.Split(strings.TrimSpace(namesOut), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			changedFiles = append(changedFiles, line)
		}
	}
	return diffOut, changedFiles, nil
}

// EnsureWorktree creates (or reuses) an isolated git worktree outside the target repository
// under worktreeRoot (defaulting to ~/.agentplatform/worktrees/<runShortID>).
func EnsureWorktree(ctx context.Context, repoPath, runID, worktreeRoot string) (worktreePath string, branch string, err error) {
	if _, gitErr := gitRun(ctx, repoPath, nil, "rev-parse", "--git-dir"); gitErr != nil {
		return "", "", fmt.Errorf("workspace %q is not a git repository: %w", repoPath, gitErr)
	}
	shortID := runID
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	if worktreeRoot == "" {
		home, homeErr := os.UserHomeDir()
		if homeErr != nil || home == "" {
			worktreeRoot = filepath.Join(os.TempDir(), "agentplatform-worktrees")
		} else {
			worktreeRoot = filepath.Join(home, ".agentplatform", "worktrees")
		}
	}
	if err := os.MkdirAll(worktreeRoot, 0o755); err != nil {
		return "", "", fmt.Errorf("create worktree root: %w", err)
	}

	worktreePath = filepath.Join(worktreeRoot, shortID)
	branch = "ap/" + shortID

	// Reuse existing valid worktree if already created for this run.
	if st, statErr := os.Stat(worktreePath); statErr == nil && st.IsDir() {
		if _, checkErr := gitRun(ctx, worktreePath, nil, "rev-parse", "--git-dir"); checkErr == nil {
			return worktreePath, branch, nil
		}
	}

	// Create branch if not existing, otherwise attach existing branch.
	if _, refErr := gitRun(ctx, repoPath, nil, "show-ref", "--verify", "refs/heads/"+branch); refErr == nil {
		if _, wtErr := gitRun(ctx, repoPath, nil, "worktree", "add", worktreePath, branch); wtErr != nil {
			return "", "", fmt.Errorf("git worktree add existing branch %s: %w", branch, wtErr)
		}
	} else {
		if _, wtErr := gitRun(ctx, repoPath, nil, "worktree", "add", "-b", branch, worktreePath, "HEAD"); wtErr != nil {
			return "", "", fmt.Errorf("git worktree add -b %s: %w", branch, wtErr)
		}
	}
	return worktreePath, branch, nil
}

func gitRun(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = env
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}
