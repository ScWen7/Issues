package multicaplugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/bootstrap"
	"github.com/ScWen7/AgentPlatform/internal/checker"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

// Config configures the AgentPlatform Multica Plugin Governance Service.
type Config struct {
	BaseRepoPath     string // Base git repo (e.g. /Users/scwen/ReportExcel/reportHub-api)
	WorktreeRoot     string // Directory under which per-issue isolated worktrees are created
	DefaultProjectID string // AgentPlatform knowledge project id, default "reporthub"
}

// Service implements the Multica-native governance core keyed by multica_issue_id:
// 1. Per-issue isolated git worktrees (zero cross-issue diff / stale contamination)
// 2. First-class SOP registry + honest per-item checklist evidence
// 3. Zero-input 1-click PRD / TechPlan freeze with automatic workflow advancement & stale cascade
// 4. Explicit deterministic auto_check stage (pass -> review_accept; fail -> stay for human bounce)
// 5. Explicit human acceptance & Knowledge Flywheel curation right inside Multica
type Service struct {
	ledger         *LedgerStore
	knowledge      *knowledge.Service
	knowledgeStore repo.Store
	multica        *MulticaClient
	cfg            Config

	issues sync.Map // issueID -> *issueWork
}

type issueWork struct {
	mu    sync.Mutex
	runID string // Set after scheduling commits, retained until callbacks finish.
}

func NewService(ledger *LedgerStore, knowledgeSvc *knowledge.Service, knowledgeStore repo.Store, multica *MulticaClient, cfg Config) *Service {
	if cfg.DefaultProjectID == "" {
		cfg.DefaultProjectID = bootstrap.DefaultReportHubProjectID
	}
	if cfg.BaseRepoPath == "" {
		if _, err := os.Stat("/Users/scwen/ReportExcel/reportHub-api"); err == nil {
			cfg.BaseRepoPath = "/Users/scwen/ReportExcel/reportHub-api"
		} else if _, err := os.Stat(bootstrap.DefaultReportHubRepoPath); err == nil {
			cfg.BaseRepoPath = bootstrap.DefaultReportHubRepoPath
		}
	}
	return &Service{
		ledger:         ledger,
		knowledge:      knowledgeSvc,
		knowledgeStore: knowledgeStore,
		multica:        multica,
		cfg:            cfg,
	}
}

func (s *Service) Knowledge() *knowledge.Service { return s.knowledge }
func (s *Service) KnowledgeStore() repo.Store    { return s.knowledgeStore }
func (s *Service) Multica() *MulticaClient       { return s.multica }
func (s *Service) Config() Config                { return s.cfg }

func (s *Service) workForIssue(issueID string) *issueWork {
	v, _ := s.issues.LoadOrStore(issueID, &issueWork{})
	return v.(*issueWork)
}

var nonSlugRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
var errIssueIDRequired = errors.New("issue_id is required")

// ensureIssueWorktree guarantees an isolated git worktree dedicated solely to this issue UUID,
// persisting repoPath + baseRef so restarts reuse the exact directory with uncommitted edits intact.
func (s *Service) ensureIssueWorktree(ctx context.Context, item *GovernedIssue) {
	if s.cfg.WorktreeRoot == "" || s.cfg.BaseRepoPath == "" {
		if item.RepoPath == "" {
			item.RepoPath = s.cfg.BaseRepoPath
		}
		return
	}
	// If already assigned a dedicated directory under WorktreeRoot and valid git worktree, reuse it!
	if item.RepoPath != "" && strings.HasPrefix(item.RepoPath, s.cfg.WorktreeRoot) {
		if isValidGitDir(ctx, item.RepoPath) {
			return
		}
	}
	// Preserve explicit custom repo paths (e.g. unit tests or manually overridden repos)
	if item.RepoPath != "" && item.RepoPath != s.cfg.BaseRepoPath && !strings.HasPrefix(item.RepoPath, s.cfg.WorktreeRoot) {
		return
	}

	if !isValidGitDir(ctx, s.cfg.BaseRepoPath) {
		item.RepoPath = s.cfg.BaseRepoPath
		return
	}

	shortUUID := strings.ReplaceAll(item.IssueID, "-", "")
	if len(shortUUID) > 8 {
		shortUUID = shortUUID[:8]
	}
	prefix := strings.Trim(nonSlugRe.ReplaceAllString(item.Identifier, "-"), "-")
	dirName := shortUUID
	if prefix != "" {
		dirName = prefix + "-" + shortUUID
	}
	wtDir := filepath.Join(s.cfg.WorktreeRoot, dirName)

	if err := os.MkdirAll(s.cfg.WorktreeRoot, 0o755); err != nil {
		slog.Warn("create worktree root failed", "dir", s.cfg.WorktreeRoot, "err", err)
		return
	}

	// Reuse existing worktree directory for this UUID after restart.
	if isValidGitDir(ctx, wtDir) {
		item.RepoPath = wtDir
		if item.BaseRef == "" {
			if head, err := gitRevParseHead(ctx, wtDir); err == nil {
				item.BaseRef = head
			}
		}
		return
	}

	headSHA, err := gitRevParseHead(ctx, s.cfg.BaseRepoPath)
	if err != nil {
		slog.Warn("read base repo HEAD failed", "repo", s.cfg.BaseRepoPath, "err", err)
		return
	}
	cmd := exec.CommandContext(ctx, "git", "-C", s.cfg.BaseRepoPath, "worktree", "add", "--detach", wtDir, headSHA)
	if out, err := cmd.CombinedOutput(); err != nil {
		slog.Warn("git worktree add failed", "dir", wtDir, "out", string(out), "err", err)
		item.RepoPath = s.cfg.BaseRepoPath
		return
	}
	item.RepoPath = wtDir
	item.BaseRef = headSHA
	slog.Info("created isolated issue worktree", "issue_id", item.IssueID, "identifier", item.Identifier, "dir", wtDir, "base_ref", headSHA[:min(8, len(headSHA))])
}

