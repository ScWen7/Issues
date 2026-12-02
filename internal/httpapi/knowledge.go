package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/harness"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

func recordKnowledgeAccess(ctx context.Context, store repo.Store, log domain.KnowledgeAccessLog) error {
	log.ID = uuid.NewString()
	log.CreatedAt = time.Now().UTC()
	return store.CreateKnowledgeAccessLogs(ctx, []domain.KnowledgeAccessLog{log})
}

var errKnowledgeUnavailable = errors.New("知识服务未初始化")

func (s *Server) requireKnowledge(w http.ResponseWriter) bool {
	if s.knowledge == nil {
		writeErr(w, http.StatusServiceUnavailable, errKnowledgeUnavailable)
		return false
	}
	return true
}

func knowledgeResponse(w http.ResponseWriter, status int, value any, err error) {
	if err == nil {
		writeJSON(w, status, value)
		return
	}
	switch {
	case errors.Is(err, knowledge.ErrInvalid), errors.Is(err, harness.ErrInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, knowledge.ErrInvalidState), errors.Is(err, harness.ErrConflict):
		status = http.StatusConflict
	case errors.Is(err, repo.ErrNotFound), errors.Is(err, knowledge.ErrNotAccessible):
		status = http.StatusNotFound
	default:
		status = http.StatusInternalServerError
	}
	writeErr(w, status, err)
}

func knowledgeNumber(r *http.Request, key string, fallback int) (int, error) {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%w: %s 须为正整数", knowledge.ErrInvalid, key)
	}
	return n, nil
}

func (s *Server) handleListKnowledge(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := repo.KnowledgeFilter{ProjectID: q.Get("projectId"), Scope: q.Get("scope"), Query: q.Get("q"), Tags: q["tag"]}
	// Clients predating scope used projectId alone to open the project's library.
	if !q.Has("scope") && f.ProjectID != "" {
		f.Scope = "project"
	}
	switch f.Scope {
	case "", "all", "team", "effective":
	case "project":
		if f.ProjectID == "" {
			writeErr(w, 400, errors.New("项目范围需要 projectId"))
			return
		}
	default:
		writeErr(w, 400, errors.New("未知知识范围"))
		return
	}
	for _, raw := range strings.Split(strings.Join(q["kind"], ","), ",") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		kind := domain.NormalizeKnowledgeKind(raw)
		if err := domain.ValidateKnowledgeKind(kind); err != nil {
			writeErr(w, 400, err)
			return
		}
		f.Kinds = append(f.Kinds, kind)
	}
	for _, raw := range strings.Split(strings.Join(q["status"], ","), ",") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		status := domain.KnowledgeStatus(strings.TrimSpace(raw))
		switch status {
		case domain.KnowledgeStatusActive, domain.KnowledgeStatusCandidate, domain.KnowledgeStatusNeedsReview, domain.KnowledgeStatusDeprecated, domain.KnowledgeStatusRejected:
			f.Statuses = append(f.Statuses, status)
		default:
			writeErr(w, 400, errors.New("未知知识状态"))
			return
		}
	}
	if s.knowledge != nil {
		projectID := f.ProjectID
		if f.Scope == "" || f.Scope == "all" {
			projectID = ""
		}
		if err := s.knowledge.ExpireStaleItems(r.Context(), projectID); err != nil {
			knowledgeResponse(w, 500, nil, err)
			return
		}
	}
	items, err := s.store.ListKnowledgeItems(r.Context(), f)
	knowledgeResponse(w, 200, map[string]any{"items": nonNil(items)}, err)
}

func (s *Server) handleGetKnowledge(w http.ResponseWriter, r *http.Request) {
	item, err := s.store.GetKnowledgeItem(r.Context(), r.PathValue("id"))
	if err == nil && s.knowledge != nil {
		item, err = s.knowledge.RefreshItemExpiry(r.Context(), item)
	}
	knowledgeResponse(w, 200, item, err)
}

func (s *Server) handleTrialSearch(w http.ResponseWriter, r *http.Request) {
	if !s.requireKnowledge(w) {
		return
	}
	q := r.URL.Query()
	limit, err := knowledgeNumber(r, "limit", 10)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	items, err := s.knowledge.TrialSearch(r.Context(), q.Get("projectId"), q.Get("q"), domain.NormalizeKnowledgeKind(q.Get("kind")), limit)
	knowledgeResponse(w, 200, map[string]any{"items": nonNil(items)}, err)
}

func (s *Server) handleKnowledgeHealth(w http.ResponseWriter, r *http.Request) {
	if !s.requireKnowledge(w) {
		return
	}
	days, err := knowledgeNumber(r, "days", 30)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	out, err := s.knowledge.HealthSummary(r.Context(), r.URL.Query().Get("projectId"), days)
	knowledgeResponse(w, 200, out, err)
}

func (s *Server) handleKnowledgeLogs(w http.ResponseWriter, r *http.Request) {
	limit, err := knowledgeNumber(r, "limit", 100)
	if err != nil {
		writeErr(w, 400, err)
		return
	}
	q := r.URL.Query()
	logs, err := s.store.ListKnowledgeAccessLogs(r.Context(), repo.KnowledgeAccessLogFilter{
		ProjectID: q.Get("projectId"), RunID: q.Get("runId"), TaskID: q.Get("taskId"), KnowledgeItemID: q.Get("itemId"), Action: q.Get("action"), Limit: limit,
	})
	knowledgeResponse(w, 200, map[string]any{"logs": nonNil(logs)}, err)
}

