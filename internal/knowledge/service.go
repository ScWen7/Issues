package knowledge

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

const (
	DefaultMaxInjectedItems = 3
	DefaultMaxInjectedRunes = 1200
)

// Service implements the Knowledge Flywheel: triggered progressive disclosure with
// ContextReceipt, on-demand search/read, candidate adoption/dismissal, TTL aging,
// and knowledge_feedback review flagging.
type Service struct {
	store repo.Store
}

// NewService constructs a Knowledge Flywheel service.
func NewService(store repo.Store) *Service {
	return &Service{store: store}
}

// InjectionQuery scopes triggered knowledge recall for a node execution.
type InjectionQuery struct {
	ProjectID    string
	Repo         string
	QueryText    string
	ChangedPaths []string
	Tags         []string
	MaxItems     int
	MaxRunes     int
	TaskID       string
	RunID        string
	AttemptID    string
	NodeKey      string
}

// InjectionBundle contains the bounded progressive prompt hint block and persisted ContextReceipt.
type InjectionBundle struct {
	PromptSection string
	Receipt       domain.ContextReceipt
	Items         []domain.KnowledgeItem
}

// PrepareTriggeredInjection selects only relevant, active, non-expired KnowledgeItems
// matching the current task query or changed paths, enforces strict item & rune budgets,
// persists a ContextReceipt, and renders 1-line actionable hints (empty when 0 matched).
func (s *Service) PrepareTriggeredInjection(ctx context.Context, q InjectionQuery) (InjectionBundle, error) {
	now := time.Now().UTC()
	maxItems := q.MaxItems
	if maxItems <= 0 {
		maxItems = DefaultMaxInjectedItems
	}
	maxRunes := q.MaxRunes
	if maxRunes <= 0 {
		maxRunes = DefaultMaxInjectedRunes
	}

	candidates, err := s.store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{
		ProjectID: q.ProjectID,
		Statuses:  []domain.KnowledgeStatus{domain.KnowledgeStatusActive},
	})
	if err != nil {
		return InjectionBundle{}, err
	}

	type scored struct {
		item  domain.KnowledgeItem
		score int
	}

	hasSignal := strings.TrimSpace(q.QueryText) != "" ||
		len(q.ChangedPaths) > 0 ||
		len(q.Tags) > 0 ||
		strings.TrimSpace(q.Repo) != ""

	var matches []scored
	for _, item := range candidates {
		if item.IsExpired(now) {
			item.Status = domain.KnowledgeStatusNeedsReview
			item.UpdatedAt = now
			_ = s.store.UpdateKnowledgeItem(ctx, item)
			continue
		}
		if !hasSignal {
			continue
		}
		sc := scoreKnowledgeMatch(item, q)
		if sc > 0 {
			matches = append(matches, scored{item: item, score: sc})
		}
	}

	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		return matches[i].item.UpdatedAt.After(matches[j].item.UpdatedAt)
	})

	if len(matches) > maxItems {
		matches = matches[:maxItems]
	}

	selected := make([]domain.KnowledgeItem, 0, len(matches))
	refs := make([]domain.InjectedKnowledgeRef, 0, len(matches))
	for _, m := range matches {
		selected = append(selected, m.item)
		refs = append(refs, domain.InjectedKnowledgeRef{
			KnowledgeItemID: m.item.ID,
			Version:         m.item.Version,
			Title:           m.item.Title,
			Kind:            m.item.Kind,
		})
	}

	receipt := domain.ContextReceipt{
		ID:            uuid.NewString(),
		TaskID:        q.TaskID,
		RunID:         q.RunID,
		AttemptID:     q.AttemptID,
		NodeKey:       q.NodeKey,
		InjectedItems: refs,
		CreatedAt:     now,
	}
	if q.AttemptID != "" {
		if err := s.store.CreateContextReceipt(ctx, receipt); err != nil {
			return InjectionBundle{}, fmt.Errorf("create context receipt: %w", err)
		}
	}

	return InjectionBundle{
		PromptSection: formatTriggeredInjectionBlock(selected, maxRunes),
		Receipt:       receipt,
		Items:         selected,
	}, nil
}

// PrepareInjection is kept as a thin compatibility wrapper around PrepareTriggeredInjection.
func (s *Service) PrepareInjection(
	ctx context.Context,
	projectID, repoName string,
	tags []string,
	taskID, runID, attemptID, nodeKey string,
) (InjectionBundle, error) {
	return s.PrepareTriggeredInjection(ctx, InjectionQuery{
		ProjectID: projectID,
		Repo:      repoName,
		Tags:      tags,
		TaskID:    taskID,
		RunID:     runID,
		AttemptID: attemptID,
		NodeKey:   nodeKey,
	})
}

