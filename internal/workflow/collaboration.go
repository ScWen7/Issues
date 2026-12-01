package workflow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/google/uuid"
)

var ErrInvalidAssignment = errors.New("invalid assignment")

// AssignTaskInput updates human ownership independently from agent execution.
type AssignTaskInput struct {
	TaskID       string                     `json:"taskId"`
	AssigneeID   string                     `json:"assigneeId,omitempty"`
	SetAssignee  bool                       `json:"setAssignee,omitempty"`
	StageKey     domain.StageKey            `json:"stageKey,omitempty"`
	StageOwners  map[domain.StageKey]string `json:"stageOwners,omitempty"`
	AssignedByID string                     `json:"-"`
	Reason       domain.AssignmentReason    `json:"-"`
	Note         string                     `json:"note,omitempty"`
}

// ValidateStageOwners checks the four delivery stages and their enabled members.
func ValidateStageOwners(ctx context.Context, store repo.Store, owners map[domain.StageKey]string) error {
	for stage, id := range owners {
		if !domain.IsValidStageKey(stage) {
			return fmt.Errorf("%w: invalid stage key %q", ErrInvalidAssignment, stage)
		}
		if err := validateAssignee(ctx, store, id); err != nil {
			return err
		}
	}
	return nil
}

func validateAssignee(ctx context.Context, store repo.Store, id string) error {
	if id == "" {
		return nil
	}
	u, err := store.GetUser(ctx, id)
	if errors.Is(err, repo.ErrNotFound) {
		return fmt.Errorf("%w: assignee %q does not exist", ErrInvalidAssignment, id)
	}
	if err != nil {
		return fmt.Errorf("load assignee %q: %w", id, err)
	}
	if u.Disabled {
		return fmt.Errorf("%w: assignee %q is disabled", ErrInvalidAssignment, id)
	}
	return nil
}

func firstOwner(ids ...string) string {
	for _, id := range ids {
		if id != "" {
			return id
		}
	}
	return ""
}

func (e *Engine) AssignTask(ctx context.Context, in AssignTaskInput) (domain.Task, error) {
	var task domain.Task
	var notification *domain.Notification
	err := e.store.WithTransaction(ctx, func(tx repo.Store) error {
		var err error
		task, err = tx.GetTaskForUpdate(ctx, in.TaskID)
		if err != nil {
			return err
		}
		if err := ValidateStageOwners(ctx, tx, in.StageOwners); err != nil {
			return err
		}
		if err := validateAssignee(ctx, tx, in.AssigneeID); err != nil {
			return err
		}
		task.StageOwners = maps.Clone(task.StageOwners)
		if task.StageOwners == nil {
			task.StageOwners = make(map[domain.StageKey]string)
		}
		maps.Copy(task.StageOwners, in.StageOwners)
		explicit := in.SetAssignee || in.AssigneeID != ""
		if in.StageKey != "" {
			if !domain.IsValidStageKey(in.StageKey) {
				return fmt.Errorf("%w: invalid stage key %q", ErrInvalidAssignment, in.StageKey)
			}
			if explicit {
				task.StageOwners[in.StageKey] = in.AssigneeID
			}
		}
		from := task.CurrentAssigneeID
		if explicit {
			task.CurrentAssigneeID = in.AssigneeID
		}
		hasNote := strings.TrimSpace(in.Note) != ""
		if hasNote && (explicit || (in.StageKey == "" && len(in.StageOwners) == 0)) {
			task.HandoffNote = in.Note
		}
		task.UpdatedAt = time.Now().UTC()
		if err := tx.UpdateTask(ctx, task); err != nil {
			return err
		}
		if explicit && (from != task.CurrentAssigneeID || hasNote) {
			reason := in.Reason
			if reason == "" {
				reason = domain.AssignReasonManual
			}
			notification, err = persistAssignment(ctx, tx, task, from, in.AssignedByID, in.StageKey, reason, in.Note)
			return err
		}
		return nil
	})
	if err != nil {
		return domain.Task{}, err
	}
	e.assignmentCommitted(task, notification)
	return task, nil
}

// persistAssignment belongs in the same transaction as its task or stage transition.
func persistAssignment(ctx context.Context, store repo.Store, task domain.Task, from, actor string, stage domain.StageKey, reason domain.AssignmentReason, note string) (*domain.Notification, error) {
	now := time.Now().UTC()
	event := domain.TaskAssignmentEvent{
		ID: uuid.NewString(), TaskID: task.ID, ProjectID: task.ProjectID, StageKey: stage,
		FromAssigneeID: from, ToAssigneeID: task.CurrentAssigneeID, AssignedByID: actor,
		Reason: reason, Note: note, CreatedAt: now,
	}
	if err := store.CreateTaskAssignmentEvent(ctx, event); err != nil {
		return nil, err
	}
	if task.CurrentAssigneeID == "" || task.CurrentAssigneeID == actor {
		return nil, nil
	}
	kind, title := domain.NotificationTaskAssigned, "任务已派发，待你处理"
	switch reason {
	case domain.AssignReasonClarifyFreeze:
		kind, title = domain.NotificationStageHandoff, "需求已定稿，待你接手技术方案"
	case domain.AssignReasonPlanApprove:
		kind, title = domain.NotificationStageHandoff, "技术方案已批准，待你开发实现"
	case domain.AssignReasonReadyForAccept:
		kind, title = domain.NotificationReadyForAccept, "交付已就绪，待你业务验收"
	case domain.AssignReasonAcceptanceReject:
		kind, title = domain.NotificationAcceptanceRejected, "业务验收已退回，请处理返工"
	}
	n := domain.Notification{
		ID: uuid.NewString(), UserID: task.CurrentAssigneeID, TaskID: task.ID, ProjectID: task.ProjectID,
		Kind: kind, Title: title, Body: note, ActorID: actor, CreatedAt: now,
	}
	if err := store.CreateNotification(ctx, n); err != nil {
		return nil, err
	}
	return &n, nil
}

func (e *Engine) assignmentCommitted(task domain.Task, n *domain.Notification) {
	if n != nil && e.OnNotificationCreated != nil {
		e.OnNotificationCreated(*n)
	}
	e.notifyEntityChanged("task", task.ID, task.ProjectID, "updated")
}

// prepareStageHandoff resolves and validates ownership before any stage approval writes.
func prepareStageHandoff(ctx context.Context, store repo.Store, task *domain.Task, proj domain.Project, stage domain.StageKey, explicit, note string) (string, bool, error) {
	next := firstOwner(explicit, task.StageOwners[stage], proj.DefaultStageOwners[stage])
	if next == "" {
		return task.CurrentAssigneeID, false, nil
	}
	if err := validateAssignee(ctx, store, next); err != nil {
		return "", false, err
	}
	from := task.CurrentAssigneeID
	changed := from != next || task.StageOwners[stage] != next || note != ""
	task.StageOwners = maps.Clone(task.StageOwners)
	if task.StageOwners == nil {
		task.StageOwners = make(map[domain.StageKey]string)
	}
	task.StageOwners[stage] = next
	if stage == domain.StagePlan && task.StageOwners[domain.StageImplement] == "" {
		task.StageOwners[domain.StageImplement] = next
	}
	task.CurrentAssigneeID = next
	if stage == domain.StagePlan || changed {
		task.HandoffNote = note
	}
	return from, changed, nil
}