func (s *Server) handleCreateKnowledge(w http.ResponseWriter, r *http.Request) {
	if !s.requireKnowledge(w) {
		return
	}
	var in domain.KnowledgeItem
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, err)
		return
	}
	item, err := s.knowledge.CreateItem(r.Context(), domain.KnowledgeItem{
		ProjectID: in.ProjectID, Title: in.Title, Content: in.Content, Kind: in.Kind,
		Tags: in.Tags, EvidenceAnchor: in.EvidenceAnchor, TTLDays: in.TTLDays,
		SourceType: "human", Status: domain.KnowledgeStatusActive,
	})
	if err == nil {
		s.emitEntityChanged("knowledge", item.ID, item.ProjectID, "created")
	}
	knowledgeResponse(w, http.StatusCreated, item, err)
}

func (s *Server) handleUpdateKnowledge(w http.ResponseWriter, r *http.Request) {
	if !s.requireKnowledge(w) {
		return
	}
	var patch knowledge.Patch
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeErr(w, 400, err)
		return
	}
	item, err := s.knowledge.UpdateItem(r.Context(), r.PathValue("id"), patch)
	if err == nil {
		s.emitEntityChanged("knowledge", item.ID, item.ProjectID, "updated")
	}
	knowledgeResponse(w, 200, item, err)
}

func (s *Server) handleKnowledgeAction(w http.ResponseWriter, r *http.Request) {
	if !s.requireKnowledge(w) {
		return
	}
	var body struct {
		knowledge.Patch
		Reason string
		Detail string
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, 400, err)
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	var item domain.KnowledgeItem
	var err error
	switch path.Base(r.URL.Path) {
	case "adopt":
		item, err = s.knowledge.AdoptCandidate(ctx, id, body.Patch)
	case "reject":
		item, err = s.knowledge.RejectCandidate(ctx, id, body.Reason)
	case "confirm":
		item, err = s.knowledge.ConfirmReview(ctx, id, body.Patch)
	case "deprecate":
		item, err = s.knowledge.DeprecateItem(ctx, id)
	case "reactivate":
		item, err = s.knowledge.ReactivateItem(ctx, id)
	case "feedback":
		err = s.store.WithTransaction(ctx, func(tx repo.Store) error {
			var err error
			item, err = knowledge.NewService(tx).ApplyFeedback(ctx, domain.KnowledgeFeedback{KnowledgeItemID: id, Reason: body.Reason, Detail: body.Detail})
			if err != nil {
				return err
			}
			return recordKnowledgeAccess(ctx, tx, domain.KnowledgeAccessLog{
				Actor: auditActorLabel(r, "human"), Action: "flag", ProjectID: item.ProjectID, KnowledgeItemID: id, KnowledgeVersion: item.Version, Reason: body.Reason,
			})
		})
	case "dismiss":
		item, err = s.knowledge.DismissCandidate(ctx, id)
	}
	if err == nil {
		s.emitEntityChanged("knowledge", item.ID, item.ProjectID, "updated")
	}
	knowledgeResponse(w, 200, item, err)
}

func (s *Server) handlePromoteKnowledge(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID       *string `json:"projectId"`
		Name            *string `json:"name"`
		Slug            *string `json:"slug"`
		Description     *string `json:"description"`
		Content         *string `json:"content"`
		DeprecateSource bool    `json:"deprecateSource"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, 400, err)
		return
	}
	ctx := r.Context()
	var item domain.KnowledgeItem
	var asset domain.HarnessAsset
	expired := false
	err := s.store.WithTransaction(ctx, func(store repo.Store) error {
		var err error
		item, err = store.GetKnowledgeItem(ctx, r.PathValue("id"))
		if err != nil {
			return err
		}
		if item.Status == domain.KnowledgeStatusActive && item.IsExpired(time.Now().UTC()) {
			item.Status = domain.KnowledgeStatusNeedsReview
			item.FlagReason = "超过有效期，待人工复核"
			item.UpdatedAt = time.Now().UTC()
			expired = true
			return store.UpdateKnowledgeItem(ctx, item)
		}
		if item.Status != domain.KnowledgeStatusActive || item.PromotedRuleAssetID != "" {
			return fmt.Errorf("%w: 仅可将尚未提升的生效知识提升为规则草稿", knowledge.ErrInvalidState)
		}
		input := harness.CreateAssetInput{
			ProjectID: item.ProjectID, Kind: domain.HarnessKindRule,
			Slug: domain.NormalizeHarnessSlug("knowledge-" + item.ID),
			Name: item.Title, Content: item.Content, Description: item.EvidenceAnchor,
		}
		if body.ProjectID != nil {
			input.ProjectID = *body.ProjectID
		}
		if body.Name != nil {
			input.Name = *body.Name
		}
		if body.Slug != nil {
			input.Slug = *body.Slug
		}
		if body.Description != nil {
			input.Description = *body.Description
		}
		if body.Content != nil {
			input.Content = *body.Content
		}
		asset, err = harness.NewService(store).CreateAsset(ctx, input)
		if err != nil {
			return err
		}
		item, err = knowledge.NewService(store).MarkPromotedRule(ctx, item.ID, asset.ID, body.DeprecateSource)
		return err
	})
	if err == nil && expired {
		s.emitEntityChanged("knowledge", item.ID, item.ProjectID, "updated")
		err = fmt.Errorf("%w: 该知识已过有效期，已转为待复核，请先复核确认后再提升为规范", knowledge.ErrInvalidState)
	}
	if err == nil {
		s.emitEntityChanged("knowledge", item.ID, item.ProjectID, "updated")
		s.emitEntityChanged("harness", asset.ID, asset.ProjectID, "created")
	}
	knowledgeResponse(w, 200, map[string]any{"item": item, "ruleAsset": asset}, err)
}
