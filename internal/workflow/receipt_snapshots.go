package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

type receiptVerifiedSnapshots struct {
	HeadCommit    string
	RepoSnapshots map[string]string
}

// Resolve legacy clean receipts on a copy. Keep the original evidence for storage and display.
func receiptForComparison(ctx context.Context, run domain.Run, r domain.DeliveryReceipt) domain.DeliveryReceipt {
	r.HeadCommit = runtime.WithSnapshotTree(ctx, run.WorkspacePath, r.HeadCommit)
	r.RepoSnapshots = maps.Clone(r.RepoSnapshots)
	for key, token := range r.RepoSnapshots {
		dir := run.WorkspacePath
		if rw, ok := run.RepoWorkspaces[key]; ok {
			dir = rw.WorkspacePath
		}
		r.RepoSnapshots[key] = runtime.WithSnapshotTree(ctx, dir, token)
	}
	return r
}

// verifyReceiptSnapshots preserves the snapshots taken when validation completed.
func (e *Engine) verifyReceiptSnapshots(ctx context.Context, proj domain.Project, task domain.Task, run domain.Run, act domain.NodeActivation, planNodes []domain.StagePlanNode, attempts []domain.NodeAttempt, workDir func(domain.NodeAttempt) string) (*receiptVerifiedSnapshots, error) {
	// Check carried evidence independently even when a rerun shares its workspace.
	type verificationGroup struct{ dir, sourceNode string }
	verifiedGroups := make(map[verificationGroup]domain.NodeAttempt)
	commitChecks := make(map[verificationGroup][]domain.CommitCheck)
	for _, a := range attempts {
		if a.Status != domain.NodeStatusSucceeded {
			continue
		}
		wd := workDir(a)
		group := verificationGroup{dir: wd}
		if a.ActivationID != act.ID {
			group.sourceNode = a.PlanNodeID
		}
		if a.StepKind == domain.StepKindCheck && a.ArtifactsJSON != "" {
			var art struct {
				CheckerReport struct {
					CommitChecks []domain.CommitCheck `json:"commitChecks"`
				} `json:"checkerReport"`
			}
			if err := json.Unmarshal([]byte(a.ArtifactsJSON), &art); err != nil {
				return nil, fmt.Errorf("读取检查证据: %w", err)
			}
			commitChecks[group] = append(commitChecks[group], art.CheckerReport.CommitChecks...)
		}
		prev, exists := verifiedGroups[group]
		validation := a.StepKind == domain.StepKindCheck || a.StepKind == domain.StepKindReview
		prevValidation := prev.StepKind == domain.StepKindCheck || prev.StepKind == domain.StepKindReview
		completed, prevCompleted := a.StartedAt, prev.StartedAt
		if a.FinishedAt != nil {
			completed = *a.FinishedAt
		}
		if prev.FinishedAt != nil {
			prevCompleted = *prev.FinishedAt
		}
		if !exists || (validation && !prevValidation) || (validation == prevValidation && !completed.Before(prevCompleted)) {
			verifiedGroups[group] = a
		}
	}
	snaps := make(map[string]string)
	headCommit := ""
	var driftReasons []string
	for group, verified := range verifiedGroups {
		wd := group.dir
		var live runtime.WorkspaceSnapshot
		var snapErr error
		if strings.TrimSpace(wd) != "" {
			live, snapErr = runtime.SnapshotWorkspace(ctx, wd)
		}
		waiverChanged := false
		for _, a := range attempts {
			if workDir(a) == wd && a.GateVerdict == "waived" && a.AgreementVersion != task.AgreementVersion {
				waiverChanged = true
			}
		}
		commitDrift := ""
		for _, check := range commitChecks[group] {
			if !check.Matches(live.Token) {
				commitDrift = check.DriftReason()
				break
			}
		}
		hasGitBinding := wd == run.WorkspacePath && (run.CurrentHeadCommit != "" || run.BaseCommit != "")
		for _, rw := range run.RepoWorkspaces {
			if rw.WorkspacePath == wd && (rw.HeadCommit != "" || rw.BaseCommit != "") {
				hasGitBinding = true
			}
		}
		if strings.TrimSpace(wd) != "" && snapErr == nil && !live.IsGitRepo && verified.HeadCommit == "" && !hasGitBinding && !waiverChanged && commitDrift == "" {
			continue
		}
		if strings.TrimSpace(wd) == "" || snapErr != nil || !live.IsGitRepo || live.Token == "" || verified.HeadCommit == "" || !runtime.SameWorkspaceContent(ctx, wd, live.Token, verified.HeadCommit) || waiverChanged || commitDrift != "" {
			repoKey := primaryRepoKeyForRun(proj, run)
			for key, rw := range run.RepoWorkspaces {
				if rw.WorkspacePath == wd {
					repoKey = key
					break
				}
			}
			reason := fmt.Sprintf("仓库 %s 发布交付回执前代码快照变更、读取失败或放行口径失效，请对该仓库工作包重新验证", repoKey)
			if commitDrift != "" {
				reason = fmt.Sprintf("仓库 %s：%s", repoKey, commitDrift)
			}
			driftReasons = append(driftReasons, reason)
			now := time.Now().UTC()
			for _, pn := range planNodes {
				if workDir(domain.NodeAttempt{PlanNodeID: pn.ID}) != wd || (group.sourceNode != "" && group.sourceNode != pn.ID) {
					continue
				}
				pn.SourcePlanNodeID = ""
				pn.Status, pn.ErrorMessage, pn.UpdatedAt = domain.PlanNodeStatusFailed, reason, now
				if err := e.store.UpdateStagePlanNode(ctx, pn); err != nil {
					return nil, err
				}
			}
			for _, a := range attempts {
				if a.ActivationID != act.ID || group.sourceNode != "" || workDir(a) != wd {
					continue
				}
				a.Stale, a.StaleReason = true, reason
				if err := e.store.UpdateNodeAttempt(ctx, a); err != nil {
					return nil, err
				}
			}
			act.Status, act.UpdatedAt = domain.NodeStatusBlocked, now
			run.Status, run.UpdatedAt = domain.RunStatusFailed, now
			if err := e.store.UpdateNodeActivation(ctx, act); err != nil {
				return nil, err
			}
			if err := e.store.UpdateRun(ctx, run); err != nil {
				return nil, err
			}
			e.emitRunSystemEvent(ctx, run.ID, verified.ID, map[string]any{"event": "workspace_drifted", "stageKey": domain.StageImplement, "message": reason})
			continue
		}
		if wd == run.WorkspacePath {
			headCommit = verified.HeadCommit
			snaps[primaryRepoKeyForRun(proj, run)] = verified.HeadCommit
		}
		for key, rw := range run.RepoWorkspaces {
			if rw.WorkspacePath == wd {
				snaps[key] = verified.HeadCommit
			}
		}
	}
	if len(driftReasons) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(driftReasons, "；"))
	}
	if len(run.RepoWorkspaces) == 0 {
		snaps = nil
	}
	return &receiptVerifiedSnapshots{HeadCommit: headCommit, RepoSnapshots: snaps}, nil
}