func isValidGitDir(ctx context.Context, dir string) bool {
	if _, err := os.Stat(dir); err != nil {
		return false
	}
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--is-inside-work-tree")
	out, err := cmd.Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

func gitRevParseHead(ctx context.Context, dir string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// EnsureIssue loads or creates the governance record for a Multica issue, hydrates its
// latest metadata from Multica, and ensures its isolated per-issue git worktree exists.
func (s *Service) EnsureIssue(ctx context.Context, issueID, workspaceID, cbURL, cbToken string) (GovernedIssue, error) {
	issueID = strings.TrimSpace(issueID)
	if issueID == "" {
		return GovernedIssue{}, errIssueIDRequired
	}
	work := s.workForIssue(issueID)
	work.mu.Lock()
	defer work.mu.Unlock()
	return s.ensureIssueLocked(ctx, issueID, workspaceID, cbURL, cbToken)
}

func (s *Service) ensureIssueLocked(ctx context.Context, issueID, workspaceID, cbURL, cbToken string) (GovernedIssue, error) {
	item, err := s.ledger.GetIssue(ctx, issueID)
	if errors.Is(err, ErrNotFound) {
		item = GovernedIssue{
			IssueID:     issueID,
			WorkspaceID: workspaceID,
			StageSOPs:   DefaultStageSOPSelection(),
		}
	} else if err != nil {
		return GovernedIssue{}, err
	}
	if item.WorkspaceID == "" && workspaceID != "" {
		item.WorkspaceID = workspaceID
	}
	if s.multica != nil {
		if dto, fetchErr := s.multica.FetchIssue(ctx, cbURL, cbToken, issueID); fetchErr == nil {
			if dto.Identifier != "" {
				item.Identifier = dto.Identifier
			}
			if dto.Title != "" {
				item.Title = dto.Title
			}
			if dto.Status != "" {
				item.MulticaStatus = dto.Status
			}
			if dto.Revision > 0 {
				item.Revision = dto.Revision
			}
			if dto.ProjectID != nil && *dto.ProjectID != "" {
				item.ProjectID = *dto.ProjectID
			}
		}
	}
	s.ensureIssueWorktree(ctx, &item)
	if err := s.ledger.UpsertIssue(ctx, item); err != nil {
		return GovernedIssue{}, err
	}
	return item, nil
}

// UpdateIssueConfig updates repoPath / baseRef metadata for an issue.
func (s *Service) UpdateIssueConfig(ctx context.Context, issueID, repoPath, baseRef string) (GovernedIssue, error) {
	item, err := s.EnsureIssue(ctx, issueID, "", "", "")
	if err != nil {
		return GovernedIssue{}, err
	}
	if strings.TrimSpace(repoPath) != "" {
		item.RepoPath = strings.TrimSpace(repoPath)
	}
	if strings.TrimSpace(baseRef) != "" {
		item.BaseRef = strings.TrimSpace(baseRef)
	}
	if err := s.ledger.UpsertIssue(ctx, item); err != nil {
		return GovernedIssue{}, err
	}
	_, _ = s.SyncGateToMultica(ctx, issueID)
	return item, nil
}

// GetSnapshot returns the complete governance view rendered by Multica's native issue_panel & modal.
func (s *Service) GetSnapshot(ctx context.Context, issueID, workspaceID, cbURL, cbToken string) (IssueGovernanceSnapshot, error) {
	iss, err := s.EnsureIssue(ctx, issueID, workspaceID, cbURL, cbToken)
	if err != nil {
		return IssueGovernanceSnapshot{}, err
	}
	prds, err := s.ledger.ListArtifactVersions(ctx, issueID, ArtifactTypePRD)
	if err != nil {
		return IssueGovernanceSnapshot{}, err
	}
	plans, err := s.ledger.ListArtifactVersions(ctx, issueID, ArtifactTypeTechPlan)
	if err != nil {
		return IssueGovernanceSnapshot{}, err
	}
	runs, err := s.ledger.ListVerificationRuns(ctx, issueID)
	if err != nil {
		return IssueGovernanceSnapshot{}, err
	}
	receipts, err := s.ledger.ListDeliveryReceipts(ctx, issueID)
	if err != nil {
		return IssueGovernanceSnapshot{}, err
	}
	sopEvidence, err := s.ledger.ListSOPEvidence(ctx, issueID)
	if err != nil {
		sopEvidence = map[string][]ChecklistEvidenceItem{}
	}

	prdDraft, _ := s.ledger.GetDraft(ctx, issueID, ArtifactTypePRD)
	planDraft, _ := s.ledger.GetDraft(ctx, issueID, ArtifactTypeTechPlan)

	// Fallback: if Agent wrote a draft in Multica comments without calling submit_draft,
	// auto-extract the newest Agent comment and clearly flag it as "auto_comment" ("自动提取，请核对").
	stage := normalizeStageKey(iss.MulticaStatus)
	if s.multica != nil {
		if stage == "clarify" && prdDraft == nil {
			prdDraft = s.extractAutoDraftFromComments(ctx, cbURL, cbToken, iss, ArtifactTypePRD, prds)
		}
		if stage == "tech_plan" && planDraft == nil {
			planDraft = s.extractAutoDraftFromComments(ctx, cbURL, cbToken, iss, ArtifactTypeTechPlan, plans)
		}
	}

	gate := s.computeGateState(ctx, iss, runs, receipts, sopEvidence)

	var matched []domain.KnowledgeItem
	if s.knowledge != nil {
		qText := iss.Title
		if len(prds) > 0 {
			qText += "\n" + prds[0].Summary + "\n" + prds[0].Content
		}
		if items, kErr := s.knowledge.SearchEffective(ctx, s.cfg.DefaultProjectID, qText, "", 5); kErr == nil {
			matched = items
		}
	}

	var candidates []domain.KnowledgeItem
	activeCount := 0
	if s.knowledgeStore != nil {
		if allItems, lErr := s.knowledgeStore.ListKnowledgeItems(ctx, repo.KnowledgeFilter{Scope: "effective", ProjectID: s.cfg.DefaultProjectID}); lErr == nil {
			for _, it := range allItems {
				if it.Status == domain.KnowledgeStatusCandidate {
					candidates = append(candidates, it)
				} else if it.Status == domain.KnowledgeStatusActive {
					activeCount++
				}
			}
		}
	}

	return IssueGovernanceSnapshot{
		Issue:                iss,
		Gate:                 gate,
		PendingPRDDraft:      prdDraft,
		PendingTechPlanDraft: planDraft,
		PRDVersions:          nonNilSlice(prds),
		TechPlanVersions:     nonNilSlice(plans),
		Runs:                 nonNilSlice(runs),
		Receipts:             nonNilSlice(receipts),
		AvailableSOPs:        DefaultStageSOPCatalog(),
		SOPEvidence:          sopEvidence,
		MatchedKnowledge:     nonNilSlice(matched),
		KnowledgeCandidates:  nonNilSlice(candidates),
		ActiveKnowledgeCount: activeCount,
	}, nil
}

func (s *Service) extractAutoDraftFromComments(ctx context.Context, cbURL, cbToken string, iss GovernedIssue, artType ArtifactType, frozen []ArtifactVersion) *ArtifactDraft {
	comments, err := s.multica.ListComments(ctx, cbURL, cbToken, iss.IssueID)
	if err != nil || len(comments) == 0 {
		return nil
	}
	var lastFrozenAt time.Time
	if len(frozen) > 0 {
		lastFrozenAt = frozen[0].CreatedAt
	}
	// Scan newest to oldest for an Agent comment written after the last frozen version.
	sort.Slice(comments, func(i, j int) bool { return comments[i].CreatedAt.After(comments[j].CreatedAt) })
	for _, c := range comments {
		if c.AuthorType != "agent" {
			continue
		}
		text := strings.TrimSpace(c.Content)
		if text == "" || strings.HasPrefix(text, "### [AgentPlatform]") {
			continue
		}
		if !lastFrozenAt.IsZero() && !c.CreatedAt.After(lastFrozenAt) {
			continue
		}
		sum := sha256.Sum256([]byte(text))
		return &ArtifactDraft{
			IssueID:      iss.IssueID,
			ArtifactType: artType,
			Summary:      firstLine(text, 80),
			Content:      text,
			ContentHash:  hex.EncodeToString(sum[:])[:12],
			Source:       "auto_comment",
			Author:       "agent:" + c.AuthorID,
			UpdatedAt:    c.CreatedAt,
		}
	}
	return nil
}

func (s *Service) computeGateState(
	ctx context.Context,
	iss GovernedIssue,
	runs []VerificationRun,
	receipts []DeliveryReceipt,
	sopEvidence map[string][]ChecklistEvidenceItem,
) GateState {
	var currentCommit string
	if iss.RepoPath != "" {
		if snap, err := runtime.SnapshotWorkspace(ctx, iss.RepoPath); err == nil && snap.IsGitRepo {
			currentCommit = snap.Token
		}
	}

	stage := normalizeStageKey(iss.MulticaStatus)
	nextStage, nextStageLabel := nextStageFor(stage)

	var activeSOP *StageSOP
	var activeChecklist []ChecklistEvidenceItem
	if sop, ok := LookupStageSOP(stage, iss.StageSOPs[stage]); ok {
		activeSOP = &sop
		activeChecklist = mergeSOPChecklistEvidence(sop.Checklist, sopEvidence[stage])
	}

	var verifyHint *VerifyHint
	if iss.RepoPath != "" {
		var changed []string
		var testCmd string
		if len(runs) > 0 && runs[0].CheckerReport != nil {
			changed = runs[0].CheckerReport.ChangedFiles
			for _, cr := range runs[0].CheckerReport.CommandResults {
				if cr.Command != "" {
					testCmd = cr.Command
					break
				}
			}
		}
		if len(changed) == 0 {
			changed = listChangedFilesQuick(ctx, iss.RepoPath, iss.BaseRef)
		}
		verifyHint = &VerifyHint{
			RepoPath:     iss.RepoPath,
			BaseRef:      shortSHA(iss.BaseRef),
			ChangedFiles: nonNilSlice(changed),
			TestCommand:  testCmd,
		}
	}

	state := GateState{
		Status:             GateStatusUnverified,
		StatusLabel:        "未验证",
		Stage:              stage,
		StageLabel:         StageDisplayLabel(stage),
		NextStage:          nextStage,
		NextStageLabel:     nextStageLabel,
		ActiveSOP:          activeSOP,
		ActiveSOPChecklist: activeChecklist,
		BlockReasons:       []string{},
		PRDVersion:         iss.PRDVersion,
		TechPlanVersion:    iss.TechPlanVersion,
		CurrentCommit:      currentCommit,
		CurrentCommitShort: runtime.FormatSnapshotShort(currentCommit),
		VerifyHint:         verifyHint,
	}

	work := s.workForIssue(iss.IssueID)
	work.mu.Lock()
	activeRun := work.runID
	work.mu.Unlock()
	if activeRun != "" && activeRun == iss.ActiveRunID {
		state.Status = GateStatusVerifying
		state.StatusLabel = "检查中"
		state.ActiveRunID = activeRun
		state.BlockReasons = append(state.BlockReasons, "确定性检查正在执行（变更快照与仓库定向检查），完成后将自动更新")
		return state
	}

	var latestReceipt *DeliveryReceipt
	if len(receipts) > 0 {
		latestReceipt = &receipts[0]
		state.LatestReceiptID = latestReceipt.ID
		state.LatestReceiptCommit = runtime.FormatSnapshotShort(latestReceipt.CommitSHA)
		state.LatestReceiptPRD = latestReceipt.PRDVersion
		state.LatestReceiptPlan = latestReceipt.TechPlanVersion
	}

	if len(runs) > 0 && runs[0].Status == "failed" {
		if latestReceipt == nil || runs[0].StartedAt.After(latestReceipt.CreatedAt) {
			state.Status = GateStatusNeedsFix
			state.StatusLabel = "检查未通过"
			state.BlockReasons = collectRunBlockers(runs[0])
			if len(state.BlockReasons) == 0 {
				state.BlockReasons = []string{"最新确定性检查未通过，请查看详情并决定是否退回编码修复"}
			}
			return state
		}
	}

	if latestReceipt == nil {
		state.Status = GateStatusUnverified
		state.StatusLabel = "待检查"
		state.BlockReasons = []string{"尚未完成确定性检查，进入「确定性检查」列后将自动生成交付回执"}
		return state
	}

	stale := latestReceipt.Stale
	staleReason := latestReceipt.StaleReason
	if !stale && iss.PRDVersion > latestReceipt.PRDVersion {
		stale = true
		staleReason = fmt.Sprintf("回执基于 PRD v%d，当前已升级至 PRD v%d", latestReceipt.PRDVersion, iss.PRDVersion)
	}
	if !stale && iss.TechPlanVersion > latestReceipt.TechPlanVersion {
		stale = true
		staleReason = fmt.Sprintf("回执基于技术方案 v%d，当前已升级至 v%d", latestReceipt.TechPlanVersion, iss.TechPlanVersion)
	}
	if !stale && currentCommit != "" && latestReceipt.CommitSHA != "" && currentCommit != latestReceipt.CommitSHA {
		stale = true
		staleReason = fmt.Sprintf("代码已变更（回执快照 %s → 当前 %s）",
			runtime.FormatSnapshotShort(latestReceipt.CommitSHA),
			runtime.FormatSnapshotShort(currentCommit))
	}
	if stale {
		state.Stale = true
		state.StaleReason = staleReason
	}

	if latestReceipt.Verdict != "pass" {
		state.Status = GateStatusNeedsFix
		state.StatusLabel = "检查未通过"
		reason := latestReceipt.RejectReason
		if reason == "" {
			reason = latestReceipt.Summary
		}
		if reason == "" {
			reason = "最近一次确定性检查未通过"
		}
		state.BlockReasons = []string{reason}
		return state
	}

	if stale {
		state.Status = GateStatusNeedsFix
		state.StatusLabel = "已过期"
		state.BlockReasons = []string{staleReason + "，严禁拿旧回执关单，请重新运行确定性检查"}
		return state
	}

	if !latestReceipt.Accepted {
		state.Status = GateStatusAwaitingAcceptance
		state.StatusLabel = "待人工验收"
		if latestReceipt.RejectReason != "" {
			state.BlockReasons = []string{fmt.Sprintf("人工验收已退回：%s", latestReceipt.RejectReason)}
		} else {
			state.BlockReasons = []string{"确定性检查已通过，尚待验收人确认业务验收后方可关单"}
		}
		return state
	}

	state.Status = GateStatusReadyToClose
	state.StatusLabel = "已验收可关单"
	state.CanClose = true
	return state
}

func mergeSOPChecklistEvidence(checklist []string, recorded []ChecklistEvidenceItem) []ChecklistEvidenceItem {
	byItem := make(map[string]ChecklistEvidenceItem, len(recorded))
	for _, r := range recorded {
		byItem[strings.TrimSpace(r.Item)] = r
	}
	out := make([]ChecklistEvidenceItem, 0, len(checklist))
	for idx, item := range checklist {
		if r, ok := byItem[strings.TrimSpace(item)]; ok {
			out = append(out, ChecklistEvidenceItem{
				Item:      item,
				Evidenced: r.Evidenced && strings.TrimSpace(r.Evidence) != "",
				Evidence:  strings.TrimSpace(r.Evidence),
			})
			continue
		}
		// Only fall back to positional matching if the submitted item omitted its label.
		if idx < len(recorded) && strings.TrimSpace(recorded[idx].Item) == "" && recorded[idx].Evidenced && strings.TrimSpace(recorded[idx].Evidence) != "" {
			out = append(out, ChecklistEvidenceItem{
				Item:      item,
				Evidenced: true,
				Evidence:  strings.TrimSpace(recorded[idx].Evidence),
			})
			continue
		}
		out = append(out, ChecklistEvidenceItem{Item: item, Evidenced: false})
	}
	return out
}

func nextStageFor(stage string) (string, string) {
	switch stage {
	case "todo":
		return "clarify", "需求澄清"
	case "clarify":
		return "tech_plan", "技术方案"
	case "tech_plan":
		return "coding", "编码交付"
	case "coding":
		return "auto_check", "确定性检查"
	case "auto_check":
		return "review_accept", "人工验收"
	case "review_accept":
		return "done", "已完成"
	default:
		return "", ""
	}
}

// SyncGateToMultica pushes the authoritative GateState into Multica plugin_storage
// (ap.gate.receipt.<issue_id>) via the persistent mpi_ install token.
func (s *Service) SyncGateToMultica(ctx context.Context, issueID string) (GateState, error) {
	snap, err := s.GetSnapshot(ctx, issueID, "", "", "")
	if err != nil {
		return GateState{}, err
	}
	if s.multica == nil {
		return snap.Gate, nil
	}
	verdict := "fail"
	reason := strings.Join(snap.Gate.BlockReasons, "；")
	if snap.Gate.CanClose {
		verdict = "pass"
		reason = "已通过确定性检查与人工业务验收"
	} else if snap.Gate.Status == GateStatusAwaitingAcceptance {
		verdict = "awaiting_acceptance"
	}
	rec := map[string]any{
		"governed":          true,
		"valid":             snap.Gate.CanClose,
		"stale":             snap.Gate.Stale,
		"verdict":           verdict,
		"receipt_id":        snap.Gate.LatestReceiptID,
		"prd_version":       snap.Gate.PRDVersion,
		"tech_plan_version": snap.Gate.TechPlanVersion,
		"commit_sha":        snap.Gate.LatestReceiptCommit,
		"reason":            reason,
	}
	if err := s.multica.PutWorkspaceStorage(ctx, "ap.gate.receipt."+issueID, rec); err != nil {
		slog.Warn("sync gate receipt to multica failed", "issue_id", issueID, "err", err)
		return snap.Gate, err
	}
	return snap.Gate, nil
}

// EnableProjectGate turns on the Multica done hard gate for all issues in projectID.
func (s *Service) EnableProjectGate(ctx context.Context, projectID string, require bool) error {
	if s.multica == nil {
		return errors.New("multica client not configured")
	}
	return s.multica.PutWorkspaceStorage(ctx, "ap.gate.project."+projectID, map[string]any{
		"require_receipt_for_done": require,
	})
}

// SubmitDraftInput stores an Agent-authored PRD / TechPlan draft and optional per-item SOP evidence.
type SubmitDraftInput struct {
	IssueID           string                  `json:"issue_id"`
	ArtifactType      ArtifactType            `json:"artifact_type"` // prd | tech_plan
	Summary           string                  `json:"summary"`
	Content           string                  `json:"content"`
	Author            string                  `json:"author,omitempty"`
	Stage             string                  `json:"stage,omitempty"`
	ChecklistEvidence []ChecklistEvidenceItem `json:"checklist_evidence,omitempty"`
}

func (s *Service) SubmitDraft(ctx context.Context, in SubmitDraftInput, workspaceID, cbURL, cbToken string) (ArtifactDraft, error) {
	iss, err := s.EnsureIssue(ctx, in.IssueID, workspaceID, cbURL, cbToken)
	if err != nil {
		return ArtifactDraft{}, err
	}
	artType := in.ArtifactType
	if artType == "" {
		if normalizeStageKey(iss.MulticaStatus) == "tech_plan" {
			artType = ArtifactTypeTechPlan
		} else {
			artType = ArtifactTypePRD
		}
	}
	content := strings.TrimSpace(in.Content)
	summary := strings.TrimSpace(in.Summary)
	if content == "" {
		content = summary
	}
	if content == "" {
		return ArtifactDraft{}, errors.New("草案正文不能为空")
	}
	if summary == "" {
		summary = firstLine(content, 80)
	}
	sum := sha256.Sum256([]byte(content))
	draft := ArtifactDraft{
		IssueID:      iss.IssueID,
		ArtifactType: artType,
		Summary:      summary,
		Content:      content,
		ContentHash:  hex.EncodeToString(sum[:])[:12],
		Source:       "agent_draft",
		Author:       in.Author,
		UpdatedAt:    time.Now().UTC(),
	}
	if err := s.ledger.UpsertDraft(ctx, draft); err != nil {
		return ArtifactDraft{}, err
	}
	stage := strings.TrimSpace(in.Stage)
	if stage == "" {
		if artType == ArtifactTypeTechPlan {
			stage = "tech_plan"
		} else {
			stage = "clarify"
		}
	}
	if len(in.ChecklistEvidence) > 0 {
		sopID := iss.StageSOPs[stage]
		_ = s.ledger.UpsertSOPEvidence(ctx, iss.IssueID, stage, sopID, in.ChecklistEvidence)
	}
	return draft, nil
}

// RecordSOPEvidence allows an Agent in coding/clarify/tech_plan to attach verifiable evidence to SOP checklist items.
func (s *Service) RecordSOPEvidence(ctx context.Context, issueID, stage string, items []ChecklistEvidenceItem) error {
	iss, err := s.EnsureIssue(ctx, issueID, "", "", "")
	if err != nil {
		return err
	}
	if stage == "" {
		stage = normalizeStageKey(iss.MulticaStatus)
	}
	return s.ledger.UpsertSOPEvidence(ctx, iss.IssueID, stage, iss.StageSOPs[stage], items)
}

// FreezeArtifactInput freezes a PRD or TechPlan version (with zero required text when a draft exists!)
// and optionally auto-advances the Multica issue to the next workflow stage.
type FreezeArtifactInput struct {
	IssueID           string       `json:"issue_id"`
	ArtifactType      ArtifactType `json:"artifact_type"` // prd | tech_plan
	Summary           string       `json:"summary,omitempty"`
	Content           string       `json:"content,omitempty"`
	Note              string       `json:"note,omitempty"`
	ExpectedDraftHash string       `json:"expected_draft_hash,omitempty"`
	Advance           bool         `json:"advance"`
	FrozenBy          string       `json:"frozen_by,omitempty"`
}

type FreezeArtifactResult struct {
	Artifact       ArtifactVersion `json:"artifact"`
	StaleReceipts  int64           `json:"staleReceipts"`
	StaleTechPlans int64           `json:"staleTechPlans"`
	TransitionedTo string          `json:"transitionedTo,omitempty"`
	Gate           GateState       `json:"gate"`
}

func (s *Service) FreezeArtifact(ctx context.Context, in FreezeArtifactInput, workspaceID, cbURL, cbToken string) (FreezeArtifactResult, error) {
	if in.ArtifactType == "" {
		in.ArtifactType = ArtifactTypePRD
	}
	if in.ArtifactType != ArtifactTypePRD && in.ArtifactType != ArtifactTypeTechPlan {
		return FreezeArtifactResult{}, fmt.Errorf("artifact_type must be prd or tech_plan")
	}
	iss, err := s.EnsureIssue(ctx, in.IssueID, workspaceID, cbURL, cbToken)
	if err != nil {
		return FreezeArtifactResult{}, err
	}

	content := strings.TrimSpace(in.Content)
	summary := strings.TrimSpace(in.Summary)

	// Zero-input 1-click freeze: automatically hydrate from pending Agent draft or latest Agent comment!
	if content == "" {
		draft, _ := s.ledger.GetDraft(ctx, iss.IssueID, in.ArtifactType)
		if draft == nil && s.multica != nil {
			frozen, _ := s.ledger.ListArtifactVersions(ctx, iss.IssueID, in.ArtifactType)
			draft = s.extractAutoDraftFromComments(ctx, cbURL, cbToken, iss, in.ArtifactType, frozen)
		}
		if draft != nil {
			if in.ExpectedDraftHash != "" && draft.ContentHash != in.ExpectedDraftHash {
				return FreezeArtifactResult{}, errors.New("草案刚被 Agent 更新，请先刷新核对最新版本后再冻结")
			}
			content = draft.Content
			if summary == "" {
				summary = draft.Summary
			}
		}
	}
	if content == "" {
		content = summary
	}
	if summary == "" {
		summary = firstLine(content, 80)
	}
	if content == "" {
		return FreezeArtifactResult{}, errors.New("当前尚无可供冻结的草案正文，请等待 Agent 输出草案或在详情弹窗中填写")
	}
	if note := strings.TrimSpace(in.Note); note != "" {
		content = content + "\n\n> 冻结补充说明：" + note
	}

	sum := sha256.Sum256([]byte(content))
	hash := hex.EncodeToString(sum[:])[:12]

	var newVer int
	var stalePlans, staleReceipts int64
	if in.ArtifactType == ArtifactTypePRD {
		iss.PRDVersion++
		newVer = iss.PRDVersion
		reason := fmt.Sprintf("上游 PRD 已升级至 v%d（%s），请重检下游方案与交付回执", newVer, hash)
		stalePlans, _ = s.ledger.MarkTechPlansStale(ctx, iss.IssueID, newVer, reason)
		staleReceipts, _ = s.ledger.MarkReceiptsStale(ctx, iss.IssueID, reason)
	} else {
		iss.TechPlanVersion++
		newVer = iss.TechPlanVersion
		reason := fmt.Sprintf("上游技术方案已升级至 v%d（%s），旧交付回执已自动过期", newVer, hash)
		staleReceipts, _ = s.ledger.MarkReceiptsStale(ctx, iss.IssueID, reason)
	}

	art := ArtifactVersion{
		ID:           uuid.NewString(),
		IssueID:      iss.IssueID,
		ArtifactType: in.ArtifactType,
		Version:      newVer,
		Summary:      summary,
		Content:      content,
		ContentHash:  hash,
		FrozenBy:     in.FrozenBy,
		BoundPRDVer:  iss.PRDVersion,
		CreatedAt:    time.Now().UTC(),
	}
	if err := s.ledger.InsertArtifactVersion(ctx, art); err != nil {
		return FreezeArtifactResult{}, err
	}
	_ = s.ledger.DeleteDraft(ctx, iss.IssueID, in.ArtifactType)
	if err := s.ledger.UpsertIssue(ctx, iss); err != nil {
		return FreezeArtifactResult{}, err
	}

	label := "PRD"
	if in.ArtifactType == ArtifactTypeTechPlan {
		label = "技术方案"
	}

	// Auto-advance workflow stage when requested and currently in the matching stage!
	transitionedTo := ""
	if in.Advance && s.multica != nil {
		curStage := normalizeStageKey(iss.MulticaStatus)
		target := ""
		if in.ArtifactType == ArtifactTypePRD && curStage == "clarify" {
			target = "tech_plan"
		} else if in.ArtifactType == ArtifactTypeTechPlan && curStage == "tech_plan" {
			target = "coding"
		}
		if target != "" {
			note := fmt.Sprintf("已冻结 %s v%d（%s），进入「%s」阶段。", label, newVer, hash, StageDisplayLabel(target))
			if dto, tErr := s.multica.TransitionIssue(ctx, cbURL, cbToken, iss.IssueID, target, nil, note); tErr == nil {
				transitionedTo = dto.Status
				if transitionedTo == "" {
					transitionedTo = target
				}
				iss.MulticaStatus = transitionedTo
				if dto.Revision > 0 {
					iss.Revision = dto.Revision
				}
				_ = s.ledger.UpsertIssue(ctx, iss)
			} else {
				slog.Warn("auto-advance after freeze failed", "issue_id", iss.IssueID, "target", target, "err", tErr)
			}
		}
	}

	gate, _ := s.SyncGateToMultica(ctx, iss.IssueID)

	staleNote := ""
	if staleReceipts > 0 || stalePlans > 0 {
		staleNote = fmt.Sprintf("\n- **级联过期**：已将 %d 份旧回执、%d 份旧技术方案标为已过期。", staleReceipts, stalePlans)
	}
	advanceNote := ""
	if transitionedTo != "" {
		advanceNote = fmt.Sprintf("\n- **自动流转**：工单已推进至 **%s**。", StageDisplayLabel(transitionedTo))
	}
	comment := fmt.Sprintf(
		"### [AgentPlatform] 已冻结 %s **v%d** (`%s`)\n- **摘要**：%s%s%s",
		label, newVer, hash, summary, staleNote, advanceNote,
	)
	if s.multica != nil {
		_ = s.multica.PostComment(ctx, cbURL, cbToken, iss.IssueID, comment)
	}

	return FreezeArtifactResult{
		Artifact:       art,
		StaleReceipts:  staleReceipts,
		StaleTechPlans: stalePlans,
		TransitionedTo: transitionedTo,
		Gate:           gate,
	}, nil
}

// SetStageSOP switches the active SOP for one automated workflow stage on this issue.
func (s *Service) SetStageSOP(ctx context.Context, issueID, stage, sopID string) (GovernedIssue, StageSOP, error) {
	iss, err := s.EnsureIssue(ctx, issueID, "", "", "")
	if err != nil {
		return GovernedIssue{}, StageSOP{}, err
	}
	if stage == "" {
		stage = normalizeStageKey(iss.MulticaStatus)
	}
	sop, ok := LookupStageSOP(stage, sopID)
	if !ok {
		return GovernedIssue{}, StageSOP{}, fmt.Errorf("阶段「%s」为人工环节，无可选 SOP", StageDisplayLabel(stage))
	}
	if iss.StageSOPs == nil {
		iss.StageSOPs = DefaultStageSOPSelection()
	}
	iss.StageSOPs[stage] = sop.ID
	if err := s.ledger.UpsertIssue(ctx, iss); err != nil {
		return GovernedIssue{}, StageSOP{}, err
	}
	return iss, sop, nil
}

// GetStageSOP returns the active SOP, full rules & checklist, isolated worktree repoPath,
// and bound artifact versions for an Agent working in that stage.
func (s *Service) GetStageSOP(ctx context.Context, issueID, stage string) (map[string]any, error) {
	iss, err := s.EnsureIssue(ctx, issueID, "", "", "")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(stage) == "" {
		stage = normalizeStageKey(iss.MulticaStatus)
	}
	sop, hasSOP := LookupStageSOP(stage, iss.StageSOPs[stage])

	prds, _ := s.ledger.ListArtifactVersions(ctx, issueID, ArtifactTypePRD)
	plans, _ := s.ledger.ListArtifactVersions(ctx, issueID, ArtifactTypeTechPlan)

	out := map[string]any{
		"issue_id":          iss.IssueID,
		"identifier":        iss.Identifier,
		"stage":             stage,
		"stage_label":       StageDisplayLabel(stage),
		"has_sop":           hasSOP,
		"repo_path":         iss.RepoPath,
		"base_ref":          iss.BaseRef,
		"prd_version":       iss.PRDVersion,
		"tech_plan_version": iss.TechPlanVersion,
	}
	if hasSOP {
		out["sop"] = sop
	}
	if len(prds) > 0 {
		out["latest_prd"] = map[string]any{
			"version": prds[0].Version,
			"hash":    prds[0].ContentHash,
			"summary": prds[0].Summary,
			"content": prds[0].Content,
		}
	}
	if len(plans) > 0 {
		out["latest_tech_plan"] = map[string]any{
			"version": plans[0].Version,
			"hash":    plans[0].ContentHash,
			"summary": plans[0].Summary,
			"content": plans[0].Content,
			"stale":   plans[0].Stale,
		}
	}
	return out, nil
}

// TriggerVerificationInput requests a deterministic check run in auto_check.
type TriggerVerificationInput struct {
	IssueID       string `json:"issue_id"`
	RepoPath      string `json:"repo_path,omitempty"`
	BaseRef       string `json:"base_ref,omitempty"`
	Trigger       string `json:"trigger,omitempty"`
	EntryRevision int64  `json:"entry_revision,omitempty"`
}

// StartVerificationAsync validates & deduplicates, immediately returns (runID, alreadyRunning),
// and runs PURE deterministic checks (workspace diff + targeted repo tests)
// in the background. On pass, automatically advances auto_check -> review_accept;
// on fail, STAYS in auto_check waiting for human inspection and explicit "return to coding".
func (s *Service) StartVerificationAsync(ctx context.Context, in TriggerVerificationInput, workspaceID string) (string, bool, error) {
	issueID := strings.TrimSpace(in.IssueID)
	if issueID == "" {
		return "", false, errIssueIDRequired
	}
	work := s.workForIssue(issueID)
	work.mu.Lock()
	defer work.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if work.runID != "" {
		return work.runID, true, nil
	}
	iss, err := s.ensureIssueLocked(ctx, issueID, workspaceID, "", "")
	if err != nil {
		return "", false, err
	}
	if strings.TrimSpace(in.RepoPath) != "" {
		iss.RepoPath = strings.TrimSpace(in.RepoPath)
	}
	if strings.TrimSpace(in.BaseRef) != "" {
		iss.BaseRef = strings.TrimSpace(in.BaseRef)
	}

	runID := "chk-" + uuid.NewString()[:8]

	trigger := strings.TrimSpace(in.Trigger)
	if trigger == "" {
		trigger = "manual"
	}
	entryRev := in.EntryRevision
	if entryRev == 0 {
		entryRev = iss.Revision
	}

	run := VerificationRun{
		ID:              runID,
		IssueID:         iss.IssueID,
		Status:          "running",
		Trigger:         trigger,
		EntryRevision:   entryRev,
		PRDVersion:      iss.PRDVersion,
		TechPlanVersion: iss.TechPlanVersion,
		RepoPath:        iss.RepoPath,
		BaseRef:         iss.BaseRef,
		StartedAt:       time.Now().UTC(),
	}
	s.ledger.workerMu.Lock()
	defer s.ledger.workerMu.Unlock()
	if err := s.ledger.workerCtx.Err(); err != nil {
		return "", false, err
	}
	if err := s.ledger.UpsertVerificationRun(ctx, run); err != nil {
		return "", false, err
	}
	work.runID = runID
	s.ledger.workers.Go(func() {
		defer func() {
			work.mu.Lock()
			work.runID = ""
			work.mu.Unlock()
		}()
		s.executeDeterministicCheckBackground(iss, run)
	})
	return runID, false, nil
}

func (s *Service) executeDeterministicCheckBackground(iss GovernedIssue, run VerificationRun) {
	bgCtx, cancel := context.WithTimeout(s.ledger.workerCtx, 4*time.Minute)
	defer cancel()
	published := false
	defer func() {
		reason := "verification result could not be saved"
		if recover() != nil {
			reason = "verification worker panicked"
			slog.Error(reason, "run_id", run.ID)
		} else if bgCtx.Err() != nil {
			reason = bgCtx.Err().Error()
		}
		if !published {
			now := time.Now().UTC()
			run.Status, run.Summary, run.ErrorMessage = "failed", reason, reason
			run.CheckerPassed, run.FinishedAt = false, &now
			if err := s.ledger.UpsertVerificationRun(context.WithoutCancel(bgCtx), run); err != nil {
				slog.Error("save failed verification", "run_id", run.ID, "err", err)
			}
		}
	}()

	spec := checker.Spec{ID: "multica:auto_check", Name: "确定性检查"}
	if command := detectTargetedRepoCommand(bgCtx, run.RepoPath, run.BaseRef); command != nil {
		spec.Commands = []domain.CheckerCommand{*command}
	}
	report, diffText, checkErr := checker.Run(bgCtx, run.RepoPath, spec, run.BaseRef, 0)
	if bgCtx.Err() != nil {
		return
	}
	if len(spec.Commands) == 0 {
		report.Passed = false
	}
	if checkErr != nil {
		report.Passed = false
		report.DiffError = checkErr.Error()
	}

	if len(diffText) > 24000 {
		diffText = diffText[:24000] + "\n... (diff 已截断)"
	}
	run.HeadCommit = report.HeadCommit
	run.CheckerPassed = report.Passed
	run.CheckerReport = &report
	run.DiffSnippet = diffText

	passed := report.Passed
	now := time.Now().UTC()
	run.FinishedAt = &now
	if passed {
		run.Status = "passed"
		run.Summary = fmt.Sprintf("确定性检查通过（变更 %d 个文件，已通过 %d 项检查命令）", len(report.ChangedFiles), len(report.CommandResults))
	} else {
		run.Status = "failed"
		run.ErrorMessage = "确定性检查未通过"
		run.Summary = strings.Join(collectRunBlockers(run), "；")
	}
	cmdAllPassed := len(report.CommandResults) > 0
	cmdNames := make([]string, 0, len(report.CommandResults))
	for _, c := range report.CommandResults {
		cmdNames = append(cmdNames, fmt.Sprintf("%s(%s)", c.Name, passLabel(c.Passed)))
		if c.Required && !c.Passed {
			cmdAllPassed = false
		}
	}
	if len(cmdNames) == 0 {
		cmdNames = []string{"未配置检查命令"}
	}
	if err := s.ledger.UpsertSOPEvidence(bgCtx, iss.IssueID, "auto_check", iss.StageSOPs["auto_check"], []ChecklistEvidenceItem{
		{
			Item:      "已采集工作区变更快照",
			Evidenced: report.DiffScanned,
			Evidence:  fmt.Sprintf("变更 %d 个文件", len(report.ChangedFiles)),
		},
		{
			Item:      "仓库确定性编译与定向单测全部通过",
			Evidenced: cmdAllPassed,
			Evidence:  strings.Join(cmdNames, "，"),
		},
		{
			Item:      "代码快照与已冻结 PRD/方案版本绑定一致（非 stale）",
			Evidenced: run.HeadCommit != "",
			Evidence:  fmt.Sprintf("PRD v%d · 方案 v%d · 快照 %s", run.PRDVersion, run.TechPlanVersion, runtime.FormatSnapshotShort(run.HeadCommit)),
		},
	}); err != nil {
		return
	}

	latestIss, err := s.ledger.GetIssue(bgCtx, iss.IssueID)
	if err != nil {
		return
	}
	iss = latestIss

	staleDuringRun := iss.PRDVersion != run.PRDVersion || iss.TechPlanVersion != run.TechPlanVersion
	staleReason := ""
	if staleDuringRun {
		staleReason = fmt.Sprintf("检查期间上游版本已变更为 PRD v%d / 方案 v%d，本次回执已自动过期", iss.PRDVersion, iss.TechPlanVersion)
	}
	verdictStr := "pass"
	if !passed {
		verdictStr = "fail"
	}
	receipt := DeliveryReceipt{
		ID:              "rcpt-" + uuid.NewString()[:8],
		IssueID:         iss.IssueID,
		RunID:           run.ID,
		PRDVersion:      run.PRDVersion,
		TechPlanVersion: run.TechPlanVersion,
		CommitSHA:       run.HeadCommit,
		Verdict:         verdictStr,
		Accepted:        false, // Bottom Line 3: machine pass NEVER replaces human business acceptance!
		Stale:           staleDuringRun,
		StaleReason:     staleReason,
		Summary:         run.Summary,
		CheckerReport:   &report,
		CreatedAt:       now,
	}
	if err := s.ledger.saveVerificationRun(bgCtx, run, &receipt); err != nil {
		return
	}
	published = true

	if !passed && len(report.CommandResults) > 0 && s.knowledge != nil {
		s.distillFailureKnowledgeCandidate(bgCtx, iss, run)
	}

	// Sync authoritative gate state to Multica plugin_storage via mpi_ token.
	gate, _ := s.SyncGateToMultica(bgCtx, iss.IssueID)

	// Auto-advance ONLY on pass when issue is still sitting at auto_check (at entryRevision)!
	// On failure: STAY in auto_check so human reviews exact blockers and clicks "退回编码修复".
	advancedToReview := false
	if passed && !staleDuringRun && s.multica != nil && normalizeStageKey(iss.MulticaStatus) == "auto_check" {
		var expRev *int64
		if run.EntryRevision > 0 {
			r := run.EntryRevision
			expRev = &r
		}
		if dto, tErr := s.multica.TransitionIssue(bgCtx, "", "", iss.IssueID, "review_accept", expRev, "确定性检查全部通过，流转至「人工验收」等待业务确认。"); tErr == nil {
			advancedToReview = true
			iss.MulticaStatus = dto.Status
			if dto.Revision > 0 {
				iss.Revision = dto.Revision
			}
			_ = s.ledger.UpsertIssue(bgCtx, iss)
		} else {
			slog.Warn("auto-advance auto_check -> review_accept skipped/failed", "issue_id", iss.IssueID, "err", tErr)
		}
	}

	if s.multica != nil {
		comment := formatVerificationComment(iss, run, receipt, gate, advancedToReview)
		if err := s.multica.PostComment(bgCtx, "", "", iss.IssueID, comment); err != nil {
			slog.Warn("post verification comment to multica failed", "issue_id", iss.IssueID, "err", err)
		}
	}
}

// detectTargetedRepoCommand inspects changed files in a git repo and builds a fast,
// deterministic repo verification command (e.g. Maven targeted JUnit test for ReportHub Java repos).
func detectTargetedRepoCommand(ctx context.Context, repoPath, baseRef string) *domain.CheckerCommand {
	if repoPath == "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(repoPath, "pom.xml")); err != nil {
		return nil
	}
	changed := listChangedFilesQuick(ctx, repoPath, baseRef)
	var javaChanged bool
	testNames := make(map[string]struct{})
	for _, f := range changed {
		if !strings.HasSuffix(f, ".java") {
			continue
		}
		javaChanged = true
		base := strings.TrimSuffix(filepath.Base(f), ".java")
		if strings.HasSuffix(base, "Test") {
			testNames[base] = struct{}{}
			continue
		}
		// Check if matching <ClassName>Test.java exists anywhere under src/test/java
		testFile := base + "Test.java"
		if found := findFileUnder(filepath.Join(repoPath, "src", "test", "java"), testFile); found {
			testNames[base+"Test"] = struct{}{}
		}
	}
	if !javaChanged {
		return nil
	}
	if len(testNames) > 0 {
		list := make([]string, 0, len(testNames))
		for name := range testNames {
			list = append(list, name)
		}
		sort.Strings(list)
		return &domain.CheckerCommand{
			Name:     "Maven 定向单元测试",
			Command:  "mvn -q test -Dtest=" + strings.Join(list, ","),
			Required: true,
		}
	}
	return &domain.CheckerCommand{
		Name:     "Maven 编译校验",
		Command:  "mvn -q test-compile",
		Required: true,
	}
}

func findFileUnder(root, targetName string) bool {
	found := false
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || found {
			return nil
		}
		if !d.IsDir() && d.Name() == targetName {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

func listChangedFilesQuick(ctx context.Context, repoPath, baseRef string) []string {
	if repoPath == "" || !isValidGitDir(ctx, repoPath) {
		return nil
	}
	seen := make(map[string]struct{})
	ref := strings.TrimSpace(baseRef)
	if ref == "" {
		ref = "HEAD"
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", repoPath, "diff", "--name-only", ref).Output(); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if p := strings.TrimSpace(line); p != "" {
				seen[p] = struct{}{}
			}
		}
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", repoPath, "ls-files", "--others", "--exclude-standard").Output(); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if p := strings.TrimSpace(line); p != "" {
				seen[p] = struct{}{}
			}
		}
	}
	list := make([]string, 0, len(seen))
	for k := range seen {
		list = append(list, k)
	}
	sort.Strings(list)
	return list
}

