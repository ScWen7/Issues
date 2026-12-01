package workflow_test

import (
	"context"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ScWen7/AgentPlatform/internal/bootstrap"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func TestLayeredTimeoutAcrossStepsAndStopRun(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	svc := knowledge.NewService(store)
	if err := bootstrap.EnsureDefaults(ctx, store, svc); err != nil {
		t.Fatal(err)
	}
	proj := seedStopTestProject(t, ctx, store, t.TempDir())
	steps := []domain.StepSpec{
		{Key: "draft", Kind: domain.StepKindAgent, TimeoutMinutes: 1},
		{Key: "verify", Kind: domain.StepKindReview, TimeoutMinutes: 1},
		{Key: "finalize", Kind: domain.StepKindAgent},
	}
	sop := domain.StageSOP{ProjectID: proj.ID, StageKey: domain.StageClarify, Steps: steps}
	if err := domain.ValidateAndNormalizeStageSOP(&sop); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}

	lastStep := make(chan struct{})
	mock := &runtime.MockExecutor{Handler: func(parent context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		deadline, ok := parent.Deadline()
		if left := time.Until(deadline); !ok || left < 5*time.Hour || left > 6*time.Hour {
			t.Errorf("stage deadline remaining %s", left)
		}
		b := req.PromptBreakdown
		if b == nil || b.TaskContextChars == 0 || b.StageDisciplineChars == 0 || b.TaskContextChars+b.StageDisciplineChars+b.ReviewEvidenceChars+b.AgentPromptChars != utf8.RuneCountInString(req.Prompt) {
			t.Errorf("step %s breakdown %+v", req.InjectionMeta.StepKey, b)
		}
		if req.InjectionMeta.StepKey == "finalize" {
			if req.AttemptTimeout != 20*time.Minute {
				t.Errorf("default clarify timeout %s", req.AttemptTimeout)
			}
			close(lastStep)
			<-parent.Done()
			return runtime.ExecuteResult{}, parent.Err()
		}
		if req.AttemptTimeout != time.Minute {
			t.Errorf("custom timeout %s", req.AttemptTimeout)
		}
		res, err := (&runtime.MockExecutor{}).Execute(parent, req)
		res.DurationMS = (40 * time.Second).Milliseconds()
		return res, err
	}}
	engine := workflow.NewEngine(store, mock, svc, runtime.DefaultAliasConfig(), nil)
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "分步超时", BusinessSymptom: "确认每步独立计时"})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.StartNodeAsync(workflow.ExecuteNodeInput{RunID: created.Run.ID, NodeKey: "clarify"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-lastStep:
	case <-time.After(5 * time.Second):
		engine.StopRunWait(ctx, created.Run.ID)
		t.Fatal("third SOP step did not start")
	}
	stopCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if stopped, err := engine.StopRunWait(stopCtx, created.Run.ID); err != nil || !stopped {
		t.Fatalf("stop=%v err=%v", stopped, err)
	}
	attempts, err := store.ListNodeAttempts(ctx, created.Run.ID)
	if err != nil || len(attempts) != 3 {
		t.Fatalf("attempts=%+v err=%v", attempts, err)
	}
	var elapsed int64
	for _, a := range attempts {
		if a.StepKey == "finalize" {
			if a.Status != domain.NodeStatusFailed || a.ErrorMessage != "已手动停止当前执行" {
				t.Fatalf("stopped attempt: %+v", a)
			}
		} else {
			if a.Status != domain.NodeStatusSucceeded {
				t.Fatalf("completed attempt: %+v", a)
			}
			elapsed += a.DurationMS
		}
	}
	if elapsed != (80 * time.Second).Milliseconds() {
		t.Fatalf("completed steps took %dms", elapsed)
	}
}

func TestLayeredTimeoutImplementDefaults(t *testing.T) {
	steps := []domain.StepSpec{
		{Key: "implement", Kind: domain.StepKindAgent, GateTool: "submit_implement_result"},
		{Key: "review", Kind: domain.StepKindReview, GateTool: "submit_review_result"},
	}
	_, _, _, _, _, calls := setupTakeoverSingleSOPFixture(t, steps, nil)
	want := map[string]time.Duration{"implement": 45 * time.Minute, "review": 20 * time.Minute}
	for _, req := range *calls {
		if req.InjectionMeta.StageKey != "implement" {
			continue
		}
		key := req.InjectionMeta.StepKey
		if req.AttemptTimeout != want[key] {
			t.Errorf("%s timeout=%s, want %s", key, req.AttemptTimeout, want[key])
		}
		delete(want, key)
	}
	if len(want) > 0 {
		t.Fatalf("missing steps %v", want)
	}
}
