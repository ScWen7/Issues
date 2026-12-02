package knowledge

import (
	"context"
	"sort"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

type HealthCounts struct {
	Total               int `json:"total"`
	TeamCount           int `json:"teamCount"`
	ProjectCount        int `json:"projectCount"`
	Active              int `json:"active"`
	Candidate           int `json:"candidate"`
	NeedsReview         int `json:"needsReview"`
	Deprecated          int `json:"deprecated"`
	Rejected            int `json:"rejected"`
	ExpiringSoon        int `json:"expiringSoon"`
	PromotedToRuleCount int `json:"promotedToRuleCount"`
}
type HealthUsage struct {
	SearchCount        int     `json:"searchCount"`
	ZeroHitSearchCount int     `json:"zeroHitSearchCount"`
	ZeroHitRate        float64 `json:"zeroHitRate"`
	ReadCount          int     `json:"readCount"`
	FlagCount          int     `json:"flagCount"`
	DistinctItemsRead  int     `json:"distinctItemsRead"`
	UnusedActiveCount  int     `json:"unusedActiveCount"`
}
type ReadCount struct {
	KnowledgeItemID string `json:"knowledgeItemId"`
	Title           string `json:"title"`
	Count           int    `json:"count"`
}
type QueryCount struct {
	Query string `json:"query"`
	Count int    `json:"count"`
}
type HealthActions struct {
	PendingCandidates []domain.KnowledgeItem `json:"pendingCandidates"`
	NeedsReview       []domain.KnowledgeItem `json:"needsReview"`
	ExpiringSoon      []domain.KnowledgeItem `json:"expiringSoon"`
	UnusedActive      []domain.KnowledgeItem `json:"unusedActive"`
}
type HealthSummary struct {
	WindowDays        int           `json:"windowDays"`
	Counts            HealthCounts  `json:"counts"`
	Usage             HealthUsage   `json:"usage"`
	TopReadItems      []ReadCount   `json:"topReadItems"`
	TopZeroHitQueries []QueryCount  `json:"topZeroHitQueries"`
	Actionable        HealthActions `json:"actionable"`
}

func (s *Service) HealthSummary(ctx context.Context, projectID string, windowDays int) (HealthSummary, error) {
	if windowDays <= 0 {
		windowDays = 30
	}
	scope := "effective"
	if projectID == "" {
		scope = "all"
	}
	items, err := s.store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{Scope: scope, ProjectID: projectID})
	if err != nil {
		return HealthSummary{}, err
	}
	now := time.Now().UTC()
	if err := s.expireItems(ctx, items, now); err != nil {
		return HealthSummary{}, err
	}
	since := now.AddDate(0, 0, -windowDays)
	logs, err := s.store.ListKnowledgeAccessLogs(ctx, repo.KnowledgeAccessLogFilter{ProjectID: projectID, Since: &since})
	if err != nil {
		return HealthSummary{}, err
	}
	result := HealthSummary{WindowDays: windowDays, TopReadItems: []ReadCount{}, TopZeroHitQueries: []QueryCount{}, Actionable: HealthActions{PendingCandidates: []domain.KnowledgeItem{}, NeedsReview: []domain.KnowledgeItem{}, ExpiringSoon: []domain.KnowledgeItem{}, UnusedActive: []domain.KnowledgeItem{}}}
	reads := map[string]int{}
	zeroQueries := map[string]int{}
	titles := map[string]string{}
	for _, log := range logs {
		switch log.Action {
		case "search":
			result.Usage.SearchCount++
			if log.HitCount == 0 {
				result.Usage.ZeroHitSearchCount++
				zeroQueries[log.Query]++
			}
		case "read":
			result.Usage.ReadCount++
			reads[log.KnowledgeItemID]++
		case "flag":
			result.Usage.FlagCount++
		}
	}
	result.Usage.DistinctItemsRead = len(reads)
	if result.Usage.SearchCount > 0 {
		result.Usage.ZeroHitRate = float64(result.Usage.ZeroHitSearchCount) / float64(result.Usage.SearchCount)
	}
	soon := now.AddDate(0, 0, 14)
	old := now.AddDate(0, 0, -14)
	// Project usage counts describe activity in that project. A team item is
	// unused only when no project has read it during the window.
	teamReads := map[string]bool{}
	for _, item := range items {
		if projectID != "" && item.ProjectID == "" && item.Status == domain.KnowledgeStatusActive &&
			item.CreatedAt.Before(old) && reads[item.ID] == 0 {
			globalReads, err := s.store.ListKnowledgeAccessLogs(ctx, repo.KnowledgeAccessLogFilter{Action: "read", Since: &since})
			if err != nil {
				return HealthSummary{}, err
			}
			for _, log := range globalReads {
				teamReads[log.KnowledgeItemID] = true
			}
			break
		}
	}
	for _, item := range items {
		if projectID != "" && item.ProjectID != "" && item.ProjectID != projectID {
			continue
		}
		titles[item.ID] = item.Title
		result.Counts.Total++
		if item.ProjectID == "" {
			result.Counts.TeamCount++
		} else {
			result.Counts.ProjectCount++
		}
		if item.PromotedRuleAssetID != "" {
			result.Counts.PromotedToRuleCount++
		}
		switch item.Status {
		case domain.KnowledgeStatusActive:
			result.Counts.Active++
			if item.ExpiresAt != nil && !item.ExpiresAt.After(soon) {
				result.Counts.ExpiringSoon++
				result.Actionable.ExpiringSoon = append(result.Actionable.ExpiringSoon, item)
			}
			if item.CreatedAt.Before(old) && reads[item.ID] == 0 && (item.ProjectID != "" || !teamReads[item.ID]) {
				result.Usage.UnusedActiveCount++
				result.Actionable.UnusedActive = append(result.Actionable.UnusedActive, item)
			}
		case domain.KnowledgeStatusCandidate:
			result.Counts.Candidate++
			result.Actionable.PendingCandidates = append(result.Actionable.PendingCandidates, item)
		case domain.KnowledgeStatusNeedsReview:
			result.Counts.NeedsReview++
			result.Actionable.NeedsReview = append(result.Actionable.NeedsReview, item)
		case domain.KnowledgeStatusDeprecated:
			result.Counts.Deprecated++
		case domain.KnowledgeStatusRejected:
			result.Counts.Rejected++
		}
	}
	for id, count := range reads {
		title := titles[id]
		if title == "" {
			title = id
		}
		result.TopReadItems = append(result.TopReadItems, ReadCount{id, title, count})
	}
	sort.Slice(result.TopReadItems, func(i, j int) bool {
		a, b := result.TopReadItems[i], result.TopReadItems[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.KnowledgeItemID < b.KnowledgeItemID
	})
	if len(result.TopReadItems) > 5 {
		result.TopReadItems = result.TopReadItems[:5]
	}
	for query, count := range zeroQueries {
		result.TopZeroHitQueries = append(result.TopZeroHitQueries, QueryCount{query, count})
	}
	sort.Slice(result.TopZeroHitQueries, func(i, j int) bool {
		a, b := result.TopZeroHitQueries[i], result.TopZeroHitQueries[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.Query < b.Query
	})
	if len(result.TopZeroHitQueries) > 5 {
		result.TopZeroHitQueries = result.TopZeroHitQueries[:5]
	}
	return result, nil
}
