package workflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/checker"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/runner"
)

type preferredMemberKey struct{}

// WithPreferredMemberID carries the authenticated member into host selection and execution.
func WithPreferredMemberID(ctx context.Context, memberID string) context.Context {
	return context.WithValue(ctx, preferredMemberKey{}, memberID)
}

// PreferredMemberID extracts the authenticated member carried by ctx, if any.
func PreferredMemberID(ctx context.Context) string {
	return preferredMemberID(ctx)
}

func preferredMemberID(ctx context.Context) string {
	id, _ := ctx.Value(preferredMemberKey{}).(string)
	return id
}

func (e *Engine) SetRunnerHub(hub *runner.Hub) { e.runnerHub = hub }

func (e *Engine) workspace(run domain.Run) runner.Workspace {
	if run.RunnerID != "" {
		// RemoteWorkspace returns ErrRunnerOffline for a missing hub, too.
		return runner.NewRemoteWorkspace(e.runnerHub, run.RunnerID)
	}
	return runner.LocalWorkspace{WorktreeRoot: e.WorktreeRoot, CheckFunc: checker.Run}
}

func (e *Engine) collectWorkspaceDiff(ctx context.Context, run domain.Run, dir, base string) (domain.CheckerReport, string, error) {
	if run.RunnerID == "" {
		return checker.CollectDiff(ctx, dir, base)
	}
	return e.workspace(run).Check(ctx, dir, checker.Spec{ID: "workspace-snapshot", Name: "工作区变更快照"}, base, 0)
}

func (e *Engine) boundRunnerProject(run domain.Run, proj domain.Project) (domain.Project, error) {
	if run.RunnerID == "" {
		return proj, nil
	}
	if e.runnerHub != nil {
		for _, online := range e.runnerHub.ListOnlineRunners() {
			if online.RunnerID == run.RunnerID {
				// Project paths belong to the center. An absent mapping on reconnect must
				// never turn one of them into an execution path on the member's machine.
				proj.RepoPath = ""
				proj.Repos = slices.Clone(proj.Repos)
				for i := range proj.Repos {
					proj.Repos[i].Path = ""
				}
				paths := make(map[string]string)
				for key, path := range online.Repos {
					if key == proj.ID || strings.HasPrefix(key, proj.ID+":") {
						paths[key] = path
					}
				}
				mapped := proj.WithRunnerPaths(paths)
				if mapped.PrimaryGitRepoPath() == "" {
					return proj, fmt.Errorf("runner %s 缺少项目 %s 的仓库映射", run.RunnerID, proj.ID)
				}
				for _, r := range mapped.Repos {
					if r.Path == "" {
						return proj, fmt.Errorf("runner %s 缺少仓库 %s 的映射", run.RunnerID, r.Name)
					}
				}
				return mapped, nil
			}
		}
	}
	return proj, fmt.Errorf("runner %s: %w", run.RunnerID, runner.ErrRunnerOffline)
}

func (e *Engine) ensureRunWorkspaceBound(ctx context.Context, run *domain.Run, proj *domain.Project) error {
	if run.RunnerID != "" {
		mapped, err := e.boundRunnerProject(*run, *proj)
		*proj = mapped
		return err
	}
	dir := run.WorkspacePath
	if e.runnerHub != nil {
		var keys []string
		for _, r := range proj.Repos {
			keys = append(keys, r.Name)
		}
		if id, paths, ok := e.runnerHub.ResolveRunnerForProject(preferredMemberID(ctx), proj.ID, keys); ok {
			if dir == proj.RepoPath || dir == defaultProjectWorkspacePath(*proj) {
				dir = ""
			}
			*proj = proj.WithRunnerPaths(paths)
			run.RunnerID = id
		} else if dir != "" && run.BaseCommit != "" {
			return nil
		}
	} else if dir != "" {
		return nil
	}
	if dir == "" {
		dir = strings.TrimSpace(proj.RepoPath)
	}
	if dir == "" {
		return ErrRepoRequired
	}
	if e.runnerHub != nil {
		path, branch, base, err := e.resolveWorkspaceSelection(ctx, *run, *proj, run.WorkspaceMode, dir)
		if err != nil {
			return err
		}
		dir = path
		if run.WorktreeBranch == "" {
			run.WorktreeBranch = branch
		}
		if run.BaseCommit == "" {
			run.BaseCommit, run.CurrentHeadCommit = base, base
		}
	}
	run.WorkspacePath, run.UpdatedAt = dir, time.Now().UTC()
	return e.store.UpdateRun(ctx, *run)
}