// ReturnToCoding explicitly bounces an issue from auto_check / review_accept / tech_plan
// back to coding (or clarify) upon human click, posting the exact reason and waking the target Agent.
func (s *Service) ReturnToCoding(ctx context.Context, issueID, targetStage, reason, actor, cbURL, cbToken string) (GateState, string, error) {
	iss, err := s.EnsureIssue(ctx, issueID, "", cbURL, cbToken)
	if err != nil {
		return GateState{}, "", err
	}
	if targetStage == "" {
		targetStage = "coding"
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		runs, _ := s.ledger.ListVerificationRuns(ctx, iss.IssueID)
		if len(runs) > 0 {
			if blockers := collectRunBlockers(runs[0]); len(blockers) > 0 {
				reason = strings.Join(blockers, "；")
			}
		}
	}
	if reason == "" {
		reason = "人工退回修复"
	}
	if s.multica != nil {
		msg := fmt.Sprintf("### [AgentPlatform] 已退回「%s」\n- **退回原因**：%s\n- **操作人**：%s", StageDisplayLabel(targetStage), reason, nonEmpty(actor, "验收人"))
		_ = s.multica.PostComment(ctx, cbURL, cbToken, iss.IssueID, msg)
		if dto, tErr := s.multica.TransitionIssue(ctx, cbURL, cbToken, iss.IssueID, targetStage, nil, reason); tErr != nil {
			return GateState{}, "", tErr
		} else {
			iss.MulticaStatus = dto.Status
			if dto.Revision > 0 {
				iss.Revision = dto.Revision
			}
			_ = s.ledger.UpsertIssue(ctx, iss)
		}
	}
	gate, _ := s.SyncGateToMultica(ctx, iss.IssueID)
	return gate, targetStage, nil
}

