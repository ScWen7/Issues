package workflow_test

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

type approvalFailStore struct {
	repo.Store
	failure string
}

func (s *approvalFailStore) WithTransaction(ctx context.Context, fn func(repo.Store) error) error {
	return s.Store.WithTransaction(ctx, func(tx repo.Store) error { return fn(&approvalFailStore{Store: tx, failure: s.failure}) })
}
func (s *approvalFailStore) CreateStagePlanNode(ctx context.Context, node domain.StagePlanNode) error {
	if s.failure == "plan-node" {
		return errors.New("injected plan node failure")
	}
	return s.Store.CreateStagePlanNode(ctx, node)
}
func (s *approvalFailStore) UpdateRun(ctx context.Context, run domain.Run) error {
	if s.failure == "run" {
		return errors.New("injected run update failure")
	}
	return s.Store.UpdateRun(ctx, run)
}
func (s *approvalFailStore) UpdateHumanGate(ctx context.Context, gate domain.HumanGate) error {
	if s.failure == "gate" {
		return errors.New("injected gate update failure")
	}
	return s.Store.UpdateHumanGate(ctx, gate)
}

func (s *approvalFailStore) ListStageSOPsByStage(ctx context.Context, projectID string, stage domain.StageKey) ([]domain.StageSOP, error) {
	if s.failure == "sop-read" && stage == domain.StageImplement {
		return nil, errors.New("injected SOP read failure")
	}
	return s.Store.ListStageSOPsByStage(ctx, projectID, stage)
}

func TestConfirmPlanAtomicRollback(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"invalid-plan", "invalid-worktree", "invalid-local", "invalid-new-worktree", "plan-node", "run", "gate", "sop-read"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := pgtest.Open(t)
			proj := seedProjectSubSOPs(t, ctx, store, t.TempDir())
			wrapped := &approvalFailStore{Store: store}
			engine := workflow.NewEngine(wrapped, &runtime.MockExecutor{}, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
			created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "atomic approval", BusinessSymptom: "approval rollback"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
				t.Fatal(err)
			}
			if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
				t.Fatal(err)
			}
			beforeAttempts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
			beforeActivations, _ := store.ListNodeActivations(ctx, created.Run.ID)
			beforeGates, _ := store.ListHumanGatesByRun(ctx, created.Run.ID)
			beforeRun, _ := store.GetRun(ctx, created.Run.ID)
			beforeNodes, _ := store.ListStagePlanNodesByRun(ctx, created.Run.ID)
			pendingPlanGate := false
			for _, gate := range beforeGates {
				if gate.NodeKey == "plan" && gate.Status == domain.HumanGatePending {
					pendingPlanGate = true
				}
			}
			if !pendingPlanGate {
				t.Fatal("fixture must contain pending plan gate")
			}
			input := workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan", DisableWorktree: true}
			switch failure {
			case "invalid-plan":
				input.ExecutionPlan = &domain.ExecutionPlan{Version: 1, Nodes: []domain.PlanNodeSpec{{ID: "missing-template", Kind: domain.PlanNodeKindSubSOP, SOPKey: "removed-template"}}}
			case "invalid-worktree":
				input.WorkspaceMode = domain.WorkspaceModeExistingWorktree
				input.WorkspacePath = t.TempDir()
			case "invalid-local":
				input.WorkspaceMode = domain.WorkspaceModeLocal
				input.WorkspacePath = filepath.Join(t.TempDir(), "missing")
			case "invalid-new-worktree":
				input.WorkspaceMode = domain.WorkspaceModeNewWorktree
				input.WorkspacePath = t.TempDir()
			default:
				wrapped.failure = failure
				if failure == "run" {
					input.WorkspaceMode = domain.WorkspaceModeLocal
					input.WorkspacePath = proj.RepoPath
				}
			}
			if _, err := engine.ConfirmStage(ctx, input); err == nil {
				t.Fatal("expected approval failure")
			}
			afterAttempts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
			afterActivations, _ := store.ListNodeActivations(ctx, created.Run.ID)
			afterGates, _ := store.ListHumanGatesByRun(ctx, created.Run.ID)
			afterRun, _ := store.GetRun(ctx, created.Run.ID)
			afterNodes, _ := store.ListStagePlanNodesByRun(ctx, created.Run.ID)
			if !reflect.DeepEqual(beforeAttempts, afterAttempts) {
				t.Fatal("attempts changed after failed approval")
			}
			if !reflect.DeepEqual(beforeActivations, afterActivations) {
				t.Fatal("activations changed after failed approval")
			}
			if !reflect.DeepEqual(beforeGates, afterGates) {
				t.Fatal("human gates changed after failed approval")
			}
			if !reflect.DeepEqual(beforeRun, afterRun) {
				t.Fatal("run changed after failed approval")
			}
			if !reflect.DeepEqual(beforeNodes, afterNodes) {
				t.Fatal("work packages changed after failed approval")
			}
			if failure == "run" {
				wrapped.failure = ""
				if _, err := engine.ConfirmStage(ctx, input); err != nil {
					t.Fatalf("retry approval after rollback: %v", err)
				}
				gates, _ := store.ListHumanGatesByRun(ctx, created.Run.ID)
				for _, gate := range gates {
					if gate.NodeKey == "plan" && gate.Status != domain.HumanGateResolved {
						t.Fatalf("retried approval did not resolve gate: %+v", gate)
					}
				}
			}
		})
	}
}

func TestConfirmPlanMultiRepoContainerWorkspace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)
	container := t.TempDir()
	proj := seedProjectSubSOPs(t, ctx, store, container)
	proj.Repos = []domain.ProjectRepo{{Name: "api", Path: initTempGitRepo(t)}, {Name: "web", Path: initTempGitRepo(t)}}
	if err := store.UpdateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "multi repo container", BusinessSymptom: "approve container workspace"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan", WorkspaceMode: domain.WorkspaceModeNewWorktree, WorkspacePath: container}); err != nil {
		t.Fatalf("approve multi repo container: %v", err)
	}
}
