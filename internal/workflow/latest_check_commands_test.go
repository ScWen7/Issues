package workflow_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func TestRetryFailedCheckWithLatestCommands(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	project := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
	sop, err := store.GetStageSOPByKey(ctx, project.ID, domain.StageImplement, "backend")
	if err != nil {
		t.Fatal(err)
	}
	sop.Steps = []domain.StepSpec{
		sop.Steps[0],
		{Key: "check", Name: "构建检查", Kind: domain.StepKindCheck, Commands: []string{"false"}},
	}
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: project.ID, Title: "更新构建命令", BusinessSymptom: "构建脚本更新"})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, engine, created.Run.ID, &domain.ExecutionPlan{
		Version: 1,
		Nodes:   []domain.PlanNodeSpec{{ID: "api", Title: "接口实现", SOPKey: "backend"}},
	})
	activations, err := store.ListNodeActivations(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var activation domain.NodeActivation
	for _, candidate := range activations {
		if candidate.EffectiveStageKey() == domain.StageImplement {
			activation = candidate
		}
	}
	node, err := store.GetStagePlanNodeByKey(ctx, activation.ID, "api")
	if err != nil || node.Status != domain.PlanNodeStatusFailed {
		t.Fatalf("expected failed work package: %+v %v", node, err)
	}
	attempts, err := store.ListNodeAttempts(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var oldCheck domain.NodeAttempt
	for _, attempt := range attempts {
		if attempt.PlanNodeID == node.ID && attempt.EffectiveStepKey() == "check" {
			oldCheck = attempt
		}
	}
	if oldCheck.Status != domain.NodeStatusFailed {
		t.Fatalf("expected initial failed check: %+v", oldCheck)
	}
	sop.Steps[1].Commands = []string{"echo latest-command"}
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}
	input := workflow.RetryStageStepInput{
		RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: "api",
		StepKey: "check", LatestCheckCommands: []string{"echo stale-command"},
	}
	for _, commands := range [][]string{input.LatestCheckCommands, {}} {
		input.LatestCheckCommands = commands
		if _, err := engine.RetryStageStep(ctx, input); !errors.Is(err, workflow.ErrInvalidAdvance) {
			t.Fatalf("expected unconfirmed commands rejected: %v", err)
		}
		unchanged, _ := store.GetStagePlanNodeByKey(ctx, activation.ID, "api")
		currentAttempts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
		if unchanged.Status != domain.PlanNodeStatusFailed || len(currentAttempts) != len(attempts) {
			t.Fatal("rejected command selection mutated the work package or attempts")
		}
	}
	input.StepKey = "implement"
	input.LatestCheckCommands = slices.Clone(sop.Steps[1].Commands)
	if _, err := engine.RetryStageStep(ctx, input); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected command override for agent step to be rejected: %v", err)
	}
	input.StepKey = "check"
	input.LatestCheckCommands = slices.Clone(sop.Steps[1].Commands)
	check, err := engine.RetryStageStep(ctx, input)
	if err != nil || check.Status != domain.NodeStatusSucceeded {
		t.Fatalf("latest-command retry failed: %+v %v", check, err)
	}
	var artifacts struct {
		CheckerReport domain.CheckerReport `json:"checkerReport"`
	}
	if err := json.Unmarshal([]byte(check.ArtifactsJSON), &artifacts); err != nil {
		t.Fatal(err)
	}
	if len(artifacts.CheckerReport.CommandResults) != 1 || artifacts.CheckerReport.CommandResults[0].Command != "echo latest-command" {
		t.Fatalf("attempt must record commands actually executed: %+v", artifacts.CheckerReport)
	}
	frozen, err := store.GetNodeActivation(ctx, activation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if commands := frozen.SubSOPSnapshots["backend"].Steps[1].Commands; !slices.Equal(commands, []string{"false"}) {
		t.Fatalf("frozen SOP changed: %v", commands)
	}
	oldAfter, err := store.GetNodeAttempt(ctx, oldCheck.ID)
	if err != nil || oldAfter.ArtifactsJSON != oldCheck.ArtifactsJSON {
		t.Fatalf("historical check report changed: %v", err)
	}
}