// DecideAcceptance records explicit human business acceptance or rejection on the latest receipt.
type DecideAcceptanceInput struct {
	IssueID   string `json:"issue_id"`
	Outcome   string `json:"outcome"` // accepted | rejected
	Reason    string `json:"reason,omitempty"`
	DecidedBy string `json:"decided_by,omitempty"`
	Advance   bool   `json:"advance"`
}

func (s *Service) DecideAcceptance(ctx context.Context, in DecideAcceptanceInput, cbURL, cbToken string) (GateState, DeliveryReceipt, string, error) {
	snap, err := s.GetSnapshot(ctx, in.IssueID, "", cbURL, cbToken)
	if err != nil {
		return GateState{}, DeliveryReceipt{}, "", err
	}
	if len(snap.Receipts) == 0 {
		return snap.Gate, DeliveryReceipt{}, "", errors.New("当前尚无确定性检查交付回执，请先通过「确定性检查」")
	}
	rec := snap.Receipts[0]

	outcome := strings.ToLower(strings.TrimSpace(in.Outcome))
	if outcome != "accepted" && outcome != "rejected" {
		return snap.Gate, rec, "", errors.New("outcome 必须为 accepted 或 rejected")
	}
	if outcome == "accepted" {
		if snap.Gate.Stale {
			return snap.Gate, rec, "", fmt.Errorf("回执已过期（%s），请重新运行确定性检查后再验收", snap.Gate.StaleReason)
		}
		if rec.Verdict != "pass" {
			return snap.Gate, rec, "", errors.New("最近一次确定性检查未通过，不允许验收通过")
		}
		now := time.Now().UTC()
		rec.Accepted = true
		rec.AcceptedBy = nonEmpty(in.DecidedBy, "验收人")
		rec.AcceptedAt = &now
		rec.RejectReason = ""
	} else {
		reason := strings.TrimSpace(in.Reason)
		if reason == "" {
			reason = "人工业务验收未通过，退回编码返工"
		}
		rec.Accepted = false
		rec.Verdict = "fail"
		rec.RejectReason = reason
		if s.knowledge != nil {
			_, _ = s.knowledge.CreateItem(ctx, domain.KnowledgeItem{
				ProjectID:      s.cfg.DefaultProjectID,
				Tags:           []string{"acceptance-reject", snap.Issue.Identifier, "返工"},
				Kind:           domain.KnowledgeKindPitfall,
				Title:          fmt.Sprintf("[%s] 业务验收退回教训：%s", snap.Issue.Identifier, firstLine(reason, 48)),
				Content:        fmt.Sprintf("工单 %s（%s）在人工验收阶段被退回，原因：%s。后续同类需求需在澄清/编码前提前核对。", snap.Issue.Identifier, snap.Issue.Title, reason),
				EvidenceAnchor: fmt.Sprintf("Multica Issue %s / Receipt %s", snap.Issue.Identifier, rec.ID),
				Confidence:     0.8,
				TTLDays:        90,
				Status:         domain.KnowledgeStatusCandidate,
				SourceType:     "task_feedback",
			})
		}
	}

	if err := s.ledger.UpsertDeliveryReceipt(ctx, rec); err != nil {
		return snap.Gate, rec, "", err
	}
	// Sync Multica ap.gate.receipt.* BEFORE transitioning to done so the transactional hard gate unlocks!
	gate, _ := s.SyncGateToMultica(ctx, snap.Issue.IssueID)

	transitionedTo := ""
	if in.Advance && s.multica != nil {
		target := "done"
		note := "人工业务验收已通过，自动关单。"
		if outcome == "rejected" {
			target = "coding"
			note = rec.RejectReason
		}
		if dto, tErr := s.multica.TransitionIssue(ctx, cbURL, cbToken, snap.Issue.IssueID, target, nil, note); tErr == nil {
			transitionedTo = dto.Status
			if transitionedTo == "" {
				transitionedTo = target
			}
			iss := snap.Issue
			iss.MulticaStatus = transitionedTo
			if dto.Revision > 0 {
				iss.Revision = dto.Revision
			}
			_ = s.ledger.UpsertIssue(ctx, iss)
		} else {
			slog.Warn("auto-transition after acceptance decision failed", "issue_id", snap.Issue.IssueID, "target", target, "err", tErr)
		}
	}

	if s.multica != nil {
		var comment string
		if outcome == "accepted" {
			suffix := "现可将工单移入 **已完成**。"
			if transitionedTo == "done" {
				suffix = "工单已自动推进至 **已完成**。"
			}
			comment = fmt.Sprintf(
				"### [AgentPlatform] 人工业务验收通过\n- **回执**：`%s`（PRD v%d · 方案 v%d · 代码 `%s`）\n- **状态**：%s",
				rec.ID, rec.PRDVersion, rec.TechPlanVersion, runtime.FormatSnapshotShort(rec.CommitSHA), suffix,
			)
		} else {
			suffix := "请将工单退回 **编码交付** 列。"
			if transitionedTo == "coding" {
				suffix = "工单已退回 **编码交付** 唤醒编码 Agent 返工，并沉淀 1 条知识候选。"
			}
			comment = fmt.Sprintf(
				"### [AgentPlatform] 人工验收退回返工\n- **退回理由**：%s\n- **状态**：%s",
				rec.RejectReason, suffix,
			)
		}
		_ = s.multica.PostComment(ctx, cbURL, cbToken, snap.Issue.IssueID, comment)
	}
	return gate, rec, transitionedTo, nil
}

