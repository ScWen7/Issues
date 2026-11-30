package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

func (e *Engine) directoryLocker() *WorkspaceLocker {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.workspaceLocker == nil {
		e.workspaceLocker = &WorkspaceLocker{}
	}
	return e.workspaceLocker
}

func (e *Engine) WorkspaceWaitState(runID string) *WorkspaceWaitState {
	return e.directoryLocker().WaitState(runID)
}

func (e *Engine) trackStageInput(ctx context.Context, in RunStageInput) (context.Context, func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.activeStageInputs == nil {
		e.activeStageInputs = make(map[string]RunStageInput)
	}
	e.activeStageInputs[in.RunID] = in
	var cancel context.CancelCauseFunc
	if e.activeCancels[in.RunID] == nil && in.StageKey == domain.StageImplement && in.DisableWorktree {
		// Synchronous callers can queue too, so Stop and switch must be able to cancel them.
		ctx, cancel = context.WithCancelCause(ctx)
		if e.activeCancels == nil {
			e.activeCancels = make(map[string]context.CancelCauseFunc)
		}
		e.activeCancels[in.RunID] = cancel
		if e.shuttingDown {
			cancel(errServerShutdown)
		}
	}
	return ctx, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		delete(e.activeStageInputs, in.RunID)
		if cancel != nil {
			cancel(nil)
			delete(e.activeCancels, in.RunID)
		}
	}
}

func (e *Engine) prepareSharedWorkspaceLocked(ctx context.Context, proj domain.Project, run *domain.Run, refresh bool) error {
	if err := e.ensureImplementWorktreeLocked(ctx, run, proj, true); err != nil {
		return err
	}
	repoKey := ""
	for key, rw := range run.RepoWorkspaces {
		if rw.WorkspacePath == run.WorkspacePath {
			repoKey = key
			break
		}
	}
	base, branch, err := e.reanchorSharedWorkspaceLocked(ctx, *run, run.WorkspacePath, repoKey, "", run.BaseCommit, refresh)
	if err != nil {
		return err
	}
	return e.saveWorkspaceAnchor(ctx, run, run.WorkspacePath, repoKey, base, branch)
}

func (e *Engine) acquireSharedWorkspace(ctx context.Context, run domain.Run, task domain.Task, dir, repoKey, nodeKey string) (func(), bool, error) {
	holder := WorkspaceLockHolder{RunID: run.ID, TaskID: task.ID, TaskTitle: task.Title}
	release, waited, err := e.directoryLocker().Acquire(ctx, dir, holder, func(ws WorkspaceWaitState) {
		e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
			"event": "workspace_queued", "workspacePath": dir, "repoKey": repoKey, "nodeKey": nodeKey,
			"position": ws.Position, "holderRunId": ws.HolderRunID, "holderTaskId": ws.HolderTaskID, "holderTaskTitle": ws.HolderTaskTitle,
			"message": fmt.Sprintf("目标目录正被任务「%s」占用，当前排队第 %d 位等待中…", ws.HolderTaskTitle, ws.Position),
		})
		e.notifyEntityChanged("run", run.ID, run.ProjectID, "updated")
	})
	if waited && err == nil {
		e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
			"event": "workspace_acquired", "workspacePath": dir, "repoKey": repoKey, "nodeKey": nodeKey,
			"message": "目录锁已释放，开始在本地目录执行实现",
		})
		e.notifyEntityChanged("run", run.ID, run.ProjectID, "updated")
	}
	return release, waited, err
}

// Workers return the snapshot to their coordinator; only the coordinator writes Run.
func (e *Engine) reanchorSharedWorkspaceLocked(ctx context.Context, run domain.Run, dir, repoKey, nodeKey, base string, refresh bool) (string, string, error) {
	snap, err := runtime.SnapshotWorkspace(ctx, dir)
	if err != nil {
		return "", "", err
	}
	if snap.IsGitRepo {
		if refresh || base == "" {
			base = snap.Token
			if base == "" {
				base = snap.HeadCommit
			}
		}
		if snap.Dirty {
			e.emitRunSystemEvent(ctx, run.ID, "", map[string]any{
				"event": "workspace_dirty_notice", "workspacePath": dir, "repoKey": repoKey, "nodeKey": nodeKey,
				"message": fmt.Sprintf("目录存在未提交的变更，当前快照为 %s，本次执行以 %s 为变更基线", runtime.FormatSnapshotShort(snap.Token), runtime.FormatSnapshotShort(base)),
			})
		}
	}
	e.warnIfPeerHumanTakeoverLocked(ctx, run.ProjectID, run.ID, dir)
	return base, snap.Branch, ctx.Err()
}

