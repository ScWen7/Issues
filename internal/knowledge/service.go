package knowledge

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/google/uuid"
)

var (
	ErrInvalid       = errors.New("invalid knowledge input")
	ErrInvalidState  = errors.New("invalid knowledge state")
	ErrNotAccessible = errors.New("knowledge is not accessible")
)

type Service struct{ store repo.Store }

func NewService(store repo.Store) *Service { return &Service{store: store} }

// Patch distinguishes omitted fields from deliberately empty values.
type Patch struct {
	ProjectID      *string               `json:"projectId"`
	Kind           *domain.KnowledgeKind `json:"kind"`
	Title          *string               `json:"title"`
	Content        *string               `json:"content"`
	Tags           *[]string             `json:"tags"`
	EvidenceAnchor *string               `json:"evidenceAnchor"`
	TTLDays        *int                  `json:"ttlDays"`
}

// ExpireStaleItems refreshes the project and team library, or every project when projectID is empty.
func (s *Service) ExpireStaleItems(ctx context.Context, projectID string) error {
	filter := repo.KnowledgeFilter{Statuses: []domain.KnowledgeStatus{domain.KnowledgeStatusActive}}
	if projectID != "" {
		filter.Scope, filter.ProjectID = "effective", projectID
	}
	items, err := s.store.ListKnowledgeItems(ctx, filter)
	if err != nil {
		return err
	}
	return s.expireItems(ctx, items, time.Now().UTC())
}

func (s *Service) EffectiveItems(ctx context.Context, projectID string) ([]domain.KnowledgeItem, error) {
	items, err := s.store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{Scope: "effective", ProjectID: projectID, Statuses: []domain.KnowledgeStatus{domain.KnowledgeStatusActive}})
	if err != nil {
		return nil, err
	}
	if err := s.expireItems(ctx, items, time.Now().UTC()); err != nil {
		return nil, err
	}
	out := make([]domain.KnowledgeItem, 0, len(items))
	for _, item := range items {
		if item.Status == domain.KnowledgeStatusActive && (item.ProjectID == "" || item.ProjectID == projectID) {
			out = append(out, item)
		}
	}
	return out, nil
}

// Recheck expired rows under lock so a concurrent review or edit is preserved.
func (s *Service) expireItems(ctx context.Context, items []domain.KnowledgeItem, now time.Time) error {
	var expired []int
	for i, item := range items {
		if item.Status == domain.KnowledgeStatusActive && item.IsExpired(now) {
			expired = append(expired, i)
		}
	}
	if len(expired) == 0 {
		return nil
	}
	sort.Slice(expired, func(i, j int) bool { return items[expired[i]].ID < items[expired[j]].ID })
	return s.store.WithTransaction(ctx, func(tx repo.Store) error {
		for _, i := range expired {
			current, err := tx.GetKnowledgeItem(ctx, items[i].ID)
			if err != nil {
				return err
			}
			if current.Status == domain.KnowledgeStatusActive && current.IsExpired(now) {
				current.Status = domain.KnowledgeStatusNeedsReview
				current.FlagReason = "超过有效期，待人工复核"
				current.UpdatedAt = now
				if err := tx.UpdateKnowledgeItem(ctx, current); err != nil {
					return err
				}
			}
			items[i] = current
		}
		return nil
	})
}