// HandleStatusChangedEvent processes Multica's issue.status_changed event webhook.
// ONLY triggers deterministic check when entering the explicit `auto_check` stage,
// claimed atomically per (issue_id, revision) to prevent duplicate/loop runs.
func (s *Service) HandleStatusChangedEvent(ctx context.Context, issueID, workspaceID, toStatus string, eventRevision int64) (map[string]any, error) {
	iss, err := s.EnsureIssue(ctx, issueID, workspaceID, "", "")
	if err != nil {
		return nil, err
	}
	if toStatus != "" {
		iss.MulticaStatus = toStatus
	}
	rev := eventRevision
	if rev == 0 {
		rev = iss.Revision
	} else if rev > iss.Revision {
		iss.Revision = rev
	}
	_ = s.ledger.UpsertIssue(ctx, iss)

	if toStatus == "auto_check" {
		claimed, claimErr := s.ledger.TryClaimAutoCheck(ctx, iss.IssueID, rev)
		if claimErr != nil {
			return nil, claimErr
		}
		if !claimed {
			return map[string]any{
				"received":       true,
				"auto_triggered": false,
				"deduped":        true,
				"multica_status": toStatus,
			}, nil
		}
		runID, already, err := s.StartVerificationAsync(ctx, TriggerVerificationInput{
			IssueID:       iss.IssueID,
			Trigger:       "auto_check",
			EntryRevision: rev,
		}, workspaceID)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"received":        true,
			"auto_triggered":  true,
			"run_id":          runID,
			"already_running": already,
			"multica_status":  toStatus,
		}, nil
	}
	return map[string]any{
		"received":       true,
		"auto_triggered": false,
		"multica_status": toStatus,
	}, nil
}

