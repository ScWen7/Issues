package runtime

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ScWen7/AgentPlatform/internal/domain"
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
	root, err := gitRun(ctx, dir, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return WorkspaceSnapshot{IsGitRepo: false}, nil
	}
	dir = strings.TrimSuffix(root, "\n")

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
	tmpFile, err := os.CreateTemp(safeTempDir(), "agentplatform-git-index-*")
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
	paths := []string{":(top)", ":(top,glob,exclude).tmp/agentplatform*", ":(top,glob,exclude).tmp/agentplatform*/**"}
	if _, err := gitRun(ctx, dir, env, append([]string{"add", "-u", "--"}, paths...)...); err != nil {
		return WorkspaceSnapshot{}, fmt.Errorf("stage tracked files in temp index: %w", err)
	}
	// Let Git apply its ignore rules before passing explicit untracked paths to git add.
	untracked, err := gitRun(ctx, dir, env, append([]string{"ls-files", "--others", "--exclude-standard", "-z", "--"}, paths...)...)
	if err != nil {
		return WorkspaceSnapshot{}, fmt.Errorf("list untracked files for temp index: %w", err)
	}
	if untracked != "" {
		if _, err := gitRunWithInput(ctx, dir, env, strings.NewReader(untracked), "--literal-pathspecs", "add", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return WorkspaceSnapshot{}, fmt.Errorf("stage untracked files in temp index: %w", err)
		}
	}
	treeOut, err := gitRun(ctx, dir, env, "write-tree")
	if err != nil {
		return WorkspaceSnapshot{}, fmt.Errorf("write-tree: %w", err)
	}
	treeOID := strings.TrimSpace(treeOut)

	dirty := treeOID != headTree
	token := headCommit + ":" + treeOID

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

// WithSnapshotTree adds the content identity of a legacy clean commit. An
// unavailable commit remains an exact-only reference, never a guessed tree.
func WithSnapshotTree(ctx context.Context, dir, token string) string {
	if dir == "" || strings.Contains(token, ":") || (len(token) != 40 && len(token) != 64) {
		return token
	}
	if _, err := hex.DecodeString(token); err != nil {
		return token
	}
	tree, err := ResolveExactTreeOID(ctx, dir, token)
	if err != nil {
		return token
	}
	return token + ":" + tree
}

