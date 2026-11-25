package knowledge

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

// Service implements the Knowledge Flywheel: forced pre-injection with ContextReceipt,
// candidate adoption/dismissal, TTL aging, and knowledge_feedback confidence decay.
type Service struct {
	store repo.Store
}

// NewService constructs a Knowledge Flywheel service.
func NewService(store repo.Store) *Service {
	return &Service{store: store}
}

// InjectionBundle contains the formatted prompt block and persisted ContextReceipt.
type InjectionBundle struct {
	PromptSection string
	Receipt       domain.ContextReceipt
	Items         []domain.KnowledgeItem
}

// PrepareInjection selects active, non-expired KnowledgeItems for (projectID, repo, tags),
// persists an immutable ContextReceipt for the NodeAttempt, and renders the forced-injection prompt section.
func (s *Service) PrepareInjection(
	ctx context.Context,
	projectID, repoName string,
	tags []string,
	taskID, runID, attemptID, nodeKey string,
) (InjectionBundle, error) {
	now := time.Now().UTC()
	candidates, err := s.store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{
		ProjectID: projectID,
		Repo:      repoName,
		Tags:      tags,
		Statuses:  []domain.KnowledgeStatus{domain.KnowledgeStatusActive},
	})
	if err != nil {
		return InjectionBundle{}, err
	}

	var active []domain.KnowledgeItem
	var refs []domain.InjectedKnowledgeRef
	for _, item := range candidates {
		if item.IsExpired(now) {
			// Lazily mark expired knowledge as needs_review so stale knowledge ages out.
			item.Status = domain.KnowledgeStatusNeedsReview
			item.UpdatedAt = now
			_ = s.store.UpdateKnowledgeItem(ctx, item)
			continue
		}
		active = append(active, item)
		refs = append(refs, domain.InjectedKnowledgeRef{
			KnowledgeItemID: item.ID,
			Version:         item.Version,
			Title:           item.Title,
			Kind:            item.Kind,
		})
	}

	receipt := domain.ContextReceipt{
		ID:            uuid.NewString(),
		TaskID:        taskID,
		RunID:         runID,
		AttemptID:     attemptID,
		NodeKey:       nodeKey,
		InjectedItems: refs,
		CreatedAt:     now,
	}
	if err := s.store.CreateContextReceipt(ctx, receipt); err != nil {
		return InjectionBundle{}, fmt.Errorf("create context receipt: %w", err)
	}

	return InjectionBundle{
		PromptSection: formatInjectionBlock(active),
		Receipt:       receipt,
		Items:         active,
	}, nil
}

// CreateItem stores a new KnowledgeItem with default TTL and computed ExpiresAt.
func (s *Service) CreateItem(ctx context.Context, item domain.KnowledgeItem) (domain.KnowledgeItem, error) {
	now := time.Now().UTC()
	if item.ID == "" {
		item.ID = uuid.NewString()
	}
	if item.TTLDays <= 0 {
		item.TTLDays = 90
	}
	if item.Confidence <= 0 {
		item.Confidence = 0.85
	}
	if item.Status == "" {
		item.Status = domain.KnowledgeStatusActive
	}
	if item.Version <= 0 {
		item.Version = 1
	}
	exp := now.Add(time.Duration(item.TTLDays) * 24 * time.Hour)
	item.ExpiresAt = &exp
	item.CreatedAt = now
	item.UpdatedAt = now
	if err := s.store.CreateKnowledgeItem(ctx, item); err != nil {
		return domain.KnowledgeItem{}, err
	}
	return item, nil
}

// AdoptCandidate promotes a distilled candidate into active project knowledge.
func (s *Service) AdoptCandidate(ctx context.Context, id string) (domain.KnowledgeItem, error) {
	item, err := s.store.GetKnowledgeItem(ctx, id)
	if err != nil {
		return domain.KnowledgeItem{}, err
	}
	now := time.Now().UTC()
	item.Status = domain.KnowledgeStatusActive
	if item.TTLDays <= 0 {
		item.TTLDays = 90
	}
	exp := now.Add(time.Duration(item.TTLDays) * 24 * time.Hour)
	item.ExpiresAt = &exp
	item.UpdatedAt = now
	if err := s.store.UpdateKnowledgeItem(ctx, item); err != nil {
		return domain.KnowledgeItem{}, err
	}
	return item, nil
}

// DismissCandidate marks a distilled candidate as deprecated.
func (s *Service) DismissCandidate(ctx context.Context, id string) (domain.KnowledgeItem, error) {
	item, err := s.store.GetKnowledgeItem(ctx, id)
	if err != nil {
		return domain.KnowledgeItem{}, err
	}
	item.Status = domain.KnowledgeStatusDeprecated
	item.UpdatedAt = time.Now().UTC()
	if err := s.store.UpdateKnowledgeItem(ctx, item); err != nil {
		return domain.KnowledgeItem{}, err
	}
	return item, nil
}

// ApplyFeedback decays confidence and flags outdated/conflicting knowledge for review.
func (s *Service) ApplyFeedback(ctx context.Context, fb domain.KnowledgeFeedback) (domain.KnowledgeItem, error) {
	item, err := s.store.GetKnowledgeItem(ctx, fb.KnowledgeItemID)
	if err != nil {
		return domain.KnowledgeItem{}, err
	}
	item.NegativeFeedbackCount++
	item.Confidence -= 0.25
	if item.Confidence < 0.1 {
		item.Confidence = 0.1
	}
	if fb.Reason == "outdated" || fb.Reason == "conflict" || item.NegativeFeedbackCount >= 2 {
		item.Status = domain.KnowledgeStatusNeedsReview
	}
	item.UpdatedAt = time.Now().UTC()
	if err := s.store.UpdateKnowledgeItem(ctx, item); err != nil {
		return domain.KnowledgeItem{}, err
	}
	return item, nil
}

func formatInjectionBlock(items []domain.KnowledgeItem) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## 平台前置强注入知识（请优先遵循；若发现与代码冲突请通过 Gate knowledge_feedback 上报）\n\n")
	for _, it := range items {
		fmt.Fprintf(&b, "- [%s][%s v%d] **%s**：%s", it.Kind, it.ID, it.Version, it.Title, it.Content)
		if it.EvidenceAnchor != "" {
			fmt.Fprintf(&b, "（证据：%s）", it.EvidenceAnchor)
		}
		b.WriteString("\n")
	}
	return b.String()
}
