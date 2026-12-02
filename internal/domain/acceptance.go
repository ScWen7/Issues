package domain

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// DecisionQuestion represents a structured choice or open question in a HumanGate.
type DecisionQuestion struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"` // choice | open
	Prompt      string   `json:"prompt"`
	Required    bool     `json:"required"`
	Options     []string `json:"options,omitempty"`
	Recommended string   `json:"recommended,omitempty"`
	Answer      string   `json:"answer,omitempty"`
}

// HumanGateStatus represents the state of a human decision card.
type HumanGateStatus string

const (
	HumanGatePending   HumanGateStatus = "pending"
	HumanGateResolved  HumanGateStatus = "resolved"
	HumanGateCancelled HumanGateStatus = "cancelled"
)

// HumanGate pauses workflow progress until a human resolves structured questions.
type HumanGate struct {
	ID                string             `json:"id"`
	TaskID            string             `json:"taskId"`
	RunID             string             `json:"runId"`
	NodeKey           string             `json:"nodeKey"`
	AttemptID         string             `json:"attemptId,omitempty"`
	Title             string             `json:"title"`
	Summary           string             `json:"summary,omitempty"`
	Questions         []DecisionQuestion `json:"questions"`
	Status            HumanGateStatus    `json:"status"`
	ResolvesAgreement bool               `json:"resolvesAgreement"`
	CreatedAt         time.Time          `json:"createdAt"`
	ResolvedAt        *time.Time         `json:"resolvedAt,omitempty"`
	ResolvedBy        string             `json:"resolvedBy,omitempty"`
}

// ACVerificationStatus tracks whether each AC has fresh verification evidence.
type ACVerificationStatus string

const (
	ACStatusVerified            ACVerificationStatus = "verified"
	ACStatusPendingVerification ACVerificationStatus = "pending_verification"
	ACStatusFailed              ACVerificationStatus = "failed"
	ACStatusStale               ACVerificationStatus = "stale"
)

// ACPackageVerification preserves the latest conclusion from one work package.
type ACPackageVerification struct {
	PlanNodeKey   string               `json:"planNodeKey,omitempty"`
	PlanNodeTitle string               `json:"planNodeTitle,omitempty"`
	RepoKey       string               `json:"repoKey,omitempty"`
	Status        ACVerificationStatus `json:"status,omitempty"`
	Evidence      string               `json:"evidence,omitempty"`
}

// ACVerificationItem links an acceptance criterion to its verification status and evidence.
type ACVerificationItem struct {
	ACID              string                  `json:"acId"`
	Text              string                  `json:"text"`
	Status            ACVerificationStatus    `json:"status"`
	Evidence          string                  `json:"evidence,omitempty"`
	VerifiedInVersion int                     `json:"verifiedInVersion,omitempty"`
	PackageResults    []ACPackageVerification `json:"packageResults,omitempty"`
}

// SecurityRedlineCheck records one security redline verification item in Review.
type SecurityRedlineCheck struct {
	RuleID  string `json:"ruleId"`
	Name    string `json:"name"`
	Passed  bool   `json:"passed"`
	Details string `json:"details,omitempty"`
}

// WaivedReviewRecord captures an auditable human waiver of an AI review rework decision,
// preserving the original blocking issues, operator reason, and bound evidence snapshot.
type WaivedReviewRecord struct {
	PlanNodeKey         string    `json:"planNodeKey,omitempty"`
	PlanNodeTitle       string    `json:"planNodeTitle,omitempty"`
	StepKey             string    `json:"stepKey"`
	StepName            string    `json:"stepName,omitempty"`
	WaivedAttemptID     string    `json:"waivedAttemptId"`
	WaivedAttemptNumber int       `json:"waivedAttemptNumber,omitempty"`
	DecisionMode        string    `json:"decisionMode,omitempty"` // accept_non_blocking | waive
	Reason              string    `json:"reason"`
	WaivedBy            string    `json:"waivedBy,omitempty"`
	WaivedAt            time.Time `json:"waivedAt"`
	BlockingIssues      []string  `json:"blockingIssues,omitempty"`
	HeadCommit          string    `json:"headCommit,omitempty"`
	AgreementVersion    int       `json:"agreementVersion,omitempty"`
}