func (s *Service) SearchEffective(ctx context.Context, projectID, query string, kind domain.KnowledgeKind, limit int) ([]domain.KnowledgeItem, error) {
	if kind != "" {
		kind = domain.NormalizeKnowledgeKind(string(kind))
		if err := domain.ValidateKnowledgeKind(kind); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	}
	items, err := s.EffectiveItems(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return SearchCatalog(items, projectID, query, kind, limit), nil
}
func (s *Service) ReadEffective(ctx context.Context, projectID, id string) (domain.KnowledgeItem, error) {
	item, err := s.store.GetKnowledgeItem(ctx, id)
	if err != nil {
		return item, err
	}
	if (item.ProjectID != "" && item.ProjectID != projectID) || item.Status != domain.KnowledgeStatusActive {
		return domain.KnowledgeItem{}, ErrNotAccessible
	}
	item, err = s.RefreshItemExpiry(ctx, item)
	if err != nil {
		return domain.KnowledgeItem{}, err
	}
	if item.Status != domain.KnowledgeStatusActive || (item.ProjectID != "" && item.ProjectID != projectID) {
		return domain.KnowledgeItem{}, ErrNotAccessible
	}
	return item, nil
}

func (s *Service) RefreshItemExpiry(ctx context.Context, item domain.KnowledgeItem) (domain.KnowledgeItem, error) {
	items := []domain.KnowledgeItem{item}
	err := s.expireItems(ctx, items, time.Now().UTC())
	return items[0], err
}

type SearchResult struct {
	domain.KnowledgeSummary
	MatchedFields []string `json:"matchedFields"`
}
type match struct {
	item   domain.KnowledgeItem
	score  int
	direct bool
	fields []string
}

var (
	asciiTitleWord = regexp.MustCompile(`[a-z0-9]{2,}`)
	queryStopWords = regexp.MustCompile(`为什么|如何|怎么|怎样|什么|哪些|是否|可以|应该|需要|问题|情况|时候|处理|解决|方式|方法|一下|关于|我们|项目|这个|那个`)
)

// Split at question words and punctuation so adjacent fragments never form a pair.
func queryBigrams(query string) map[string]struct{} {
	pairs := make(map[string]struct{})
	var prev rune
	for _, r := range queryStopWords.ReplaceAllString(query, " ") {
		if !unicode.Is(unicode.Han, r) {
			prev = 0
			continue
		}
		if prev != 0 {
			pairs[string([]rune{prev, r})] = struct{}{}
		}
		prev = r
	}
	return pairs
}

func searchMatches(items []domain.KnowledgeItem, projectID, query string, kind domain.KnowledgeKind, limit int) []match {
	query = strings.ToLower(strings.TrimSpace(query))
	tokens := strings.FieldsFunc(query, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' })
	// Mixed terms such as “调整Nginx超时” contain no whitespace at script boundaries.
	for _, token := range tokens {
		if strings.ContainsFunc(token, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
			tokens = append(tokens, asciiTitleWord.FindAllString(token, -1)...)
		}
	}
	pairs := queryBigrams(query)
	matches := make([]match, 0)
	kind = domain.NormalizeKnowledgeKind(string(kind))
	for _, item := range items {
		if (item.ProjectID != "" && item.ProjectID != projectID) || item.Status != domain.KnowledgeStatusActive || (kind != "" && item.Kind != kind) {
			continue
		}
		m := match{item: item, fields: []string{}}
		fields := []struct {
			name, value        string
			weight, pairWeight int
		}{{"title", item.Title, 8, 4}, {"tags", strings.Join(item.Tags, " "), 5, 3}, {"evidenceAnchor", item.EvidenceAnchor, 3, 2}, {"content", item.Content, 1, 1}}
		for _, field := range fields {
			value := strings.ToLower(field.value)
			score := 0
			if query != "" && strings.Contains(value, query) {
				score += field.weight * 2
			}
			for _, token := range tokens {
				if strings.Contains(value, token) {
					score += field.weight
				}
			}
			switch field.name {
			case "title":
				for _, word := range asciiTitleWord.FindAllString(value, -1) {
					if strings.Contains(query, word) {
						score += 8
						break
					}
				}
			case "tags":
				for _, tag := range item.Tags {
					tag = strings.ToLower(strings.TrimSpace(tag))
					if utf8.RuneCountInString(tag) >= 2 && strings.Contains(query, tag) {
						score += 10
						break
					}
				}
			}
			if score > 0 {
				m.direct = true
			}
			hits := 0
			for pair := range pairs {
				if strings.Contains(value, pair) {
					hits++
				}
			}
			if field.name != "content" || hits >= 2 || len(m.fields) > 0 {
				score += hits * field.pairWeight
				if hits >= 2 && hits == len(pairs) {
					score += field.weight
				}
			}
			if score > 0 {
				m.score += score
				m.fields = append(m.fields, field.name)
			}
		}
		if query == "" || m.score > 0 {
			matches = append(matches, m)
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		a, b := matches[i], matches[j]
		if a.direct != b.direct {
			return a.direct
		}
		if a.score != b.score {
			return a.score > b.score
		}
		if (a.item.ProjectID != "") != (b.item.ProjectID != "") {
			return a.item.ProjectID != ""
		}
		if !a.item.UpdatedAt.Equal(b.item.UpdatedAt) {
			return a.item.UpdatedAt.After(b.item.UpdatedAt)
		}
		return a.item.ID < b.item.ID
	})
	if limit <= 0 {
		limit = 5
	}
	if len(matches) > limit {
		matches = matches[:limit]
	}
	return matches
}

// SearchCatalog uses the same visibility and ranking for a frozen MCP catalog.
func SearchCatalog(items []domain.KnowledgeItem, projectID, query string, kind domain.KnowledgeKind, limit int) []domain.KnowledgeItem {
	matches := searchMatches(items, projectID, query, kind, limit)
	out := make([]domain.KnowledgeItem, 0, len(matches))
	for _, m := range matches {
		out = append(out, m.item)
	}
	return out
}
func (s *Service) TrialSearch(ctx context.Context, projectID, query string, kind domain.KnowledgeKind, limit int) ([]SearchResult, error) {
	if kind != "" {
		kind = domain.NormalizeKnowledgeKind(string(kind))
		if err := domain.ValidateKnowledgeKind(kind); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
	}
	items, err := s.EffectiveItems(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]SearchResult, 0)
	for _, m := range searchMatches(items, projectID, query, kind, limit) {
		it := m.item
		out = append(out, SearchResult{KnowledgeSummary: it.Summary(), MatchedFields: m.fields})
	}
	return out, nil
}
func (s *Service) GetItem(ctx context.Context, id string) (domain.KnowledgeItem, error) {
	return s.store.GetKnowledgeItem(ctx, id)
}

func validate(item *domain.KnowledgeItem) error {
	item.Kind = domain.NormalizeKnowledgeKind(string(item.Kind))
	if err := domain.ValidateKnowledgeKind(item.Kind); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if strings.TrimSpace(item.Title) == "" || strings.TrimSpace(item.Content) == "" {
		return fmt.Errorf("%w: title and content are required", ErrInvalid)
	}
	if item.TTLDays < 0 {
		return fmt.Errorf("%w: ttlDays must be positive", ErrInvalid)
	}
	return nil
}
func refresh(item *domain.KnowledgeItem) {
	now := time.Now().UTC()
	if item.TTLDays <= 0 {
		item.TTLDays = 90
	}
	expiry := now.AddDate(0, 0, item.TTLDays)
	item.ExpiresAt = &expiry
	item.ReviewedAt = &now
	item.FlagReason = ""
	item.UpdatedAt = now
}

func (s *Service) CreateItem(ctx context.Context, item domain.KnowledgeItem) (domain.KnowledgeItem, error) {
	if item.SourceType == "" || item.SourceType == "human" {
		item.Status = domain.KnowledgeStatusActive
	}
	result, _, err := s.createItem(ctx, item)
	return result, err
}

func (s *Service) CreateCandidate(ctx context.Context, item domain.KnowledgeItem) (domain.KnowledgeItem, error) {
	result, _, err := s.CreateCandidateWithStatus(ctx, item)
	return result, err
}

func (s *Service) CreateCandidateWithStatus(ctx context.Context, item domain.KnowledgeItem) (domain.KnowledgeItem, bool, error) {
	item.Status = domain.KnowledgeStatusCandidate
	return s.createItem(ctx, item)
}

func (s *Service) createItem(ctx context.Context, item domain.KnowledgeItem) (domain.KnowledgeItem, bool, error) {
	if err := validate(&item); err != nil {
		return domain.KnowledgeItem{}, false, err
	}
	if item.SourceType == "" {
		item.SourceType = "human"
	}
	switch item.SourceType {
	case "human", "seed", "task_feedback":
	case "distill", "copilot":
		item.Status = domain.KnowledgeStatusCandidate
	default:
		return domain.KnowledgeItem{}, false, fmt.Errorf("%w: unknown sourceType", ErrInvalid)
	}
	if item.Status == "" {
		item.Status = domain.KnowledgeStatusActive
	}
	switch item.Status {
	case domain.KnowledgeStatusCandidate, domain.KnowledgeStatusActive:
	default:
		return domain.KnowledgeItem{}, false, ErrInvalidState
	}
	if item.ID == "" {
		item.ID = uuid.NewString()
	}
	if item.Version <= 0 {
		item.Version = 1
	}
	if item.Confidence <= 0 {
		item.Confidence = .85
	}
	refresh(&item)
	item.CreatedAt = item.UpdatedAt
	if item.Status == domain.KnowledgeStatusCandidate {
		item.ReviewedAt = nil
	}
	if err := s.store.CreateKnowledgeItem(ctx, item); err != nil {
		var existing interface{ ExistingKnowledgeItem() domain.KnowledgeItem }
		if errors.As(err, &existing) {
			return existing.ExistingKnowledgeItem(), false, nil
		}
		return domain.KnowledgeItem{}, false, err
	}
	return item, true, nil
}
func applyPatch(item *domain.KnowledgeItem, p Patch) error {
	oldTitle, oldContent := item.Title, item.Content
	if p.ProjectID != nil {
		item.ProjectID = *p.ProjectID
	}
	if p.Kind != nil {
		item.Kind = *p.Kind
	}
	if p.Title != nil {
		item.Title = *p.Title
	}
	if p.Content != nil {
		item.Content = *p.Content
	}
	if p.Tags != nil {
		item.Tags = *p.Tags
	}
	if p.EvidenceAnchor != nil {
		item.EvidenceAnchor = *p.EvidenceAnchor
	}
	if p.TTLDays != nil {
		item.TTLDays = *p.TTLDays
	}
	if err := validate(item); err != nil {
		return err
	}
	if oldTitle != item.Title || oldContent != item.Content {
		item.Version++
	}
	item.UpdatedAt = time.Now().UTC()
	if p.TTLDays != nil {
		if item.TTLDays == 0 {
			item.TTLDays = 90
		}
		exp := item.UpdatedAt.AddDate(0, 0, item.TTLDays)
		item.ExpiresAt = &exp
	}
	return nil
}

// mutate locks the current row and commits its state change together.
func (s *Service) mutate(ctx context.Context, id string, change func(*domain.KnowledgeItem, repo.Store) error) (domain.KnowledgeItem, error) {
	var item domain.KnowledgeItem
	err := s.store.WithTransaction(ctx, func(store repo.Store) error {
		var err error
		item, err = store.GetKnowledgeItem(ctx, id)
		if err != nil {
			return err
		}
		if err = change(&item, store); err != nil {
			return err
		}
		return store.UpdateKnowledgeItem(ctx, item)
	})
	if err != nil {
		return domain.KnowledgeItem{}, err
	}
	return item, nil
}
func (s *Service) UpdateItem(ctx context.Context, id string, p Patch) (domain.KnowledgeItem, error) {
	return s.mutate(ctx, id, func(item *domain.KnowledgeItem, _ repo.Store) error { return applyPatch(item, p) })
}
func (s *Service) AdoptCandidate(ctx context.Context, id string, patches ...Patch) (domain.KnowledgeItem, error) {
	return s.mutate(ctx, id, func(item *domain.KnowledgeItem, _ repo.Store) error {
		if item.Status != domain.KnowledgeStatusCandidate {
			return ErrInvalidState
		}
		if len(patches) > 0 {
			if err := applyPatch(item, patches[0]); err != nil {
				return err
			}
		}
		item.Status = domain.KnowledgeStatusActive
		refresh(item)
		return nil
	})
}
func (s *Service) RejectCandidate(ctx context.Context, id, reason string) (domain.KnowledgeItem, error) {
	return s.mutate(ctx, id, func(item *domain.KnowledgeItem, _ repo.Store) error {
		if item.Status != domain.KnowledgeStatusCandidate {
			return ErrInvalidState
		}
		item.Status = domain.KnowledgeStatusRejected
		item.FlagReason = reason
		item.UpdatedAt = time.Now().UTC()
		return nil
	})
}
func (s *Service) ConfirmReview(ctx context.Context, id string, p Patch) (domain.KnowledgeItem, error) {
	return s.mutate(ctx, id, func(item *domain.KnowledgeItem, _ repo.Store) error {
		if item.Status != domain.KnowledgeStatusNeedsReview {
			return ErrInvalidState
		}
		if err := applyPatch(item, p); err != nil {
			return err
		}
		item.Status = domain.KnowledgeStatusActive
		item.NegativeFeedbackCount = 0
		item.Confidence = max(item.Confidence, 0.8)
		refresh(item)
		return nil
	})
}
func (s *Service) DeprecateItem(ctx context.Context, id string) (domain.KnowledgeItem, error) {
	return s.mutate(ctx, id, func(item *domain.KnowledgeItem, _ repo.Store) error {
		switch item.Status {
		case domain.KnowledgeStatusActive, domain.KnowledgeStatusNeedsReview:
		default:
			return ErrInvalidState
		}
		item.Status = domain.KnowledgeStatusDeprecated
		item.UpdatedAt = time.Now().UTC()
		return nil
	})
}
func (s *Service) ReactivateItem(ctx context.Context, id string) (domain.KnowledgeItem, error) {
	return s.mutate(ctx, id, func(item *domain.KnowledgeItem, _ repo.Store) error {
		switch item.Status {
		case domain.KnowledgeStatusDeprecated, domain.KnowledgeStatusRejected:
		default:
			return ErrInvalidState
		}
		item.Status = domain.KnowledgeStatusActive
		item.NegativeFeedbackCount = 0
		item.Confidence = max(item.Confidence, 0.8)
		refresh(item)
		return nil
	})
}
func (s *Service) DismissCandidate(ctx context.Context, id string) (domain.KnowledgeItem, error) {
	return s.mutate(ctx, id, func(item *domain.KnowledgeItem, _ repo.Store) error {
		switch item.Status {
		case domain.KnowledgeStatusCandidate:
			item.Status = domain.KnowledgeStatusRejected
			item.FlagReason = ""
		case domain.KnowledgeStatusActive, domain.KnowledgeStatusNeedsReview:
			item.Status = domain.KnowledgeStatusDeprecated
		default:
			return ErrInvalidState
		}
		item.UpdatedAt = time.Now().UTC()
		return nil
	})
}
func (s *Service) ApplyFeedback(ctx context.Context, fb domain.KnowledgeFeedback) (domain.KnowledgeItem, error) {
	switch fb.Reason {
	case "outdated", "conflict", "irrelevant":
	default:
		return domain.KnowledgeItem{}, fmt.Errorf("%w: unknown feedback reason", ErrInvalid)
	}
	return s.mutate(ctx, fb.KnowledgeItemID, func(item *domain.KnowledgeItem, _ repo.Store) error {
		if item.Status != domain.KnowledgeStatusActive && item.Status != domain.KnowledgeStatusNeedsReview {
			return ErrInvalidState
		}
		item.NegativeFeedbackCount++
		item.Confidence -= .25
		if item.Confidence < .1 {
			item.Confidence = .1
		}
		item.FlagReason = fb.Reason
		if fb.Detail != "" {
			item.FlagReason += " — " + fb.Detail
		}
		if fb.Reason == "outdated" || fb.Reason == "conflict" || item.NegativeFeedbackCount >= 2 {
			item.Status = domain.KnowledgeStatusNeedsReview
		}
		item.UpdatedAt = time.Now().UTC()
		return nil
	})
}
func (s *Service) MarkPromotedRule(ctx context.Context, id, ruleAssetID string, deprecateSource bool) (domain.KnowledgeItem, error) {
	ruleAssetID = strings.TrimSpace(ruleAssetID)
	if ruleAssetID == "" {
		return domain.KnowledgeItem{}, ErrInvalid
	}
	return s.mutate(ctx, id, func(item *domain.KnowledgeItem, tx repo.Store) error {
		if item.PromotedRuleAssetID != "" {
			previous, err := tx.GetHarnessAsset(ctx, item.PromotedRuleAssetID)
			if err != nil {
				return err
			}
			if previous.ArchivedAt == nil {
				return fmt.Errorf("%w: 已提升为规则", ErrInvalidState)
			}
		}
		if deprecateSource {
			switch item.Status {
			case domain.KnowledgeStatusActive, domain.KnowledgeStatusNeedsReview:
				item.Status = domain.KnowledgeStatusDeprecated
			default:
				return ErrInvalidState
			}
		}
		item.PromotedRuleAssetID = ruleAssetID
		item.UpdatedAt = time.Now().UTC()
		return nil
	})
}