func (s *Service) distillFailureKnowledgeCandidate(ctx context.Context, iss GovernedIssue, run VerificationRun) {
	blockers := collectRunBlockers(run)
	if len(blockers) == 0 {
		return
	}
	_, _ = s.knowledge.CreateItem(ctx, domain.KnowledgeItem{
		ProjectID:      s.cfg.DefaultProjectID,
		Tags:           []string{"checker", iss.Identifier},
		Kind:           domain.KnowledgeKindPitfall,
		Title:          fmt.Sprintf("[%s] 确定性检查拦截：%s", iss.Identifier, firstLine(blockers[0], 46)),
		Content:        fmt.Sprintf("工单 %s 在确定性检查轮次 %s 中被拦截：%s。建议在同类开发前通过 SOP/知识注入提前规避。", iss.Identifier, run.ID, strings.Join(blockers, "；")),
		EvidenceAnchor: fmt.Sprintf("Multica Issue %s / Run %s", iss.Identifier, run.ID),
		Confidence:     0.85,
		TTLDays:        90,
		Status:         domain.KnowledgeStatusCandidate,
		SourceType:     "task_feedback",
	})
}

func collectRunBlockers(run VerificationRun) []string {
	var out []string
	if run.CheckerReport != nil {
		if len(run.CheckerReport.CommandResults) == 0 && len(run.CheckerReport.SkippedChecks) > 0 {
			out = append(out, run.CheckerReport.SkippedChecks...)
		} else if run.CheckerReport.DiffError != "" {
			out = append(out, "增量 diff 扫描失败："+run.CheckerReport.DiffError)
		}
		for _, c := range run.CheckerReport.CommandResults {
			if c.Required && !c.Passed {
				out = append(out, fmt.Sprintf("必过检查失败：%s（exit=%d）", c.Name, c.ExitCode))
			}
		}
		for _, f := range run.CheckerReport.DiffFindings {
			if f.Severity == domain.DiffSeverityBlock {
				out = append(out, fmt.Sprintf("[%s] %s (%s:%d)", f.RuleID, f.RuleName, f.File, f.Line))
			}
		}
	}
	return out
}

