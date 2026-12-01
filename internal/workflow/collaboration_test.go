package workflow_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

type assignmentFailStore struct {
	repo.Store
	fail    bool
	failure string
}

func (s *assignmentFailStore) WithTransaction(ctx context.Context, fn func(repo.Store) error) error {
	return s.Store.WithTransaction(ctx, func(tx repo.Store) error {
		return fn(&assignmentFailStore{Store: tx, fail: s.fail, failure: s.failure})
	})
}
func (s *assignmentFailStore) CreateNotification(ctx context.Context, n domain.Notification) error {
	if s.fail {
		return errors.New("injected notification write failure")
	}
	return s.Store.CreateNotification(ctx, n)
}

func (s *assignmentFailStore) CreateRun(ctx context.Context, run domain.Run) error {
	if s.failure == "run" {
		return errors.New("injected run write failure")
	}
	return s.Store.CreateRun(ctx, run)
}
func (s *assignmentFailStore) CreateNodeActivation(ctx context.Context, act domain.NodeActivation) error {
	if s.failure == "activation" {
		return errors.New("injected activation write failure")
	}
	return s.Store.CreateNodeActivation(ctx, act)
}
func (s *assignmentFailStore) CreateHumanGate(ctx context.Context, gate domain.HumanGate) error {
	if s.failure == "gate" {
		return errors.New("injected gate write failure")
	}
	return s.Store.CreateHumanGate(ctx, gate)
}

func TestTaskCreationAssignmentRollback(t *testing.T) {
	for _, failure := range []string{"run", "activation", "gate", "notification"} {
		t.Run(failure, func(t *testing.T) {
			ctx := context.Background()
			store := pgtest.Open(t)
			now := time.Now().UTC()
			for _, id := range []string{"product", "developer"} {
				if err := store.CreateUser(ctx, domain.User{ID: id, Username: id, Role: domain.UserRoleMember, CreatedAt: now, UpdatedAt: now}); err != nil {
					t.Fatal(err)
				}
			}
			proj := seedProjectSubSOPs(t, ctx, store, t.TempDir())
			wrapped := &assignmentFailStore{Store: store, failure: failure, fail: failure == "notification"}
			engine := workflow.NewEngine(wrapped, &runtime.MockExecutor{}, nil, runtime.DefaultAliasConfig(), nil)
			callbacks := 0
			engine.OnNotificationCreated = func(domain.Notification) { callbacks++ }
			engine.OnEntityChanged = func(string, string, string, string) { callbacks++ }
			_, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "atomic create", CreatedBy: "product", AssigneeID: "developer", SeedAsDraft: true, SpecMarkdown: "# 需求\n用户可以查看任务"})
			if err == nil {
				t.Fatal("expected creation write failure")
			}
			tasks, err := store.ListTasks(ctx, proj.ID)
			if err != nil {
				t.Fatal(err)
			}
			notifications, err := store.ListNotifications(ctx, "developer", false, 30)
			if err != nil {
				t.Fatal(err)
			}
			if len(tasks) != 0 || len(notifications) != 0 || callbacks != 0 {
				t.Fatalf("failed create left tasks=%d notifications=%d callbacks=%d", len(tasks), len(notifications), callbacks)
			}
		})
	}
}