// SearchItems returns concise matching active knowledge items for on-demand MCP lookup.
func (s *Service) SearchItems(ctx context.Context, projectID, query string, limit int) ([]domain.KnowledgeItem, error) {
	if limit <= 0 {
		limit = 5
	}
	now := time.Now().UTC()
	items, err := s.store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{
		ProjectID: projectID,
		Statuses:  []domain.KnowledgeStatus{domain.KnowledgeStatusActive},
	})
	if err != nil {
		return nil, err
	}
	qLower := strings.ToLower(strings.TrimSpace(query))
	type scored struct {
		item  domain.KnowledgeItem
		score int
	}
	var out []scored
	for _, it := range items {
		if it.IsExpired(now) {
			continue
		}
		if qLower == "" {
			out = append(out, scored{item: it, score: 1})
			continue
		}
		sc := scoreKnowledgeMatch(it, InjectionQuery{QueryText: query})
		if sc == 0 && strings.Contains(strings.ToLower(it.Content), qLower) {
			sc = 1
		}
		if sc > 0 {
			out = append(out, scored{item: it, score: sc})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].item.UpdatedAt.After(out[j].item.UpdatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	res := make([]domain.KnowledgeItem, 0, len(out))
	for _, m := range out {
		res = append(res, m.item)
	}
	return res, nil
}

// GetItem fetches one full KnowledgeItem by ID for progressive on-demand expansion.
func (s *Service) GetItem(ctx context.Context, id string) (domain.KnowledgeItem, error) {
	return s.store.GetKnowledgeItem(ctx, id)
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

func scoreKnowledgeMatch(item domain.KnowledgeItem, q InjectionQuery) int {
	score := 0
	queryLower := strings.ToLower(q.QueryText)
	repoLower := strings.ToLower(strings.TrimSpace(q.Repo))
	itemRepoLower := strings.ToLower(strings.TrimSpace(item.Repo))

	joinedPaths := strings.ToLower(strings.Join(q.ChangedPaths, "\n"))

	// 1. Explicit repo match
	if itemRepoLower != "" {
		if repoLower != "" && itemRepoLower == repoLower {
			score += 3
		}
		if queryLower != "" && strings.Contains(queryLower, itemRepoLower) {
			score += 3
		}
		if joinedPaths != "" && strings.Contains(joinedPaths, itemRepoLower) {
			score += 4
		}
	}

	// 2. Tag / alias triggers against query text, changed paths, or explicit filter tags
	wantTags := make(map[string]bool, len(q.Tags))
	for _, t := range q.Tags {
		wantTags[strings.ToLower(strings.TrimSpace(t))] = true
	}
	for _, tag := range item.Tags {
		tl := strings.ToLower(strings.TrimSpace(tag))
		if len([]rune(tl)) < 2 {
			continue
		}
		if wantTags[tl] {
			score += 4
		}
		if queryLower != "" && strings.Contains(queryLower, tl) {
			score += 3
		}
		if joinedPaths != "" && strings.Contains(joinedPaths, tl) {
			score += 4
		}
	}

	// 3. Meaningful title keyword match against query text
	if queryLower != "" {
		for _, tok := range extractKeywords(item.Title) {
			if strings.Contains(queryLower, tok) {
				score += 2
			}
		}
	}

	return score
}

func extractKeywords(text string) []string {
	lower := strings.ToLower(text)
	parts := strings.FieldsFunc(lower, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_'
	})
	seen := make(map[string]bool)
	var out []string
	for _, p := range parts {
		if len([]rune(p)) < 2 {
			continue
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func formatTriggeredInjectionBlock(items []domain.KnowledgeItem, maxRunes int) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## 本次命中的相关项目经验（按需提示，未命中项已静音；如需全文可调用 `read_knowledge`，发现过时请通过 `knowledge_feedback` 反馈）\n\n")
	for _, it := range items {
		summary := firstSentenceClipped(it.Content, 110)
		line := fmt.Sprintf("- [%s][%s v%d] **%s**：%s", it.Kind, it.ID, it.Version, it.Title, summary)
		if it.EvidenceAnchor != "" {
			line += fmt.Sprintf("（来源：%s）", it.EvidenceAnchor)
		}
		line += "\n"
		if maxRunes > 0 && len([]rune(b.String()))+len([]rune(line)) > maxRunes {
			break
		}
		b.WriteString(line)
	}
	return b.String()
}

func firstSentenceClipped(s string, maxRunes int) string {
	trimmed := strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	runes := []rune(trimmed)
	if len(runes) <= maxRunes {
		return trimmed
	}
	return string(runes[:maxRunes]) + "…"
}
