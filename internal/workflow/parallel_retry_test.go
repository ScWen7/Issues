package workflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func TestFailedPackageRetriesWhileIndependentSiblingRuns(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	proj := seedMultiRepoProject(t, ctx, store, initTempGitRepo(t), initTempGitRepo(t))
	for _, key := range []string{"backend", "frontend"} {
		sop := domain.StageSOP{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: key, Name: key,
			Steps:     []domain.StepSpec{{Key: "implement", Name: "实现", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"}},
			CreatedAt: time.Now(), UpdatedAt: time.Now(),
		}
		if err := store.UpsertStageSOP(ctx, sop); err != nil {
			t.Fatal(err)
		}
	}

	var apiCalls, manageCalls, docCalls, active atomic.Int32
	apiStarted := make(chan struct{}, 2)
	manageStarted := make(chan struct{}, 2)
	releaseFirstAPI := make(chan struct{})
	releaseFirstManage := make(chan struct{})
	releaseRetryAPI := make(chan struct{})
	releaseRetryManage := make(chan struct{})
	mock := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.GateTool != "submit_implement_result" {
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		}
		if n := active.Add(1); n > 2 {
			active.Add(-1)
			return runtime.ExecuteResult{}, fmt.Errorf("parallel workers exceeded configured capacity: %d", n)
		}
		defer active.Add(-1)
		var calls int32
		var release <-chan struct{}
		switch req.InjectionMeta.PlanNodeKey {
		case "api":
			calls = apiCalls.Add(1)
			apiStarted <- struct{}{}
			if calls == 1 {
				release = releaseFirstAPI
			} else {
				release = releaseRetryAPI
			}
		case "manage":
			calls = manageCalls.Add(1)
			manageStarted <- struct{}{}
			if calls == 1 {
				release = releaseFirstManage
			} else {
				release = releaseRetryManage
			}
		case "doc":
			docCalls.Add(1)
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		default:
			return runtime.ExecuteResult{}, fmt.Errorf("unexpected package %q", req.InjectionMeta.PlanNodeKey)
		}
		select {
		case <-release:
		case <-ctx.Done():
			return runtime.ExecuteResult{}, ctx.Err()
		}
		if calls == 1 {
			return runtime.ExecuteResult{}, fmt.Errorf("first attempt failed")
		}
		return (&runtime.MockExecutor{}).Execute(ctx, req)
	}}
	engine := workflow.NewEngine(store, mock, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	t.Cleanup(func() { engine.StopAllRuns(3 * time.Second) })
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "跨仓失败包回修", BusinessSymptom: "两个独立包失败后可并行回修"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AddACs: []domain.AcceptanceCriterion{{ID: "AC-1", Text: "两个包完成后同步文档", Confirmed: true}}, AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	plan := &domain.ExecutionPlan{Version: 1, MaxParallel: 2, Nodes: []domain.PlanNodeSpec{
		{ID: "api", Title: "API", SOPKey: "backend", RepoKey: "backend"},
		{ID: "manage", Title: "Manage", SOPKey: "frontend", RepoKey: "frontend"},
		{ID: "doc", Title: "文档", SOPKey: "frontend", RepoKey: "frontend", Needs: []string{"api", "manage"}},
	}}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan", ExecutionPlan: plan, Async: true}); err != nil {
		t.Fatal(err)
	}
	waitStarted := func(ch <-chan struct{}, label string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s", label)
		}
	}
	waitStatus := func(key string, want domain.PlanNodeStatus) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			nodes, err := store.ListStagePlanNodesByRun(ctx, created.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, node := range nodes {
				if node.NodeKey == key && node.Status == want {
					return
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("package %s did not become %s", key, want)
	}
	retry := func(key string) error {
		return engine.StartRetryStageStepAsync(ctx, workflow.RetryStageStepInput{RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: key, StepKey: "implement", Cascade: true})
	}

	waitStarted(apiStarted, "first API attempt")
	waitStarted(manageStarted, "first manage attempt")
	close(releaseFirstAPI)
	waitStatus("api", domain.PlanNodeStatusFailed)
	if err := retry("api"); err != nil {
		t.Fatalf("failed API package must accept retry while manage is running: %v", err)
	}
	waitStarted(apiStarted, "API retry alongside first manage attempt")
	if err := retry("api"); err == nil {
		t.Fatal("duplicate retry of an executing package must be rejected")
	}
	if manageCalls.Load() != 1 || docCalls.Load() != 0 {
		t.Fatal("retry restarted sibling or dispatched dependent document prematurely")
	}
	close(releaseFirstManage)
	waitStatus("manage", domain.PlanNodeStatusFailed)
	if err := retry("manage"); err != nil {
		t.Fatalf("failed manage package must accept retry while API retry is running: %v", err)
	}
	waitStarted(manageStarted, "manage retry alongside API retry")
	if active.Load() != 2 || apiCalls.Load() != 2 || manageCalls.Load() != 2 || docCalls.Load() != 0 {
		t.Fatal("expected exactly two independent retry workers and no document execution")
	}
	close(releaseRetryAPI)
	waitStatus("api", domain.PlanNodeStatusSucceeded)
	if docCalls.Load() != 0 {
		t.Fatal("document ran before manage retry completed")
	}
	close(releaseRetryManage)
	waitStatus("manage", domain.PlanNodeStatusSucceeded)
	waitStatus("doc", domain.PlanNodeStatusSucceeded)
	waitRetriedRunReady(t, store, created.Run.ID)
	if apiCalls.Load() != 2 || manageCalls.Load() != 2 || docCalls.Load() != 1 {
		t.Fatalf("unexpected call counts: API=%d manage=%d doc=%d", apiCalls.Load(), manageCalls.Load(), docCalls.Load())
	}
}

func TestLatestCheckRetryWhileIndependentPackageRuns(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	project := seedMultiRepoProject(t, ctx, store, initTempGitRepo(t), initTempGitRepo(t))
	backend, err := store.GetStageSOPByKey(ctx, project.ID, domain.StageImplement, "backend")
	if err != nil {
		t.Fatal(err)
	}
	backend.Steps = []domain.StepSpec{
		backend.Steps[0],
		{Key: "check", Name: "后端构建", Kind: domain.StepKindCheck, Commands: []string{"echo frozen-command; false"}},
	}
	if err := store.UpsertStageSOP(ctx, backend); err != nil {
		t.Fatal(err)
	}
	var apiCalls, manageCalls, docCalls atomic.Int32
	manageStarted := make(chan struct{})
	releaseManage := make(chan struct{})
	mock := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.GateTool == "submit_implement_result" {
			switch req.InjectionMeta.PlanNodeKey {
			case "api":
				apiCalls.Add(1)
			case "manage":
				manageCalls.Add(1)
				close(manageStarted)
				select {
				case <-releaseManage:
				case <-ctx.Done():
					return runtime.ExecuteResult{}, ctx.Err()
				}
			case "doc":
				docCalls.Add(1)
			}
		}
		return (&runtime.MockExecutor{}).Execute(ctx, req)
	}}
	engine := workflow.NewEngine(store, mock, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	t.Cleanup(func() { engine.StopAllRuns(3 * time.Second) })
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: project.ID, Title: "并行阶段更新检查命令", BusinessSymptom: "保留编码结果重试新命令"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AddACs: []domain.AcceptanceCriterion{{ID: "AC-1", Text: "两包检查通过后同步文档", Confirmed: true}}, AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	plan := &domain.ExecutionPlan{Version: 1, MaxParallel: 2, Nodes: []domain.PlanNodeSpec{
		{ID: "api", Title: "API", SOPKey: "backend", RepoKey: "backend"},
		{ID: "manage", Title: "Manage", SOPKey: "frontend", RepoKey: "frontend"},
		{ID: "doc", Title: "文档", SOPKey: "frontend", RepoKey: "frontend", Needs: []string{"api", "manage"}},
	}}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan", ExecutionPlan: plan, Async: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-manageStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("manage did not start alongside API")
	}
	waitNode := func(key string, status domain.PlanNodeStatus) domain.StagePlanNode {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			nodes, err := store.ListStagePlanNodesByRun(ctx, created.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, node := range nodes {
				if node.NodeKey == key && node.Status == status {
					return node
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("package %s did not become %s", key, status)
		return domain.StagePlanNode{}
	}
	apiNode := waitNode("api", domain.PlanNodeStatusFailed)
	attempts, err := store.ListNodeAttempts(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var oldCheck domain.NodeAttempt
	for _, attempt := range attempts {
		if attempt.PlanNodeID == apiNode.ID && attempt.EffectiveStepKey() == "check" {
			oldCheck = attempt
		}
	}
	if oldCheck.Status != domain.NodeStatusFailed {
		t.Fatalf("initial API check was not recorded as failed: %+v", oldCheck)
	}
	backend.Steps[1].Commands = []string{"echo latest-command"}
	if err := store.UpsertStageSOP(ctx, backend); err != nil {
		t.Fatal(err)
	}
	if err := engine.StartRetryStageStepAsync(ctx, workflow.RetryStageStepInput{
		RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: "api", StepKey: "check", Cascade: true,
		LatestCheckCommands: []string{"echo latest-command"},
	}); err != nil {
		t.Fatalf("latest-command check retry while manage runs: %v", err)
	}
	waitNode("api", domain.PlanNodeStatusSucceeded)
	waitNode("manage", domain.PlanNodeStatusRunning)
	if apiCalls.Load() != 1 || manageCalls.Load() != 1 || docCalls.Load() != 0 {
		t.Fatal("check retry re-executed coding, interrupted sibling, or dispatched document early")
	}
	attempts, err = store.ListNodeAttempts(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var latestCheck domain.NodeAttempt
	for _, attempt := range attempts {
		if attempt.PlanNodeID == apiNode.ID && attempt.EffectiveStepKey() == "check" && attempt.ID != oldCheck.ID {
			latestCheck = attempt
		}
	}
	var artifacts struct {
		CheckerReport domain.CheckerReport `json:"checkerReport"`
	}
	if err := json.Unmarshal([]byte(latestCheck.ArtifactsJSON), &artifacts); err != nil {
		t.Fatal(err)
	}
	if latestCheck.Status != domain.NodeStatusSucceeded || len(artifacts.CheckerReport.CommandResults) != 1 || artifacts.CheckerReport.CommandResults[0].Command != "echo latest-command" {
		t.Fatalf("retry must record and execute latest check command: %+v", artifacts.CheckerReport)
	}
	preserved, err := store.GetNodeAttempt(ctx, oldCheck.ID)
	if err != nil || preserved.ArtifactsJSON != oldCheck.ArtifactsJSON || preserved.Status != domain.NodeStatusFailed {
		t.Fatalf("original failed report changed: %v", err)
	}
	frozen, err := store.GetNodeActivation(ctx, apiNode.ActivationID)
	if err != nil || frozen.SubSOPSnapshots["backend"].Steps[1].Commands[0] != "echo frozen-command; false" {
		t.Fatalf("frozen SOP changed: %v", err)
	}
	close(releaseManage)
	waitNode("manage", domain.PlanNodeStatusSucceeded)
	waitNode("doc", domain.PlanNodeStatusSucceeded)
	waitRetriedRunReady(t, store, created.Run.ID)
	if apiCalls.Load() != 1 || manageCalls.Load() != 1 || docCalls.Load() != 1 {
		t.Fatal("expected one execution per coding package and document")
	}
}

func waitRetriedRunReady(t *testing.T, store *postgres.Store, runID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		run, err := store.GetRun(t.Context(), runID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status == domain.RunStatusReadyForAccept {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("run did not become ready for acceptance after both package retries completed")
}