// resolveDisableWorktree unifies Run.WorkspaceMode with call-level overrides while preserving
// legacy compatibility for existing callers that omit WorkspaceMode.
func resolveDisableWorktree(run domain.Run, explicitMode domain.WorkspaceMode, disableFlag bool, useWorktreeFlag bool) bool {
	switch explicitMode {
	case domain.WorkspaceModeLocal, domain.WorkspaceModeExistingWorktree:
		return true
	case domain.WorkspaceModeNewWorktree:
		return false
	}
	if disableFlag {
		return true
	}
	if useWorktreeFlag {
		return false
	}
	switch run.WorkspaceMode {
	case domain.WorkspaceModeLocal, domain.WorkspaceModeExistingWorktree:
		return true
	case domain.WorkspaceModeNewWorktree:
		return false
	}
	return false
}

func defaultProjectWorkspacePath(proj domain.Project) string {
	if len(proj.Repos) > 1 && strings.TrimSpace(proj.RepoPath) != "" {
		return strings.TrimSpace(proj.RepoPath)
	}
	return proj.PrimaryGitRepoPath()
}

// resolveWorkspaceSelection validates a user's workspace mode/path selection against the project
// and computes the resolved directory, branch (when binding directly), and base commit.
func (e *Engine) resolveWorkspaceSelection(
	ctx context.Context, run domain.Run,
	proj domain.Project,
	mode domain.WorkspaceMode,
	requestedPath string,
) (resolvedPath string, branch string, baseCommit string, err error) {
	if !mode.IsValid() {
		return "", "", "", fmt.Errorf("invalid workspaceMode %q", mode)
	}
	requestedPath = strings.TrimSpace(requestedPath)

	if mode == domain.WorkspaceModeExistingWorktree {
		if requestedPath == "" {
			return "", "", "", fmt.Errorf("选择「已有 worktree」时必须指定目录路径")
		}
		if run.RunnerID == "" {
			if absPath, err := filepath.Abs(requestedPath); err == nil {
				requestedPath = absPath
			}
			if st, err := os.Stat(requestedPath); err != nil || !st.IsDir() {
				return "", "", "", fmt.Errorf("指定的已有 worktree 目录不存在：%s", requestedPath)
			}
		}
		snap, snapErr := e.workspace(run).Snapshot(ctx, requestedPath)
		if snapErr != nil || !snap.IsGitRepo {
			return "", "", "", fmt.Errorf("指定目录不是有效的 Git worktree：%s", requestedPath)
		}
		// Ensure the selected worktree belongs to one of this project's Git repositories when possible.
		if !belongsToProjectGitRepo(ctx, e.workspace(run), proj, requestedPath) {
			return "", "", "", fmt.Errorf("所选 worktree 不属于当前项目的 Git 仓库：%s", requestedPath)
		}
		return requestedPath, snap.Branch, snap.HeadCommit, nil
	}

	resolvedPath = requestedPath
	if resolvedPath == "" {
		resolvedPath = defaultProjectWorkspacePath(proj)
	}
	if resolvedPath != "" {
		snap, snapErr := e.workspace(run).Snapshot(ctx, resolvedPath)
		if snapErr != nil && run.RunnerID != "" {
			return "", "", "", snapErr
		}
		if snapErr == nil && snap.IsGitRepo {
			baseCommit = snap.HeadCommit
			if mode == domain.WorkspaceModeLocal {
				branch = snap.Branch
			}
		}
	}
	return resolvedPath, branch, baseCommit, nil
}

func belongsToProjectGitRepo(ctx context.Context, ws runner.Workspace, proj domain.Project, candidateDir string) bool {
	candCommon, err := ws.GitCommonDir(ctx, candidateDir)
	if err != nil || candCommon == "" {
		return false
	}
	var roots []string
	if primary := strings.TrimSpace(proj.PrimaryGitRepoPath()); primary != "" {
		roots = append(roots, primary)
	}
	if rp := strings.TrimSpace(proj.RepoPath); rp != "" {
		roots = append(roots, rp)
	}
	for _, r := range proj.Repos {
		if p := strings.TrimSpace(r.Path); p != "" {
			roots = append(roots, p)
		}
	}
	checkedAnyGit := false
	for _, root := range roots {
		rootCommon, rErr := ws.GitCommonDir(ctx, root)
		if rErr != nil || rootCommon == "" {
			continue
		}
		checkedAnyGit = true
		if rootCommon == candCommon {
			return true
		}
	}
	// If the project itself has no initialized git repo configured, allow any valid git worktree.
	return !checkedAnyGit
}

// applyRunWorkspaceOverride updates run workspace fields when the user explicitly switches
// directory mode (e.g., at plan confirmation right before entering implement).
func (e *Engine) applyRunWorkspaceOverrideLocked(
	ctx context.Context,
	run *domain.Run,
	proj domain.Project,
	mode domain.WorkspaceMode,
	requestedPath string,
) error {
	if mode == "" && strings.TrimSpace(requestedPath) == "" {
		return nil
	}
	if err := e.prepareRunWorkspaceOverride(ctx, run, proj, mode, requestedPath); err != nil {
		return err
	}
	run.UpdatedAt = time.Now().UTC()
	return e.store.UpdateRun(ctx, *run)
}

