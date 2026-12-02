package runner

import (
	"context"
	"errors"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

// Workspace operates on paths on its owning host.
type Workspace interface {
	Snapshot(ctx context.Context, dir string) (runtime.WorkspaceSnapshot, error)
	GitCommonDir(ctx context.Context, dir string) (string, error)
	EnsureWorktree(ctx context.Context, repoPath, runID, repoKey, baseRef string) (string, string, error)
	TreeDiff(ctx context.Context, dir, fromRef, toRef string) (string, []string, error)
	Check(ctx context.Context, dir string, spec CheckSpec, baseRef string, fixRound int) (domain.CheckerReport, string, error)
	RunDiff(ctx context.Context, primaryKey, dir, baseRef string, repos map[string]domain.RepoWorkspace) runtime.RunDiffResult
	Open(ctx context.Context, tool, dir string) error
}

type LocalWorkspace struct {
	WorktreeRoot string
	CheckFunc    func(context.Context, string, CheckSpec, string, int) (domain.CheckerReport, string, error)
	OpenFunc     func(context.Context, string, string) error
}

func (LocalWorkspace) Snapshot(ctx context.Context, dir string) (runtime.WorkspaceSnapshot, error) {
	return runtime.SnapshotWorkspace(ctx, dir)
}
func (LocalWorkspace) GitCommonDir(ctx context.Context, dir string) (string, error) {
	return runtime.GitCommonDir(ctx, dir)
}
func (w LocalWorkspace) EnsureWorktree(ctx context.Context, repoPath, runID, repoKey, baseRef string) (string, string, error) {
	if repoKey == "" {
		return runtime.EnsureWorktree(ctx, repoPath, runID, w.WorktreeRoot, baseRef)
	}
	return runtime.EnsureRunRepoWorktree(ctx, repoPath, runID, repoKey, w.WorktreeRoot, baseRef)
}
func (LocalWorkspace) TreeDiff(ctx context.Context, dir, fromRef, toRef string) (string, []string, error) {
	from, err := runtime.ResolveExactTreeOID(ctx, dir, fromRef)
	if err != nil {
		return "", nil, err
	}
	to, err := runtime.ResolveExactTreeOID(ctx, dir, toRef)
	if err != nil {
		return "", nil, err
	}
	return runtime.DiffTrees(ctx, dir, from, to)
}
func (w LocalWorkspace) Check(ctx context.Context, dir string, spec CheckSpec, baseRef string, fixRound int) (domain.CheckerReport, string, error) {
	if w.CheckFunc == nil {
		return domain.CheckerReport{}, "", errors.New("workspace checker is not configured")
	}
	return w.CheckFunc(ctx, dir, spec, baseRef, fixRound)
}
func (LocalWorkspace) RunDiff(ctx context.Context, primaryKey, dir, baseRef string, repos map[string]domain.RepoWorkspace) runtime.RunDiffResult {
	return runtime.ComputeMultiRepoRunDiff(ctx, primaryKey, dir, baseRef, repos)
}
func (w LocalWorkspace) Open(ctx context.Context, tool, dir string) error {
	if w.OpenFunc == nil {
		return errors.New("workspace opener is not configured")
	}
	return w.OpenFunc(ctx, tool, dir)
}

type workspaceRequest struct {
	Dir        string                          `json:"dir,omitempty"`
	RepoPath   string                          `json:"repoPath,omitempty"`
	RunID      string                          `json:"runId,omitempty"`
	RepoKey    string                          `json:"repoKey,omitempty"`
	BaseRef    string                          `json:"baseRef,omitempty"`
	FromRef    string                          `json:"fromRef,omitempty"`
	ToRef      string                          `json:"toRef,omitempty"`
	Spec       *CheckSpec                      `json:"spec,omitempty"`
	FixRound   int                             `json:"fixRound,omitempty"`
	PrimaryKey string                          `json:"primaryKey,omitempty"`
	Repos      map[string]domain.RepoWorkspace `json:"repos,omitempty"`
	Tool       string                          `json:"tool,omitempty"`
}
type worktreeResult struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
}
type treeDiffResult struct {
	Diff  string   `json:"diff"`
	Files []string `json:"files"`
}
type checkResult struct {
	Report domain.CheckerReport `json:"report"`
	Diff   string               `json:"diff"`
}

type RemoteWorkspace struct {
	Hub      *Hub
	RunnerID string
}

func NewRemoteWorkspace(hub *Hub, runnerID string) *RemoteWorkspace {
	return &RemoteWorkspace{Hub: hub, RunnerID: runnerID}
}

func (w RemoteWorkspace) call(ctx context.Context, kind CallKind, req workspaceRequest, reply any) error {
	if w.Hub == nil {
		return ErrRunnerOffline
	}
	return w.Hub.Invoke(ctx, w.RunnerID, kind, req, reply, nil)
}
func (w RemoteWorkspace) Snapshot(ctx context.Context, dir string) (runtime.WorkspaceSnapshot, error) {
	var out runtime.WorkspaceSnapshot
	err := w.call(ctx, CallWSSnapshot, workspaceRequest{Dir: dir}, &out)
	return out, err
}
func (w RemoteWorkspace) GitCommonDir(ctx context.Context, dir string) (string, error) {
	var out string
	err := w.call(ctx, CallWSCommonDir, workspaceRequest{Dir: dir}, &out)
	return out, err
}
func (w RemoteWorkspace) EnsureWorktree(ctx context.Context, repoPath, runID, repoKey, baseRef string) (string, string, error) {
	var out worktreeResult
	err := w.call(ctx, CallWSEnsureWorktree, workspaceRequest{RepoPath: repoPath, RunID: runID, RepoKey: repoKey, BaseRef: baseRef}, &out)
	return out.Path, out.Branch, err
}
func (w RemoteWorkspace) TreeDiff(ctx context.Context, dir, fromRef, toRef string) (string, []string, error) {
	var out treeDiffResult
	err := w.call(ctx, CallWSTreeDiff, workspaceRequest{Dir: dir, FromRef: fromRef, ToRef: toRef}, &out)
	return out.Diff, out.Files, err
}
func (w RemoteWorkspace) Check(ctx context.Context, dir string, spec CheckSpec, baseRef string, fixRound int) (domain.CheckerReport, string, error) {
	var out checkResult
	err := w.call(ctx, CallWSCheck, workspaceRequest{Dir: dir, Spec: &spec, BaseRef: baseRef, FixRound: fixRound}, &out)
	return out.Report, out.Diff, err
}
func (w RemoteWorkspace) RunDiff(ctx context.Context, primaryKey, dir, baseRef string, repos map[string]domain.RepoWorkspace) runtime.RunDiffResult {
	var out runtime.RunDiffResult
	if err := w.call(ctx, CallWSRunDiff, workspaceRequest{PrimaryKey: primaryKey, Dir: dir, BaseRef: baseRef, Repos: repos}, &out); err != nil {
		return runtime.RunDiffResult{WorkspacePath: dir, Reason: err.Error()}
	}
	return out
}
func (w RemoteWorkspace) Open(ctx context.Context, tool, dir string) error {
	return w.call(ctx, CallWSOpen, workspaceRequest{Dir: dir, Tool: tool}, nil)
}