// A read-only review can discover drift before receipt publication. Invalidate
// prior checks and waivers for this repo so a final-gate retry cannot reuse them.
func (e *Engine) invalidateChangedReviewWorkspace(ctx context.Context, inv StageInvocation, reason string) error {
	repoKey := effectivePlanNodeRepoKey(inv.Project, inv.Activation, *inv.PlanNodeSpec)
	return e.store.WithTransaction(ctx, func(tx repo.Store) error {
		nodes, err := tx.ListStagePlanNodes(ctx, inv.Activation.ID)
		if err != nil {
			return err
		}
		for _, pn := range nodes {
			if effectivePlanNodeRepoKey(inv.Project, inv.Activation, pn.Spec) != repoKey {
				continue
			}
			if pn.Status != domain.PlanNodeStatusSucceeded && pn.ID != inv.PlanNodeID {
				continue
			}
			if err := tx.MarkAttemptsStaleByPlanNode(ctx, inv.Activation.ID, pn.ID, reason); err != nil {
				return err
			}
			if pn.ID != inv.PlanNodeID && pn.Spec.EffectiveKind() == domain.PlanNodeKindSubSOP {
				pn.Status, pn.SourcePlanNodeID, pn.ErrorMessage, pn.UpdatedAt = domain.PlanNodeStatusFailed, "", reason, time.Now().UTC()
				if err := tx.UpdateStagePlanNode(ctx, pn); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