func SameWorkspaceContent(ctx context.Context, dir, a, b string) bool {
	if a == b {
		return true
	}
	return domain.SameSnapshotContent(WithSnapshotTree(ctx, dir, a), WithSnapshotTree(ctx, dir, b))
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

// ResolveExactTreeOID resolves a snapshot token ("<head>:<tree>"), commit SHA, or ref name
// strictly to its exact git tree OID. Unlike ResolveTreeOID, when a "<head>:<tree>" token
// specifies a tree OID that is no longer available in the repository, it returns an error
// rather than silently falling back to head^{tree}.
func ResolveExactTreeOID(ctx context.Context, dir, refOrToken string) (string, error) {
	refOrToken = strings.TrimSpace(refOrToken)
	if refOrToken == "" {
		return "", fmt.Errorf("empty git ref or snapshot token")
	}
	head, tree := ParseSnapshotToken(refOrToken)
	target := head + "^{tree}"
	if tree != "" {
		target = tree + "^{tree}"
	}
	if strings.TrimSpace(head) == "" && strings.TrimSpace(tree) == "" {
		return "", fmt.Errorf("empty git ref or snapshot token")
	}
	out, err := gitRun(ctx, dir, nil, "rev-parse", "--verify", target)
	if err != nil {
		return "", fmt.Errorf("resolve exact tree for %q: %w", refOrToken, err)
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
	namesOut, err := gitRun(ctx, dir, nil, "diff", "--name-only", "-z", baseTree, curTree)
	if err != nil {
		return diffOut, nil, fmt.Errorf("git diff --name-only %s %s: %w", baseTree, curTree, err)
	}
	for _, entry := range strings.Split(namesOut, "\x00") {
		entry = strings.TrimSpace(entry)
		if entry != "" {
			changedFiles = append(changedFiles, entry)
		}
	}
	return diffOut, changedFiles, nil
}

// IsLockfilePath reports whether a repo-relative path points to an auto-generated dependency lockfile
// whose full line-by-line patch would crowd out source code diffs inside review prompts.
func IsLockfilePath(relPath string) bool {
	p := filepath.ToSlash(strings.TrimSpace(relPath))
	if p == "" {
		return false
	}
	base := p
	if idx := strings.LastIndexByte(base, '/'); idx >= 0 {
		base = base[idx+1:]
	}
	switch base {
	case "pnpm-lock.yaml", "package-lock.json", "yarn.lock", "bun.lock", "bun.lockb",
		"go.sum", "Cargo.lock", "poetry.lock", "composer.lock", "Gemfile.lock":
		return true
	default:
		return false
	}
}

// FoldLockfileDiff keeps source code hunks intact while collapsing auto-generated lockfile
// hunks into compact +/- line summaries so review prompts do not truncate core code diffs.
func FoldLockfileDiff(diffText string) string {
	if strings.TrimSpace(diffText) == "" {
		return diffText
	}
	lines := strings.Split(diffText, "\n")
	var sections [][]string
	var cur []string
	var preamble []string
	for _, line := range lines {
		if strings.HasPrefix(line, "diff --git ") {
			if len(cur) > 0 {
				sections = append(sections, cur)
			}
			cur = []string{line}
		} else if cur != nil {
			cur = append(cur, line)
		} else {
			preamble = append(preamble, line)
		}
	}
	if len(cur) > 0 {
		sections = append(sections, cur)
	}
	if len(sections) == 0 {
		return diffText
	}

	var out []string
	out = append(out, preamble...)
	foldedAny := false
	for _, sec := range sections {
		targetPath := extractDiffSectionPath(sec)
		if !IsLockfilePath(targetPath) {
			out = append(out, sec...)
			continue
		}
		foldedAny = true
		out = append(out, formatFoldedLockfileSection(sec)...)
	}
	if !foldedAny {
		return diffText
	}
	return strings.Join(out, "\n")
}

func extractDiffSectionPath(sec []string) string {
	if len(sec) == 0 {
		return ""
	}
	var aPath, bPath string
	for _, line := range sec[1:] {
		if strings.HasPrefix(line, "@@ ") {
			break
		}
		if strings.HasPrefix(line, "--- ") {
			p := strings.TrimSpace(strings.TrimPrefix(line, "--- "))
			p = strings.Trim(p, `"`)
			if p != "/dev/null" {
				aPath = strings.TrimPrefix(p, "a/")
			}
		} else if strings.HasPrefix(line, "+++ ") {
			p := strings.TrimSpace(strings.TrimPrefix(line, "+++ "))
			p = strings.Trim(p, `"`)
			if p != "/dev/null" {
				bPath = strings.TrimPrefix(p, "b/")
			}
		} else if strings.HasPrefix(line, "rename to ") {
			bPath = strings.TrimSpace(strings.TrimPrefix(line, "rename to "))
		}
	}
	if bPath != "" {
		return bPath
	}
	if aPath != "" {
		return aPath
	}
	rest := strings.TrimSpace(strings.TrimPrefix(sec[0], "diff --git "))
	if idx := strings.LastIndex(rest, " b/"); idx >= 0 {
		return strings.Trim(strings.TrimSpace(rest[idx+3:]), `"`)
	}
	if strings.HasPrefix(rest, "a/") {
		parts := strings.Fields(rest)
		if len(parts) >= 2 {
			return strings.TrimPrefix(strings.Trim(parts[1], `"`), "b/")
		}
	}
	return ""
}

func formatFoldedLockfileSection(sec []string) []string {
	status := "已修改"
	isBinary := false
	inHunk := false
	adds, dels := 0, 0
	for _, line := range sec[1:] {
		if !inHunk {
			switch {
			case strings.HasPrefix(line, "new file mode "):
				status = "新增"
			case strings.HasPrefix(line, "deleted file mode "):
				status = "已删除"
			case strings.HasPrefix(line, "rename from "):
				status = "重命名"
			case strings.HasPrefix(line, "Binary files ") && strings.HasSuffix(line, " differ"):
				isBinary = true
			case strings.HasPrefix(line, "@@ "):
				inHunk = true
			}
			continue
		}
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++ ") {
			adds++
		} else if strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "--- ") {
			dels++
		}
	}
	var msg string
	if isBinary {
		msg = fmt.Sprintf("[已折叠自动生成锁文件二进制 Diff 正文（%s），完整文件仍在工作区可只读查阅]", status)
	} else {
		msg = fmt.Sprintf("[已折叠自动生成锁文件 Diff 正文（%s）：+%d / -%d 行，完整文件仍在工作区可只读查阅]", status, adds, dels)
	}
	return []string{sec[0], msg}
}