// DeliveryReceipt is an immutable delivery summary bound to (AgreementVersion, HeadCommit)
// plus a verifiable version and experience entry for business acceptance.
type DeliveryReceipt struct {
	ID                 string                 `json:"id"`
	TaskID             string                 `json:"taskId"`
	RunID              string                 `json:"runId"`
	AttemptID          string                 `json:"attemptId,omitempty"`
	AgreementVersion   int                    `json:"agreementVersion"`
	HeadCommit         string                 `json:"headCommit,omitempty"`
	VerifiableVersion  string                 `json:"verifiableVersion"`
	ExperienceEntry    string                 `json:"experienceEntry"`
	ReviewSummary      string                 `json:"reviewSummary"`
	ChangeScope        []string               `json:"changeScope,omitempty"`
	CheckerResultsJSON string                 `json:"checkerResultsJson,omitempty"`
	CheckerPassed      bool                   `json:"checkerPassed"`
	ACCoverage         []ACVerificationItem   `json:"acCoverage,omitempty"`
	SecurityChecks     []SecurityRedlineCheck `json:"securityChecks,omitempty"`
	FoundButUntouched  []string               `json:"foundButUntouched,omitempty"`
	ManualConfirmItems []string               `json:"manualConfirmItems,omitempty"`
	WaivedReviews      []WaivedReviewRecord   `json:"waivedReviews,omitempty"`
	RepoSnapshots      map[string]string      `json:"repoSnapshots,omitempty"`
	Stale              bool                   `json:"stale"`
	StaleReason        string                 `json:"staleReason,omitempty"`
	CreatedAt          time.Time              `json:"createdAt"`
}

// SameSnapshotContent compares the tested Git trees. Bare legacy references
// require exact equality until a workspace can resolve their tree.
func SameSnapshotContent(a, b string) bool {
	if a == b {
		return true
	}
	_, aTree, _ := strings.Cut(a, ":")
	_, bTree, _ := strings.Cut(b, ":")
	return aTree != "" && aTree == bTree
}

func (r DeliveryReceipt) CommitChecks() []CommitCheck {
	var report struct {
		CommitChecks []CommitCheck `json:"commitChecks"`
	}
	_ = json.Unmarshal([]byte(r.CheckerResultsJSON), &report)
	return report.CommitChecks
}