// prepareRunWorkspaceOverride validates the selection and only updates the in-memory run.
func (e *Engine) prepareRunWorkspaceOverride(ctx context.Context, run *domain.Run, proj domain.Project, mode domain.WorkspaceMode, requestedPath string) error {
	if mode == "" && strings.TrimSpace(requestedPath) == "" {
		return nil
	}
	if !mode.IsValid() {
		return fmt.Errorf("invalid workspaceMode %q", mode)
	}
	effectiveMode := mode
	if effectiveMode == "" {
		effectiveMode = run.WorkspaceMode
	}

	proj, err := e.boundRunnerProject(*run, proj)
	if err != nil {
		return err
	}
	targetPath := strings.TrimSpace(requestedPath)
	if effectiveMode == domain.WorkspaceModeLocal && targetPath == "" {
		targetPath = defaultProjectWorkspacePath(proj)
	} else if effectiveMode == domain.WorkspaceModeNewWorktree && targetPath == "" {
		// Always derive a new worktree from the project's local repo, not an old worktree.
		targetPath = defaultProjectWorkspacePath(proj)
	}

	resolvedPath, branch, baseCommit, err := e.resolveWorkspaceSelection(ctx, *run, proj, effectiveMode, targetPath)
	if err != nil {
		return err
	}

	if run.RunnerID == "" && (effectiveMode == domain.WorkspaceModeLocal || effectiveMode == domain.WorkspaceModeNewWorktree) {
		st, statErr := os.Stat(resolvedPath)
		if statErr != nil || !st.IsDir() {
			return fmt.Errorf("所选工作目录不存在：%s", resolvedPath)
		}
	}
	if effectiveMode == domain.WorkspaceModeNewWorktree {
		snap, snapErr := e.workspace(*run).Snapshot(ctx, resolvedPath)
		if snapErr != nil || (!snap.IsGitRepo && len(proj.Repos) < 2) {
			return fmt.Errorf("所选目录无法创建独立 Git Worktree：%s", resolvedPath)
		}
	}

	run.WorkspaceMode = effectiveMode
	if resolvedPath != "" {
		run.WorkspacePath = resolvedPath
	}
	switch effectiveMode {
	case domain.WorkspaceModeNewWorktree:
		// Clear WorktreeBranch so ensureImplementWorktreeLocked creates a fresh isolated worktree.
		run.WorktreeBranch = ""
		run.RepoWorkspaces = nil
	case domain.WorkspaceModeExistingWorktree:
		run.WorktreeBranch = branch
		run.RepoWorkspaces = nil
	case domain.WorkspaceModeLocal:
		run.WorktreeBranch = branch
		run.RepoWorkspaces = nil
	}
	if baseCommit != "" {
		run.BaseCommit = baseCommit
		run.CurrentHeadCommit = baseCommit
	}
	return nil
}

// SwitchQueuedRunToWorktree leaves the directory queue and restarts the frozen stage in isolation.
func (e *Engine) SwitchQueuedRunToWorktree(ctx context.Context, runID string) (domain.Run, error) {
	stageIn, err := e.cancelQueuedStageForSwitch(ctx, runID)
	if err != nil {
		return domain.Run{}, err
	}
	if err := e.acquireRunLock(runID, &ctx); err != nil {
		return domain.Run{}, err
	}
	async := false
	defer func() {
		if !async {
			e.releaseRunLock(runID)
		}
	}()
	run, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return domain.Run{}, err
	}
	if run.IsHumanTakeoverActive() {
		return domain.Run{}, ErrHumanTakeoverActive
	}
	if run.WorkspaceMode == domain.WorkspaceModeNewWorktree || run.Status == domain.RunStatusCancelled {
		return domain.Run{}, ErrInvalidAdvance
	}
	proj, err := e.store.GetProject(ctx, run.ProjectID)
	if err != nil {
		return domain.Run{}, err
	}
	if err := e.applyRunWorkspaceOverrideLocked(ctx, &run, proj, domain.WorkspaceModeNewWorktree, ""); err != nil {
		return domain.Run{}, err
	}
	if err := e.resetSwitchedWorkspaceEvidence(ctx, run, &stageIn); err != nil {
		return domain.Run{}, err
	}
	stageIn.DisableWorktree = false
	e.emitRunSystemEvent(ctx, runID, "", map[string]any{
		"event": "workspace_switched_to_worktree", "message": "已退出本地目录排队，切换为独立 Git Worktree 立即并行执行",
	})
	e.notifyEntityChanged("run", runID, proj.ID, "updated")
	bgCtx, cancel := newRunContext(ctx, defaultRunSafetyTimeout)
	e.registerRunCancel(runID, cancel)
	async = true
	go func() {
		defer e.releaseRunLock(runID)
		defer cancel(nil)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic switching queued run", "runId", runID, "panic", r)
			}
		}()
		if _, err := e.runStageLocked(bgCtx, stageIn); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("switched stage finished with error", "runId", runID, "err", err)
		}
	}()
	return run, nil
}