// EnsureWorktree creates (or reuses) an isolated git worktree outside the target repository
// under worktreeRoot (defaulting to ~/.agentplatform/worktrees/<runShortID>), anchored to baseRef
// (or HEAD if empty) so retries never drift to a moving branch tip.
func EnsureWorktree(ctx context.Context, repoPath, runID, worktreeRoot, baseRef string) (worktreePath string, branch string, err error) {
	shortID := shortRunWorktreeID(runID)
	return ensureWorktreeAt(ctx, repoPath, worktreeRoot, shortID, "ap/"+shortID, baseRef)
}

// EnsureRunRepoWorktree creates (or reuses) an isolated sibling git worktree for a secondary
// project repository at <worktreeRoot>/<shortID>-<sanitizedRepoKey> on branch ap/<shortID>-<sanitizedRepoKey>.
func EnsureRunRepoWorktree(ctx context.Context, repoPath, runID, repoKey, worktreeRoot, baseRef string) (worktreePath string, branch string, err error) {
	shortID := shortRunWorktreeID(runID)
	seg := sanitizeWorktreeSegment(repoKey)
	name := shortID + "-" + seg
	return ensureWorktreeAt(ctx, repoPath, worktreeRoot, name, "ap/"+name, baseRef)
}

func shortRunWorktreeID(runID string) string {
	shortID := strings.TrimSpace(runID)
	if len(shortID) > 8 {
		return shortID[:8]
	}
	return shortID
}

func sanitizeWorktreeSegment(repoKey string) string {
	s := strings.ToLower(strings.TrimSpace(repoKey))
	var b strings.Builder
	prevDash := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b.WriteByte(c)
			prevDash = (c == '-')
			continue
		}
		if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "repo"
	}
	return out
}

func ensureWorktreeAt(ctx context.Context, repoPath, worktreeRoot, dirName, branch, baseRef string) (worktreePath string, outBranch string, err error) {
	if _, gitErr := gitRun(ctx, repoPath, nil, "rev-parse", "--git-dir"); gitErr != nil {
		return "", "", fmt.Errorf("workspace %q is not a git repository: %w", repoPath, gitErr)
	}
	if worktreeRoot == "" {
		home, homeErr := os.UserHomeDir()
		if homeErr != nil || home == "" {
			worktreeRoot = filepath.Join(safeTempDir(), "agentplatform-worktrees")
		} else {
			worktreeRoot = filepath.Join(home, ".agentplatform", "worktrees")
		}
	}
	if err := os.MkdirAll(worktreeRoot, 0o755); err != nil {
		return "", "", fmt.Errorf("create worktree root: %w", err)
	}

	worktreePath = filepath.Join(worktreeRoot, dirName)

	// Reuse existing valid worktree if already created for this run/repo.
	if st, statErr := os.Stat(worktreePath); statErr == nil && st.IsDir() {
		if _, checkErr := gitRun(ctx, worktreePath, nil, "rev-parse", "--git-dir"); checkErr == nil {
			return worktreePath, branch, nil
		}
	}

	startPoint, _ := ParseSnapshotToken(baseRef)
	if startPoint == "" {
		startPoint = "HEAD"
	}

	// Create branch if not existing, otherwise attach existing branch.
	if _, refErr := gitRun(ctx, repoPath, nil, "show-ref", "--verify", "refs/heads/"+branch); refErr == nil {
		if _, wtErr := gitRun(ctx, repoPath, nil, "worktree", "add", worktreePath, branch); wtErr != nil {
			return "", "", fmt.Errorf("git worktree add existing branch %s: %w", branch, wtErr)
		}
	} else {
		if _, wtErr := gitRun(ctx, repoPath, nil, "worktree", "add", "-b", branch, worktreePath, startPoint); wtErr != nil {
			return "", "", fmt.Errorf("git worktree add -b %s from %s: %w", branch, startPoint, wtErr)
		}
	}
	return worktreePath, branch, nil
}