// EvaluateRepoSnapshotsStale compares all repository snapshots recorded in the receipt against live
// repository snapshots and reports any primary or secondary repository drift.
func (r DeliveryReceipt) EvaluateRepoSnapshotsStale(current map[string]string) (bool, string) {
	for _, check := range r.CommitChecks() {
		if check.RepoKey != "" && !check.Matches(current[check.RepoKey]) {
			return true, check.DriftReason()
		}
	}
	if len(r.RepoSnapshots) == 0 {
		return false, ""
	}
	// Collect and sort keys deterministically without extra imports beyond fmt/sort? Keep domain minimal.
	keys := make([]string, 0, len(r.RepoSnapshots))
	for k := range r.RepoSnapshots {
		keys = append(keys, k)
	}
	for i := 0; i < len(keys); i++ {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	for _, repoKey := range keys {
		recorded := r.RepoSnapshots[repoKey]
		if recorded == "" {
			continue
		}
		live, ok := current[repoKey]
		if !ok || live == "" {
			return true, fmt.Sprintf("仓库 %s 当前代码快照无法读取或工作区不可用，请检查工作区并重新验证后再验收", repoKey)
		}
		if SameSnapshotContent(live, recorded) {
			continue
		}
		return true, fmt.Sprintf("仓库 %s 检测到代码变更（回执快照 %s，当前 %s），请重跑验证或刷新证据后再验收",
			repoKey, formatCommitSnapshotShort(recorded), formatCommitSnapshotShort(live))
	}
	return false, ""
}

// EvaluateStale checks whether this DeliveryReceipt is outdated relative to current
// (agreementVersion, headCommit) or missing newly added ACs.
func (r DeliveryReceipt) EvaluateStale(currentAgreementVersion int, currentHeadCommit string) (bool, string) {
	if r.Stale {
		if r.StaleReason == "" {
			return true, "回执已过期，请重新验证"
		}
		return true, r.StaleReason
	}
	if currentAgreementVersion > 0 && r.AgreementVersion < currentAgreementVersion {
		return true, fmt.Sprintf("回执基于旧口径 v%d（当前 v%d），请补齐最新口径证据后再验收", r.AgreementVersion, currentAgreementVersion)
	}
	for _, check := range r.CommitChecks() {
		if check.RepoKey == "" && !check.Matches(currentHeadCommit) {
			return true, check.DriftReason()
		}
	}
	if currentHeadCommit != "" && r.HeadCommit != "" && !SameSnapshotContent(r.HeadCommit, currentHeadCommit) {
		return true, fmt.Sprintf("回执基于旧代码快照 %s（当前 %s），检测到代码变更，请重跑审查补齐证据后再验收",
			formatCommitSnapshotShort(r.HeadCommit), formatCommitSnapshotShort(currentHeadCommit))
	}
	return false, ""
}

func formatCommitSnapshotShort(token string) string {
	for i := 0; i < len(token); i++ {
		if token[i] == ':' {
			head := token[:i]
			tree := token[i+1:]
			if len(head) > 8 {
				head = head[:8]
			}
			if len(tree) > 7 {
				tree = tree[:7]
			}
			return head + "+" + tree
		}
	}
	if len(token) > 8 {
		return token[:8]
	}
	return token
}

// CanAccept enforces Invariant 4 & 5: stale receipts, failed deterministic checks,
// or unverified ACs cannot pass acceptance.
func (r DeliveryReceipt) CanAccept(task Task, currentHeadCommit string) (bool, string) {
	return r.CanAcceptWithConfirmations(task, currentHeadCommit, nil, nil)
}

func (r DeliveryReceipt) CanAcceptWithConfirmations(task Task, currentHeadCommit string, confirmedACIDs, confirmedManualItems map[string]bool) (bool, string) {
	if stale, reason := r.EvaluateStale(task.AgreementVersion, currentHeadCommit); stale {
		return false, reason
	}
	if !r.CheckerPassed {
		return false, "确定性机器自检未通过，不允许直接验收通过"
	}
	unconfirmed := map[string]bool{}
	for _, ac := range task.Agreement.ACs {
		unconfirmed[ac.ID] = !ac.Confirmed
	}
	covered := make(map[string]ACVerificationItem, len(r.ACCoverage))
	for _, item := range r.ACCoverage {
		covered[item.ACID] = item
		if !unconfirmed[item.ACID] && item.Status != ACStatusVerified && !(item.Status == ACStatusPendingVerification && confirmedACIDs[item.ACID]) {
			return false, fmt.Sprintf("AC %s 当前状态为 %s，需补齐最新验证证据后才允许验收通过", item.ACID, item.Status)
		}
	}
	for _, ac := range task.Agreement.ACs {
		if _, ok := covered[ac.ID]; ac.Confirmed && !ok {
			return false, fmt.Sprintf("新增或变更的 AC %s（%s）尚未验证，请补齐证据后再验收", ac.ID, ac.Text)
		}
	}
	for _, item := range r.ManualConfirmItems {
		if key := strings.TrimSpace(item); key != "" && !confirmedManualItems[key] {
			return false, fmt.Sprintf("人工核对项尚未确认：%s", key)
		}
	}
	return true, ""
}

// AcceptanceOutcome is the explicit business verdict on a DeliveryReceipt.
type AcceptanceOutcome string

const (
	AcceptanceOutcomeAccepted AcceptanceOutcome = "accepted"
	AcceptanceOutcomeRejected AcceptanceOutcome = "rejected"
)

// AcceptanceDecision records a human business acceptance or rejection with rework reason.
type AcceptanceDecision struct {
	DecidedByUserID      string            `json:"decidedByUserId,omitempty"`
	ConfirmedACIDs       []string          `json:"confirmedAcIds,omitempty"`
	ConfirmedManualItems []string          `json:"confirmedManualItems,omitempty"`
	ID                   string            `json:"id"`
	TaskID               string            `json:"taskId"`
	RunID                string            `json:"runId"`
	DeliveryReceiptID    string            `json:"deliveryReceiptId"`
	AgreementVersion     int               `json:"agreementVersion"`
	HeadCommit           string            `json:"headCommit,omitempty"`
	Outcome              AcceptanceOutcome `json:"outcome"`
	Reason               string            `json:"reason,omitempty"`
	TargetReworkNode     string            `json:"targetReworkNode,omitempty"`
	DecidedBy            string            `json:"decidedBy,omitempty"`
	CreatedAt            time.Time         `json:"createdAt"`
}