func (e *Engine) saveWorkspaceAnchor(ctx context.Context, run *domain.Run, dir, repoKey, base, branch string) error {
	if canonicalWorkspacePath(dir) == canonicalWorkspacePath(run.WorkspacePath) {
		run.BaseCommit = base
		if run.WorktreeBranch == "" {
			run.WorktreeBranch = branch
		}
	}
	if rw, ok := run.RepoWorkspaces[repoKey]; ok {
		rw.BaseCommit = base
		if rw.Branch == "" {
			rw.Branch = branch
		}
		run.RepoWorkspaces[repoKey] = rw
	}
	run.UpdatedAt = time.Now().UTC()
	return e.store.UpdateRun(ctx, *run)
}

func (e *Engine) warnIfPeerHumanTakeoverLocked(ctx context.Context, projectID, runID, dir string) {
	target := canonicalWorkspacePath(dir)
	if target == "" {
		return
	}
	tasks, _ := e.store.ListTasks(ctx, projectID)
	for _, task := range tasks {
		runs, _ := e.store.ListRunsByTask(ctx, task.ID)
		for _, other := range runs {
			if other.ID == runID || !other.IsHumanTakeoverActive() {
				continue
			}
			matches := canonicalWorkspacePath(other.WorkspacePath) == target
			for _, rw := range other.RepoWorkspaces {
				if matches || canonicalWorkspacePath(rw.WorkspacePath) == target {
					matches = true
					break
				}
			}
			if matches {
				e.emitRunSystemEvent(ctx, runID, "", map[string]any{
					"event": "workspace_takeover_warning", "workspacePath": dir, "peerTaskId": other.TaskID,
					"message": fmt.Sprintf("注意：任务「%s」当前正处于同一目录的人工接手状态，本任务将继续执行，请留意本地文件变更避免冲突", task.Title),
				})
				return
			}
		}
	}
}

func (e *Engine) cancelQueuedStageForSwitch(ctx context.Context, runID string) (RunStageInput, error) {
	locker := e.directoryLocker()
	wait := locker.WaitState(runID)
	if wait == nil {
		if _, err := e.store.GetRun(ctx, runID); err != nil {
			return RunStageInput{}, err
		}
		return RunStageInput{}, fmt.Errorf("%w: 当前任务并未处于目录排队状态", ErrInvalidAdvance)
	}
	if _, err := runtime.GitCommonDir(ctx, wait.WorkspacePath); err != nil {
		return RunStageInput{}, fmt.Errorf("%w: 目标目录不能创建 Git Worktree", ErrInvalidAdvance)
	}
	e.mu.Lock()
	stageIn, ok := e.activeStageInputs[runID]
	if !ok {
		stageIn = RunStageInput{RunID: runID, StageKey: domain.StageImplement, Action: StageActionStart, TriggeredBy: "user"}
	}
	cancel, done := e.activeCancels[runID], e.activeRunDone[runID]
	cancelled := cancel != nil && done != nil && locker.cancelWait(runID, cancel)
	e.mu.Unlock()
	if !cancelled {
		return RunStageInput{}, fmt.Errorf("%w: 任务已退出目录排队", ErrInvalidAdvance)
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
		return stageIn, nil
	case <-timer.C:
		return RunStageInput{}, fmt.Errorf("%w: 等待任务退出目录排队超时", ErrRunBusy)
	case <-ctx.Done():
		return RunStageInput{}, ctx.Err()
	}
}

// A DAG can have finished local work on one repo while waiting on another. A fresh
// worktree does not contain those files, so never reuse that activation's evidence.
func (e *Engine) resetSwitchedWorkspaceEvidence(ctx context.Context, run domain.Run, in *RunStageInput) error {
	attempts, err := e.store.ListNodeAttempts(ctx, run.ID)
	if err != nil || !hasAttemptsForActivation(attempts, in.ActivationID) {
		return err
	}
	act, err := e.store.GetNodeActivation(ctx, in.ActivationID)
	if err != nil {
		return err
	}
	const reason = "已切换独立工作树，重新执行原目录中的实现与验证"
	if err := e.store.MarkAttemptsStaleByActivation(ctx, act.ID, nil, reason); err != nil {
		return err
	}
	e.markRunReceiptsStale(ctx, run.ID, run.TaskID, reason)
	act.Status, act.UpdatedAt = domain.NodeStatusBlocked, time.Now().UTC()
	if err := e.store.UpdateNodeActivation(ctx, act); err != nil {
		return err
	}
	act.ID, act.Round, act.Status = uuid.NewString(), act.Round+1, domain.NodeStatusPending
	act.WorkspacePath, act.CreatedAt = run.WorkspacePath, act.UpdatedAt
	in.ActivationID, in.Action, in.TargetStepKey = act.ID, StageActionStart, ""
	in.PlanNodeTargetSteps, in.ResumeSessionID = nil, ""
	return e.store.CreateNodeActivation(ctx, act)
}