// GitWorktreeInfo describes one entry from `git worktree list --porcelain`.
type GitWorktreeInfo struct {
	Path       string `json:"path"`
	Branch     string `json:"branch,omitempty"`
	HeadCommit string `json:"headCommit,omitempty"`
	IsMain     bool   `json:"isMain"`
	Bare       bool   `json:"bare,omitempty"`
	Detached   bool   `json:"detached,omitempty"`
	Locked     bool   `json:"locked,omitempty"`
	Prunable   bool   `json:"prunable,omitempty"`
}

// GitCommonDir returns the canonical shared .git directory for a git working tree or repo,
// allowing callers to check whether two directories belong to the same git repository.
func GitCommonDir(ctx context.Context, dir string) (string, error) {
	out, err := gitRun(ctx, dir, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		// Older git versions may not support --path-format=absolute.
		raw, rawErr := gitRun(ctx, dir, nil, "rev-parse", "--git-common-dir")
		if rawErr != nil {
			return "", rawErr
		}
		p := strings.TrimSpace(raw)
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		if resolved, rErr := filepath.EvalSymlinks(p); rErr == nil {
			return filepath.Clean(resolved), nil
		}
		return filepath.Clean(p), nil
	}
	p := strings.TrimSpace(out)
	if resolved, rErr := filepath.EvalSymlinks(p); rErr == nil {
		return filepath.Clean(resolved), nil
	}
	return filepath.Clean(p), nil
}

// ListGitWorktrees returns all registered git worktrees for the repository containing dir.
// The first worktree reported by git is marked IsMain=true.
func ListGitWorktrees(ctx context.Context, dir string) ([]GitWorktreeInfo, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("empty repository path")
	}
	if _, err := gitRun(ctx, dir, nil, "rev-parse", "--git-dir"); err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	out, err := gitRun(ctx, dir, nil, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	return parseGitWorktreePorcelain(out), nil
}

func parseGitWorktreePorcelain(raw string) []GitWorktreeInfo {
	var result []GitWorktreeInfo
	var cur *GitWorktreeInfo
	flush := func() {
		if cur == nil || strings.TrimSpace(cur.Path) == "" {
			cur = nil
			return
		}
		if len(result) == 0 {
			cur.IsMain = true
		}
		result = append(result, *cur)
		cur = nil
	}
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			p := strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			cur = &GitWorktreeInfo{Path: p}
		case cur == nil:
			continue
		case strings.HasPrefix(line, "HEAD "):
			cur.HeadCommit = strings.TrimSpace(strings.TrimPrefix(line, "HEAD "))
		case strings.HasPrefix(line, "branch "):
			ref := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			cur.Branch = strings.TrimPrefix(ref, "refs/heads/")
		case line == "bare":
			cur.Bare = true
		case line == "detached":
			cur.Detached = true
		case line == "locked" || strings.HasPrefix(line, "locked "):
			cur.Locked = true
		case line == "prunable" || strings.HasPrefix(line, "prunable "):
			cur.Prunable = true
		}
	}
	flush()
	return result
}

func gitRun(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	return gitRunWithInput(ctx, dir, env, nil, args...)
}

