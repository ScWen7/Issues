package domain

import (
	"fmt"
	"strings"
	"time"
)

// KnowledgeKind classifies reusable team knowledge items.
type KnowledgeKind string

const (
	KnowledgeKindProduct    KnowledgeKind = "product"
	KnowledgeKindSolution   KnowledgeKind = "solution"
	KnowledgeKindTechnical  KnowledgeKind = "technical"
	KnowledgeKindConvention KnowledgeKind = "convention"
	KnowledgeKindPitfall    KnowledgeKind = "pitfall"
	KnowledgeKindReference  KnowledgeKind = "reference"
)

func KnowledgeKinds() []KnowledgeKind {
	return []KnowledgeKind{KnowledgeKindProduct, KnowledgeKindSolution, KnowledgeKindTechnical, KnowledgeKindConvention, KnowledgeKindPitfall, KnowledgeKindReference}
}

func NormalizeKnowledgeKind(raw string) KnowledgeKind {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "architecture":
		return KnowledgeKindTechnical
	case "plan_template", "prd_template", "runbook":
		return KnowledgeKindReference
	case "redline_candidate":
		return KnowledgeKindConvention
	case "lesson":
		return KnowledgeKindPitfall
	default:
		return KnowledgeKind(strings.ToLower(strings.TrimSpace(raw)))
	}
}

func ValidateKnowledgeKind(kind KnowledgeKind) error {
	switch kind {
	case KnowledgeKindProduct, KnowledgeKindSolution, KnowledgeKindTechnical, KnowledgeKindConvention, KnowledgeKindPitfall, KnowledgeKindReference:
		return nil
	default:
		return fmt.Errorf("invalid knowledge kind %q", kind)
	}
}

// KnowledgeStatus tracks the lifecycle and freshness of a KnowledgeItem.
type KnowledgeStatus string

const (
	KnowledgeStatusCandidate   KnowledgeStatus = "candidate"
	KnowledgeStatusRejected    KnowledgeStatus = "rejected"
	KnowledgeStatusActive      KnowledgeStatus = "active"
	KnowledgeStatusNeedsReview KnowledgeStatus = "needs_review"
	KnowledgeStatusDeprecated  KnowledgeStatus = "deprecated"
)

// KnowledgeItem stores scoped, evidence-anchored, TTL-bounded team knowledge.
type KnowledgeItem struct {
	ID                    string          `json:"id"`
	ProjectID             string          `json:"projectId"`
	SourceType            string          `json:"sourceType"`
	SourceTaskID          string          `json:"sourceTaskId,omitempty"`
	SourceRunID           string          `json:"sourceRunId,omitempty"`
	PromotedRuleAssetID   string          `json:"promotedRuleAssetId,omitempty"`
	FlagReason            string          `json:"flagReason,omitempty"`
	ReviewedAt            *time.Time      `json:"reviewedAt,omitempty"`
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

func (k KnowledgeItem) Scope() string {
	if k.ProjectID == "" {
		return "team"
	}
	return "project"
}

// KnowledgeSummary is the catalog projection shared by all search entry points.
type KnowledgeSummary struct {
	ID             string        `json:"id"`
	Title          string        `json:"title"`
	Kind           KnowledgeKind `json:"kind"`
	Scope          string        `json:"scope"`
	Tags           []string      `json:"tags"`
	EvidenceAnchor string        `json:"evidenceAnchor"`
	Version        int           `json:"version"`
}

func (k KnowledgeItem) Summary() KnowledgeSummary {
	tags := k.Tags
	if tags == nil {
		tags = []string{}
	}
	return KnowledgeSummary{ID: k.ID, Title: k.Title, Kind: k.Kind, Scope: k.Scope(), Tags: tags, EvidenceAnchor: k.EvidenceAnchor, Version: k.Version}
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

// ContextReceipt records an attempt’s knowledge access. InjectedItems preserves historical receipts.
type ContextReceipt struct {
	ID              string                 `json:"id"`
	TaskID          string                 `json:"taskId"`
	RunID           string                 `json:"runId"`
	AttemptID       string                 `json:"attemptId"`
	NodeKey         string                 `json:"nodeKey"`
	InjectedItems   []InjectedKnowledgeRef `json:"injectedItems"`
	SearchedQueries []KnowledgeSearchRef   `json:"searchedQueries"`
	ReadItems       []KnowledgeReadRef     `json:"readItems"`
	FlaggedItems    []KnowledgeFlagRef     `json:"flaggedItems"`
	CreatedAt       time.Time              `json:"createdAt"`
}

// KnowledgeFeedback is reported by agents or humans when knowledge is stale or conflicting.
type KnowledgeFeedback struct {
	KnowledgeItemID string `json:"knowledgeItemId"`
	Reason          string `json:"reason"` // outdated | conflict | irrelevant
	Detail          string `json:"detail,omitempty"`
}

type KnowledgeSearchRef struct {
	Query    string `json:"query"`
	HitCount int    `json:"hitCount"`
}
type KnowledgeReadRef struct {
	KnowledgeItemID string        `json:"knowledgeItemId"`
	Version         int           `json:"version"`
	Title           string        `json:"title"`
	Kind            KnowledgeKind `json:"kind"`
	Scope           string        `json:"scope"`
}
type KnowledgeFlagRef struct {
	Source          string `json:"source,omitempty"`
	KnowledgeItemID string `json:"knowledgeItemId"`
	Reason          string `json:"reason"`
	Detail          string `json:"detail,omitempty"`
}
type KnowledgeAccessLog struct {
	ID               string    `json:"id"`
	ProjectID        string    `json:"projectId"`
	TaskID           string    `json:"taskId,omitempty"`
	RunID            string    `json:"runId,omitempty"`
	AttemptID        string    `json:"attemptId,omitempty"`
	SessionID        string    `json:"sessionId,omitempty"`
	NodeKey          string    `json:"nodeKey,omitempty"`
	Actor            string    `json:"actor"`
	Action           string    `json:"action"`
	Query            string    `json:"query,omitempty"`
	KnowledgeItemID  string    `json:"knowledgeItemId,omitempty"`
	KnowledgeVersion int       `json:"knowledgeVersion,omitempty"`
	HitCount         int       `json:"hitCount"`
	Reason           string    `json:"reason,omitempty"`
	CreatedAt        time.Time `json:"createdAt"`
}