func TestAssignmentUpdatesAndAtomicRollback(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	now := time.Now().UTC()
	for _, id := range []string{"owner-a", "owner-b", "disabled"} {
		if err := store.CreateUser(ctx, domain.User{ID: id, Username: id, DisplayName: id, Role: domain.UserRoleMember, Disabled: id == "disabled", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	proj := seedProjectSubSOPs(t, ctx, store, t.TempDir())
	wrapped := &assignmentFailStore{Store: store}
	engine := workflow.NewEngine(wrapped, &runtime.MockExecutor{}, nil, runtime.DefaultAliasConfig(), nil)
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "handoff", CreatedBy: "owner-a"})
	if err != nil {
		t.Fatal(err)
	}
	if created.Task.CurrentAssigneeID != "owner-a" || created.Task.StageOwners[domain.StageAccept] != "owner-a" {
		t.Fatalf("creator defaults missing: %+v", created.Task)
	}
	task, err := engine.AssignTask(ctx, workflow.AssignTaskInput{TaskID: created.Task.ID, AssigneeID: "owner-b", AssignedByID: "owner-a", Note: "请处理实现"})
	if err != nil {
		t.Fatal(err)
	}
	task, err = engine.AssignTask(ctx, workflow.AssignTaskInput{TaskID: task.ID, StageOwners: map[domain.StageKey]string{domain.StagePlan: "owner-a"}, Note: "纯改负责人"})
	if err != nil {
		t.Fatal(err)
	}
	if task.CurrentAssigneeID != "owner-b" || task.HandoffNote != "请处理实现" {
		t.Fatalf("stage-owner update changed live ownership: %+v", task)
	}
	before, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforeEvents, _ := store.ListTaskAssignmentEvents(ctx, task.ID)
	beforeNotifications, _ := store.ListNotifications(ctx, "owner-a", false, 30)
	callbacks := 0
	engine.OnNotificationCreated = func(domain.Notification) { callbacks++ }
	wrapped.fail = true
	_, err = engine.AssignTask(ctx, workflow.AssignTaskInput{TaskID: task.ID, AssigneeID: "owner-a", AssignedByID: "owner-b", Note: "write must rollback"})
	if err == nil {
		t.Fatal("expected notification write failure")
	}
	after, _ := store.GetTask(ctx, task.ID)
	afterEvents, _ := store.ListTaskAssignmentEvents(ctx, task.ID)
	afterNotifications, _ := store.ListNotifications(ctx, "owner-a", false, 30)
	if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(beforeEvents, afterEvents) || !reflect.DeepEqual(beforeNotifications, afterNotifications) || callbacks != 0 {
		t.Fatalf("failed assignment persisted partial state or callback: before=%+v after=%+v", before, after)
	}
	wrapped.fail = false
	for _, in := range []workflow.AssignTaskInput{
		{TaskID: task.ID, AssigneeID: "missing"},
		{TaskID: task.ID, AssigneeID: "disabled"},
		{TaskID: task.ID, StageOwners: map[domain.StageKey]string{"unknown": "owner-a"}},
	} {
		if _, err := engine.AssignTask(ctx, in); !errors.Is(err, workflow.ErrInvalidAssignment) {
			t.Fatalf("invalid assignment accepted or wrong error: %v", err)
		}
	}
	task, err = engine.AssignTask(ctx, workflow.AssignTaskInput{TaskID: task.ID, SetAssignee: true, AssignedByID: "owner-a"})
	if err != nil || task.CurrentAssigneeID != "" {
		t.Fatalf("explicit clear failed: %+v %v", task, err)
	}
	if callbacks != 0 {
		t.Fatal("clearing assignee sent a notification")
	}
}

func TestClarifyHandoffFailurePreservesDraftAndAgreement(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	now := time.Now().UTC()
	for _, id := range []string{"product", "developer"} {
		if err := store.CreateUser(ctx, domain.User{ID: id, Username: id, Role: domain.UserRoleMember, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	proj := seedProjectSubSOPs(t, ctx, store, t.TempDir())
	wrapped := &assignmentFailStore{Store: store}
	engine := workflow.NewEngine(wrapped, &runtime.MockExecutor{}, nil, runtime.DefaultAliasConfig(), nil)
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "atomic clarify", CreatedBy: "product"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	beforeTask, _ := store.GetTask(ctx, created.Task.ID)
	beforeAttempts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
	beforeActs, _ := store.ListNodeActivations(ctx, created.Run.ID)
	beforeGates, _ := store.ListHumanGatesByRun(ctx, created.Run.ID)
	wrapped.fail = true
	_, err = engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", NextAssigneeID: "developer", ActorUserID: "product", HandoffNote: "ready"})
	if err == nil {
		t.Fatal("expected failed notification")
	}
	afterTask, _ := store.GetTask(ctx, created.Task.ID)
	afterAttempts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
	afterActs, _ := store.ListNodeActivations(ctx, created.Run.ID)
	afterGates, _ := store.ListHumanGatesByRun(ctx, created.Run.ID)
	events, _ := store.ListTaskAssignmentEvents(ctx, created.Task.ID)
	notifications, _ := store.ListNotifications(ctx, "developer", false, 30)
	if !reflect.DeepEqual(beforeTask, afterTask) || !reflect.DeepEqual(beforeAttempts, afterAttempts) || !reflect.DeepEqual(beforeActs, afterActs) || !reflect.DeepEqual(beforeGates, afterGates) || len(events) != 0 || len(notifications) != 0 {
		t.Fatal("clarify approval failure left partial writes")
	}
}

func TestAcceptanceRejectionActivationFailureRollsBackHandoff(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	now := time.Now().UTC()
	for _, id := range []string{"product", "developer"} {
		if err := store.CreateUser(ctx, domain.User{ID: id, Username: id, Role: domain.UserRoleMember, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	proj := seedProjectSubSOPs(t, ctx, store, t.TempDir())
	wrapped := &assignmentFailStore{Store: store}
	engine := workflow.NewEngine(wrapped, &runtime.MockExecutor{}, nil, runtime.DefaultAliasConfig(), nil)
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "atomic rejection", CreatedBy: "product", StageOwners: map[domain.StageKey]string{domain.StagePlan: "developer"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true, ActorUserID: "product"}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan", DisableWorktree: true, ActorUserID: "developer"}); err != nil {
		t.Fatal(err)
	}
	beforeTask, _ := store.GetTask(ctx, created.Task.ID)
	beforeRun, _ := store.GetRun(ctx, created.Run.ID)
	beforeActs, _ := store.ListNodeActivations(ctx, created.Run.ID)
	beforeReceipts, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	beforeEvents, _ := store.ListTaskAssignmentEvents(ctx, created.Task.ID)
	beforeNotifications, _ := store.ListNotifications(ctx, "developer", false, 30)
	if len(beforeReceipts) == 0 {
		t.Fatal("expected a ready delivery receipt")
	}
	callbacks := 0
	engine.OnNotificationCreated = func(domain.Notification) { callbacks++ }
	wrapped.failure = "activation"
	_, err = engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{TaskID: created.Task.ID, DeliveryReceiptID: beforeReceipts[0].ID, Outcome: domain.AcceptanceOutcomeRejected, Reason: "验收场景待完善", ActorUserID: "product"})
	if err == nil {
		t.Fatal("expected rework activation write failure")
	}
	afterTask, _ := store.GetTask(ctx, created.Task.ID)
	afterRun, _ := store.GetRun(ctx, created.Run.ID)
	afterActs, _ := store.ListNodeActivations(ctx, created.Run.ID)
	afterReceipts, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	afterEvents, _ := store.ListTaskAssignmentEvents(ctx, created.Task.ID)
	afterNotifications, _ := store.ListNotifications(ctx, "developer", false, 30)
	decisions, _ := store.ListAcceptanceDecisionsByTask(ctx, created.Task.ID)
	if !reflect.DeepEqual(beforeTask, afterTask) || !reflect.DeepEqual(beforeRun, afterRun) || !reflect.DeepEqual(beforeActs, afterActs) || !reflect.DeepEqual(beforeReceipts, afterReceipts) || !reflect.DeepEqual(beforeEvents, afterEvents) || !reflect.DeepEqual(beforeNotifications, afterNotifications) || len(decisions) != 0 || callbacks != 0 {
		t.Fatal("failed rework activation left partial rejection or sent notification")
	}
}