func formatVerificationComment(iss GovernedIssue, run VerificationRun, rec DeliveryReceipt, gate GateState, advancedToReview bool) string {
	var b strings.Builder
	if run.Status == "passed" {
		fmt.Fprintf(&b, "### [AgentPlatform] 确定性检查已通过\n")
	} else {
		fmt.Fprintf(&b, "### [AgentPlatform] 确定性检查未通过（停留在当前列待处理）\n")
	}
	fmt.Fprintf(&b, "- **检查轮次**：`%s`\n", run.ID)
	fmt.Fprintf(&b, "- **绑定版本**：PRD **v%d** · 技术方案 **v%d** · 代码快照 `%s`\n",
		rec.PRDVersion, rec.TechPlanVersion, runtime.FormatSnapshotShort(rec.CommitSHA))
	if run.CheckerReport != nil {
		fmt.Fprintf(&b, "- **变更快照**：%s（变更 %d 个文件）\n", passLabel(run.CheckerReport.DiffScanned), len(run.CheckerReport.ChangedFiles))
		for _, c := range run.CheckerReport.CommandResults {
			fmt.Fprintf(&b, "- **仓库检查 · %s**：%s（`%s`）\n", c.Name, passLabel(c.Passed), c.Command)
		}
	}
	if blockers := collectRunBlockers(run); len(blockers) > 0 {
		b.WriteString("\n**阻断项明细**：\n")
		for _, bl := range blockers {
			fmt.Fprintf(&b, "- %s\n", bl)
		}
		b.WriteString("\n> 已停留在 **确定性检查** 列；核对原因后可在右侧面板点击「退回编码修复」。\n")
	} else if advancedToReview {
		b.WriteString("\n> 工单已自动推进至 **人工验收**，请在右侧面板核对体验信息并点击「验收通过并关单」。\n")
	}
	return b.String()
}

func normalizeStageKey(status string) string {
	switch strings.TrimSpace(status) {
	case "todo", "backlog":
		return "todo"
	case "clarify":
		return "clarify"
	case "tech_plan":
		return "tech_plan"
	case "coding", "in_progress":
		return "coding"
	case "auto_check":
		return "auto_check"
	case "review_accept", "in_review":
		return "review_accept"
	case "done":
		return "done"
	case "blocked":
		return "blocked"
	case "cancelled":
		return "cancelled"
	default:
		return "clarify"
	}
}

func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	s = strings.TrimLeft(s, "#*-> ")
	r := []rune(s)
	if len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

func shortSHA(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return b
}

func passLabel(ok bool) string {
	if ok {
		return "通过"
	}
	return "未通过"
}

func nonNilSlice[T any](in []T) []T {
	if in == nil {
		return []T{}
	}
	return in
}
