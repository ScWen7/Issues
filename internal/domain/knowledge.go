package domain

import "time"

// KnowledgeKind classifies reusable team knowledge items.
type KnowledgeKind string

const (
	KnowledgeKindArchitecture     KnowledgeKind = "architecture"
	KnowledgeKindPitfall          KnowledgeKind = "pitfall"
	KnowledgeKindPlanTemplate     KnowledgeKind = "plan_template"
	KnowledgeKindPRDTemplate      KnowledgeKind = "prd_template"
	KnowledgeKindRedlineCandidate KnowledgeKind = "redline_candidate"
)

// KnowledgeStatus tracks the lifecycle and freshness of a KnowledgeItem.
type KnowledgeStatus string

const (
	KnowledgeStatusCandidate   KnowledgeStatus = "candidate"
	KnowledgeStatusActive      KnowledgeStatus = "active"
	KnowledgeStatusNeedsReview KnowledgeStatus = "needs_review"
	KnowledgeStatusDeprecated  KnowledgeStatus = "deprecated"
)

// KnowledgeItem stores scoped, evidence-anchored, TTL-bounded team knowledge.
type KnowledgeItem struct {
	ID                    string          `json:"id"`
	ProjectID             string          `json:"projectId"`
	Repo                  string          `json:"repo,omitempty"`
	Tags                  []string        `json:"tags,omitempty"`
	Kind                  KnowledgeKind   `json:"kind"`
	Title                 string          `json:"title"`
	Content               string          `json:"content"`
	EvidenceAnchor        string          `json:"evidenceAnchor"`
	Confidence            float64         `json:"confidence"`
	TTLDays               int             `json:"ttlDays"`
	Status                KnowledgeStatus `json:"status"`
	NegativeFeedbackCount int             `json:"negativeFeedbackCount"`
	Version               int             `json:"version"`
	ExpiresAt             *time.Time      `json:"expiresAt,omitempty"`
	CreatedAt             time.Time       `json:"createdAt"`
	UpdatedAt             time.Time       `json:"updatedAt"`
}

// IsExpired reports whether this knowledge item has passed its TTL expiration.
func (k KnowledgeItem) IsExpired(now time.Time) bool {
	return k.ExpiresAt != nil && now.After(*k.ExpiresAt)
}

// InjectedKnowledgeRef identifies one KnowledgeItem version injected into an attempt.
type InjectedKnowledgeRef struct {
	KnowledgeItemID string        `json:"knowledgeItemId"`
	Version         int           `json:"version"`
	Title           string        `json:"title"`
	Kind            KnowledgeKind `json:"kind"`
}

// ContextReceipt records which KnowledgeItem versions were forcibly pre-injected
// before a NodeAttempt started.
type ContextReceipt struct {
	ID            string                 `json:"id"`
	TaskID        string                 `json:"taskId"`
	RunID         string                 `json:"runId"`
	AttemptID     string                 `json:"attemptId"`
	NodeKey       string                 `json:"nodeKey"`
	InjectedItems []InjectedKnowledgeRef `json:"injectedItems"`
	CreatedAt     time.Time              `json:"createdAt"`
}

// KnowledgeFeedback is reported by agents or humans when injected knowledge is stale or conflicting.
type KnowledgeFeedback struct {
	KnowledgeItemID string `json:"knowledgeItemId"`
	Reason          string `json:"reason"` // outdated | conflict | irrelevant
	Detail          string `json:"detail,omitempty"`
}