func gitRunWithInput(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Stdin = stdin
	if env != nil {
		cmd.Env = env
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// DiffFileDetail holds per-file change metadata and a bounded unified diff patch for UI inspection.
type DiffFileDetail struct {
	Path      string `json:"path"`
	Status    string `json:"status"` // added | modified | deleted | renamed
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Patch     string `json:"patch"`
	Truncated bool   `json:"truncated,omitempty"`
}

// RepoDiffDetail reports the per-repository diff inside a multi-repo RunDiffResult.
type RepoDiffDetail struct {
	RepoKey       string           `json:"repoKey"`
	WorkspacePath string           `json:"workspacePath"`
	Branch        string           `json:"branch,omitempty"`
	BaseCommit    string           `json:"baseCommit,omitempty"`
	HeadCommit    string           `json:"headCommit,omitempty"`
	IsGitRepo     bool             `json:"isGitRepo"`
	Reason        string           `json:"reason,omitempty"`
	Files         []DiffFileDetail `json:"files"`
}

// RunDiffResult is the structured diff response for GET /api/runs/{id}/diff.
type RunDiffResult struct {
	IsGitRepo     bool             `json:"isGitRepo"`
	Reason        string           `json:"reason,omitempty"`
	WorkspacePath string           `json:"workspacePath"`
	Branch        string           `json:"branch,omitempty"`
	BaseCommit    string           `json:"baseCommit,omitempty"`
	HeadCommit    string           `json:"headCommit,omitempty"`
	Files         []DiffFileDetail `json:"files"`
	Repos         []RepoDiffDetail `json:"repos,omitempty"`
}

const (
	maxDiffFiles      = 120
	maxDiffPatchBytes = 96 * 1024
)

// isPlatformRuntimeArtifact filters AgentPlatform's own ephemeral DB/tmp files out of RunDiff previews
// without altering SnapshotWorkspace tree tokens.
func IsPlatformRuntimeArtifact(path string) bool {
	p := filepath.ToSlash(strings.TrimSpace(path))
	return strings.HasPrefix(p, ".tmp/agentplatform")
}

// ComputeRunDiff compares baseRef against the live workspace snapshot (including untracked non-ignored files),
// returning structured per-file stats and bounded unified patches from one consistent tree pair.
func ComputeRunDiff(ctx context.Context, workspacePath, baseRef string) RunDiffResult {
	res := RunDiffResult{
		WorkspacePath: workspacePath,
		Files:         []DiffFileDetail{},
	}
	if strings.TrimSpace(workspacePath) == "" {
		res.Reason = "当前任务尚未绑定本地代码目录"
		return res
	}
	snap, err := SnapshotWorkspace(ctx, workspacePath)
	if err != nil {
		res.Reason = fmt.Sprintf("读取工作区快照失败：%v", err)
		return res
	}
	if !snap.IsGitRepo {
		res.Reason = "当前目录不是 Git 仓库，无法计算增量代码变更"
		return res
	}
	res.IsGitRepo = true
	res.Branch = snap.Branch
	res.HeadCommit = snap.Token

	baseTree := snap.HeadTree
	res.BaseCommit = snap.HeadCommit
	if strings.TrimSpace(baseRef) != "" {
		if resolvedTree, tErr := ResolveTreeOID(ctx, workspacePath, baseRef); tErr == nil && resolvedTree != "" {
			baseTree = resolvedTree
			res.BaseCommit = baseRef
		}
	}
	if baseTree == "" || snap.TreeOID == "" || baseTree == snap.TreeOID {
		return res
	}

	statusMap := make(map[string]string)
	if nsOut, err := gitRun(ctx, workspacePath, nil, "diff", "--name-status", baseTree, snap.TreeOID); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(nsOut), "\n") {
			if line == "" {
				continue
			}
			parts := strings.Split(line, "\t")
			if len(parts) < 2 {
				continue
			}
			code := parts[0]
			path := parts[len(parts)-1]
			switch {
			case strings.HasPrefix(code, "A"):
				statusMap[path] = "added"
			case strings.HasPrefix(code, "D"):
				statusMap[path] = "deleted"
			case strings.HasPrefix(code, "R"):
				statusMap[path] = "renamed"
			default:
				statusMap[path] = "modified"
			}
		}
	}

	numOut, err := gitRun(ctx, workspacePath, nil, "diff", "--numstat", baseTree, snap.TreeOID)
	if err != nil {
		res.Reason = fmt.Sprintf("计算文件统计失败：%v", err)
		return res
	}

	for _, line := range strings.Split(strings.TrimSpace(numOut), "\n") {
		if line == "" || len(res.Files) >= maxDiffFiles {
			break
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 3 {
			continue
		}
		adds := 0
		dels := 0
		if parts[0] != "-" {
			_, _ = fmt.Sscanf(parts[0], "%d", &adds)
		}
		if parts[1] != "-" {
			_, _ = fmt.Sscanf(parts[1], "%d", &dels)
		}
		path := parts[2]
		if IsPlatformRuntimeArtifact(path) {
			continue
		}
		st := statusMap[path]
		if st == "" {
			st = "modified"
		}

		patch, _ := gitRun(ctx, workspacePath, nil, "diff", "-U3", baseTree, snap.TreeOID, "--", path)
		truncated := false
		if len(patch) > maxDiffPatchBytes {
			patch = patch[:maxDiffPatchBytes] + "\n... [单文件 Diff 超过预览上限已截断] ..."
			truncated = true
		}
		res.Files = append(res.Files, DiffFileDetail{
			Path:      path,
			Status:    st,
			Additions: adds,
			Deletions: dels,
			Patch:     patch,
			Truncated: truncated,
		})
	}
	return res
}

// ComputeMultiRepoRunDiff computes structured diffs across the primary workspace and all recorded
// RepoWorkspaces, putting the primary repository first and remaining repositories sorted deterministically.
func ComputeMultiRepoRunDiff(
	ctx context.Context,
	primaryRepoKey string,
	primaryWorkspace string,
	primaryBaseRef string,
	repoWorkspaces map[string]domain.RepoWorkspace,
) RunDiffResult {
	res := ComputeRunDiff(ctx, primaryWorkspace, primaryBaseRef)
	if len(repoWorkspaces) == 0 {
		return res
	}

	keys := make([]string, 0, len(repoWorkspaces))
	for k := range repoWorkspaces {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	ordered := make([]string, 0, len(repoWorkspaces)+1)
	seen := make(map[string]bool, len(repoWorkspaces)+1)

	pKey := strings.TrimSpace(primaryRepoKey)
	hasPrimaryInMap := false
	if pKey == "" {
		for _, k := range keys {
			if repoWorkspaces[k].WorkspacePath == primaryWorkspace && primaryWorkspace != "" {
				pKey = k
				hasPrimaryInMap = true
				break
			}
		}
	} else {
		_, hasPrimaryInMap = repoWorkspaces[pKey]
	}
	if pKey == "" && res.IsGitRepo {
		pKey = "primary"
	}
	if pKey != "" && (hasPrimaryInMap || res.IsGitRepo) {
		ordered = append(ordered, pKey)
		seen[pKey] = true
	}
	for _, k := range keys {
		if !seen[k] {
			ordered = append(ordered, k)
			seen[k] = true
		}
	}

	res.Repos = make([]RepoDiffDetail, 0, len(ordered))
	for _, k := range ordered {
		wsPath := primaryWorkspace
		baseRef := primaryBaseRef
		if rw, ok := repoWorkspaces[k]; ok {
			if rw.WorkspacePath != "" {
				wsPath = rw.WorkspacePath
			}
			if rw.BaseCommit != "" {
				baseRef = rw.BaseCommit
			}
		}
		var sub RunDiffResult
		if wsPath == primaryWorkspace && baseRef == primaryBaseRef {
			sub = res
		} else {
			sub = ComputeRunDiff(ctx, wsPath, baseRef)
		}
		files := make([]DiffFileDetail, len(sub.Files))
		copy(files, sub.Files)
		rd := RepoDiffDetail{
			RepoKey:       k,
			WorkspacePath: sub.WorkspacePath,
			Branch:        sub.Branch,
			BaseCommit:    sub.BaseCommit,
			HeadCommit:    sub.HeadCommit,
			IsGitRepo:     sub.IsGitRepo,
			Reason:        sub.Reason,
			Files:         files,
		}
		res.Repos = append(res.Repos, rd)
	}
	if !res.IsGitRepo && len(res.Repos) > 0 {
		for _, rd := range res.Repos {
			if rd.IsGitRepo {
				res.IsGitRepo = true
				res.Reason = ""
				res.WorkspacePath = rd.WorkspacePath
				res.Branch = rd.Branch
				res.BaseCommit = rd.BaseCommit
				res.HeadCommit = rd.HeadCommit
				if len(res.Repos) == 1 {
					res.Files = append([]DiffFileDetail(nil), rd.Files...)
				}
				break
			}
		}
	}
	return res
}
