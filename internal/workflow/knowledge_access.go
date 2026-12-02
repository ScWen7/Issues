package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

func (e *Engine) freezeKnowledge(ctx context.Context, projectID string) (*runtime.KnowledgeExecutionInput, error) {
	items := []domain.KnowledgeItem{}
	if e.knowledge != nil {
		var err error
		items, err = e.knowledge.EffectiveItems(ctx, projectID)
		if err != nil {
			return nil, err
		}
	}
	return &runtime.KnowledgeExecutionInput{ProjectID: projectID, Items: items}, nil
}

func (e *Engine) recordKnowledgeAccess(ctx context.Context, task domain.Task, run domain.Run, attempt domain.NodeAttempt, result runtime.ExecuteResult, catalog *runtime.KnowledgeExecutionInput) error {
	// Preserve receipts even when the execution context was canceled.
	ctx, cancel := boundedWriteCtx(ctx)
	defer cancel()
	now := time.Now().UTC()
	receipt := domain.ContextReceipt{
		ID:              uuid.NewString(),
		TaskID:          task.ID,
		RunID:           run.ID,
		AttemptID:       attempt.ID,
		NodeKey:         attempt.NodeKey,
		InjectedItems:   []domain.InjectedKnowledgeRef{},
		SearchedQueries: []domain.KnowledgeSearchRef{},
		ReadItems:       []domain.KnowledgeReadRef{},
		FlaggedItems:    []domain.KnowledgeFlagRef{},
		CreatedAt:       now,
	}
	logs := make([]domain.KnowledgeAccessLog, 0, len(result.KnowledgeEvents))
	feedback := []domain.KnowledgeFeedback{}
	allowed := map[string]domain.KnowledgeItem{}
	if catalog != nil {
		for _, item := range catalog.Items {
			allowed[item.ID] = item
		}
	}
	seen := map[string]bool{}
	for _, event := range result.KnowledgeEvents {
		createdAt := event.CreatedAt
		if createdAt.IsZero() {
			createdAt = now
		}
		logs = append(logs, domain.KnowledgeAccessLog{
			ID:               uuid.NewString(),
			ProjectID:        run.ProjectID,
			TaskID:           task.ID,
			RunID:            run.ID,
			AttemptID:        attempt.ID,
			SessionID:        result.SessionID,
			NodeKey:          attempt.NodeKey,
			Actor:            "workflow",
			Action:           event.Action,
			Query:            event.Query,
			KnowledgeItemID:  event.KnowledgeItemID,
			KnowledgeVersion: event.Version,
			HitCount:         event.HitCount,
			Reason:           event.Reason,
			CreatedAt:        createdAt,
		})
		switch event.Action {
		case "search":
			receipt.SearchedQueries = append(receipt.SearchedQueries, domain.KnowledgeSearchRef{Query: event.Query, HitCount: event.HitCount})
		case "read":
			receipt.ReadItems = append(receipt.ReadItems, domain.KnowledgeReadRef{KnowledgeItemID: event.KnowledgeItemID, Version: event.Version, Title: event.Title, Kind: event.Kind, Scope: event.Scope})
		case "flag":
			receipt.FlaggedItems = append(receipt.FlaggedItems, domain.KnowledgeFlagRef{KnowledgeItemID: event.KnowledgeItemID, Reason: event.Reason, Detail: event.Detail, Source: "mcp_flag"})
			seen[event.KnowledgeItemID+"\x00"+event.Reason] = true
			feedback = append(feedback, domain.KnowledgeFeedback{KnowledgeItemID: event.KnowledgeItemID, Reason: event.Reason, Detail: event.Detail})
		}
	}

	if result.GateSubmission != nil {
		var payload struct {
			Feedback []struct {
				ID     string `json:"knowledge_item_id"`
				Reason string `json:"reason"`
				Detail string `json:"detail"`
			} `json:"knowledge_feedback"`
		}
		if err := json.Unmarshal(result.GateSubmission.Payload, &payload); err != nil {
			return fmt.Errorf("decode knowledge feedback: %w", err)
		}
		for _, fb := range payload.Feedback {
			item, ok := allowed[fb.ID]
			key := fb.ID + "\x00" + fb.Reason
			if !ok || seen[key] {
				continue
			}
			seen[key] = true
			feedback = append(feedback, domain.KnowledgeFeedback{KnowledgeItemID: fb.ID, Reason: fb.Reason, Detail: fb.Detail})
			receipt.FlaggedItems = append(receipt.FlaggedItems, domain.KnowledgeFlagRef{KnowledgeItemID: fb.ID, Reason: fb.Reason, Detail: fb.Detail, Source: "gate_feedback"})
			logs = append(logs, domain.KnowledgeAccessLog{
				ID: uuid.NewString(), ProjectID: run.ProjectID, TaskID: task.ID, RunID: run.ID,
				AttemptID: attempt.ID, SessionID: result.SessionID, NodeKey: attempt.NodeKey,
				Actor: "workflow_gate", Action: "flag", KnowledgeItemID: fb.ID,
				KnowledgeVersion: item.Version, Reason: fb.Reason, CreatedAt: now,
			})
		}
	}
	if len(logs) > 0 {
		if err := e.store.WithTransaction(ctx, func(store repo.Store) error {
			if err := store.CreateKnowledgeAccessLogs(ctx, logs); err != nil {
				return err
			}
			return store.CreateContextReceipt(ctx, receipt)
		}); err != nil {
			return err
		}
	}

	seen = map[string]bool{}
	for _, fb := range feedback {
		key := fb.KnowledgeItemID + "\x00" + fb.Reason
		if _, ok := allowed[fb.KnowledgeItemID]; seen[key] || e.knowledge == nil || !ok {
			continue
		}
		seen[key] = true
		updated, err := e.knowledge.ApplyFeedback(ctx, fb)
		if errors.Is(err, knowledge.ErrInvalidState) {
			slog.Info("Skipped feedback for inactive knowledge", "knowledgeItemId", fb.KnowledgeItemID, "attemptId", attempt.ID)
			continue
		}
		if err != nil {
			return err
		}
		e.notifyEntityChanged("knowledge", updated.ID, updated.ProjectID, "updated")
	}
	return nil
}
