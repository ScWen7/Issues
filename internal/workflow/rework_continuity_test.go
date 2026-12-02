package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

const (
	firstIssue   = "空输入时返回错误"
	secondIssue  = "分页时保留查询条件"
	approvedPlan = "施工方案：更新输入校验与分页查询"
)

type continuityRun struct {
	engine          *workflow.Engine
	store           *postgres.Store
	runID           string
	coding, reviews []runtime.ExecuteRequest
}

type continuityReviewOptions struct {
	agent       *domain.Agent
	omitContext bool
	onReview    func(context.Context, runtime.ExecuteRequest, int) (runtime.ExecuteResult, error)
}

func startContinuityRun(t *testing.T, onCode func(context.Context, runtime.ExecuteRequest, int) (runtime.ExecuteResult, error), reviewOptions ...continuityReviewOptions) *continuityRun {
	t.Helper()
	ctx := t.Context()
	store := pgtest.Open(t)
	proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
	sop, err := store.GetStageSOPByKey(ctx, proj.ID, domain.StageImplement, "backend")
	if err != nil {
		t.Fatal(err)
	}
	sop.Steps = slices.Insert(sop.Steps, 1, domain.StepSpec{Key: "check", Name: "自检", Kind: domain.StepKindCheck, Commands: []string{"true"}})
	var reviewOption continuityReviewOptions
	if len(reviewOptions) > 0 {
		reviewOption = reviewOptions[0]
	}
	if reviewOption.agent != nil {
		if err := store.CreateAgent(ctx, *reviewOption.agent); err != nil {
			t.Fatal(err)
		}
		sop.Steps[2].AgentID = reviewOption.agent.ID
	}
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}
	r := &continuityRun{store: store}
	exec := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		var payload string
		verdict, session := "pass", ""
		switch req.GateTool {
		case "submit_plan_result":
			payload = fmt.Sprintf(`{"plan_markdown":%q,"verdict":"pass"}`, approvedPlan)
		case "submit_implement_result":
			r.coding = append(r.coding, req)
			if len(r.coding) > 1 && onCode != nil {
				return onCode(ctx, req, len(r.coding))
			}
			session = fmt.Sprintf("sess-code-%d", len(r.coding))
			payload = `{"summary":"完成编码","verdict":"pass"}`
		case "submit_review_result":
			r.reviews = append(r.reviews, req)
			if req.OnEvent != nil && !reviewOption.omitContext {
				req.OnEvent(runtime.StreamEvent{Type: domain.EventTypeSystem, Payload: map[string]any{
					"event": "execution_context", "provider": req.Model.Provider, "model": req.Model.Model,
					"agent": map[string]any{"id": req.InjectionMeta.AgentID},
				}})
			}
			if reviewOption.onReview != nil {
				return reviewOption.onReview(ctx, req, len(r.reviews))
			}
			session = "sess-review"
			if len(r.reviews) == 1 {
				verdict = "rework"
				payload = fmt.Sprintf(`{"verdict":"rework","blocking_issues":[%q,%q,%q]}`, firstIssue, " "+firstIssue, secondIssue)
			} else {
				payload = fmt.Sprintf(`{"verdict":"pass","review_summary":"已核对","ac_coverage":[],"prior_issues_check":[{"issue":%q,"status":"resolved","evidence":"输入校验测试通过"},{"issue":%q,"status":"resolved","evidence":"分页测试通过"}]}`, firstIssue, secondIssue)
			}
		default:
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		}
		return runtime.ExecuteResult{SessionID: session, GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: verdict, Payload: json.RawMessage(payload)}}, nil
	}}
	r.engine = workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	r.engine.WorktreeRoot = t.TempDir()
	created, err := r.engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "分页修复", BusinessSymptom: "分页异常"})
	if err != nil {
		t.Fatal(err)
	}
	r.runID = created.Run.ID
	driveClarifyAndPlan(t, ctx, r.engine, r.runID, &domain.ExecutionPlan{Version: 1, Nodes: []domain.PlanNodeSpec{{ID: "pkg", Title: "查询接口", SOPKey: "backend", Objective: "修复分页"}}})
	if len(r.coding) != 1 || len(r.reviews) != 1 {
		t.Fatalf("initial coding/review calls %d/%d", len(r.coding), len(r.reviews))
	}
	return r
}

func (r *continuityRun) retryInput() workflow.RetryStageStepInput {
	return workflow.RetryStageStepInput{RunID: r.runID, StageKey: domain.StageImplement, PlanNodeKey: "pkg", StepKey: "implement", Cascade: true}
}

func checkIssueCounts(t *testing.T, prompt string, n int) {
	t.Helper()
	for _, issue := range []string{firstIssue, secondIssue} {
		if strings.Count(prompt, issue) != n {
			t.Fatalf("expected %q %d times in prompt:\n%s", issue, n, prompt)
		}
	}
}

func TestInterruptedReworkContinuesThroughIndependentReview(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	started := make(chan struct{})
	r := startContinuityRun(t, func(ctx context.Context, req runtime.ExecuteRequest, n int) (runtime.ExecuteResult, error) {
		if n == 2 {
			close(started)
			<-ctx.Done()
			return runtime.ExecuteResult{}, ctx.Err()
		}
		return (&runtime.MockExecutor{}).Execute(ctx, req)
	})
	in := r.retryInput()
	in.PromptOverride = "补充回归测试；" + firstIssue
	if err := r.engine.StartRetryStageStepAsync(ctx, in); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("second coding attempt did not start")
	}
	if stopped, err := r.engine.StopRunWait(ctx, r.runID); !stopped || err != nil {
		t.Fatalf("stop=%v err=%v", stopped, err)
	}
	if _, err := r.engine.RetryStageStep(ctx, r.retryInput()); err != nil {
		t.Fatal(err)
	}
	if len(r.coding) != 3 || len(r.reviews) != 2 {
		t.Fatalf("coding/review calls %d/%d", len(r.coding), len(r.reviews))
	}
	for _, req := range r.coding[1:] {
		if req.ResumeSession != "sess-code-1" || req.InjectionMeta.ResumedFromAttemptID != r.coding[0].AttemptID || req.InjectionMeta.ResumedFromAttemptNum != 1 || req.InjectionMeta.CarriedReworkCount != 2 {
			t.Fatalf("resume %q, meta %+v", req.ResumeSession, req.InjectionMeta)
		}
		for _, p := range []string{req.Prompt, req.ResumePrompt} {
			checkIssueCounts(t, p, 1)
			if !strings.Contains(p, in.PromptOverride) {
				t.Fatal(p)
			}
			for _, wantDiscipline := range []string{"返工修复纪律", "仅修复仍开放的阻塞项", "直接因果关系", "严禁为通过测试而改弱原有断言"} {
				if !strings.Contains(p, wantDiscipline) {
					t.Fatalf("expected rework discipline %q in prompt:\n%s", wantDiscipline, p)
				}
			}
		}
		if !strings.Contains(req.Prompt, approvedPlan) || strings.Contains(req.ResumePrompt, approvedPlan) || !strings.Contains(req.ResumePrompt, "#1") {
			t.Fatal("unexpected full or resume prompt", req)
		}
	}
	atts, err := r.store.ListNodeAttempts(ctx, r.runID)
	if err != nil {
		t.Fatal(err)
	}
	checkCount := 0
	for _, a := range atts {
		if a.StepKey == "check" && a.Status == domain.NodeStatusSucceeded {
			checkCount++
		}
	}
	if checkCount != 2 {
		t.Fatalf("successful checks=%d", checkCount)
	}
	last, err := r.store.GetNodeAttempt(ctx, r.coding[2].AttemptID)
	if err != nil || last.PromptOverride != in.PromptOverride || last.AttemptNumber != 3 {
		t.Fatalf("persisted attempt %+v, %v", last, err)
	}
	rev := r.reviews[1]
	checkIssueCounts(t, rev.Prompt, 1)
	if rev.ResumeSession != "sess-review" || rev.ResumePrompt == "" || !strings.Contains(rev.Prompt, "上轮审查阻塞项复核清单（来自第 1 次审查") || !strings.Contains(rev.Prompt, "prior_issues_check") {
		t.Fatalf("review continuity missing: session=%q resumePrompt=%t", rev.ResumeSession, rev.ResumePrompt != "")
	}
	checkIssueCounts(t, rev.ResumePrompt, 1)
	if strings.Contains(rev.ResumePrompt, approvedPlan) || !strings.Contains(rev.ResumePrompt, "prior_issues_check") {
		t.Fatal("review resume must carry incremental evidence and preserve the full prompt for fallback")
	}
	result, err := r.store.GetNodeAttempt(ctx, rev.AttemptID)
	if err != nil || result.Status != domain.NodeStatusSucceeded || !strings.Contains(result.GatePayloadJSON, "prior_issues_check") {
		t.Fatalf("review %+v, %v", result, err)
	}
	// Another review after a pass no longer needs the previous checklist.
	in = r.retryInput()
	in.StepKey = "review"
	if _, err := r.engine.RetryStageStep(ctx, in); err != nil {
		t.Fatal(err)
	}
	if len(r.reviews) != 3 {
		t.Fatal("missing third review")
	}
	checkIssueCounts(t, r.reviews[2].Prompt, 0)
}

func TestDirectReworkRetries(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"step", "work-package", "switch-model", "new-agreement"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := startContinuityRun(t, nil)
			ctx := t.Context()
			in := r.retryInput()
			if mode == "switch-model" {
				in.ModelOverride = &domain.ModelSpec{Provider: "codex", Model: "alternative"}
			}
			if mode == "new-agreement" {
				// Seed the same activation with evidence from before the current
				// approved agreement. Keep the current plan approval valid.
				attempts, err := r.store.ListNodeAttempts(ctx, r.runID)
				if err != nil {
					t.Fatal(err)
				}
				for _, a := range attempts {
					if a.StageKey != domain.StageImplement {
						continue
					}
					a.AgreementVersion--
					if err := r.store.UpdateNodeAttempt(ctx, a); err != nil {
						t.Fatal(err)
					}
				}
			}
			var err error
			if mode == "work-package" {
				_, err = r.engine.RetryPlanNode(ctx, workflow.RetryPlanNodeInput{RunID: r.runID, NodeKey: "pkg"})
			} else {
				_, err = r.engine.RetryStageStep(ctx, in)
			}
			if err != nil || len(r.coding) != 2 || len(r.reviews) != 2 {
				t.Fatalf("coding/review calls %d/%d err=%v", len(r.coding), len(r.reviews), err)
			}
			req := r.coding[1]
			if mode == "new-agreement" {
				checkIssueCounts(t, req.Prompt, 0)
				checkIssueCounts(t, r.reviews[1].Prompt, 0)
			} else {
				checkIssueCounts(t, req.Prompt, 1)
			}
			if mode == "new-agreement" || mode == "switch-model" {
				if req.ResumeSession != "" || req.ResumePrompt != "" {
					t.Fatalf("unexpected resume: %s", req.ResumeSession)
				}
			} else if req.ResumeSession != "sess-code-1" {
				t.Fatal("missing reusable coding session")
			}
		})
	}
}

// Fail the original session and accept the fresh turn through its injected Gate output.
type missingCodingSession struct {
	prompts  []string
	sessions []string
	gateTool string
}

func (b *missingCodingSession) Execute(_ context.Context, _ string, prompt string, opts runtime.BackendExecOptions) (*runtime.BackendSession, error) {
	b.prompts = append(b.prompts, prompt)
	b.sessions = append(b.sessions, opts.ResumeSessionID)
	if opts.ResumeSessionID != "" {
		return nil, errors.New("session expired")
	}
	var cfg struct {
		Servers map[string]struct{ Args []string } `json:"mcpServers"`
	}
	if err := json.Unmarshal(opts.McpConfig, &cfg); err != nil {
		return nil, err
	}
	args := cfg.Servers["agentplatform-gate"].Args
	i := slices.Index(args, "--output")
	if i < 0 || i+1 >= len(args) {
		return nil, errors.New("missing Gate output")
	}
	toolName := b.gateTool
	if toolName == "" {
		toolName = "submit_implement_result"
	}
	submission := runtime.GateSubmission{
		ToolName: toolName, Verdict: "pass",
		Payload: json.RawMessage(fmt.Sprintf(`{"verdict":"pass","review_summary":"复审通过","ac_coverage":[],"prior_issues_check":[{"issue":%q,"status":"resolved","evidence":"已核对"},{"issue":%q,"status":"resolved","evidence":"已核对"}]}`, firstIssue, secondIssue)),
	}
	raw, err := json.Marshal(submission)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(args[i+1], raw, 0600); err != nil {
		return nil, err
	}
	msgs := make(chan runtime.BackendMessage)
	close(msgs)
	res := make(chan runtime.BackendResult, 1)
	res <- runtime.BackendResult{Status: "completed", SessionID: "fresh"}
	close(res)
	return &runtime.BackendSession{Messages: msgs, Result: res}, nil
}

func TestReworkResumeFailureReplaysApprovedPlan(t *testing.T) {
	t.Parallel()
	backend := &missingCodingSession{}
	exec := runtime.NewGateEnforcingExecutor(backend, "agentplatform")
	r := startContinuityRun(t, func(ctx context.Context, req runtime.ExecuteRequest, _ int) (runtime.ExecuteResult, error) {
		return exec.Execute(ctx, req)
	})
	if _, err := r.engine.RetryStageStep(t.Context(), r.retryInput()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(backend.sessions, []string{"sess-code-1", ""}) || len(r.reviews) != 2 {
		t.Fatalf("backend sessions %v, reviews=%d", backend.sessions, len(r.reviews))
	}
	if strings.Contains(backend.prompts[0], approvedPlan) || !strings.Contains(backend.prompts[1], approvedPlan) {
		t.Fatal("unexpected prompts", backend.prompts)
	}
	checkIssueCounts(t, backend.prompts[1], 1)
}

func TestInterruptedReviewDoesNotErasePriorChecklist(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	started := make(chan struct{})
	failNextReview := true
	store := pgtest.Open(t)
	proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
	var codingCalls, reviewCalls []runtime.ExecuteRequest
	exec := &runtime.MockExecutor{Handler: func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		switch req.GateTool {
		case "submit_plan_result":
			return runtime.ExecuteResult{GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(fmt.Sprintf(`{"plan_markdown":%q,"verdict":"pass"}`, approvedPlan))}}, nil
		case "submit_implement_result":
			codingCalls = append(codingCalls, req)
			return runtime.ExecuteResult{SessionID: "sess-c1", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"summary":"ok","verdict":"pass"}`)}}, nil
		case "submit_review_result":
			reviewCalls = append(reviewCalls, req)
			if len(reviewCalls) == 1 {
				return runtime.ExecuteResult{SessionID: "rev-1", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "rework", Payload: json.RawMessage(fmt.Sprintf(`{"verdict":"rework","blocking_issues":[%q,%q]}`, firstIssue, secondIssue))}}, nil
			}
			if failNextReview {
				close(started)
				<-callCtx.Done()
				return runtime.ExecuteResult{}, callCtx.Err()
			}
			return runtime.ExecuteResult{SessionID: "rev-3", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","review_summary":"ok","ac_coverage":[]}`)}}, nil
		default:
			return (&runtime.MockExecutor{}).Execute(callCtx, req)
		}
	}}
	eng := workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()
	created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "复审中断恢复", BusinessSymptom: "复审中断"})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, eng, created.Run.ID, &domain.ExecutionPlan{Version: 1, Nodes: []domain.PlanNodeSpec{{ID: "pkg", Title: "查询接口", SOPKey: "backend"}}})
	if err := eng.StartRetryStageStepAsync(ctx, workflow.RetryStageStepInput{RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: "pkg", StepKey: "implement", Cascade: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("re-review did not start")
	}
	if stopped, err := eng.StopRunWait(ctx, created.Run.ID); !stopped || err != nil {
		t.Fatalf("stop=%v err=%v", stopped, err)
	}
	failNextReview = false
	// Retry coding (without extra override) OR retry review: neither should lose the 2 prior issues!
	if _, err := eng.RetryStageStep(ctx, workflow.RetryStageStepInput{RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: "pkg", StepKey: "implement", Cascade: true}); err != nil {
		t.Fatal(err)
	}
	if len(codingCalls) != 3 || len(reviewCalls) != 3 {
		t.Fatalf("coding/review=%d/%d", len(codingCalls), len(reviewCalls))
	}
	checkIssueCounts(t, codingCalls[2].Prompt, 1)
	checkIssueCounts(t, codingCalls[2].ResumePrompt, 1)
	checkIssueCounts(t, reviewCalls[2].Prompt, 1)
	if !strings.Contains(reviewCalls[2].Prompt, "来自第 1 次审查") {
		t.Fatalf("expected prior review source from #1, got:\n%s", reviewCalls[2].Prompt)
	}
}

func TestReReviewUsesExactInterRoundTreeDiff(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)

	proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
	sop, err := store.GetStageSOPByKey(ctx, proj.ID, domain.StageImplement, "backend")
	if err != nil {
		t.Fatal(err)
	}
	sop.Steps = slices.Insert(sop.Steps, 1, domain.StepSpec{Key: "check", Name: "自检", Kind: domain.StepKindCheck, Commands: []string{"true"}})
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}

	var codingCalls, reviewCalls []runtime.ExecuteRequest
	exec := &runtime.MockExecutor{Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		switch req.GateTool {
		case "submit_plan_result":
			return runtime.ExecuteResult{
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "pass",
					Payload:  json.RawMessage(fmt.Sprintf(`{"plan_markdown":%q,"verdict":"pass"}`, approvedPlan)),
				},
			}, nil
		case "submit_implement_result":
			codingCalls = append(codingCalls, req)
			switch len(codingCalls) {
			case 1:
				if err := os.WriteFile(filepath.Join(req.WorkspacePath, "file_a.txt"), []byte("alpha v1\n"), 0o644); err != nil {
					return runtime.ExecuteResult{}, err
				}
			case 2:
				if err := os.WriteFile(filepath.Join(req.WorkspacePath, "file_b.txt"), []byte("beta v1\n"), 0o644); err != nil {
					return runtime.ExecuteResult{}, err
				}
			case 3:
				// Deliberately leave working tree unchanged to exercise same_tree review mode.
			case 4:
				if err := os.WriteFile(filepath.Join(req.WorkspacePath, "file_c.txt"), []byte("gamma v1\n"), 0o644); err != nil {
					return runtime.ExecuteResult{}, err
				}
			}
			return runtime.ExecuteResult{
				SessionID: fmt.Sprintf("sess-code-%d", len(codingCalls)),
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "pass",
					Payload:  json.RawMessage(`{"summary":"完成编码","verdict":"pass"}`),
				},
			}, nil
		case "submit_review_result":
			reviewCalls = append(reviewCalls, req)
			if len(reviewCalls) <= 3 {
				return runtime.ExecuteResult{
					SessionID: fmt.Sprintf("sess-rev-%d", len(reviewCalls)),
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool,
						Verdict:  "rework",
						Payload:  json.RawMessage(`{"verdict":"rework","review_summary":"需要继续收敛","ac_coverage":[],"blocking_issues":["修复边界校验"]}`),
					},
				}, nil
			}
			return runtime.ExecuteResult{
				SessionID: "sess-rev-4",
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "pass",
					Payload:  json.RawMessage(`{"verdict":"pass","review_summary":"已收敛通过","ac_coverage":[]}`),
				},
			}, nil
		default:
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		}
	}}

	eng := workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()

	created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "轮间差异复审", BusinessSymptom: "多轮收敛"})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, eng, created.Run.ID, &domain.ExecutionPlan{
		Version: 1,
		Nodes:   []domain.PlanNodeSpec{{ID: "pkg", Title: "后端包", SOPKey: "backend", Objective: "修复接口"}},
	})
	if len(reviewCalls) != 1 {
		t.Fatalf("expected 1 initial review, got %d", len(reviewCalls))
	}
	if !strings.Contains(reviewCalls[0].Prompt, "## 本次任务真实增量 Git Diff") || !strings.Contains(reviewCalls[0].Prompt, "+alpha v1") {
		t.Fatalf("expected initial cumulative diff in R1, got:\n%s", reviewCalls[0].Prompt)
	}

	// Scenario 1: inter_round diff between R1 (file_a.txt) and R2 (file_b.txt).
	retryIn := workflow.RetryStageStepInput{RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: "pkg", StepKey: "implement", Cascade: true}
	if _, err := eng.RetryStageStep(ctx, retryIn); err != nil {
		t.Fatal(err)
	}
	if len(reviewCalls) != 2 {
		t.Fatalf("expected 2 reviews, got %d", len(reviewCalls))
	}
	r2 := reviewCalls[1].Prompt
	for _, want := range []string{
		"本轮修复变更文件清单（自第 1 次审查",
		"自第 1 次审查以来的轮间 Git Diff",
		"+beta v1",
		"本任务相对基线累计触达 2 个文件",
		"变更文件 2 个",
		"多轮复审收敛纪律",
	} {
		if !strings.Contains(r2, want) {
			t.Fatalf("expected %q in R2 inter-round prompt, got:\n%s", want, r2)
		}
	}
	if strings.Contains(r2, "+alpha v1") || strings.Contains(r2, "## 实际变更文件清单") {
		t.Fatalf("expected R2 inter-round prompt to exclude R1 diff content and cumulative header, got:\n%s", r2)
	}
	deltaSection := r2[strings.Index(r2, "## 本轮修复变更文件清单"):strings.Index(r2, "## 自第 1 次审查以来的轮间 Git Diff")]
	if !strings.Contains(deltaSection, "file_b.txt") || strings.Contains(deltaSection, "file_a.txt") {
		t.Fatalf("expected delta file list to contain only file_b.txt, got:\n%s", deltaSection)
	}

	// Scenario 2: same_tree when coding made zero tree changes between R2 and R3.
	if _, err := eng.RetryStageStep(ctx, retryIn); err != nil {
		t.Fatal(err)
	}
	if len(reviewCalls) != 3 {
		t.Fatalf("expected 3 reviews, got %d", len(reviewCalls))
	}
	r3 := reviewCalls[2].Prompt
	for _, want := range []string{
		"自第 2 次审查以来的轮间变更（代码未变化）",
		"当前代码树快照与第 2 次审查一致",
	} {
		if !strings.Contains(r3, want) {
			t.Fatalf("expected %q in R3 same-tree prompt, got:\n%s", want, r3)
		}
	}
	if strings.Contains(r3, "## 本次任务真实增量 Git Diff") || strings.Contains(r3, "## 自第 2 次审查以来的轮间 Git Diff") {
		t.Fatalf("expected no diff block in R3 same-tree prompt, got:\n%s", r3)
	}

	// Scenario 3: missing prior tree OID must honestly fall back to cumulative diff instead of ResolveTreeOID silent head^{tree} fallback.
	atts, err := store.ListNodeAttempts(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	updatedR3 := false
	for _, a := range atts {
		if a.StepKey == "review" && a.AttemptNumber == 3 {
			headPart, _ := runtime.ParseSnapshotToken(a.HeadCommit)
			a.HeadCommit = headPart + ":deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
			if err := store.UpdateNodeAttempt(ctx, a); err != nil {
				t.Fatal(err)
			}
			updatedR3 = true
			break
		}
	}
	if !updatedR3 {
		t.Fatal("failed to locate R3 review attempt")
	}

	if _, err := eng.RetryStageStep(ctx, retryIn); err != nil {
		t.Fatal(err)
	}
	if len(reviewCalls) != 4 {
		t.Fatalf("expected 4 reviews, got %d", len(reviewCalls))
	}
	r4 := reviewCalls[3].Prompt
	for _, want := range []string{
		"第 3 次审查的代码树快照不可用，以下回退展示本次任务相对基线的累计变更与 Git Diff",
		"## 本次任务累计 Git Diff",
		"+alpha v1",
		"+gamma v1",
	} {
		if !strings.Contains(r4, want) {
			t.Fatalf("expected %q in R4 fallback prompt, got:\n%s", want, r4)
		}
	}
	if strings.Contains(r4, "## 本轮修复变更文件清单") {
		t.Fatalf("expected R4 fallback not to claim inter-round delta list, got:\n%s", r4)
	}
}

func TestReReviewStripsAgentPromptTemplateAndResetsSessionAfterCircuitBreak(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
	implAgent := domain.Agent{
		ID:          "agent-impl-session-reset",
		Name:        "编码工程师",
		ModelAlias:  "implementer",
		SandboxMode: "workspace-write",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	revAgent := domain.Agent{
		ID:           "agent-rev-strip-check",
		Name:         "全量初审员",
		ModelAlias:   "reviewer",
		SystemPrompt: "FULL_AGENT_SYSTEM_PROMPT_MARKER_ONLY_FOR_FIRST_REVIEW",
		SandboxMode:  "read-only",
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	for _, ag := range []domain.Agent{implAgent, revAgent} {
		if err := store.CreateAgent(ctx, ag); err != nil {
			t.Fatal(err)
		}
	}

	sop, err := store.GetStageSOPByKey(ctx, proj.ID, domain.StageImplement, "backend")
	if err != nil {
		t.Fatal(err)
	}
	sop.Steps = []domain.StepSpec{
		{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, AgentID: implAgent.ID, ModelAlias: "implementer", GateTool: "submit_implement_result"},
		{Key: "check", Name: "自检", Kind: domain.StepKindCheck, Commands: []string{"true"}},
		{Key: "review", Name: "审查", Kind: domain.StepKindReview, AgentID: revAgent.ID, ModelAlias: "reviewer", PromptTemplate: "FULL_SOP_NODE_TEMPLATE_MARKER_ONLY_FOR_FIRST_REVIEW", GateTool: "submit_review_result"},
	}
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}

	var implReqs []runtime.ExecuteRequest
	var revReqs []runtime.ExecuteRequest
	exec := &runtime.MockExecutor{Handler: func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		switch req.GateTool {
		case "submit_plan_result":
			return runtime.ExecuteResult{GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"plan_markdown":"plan","verdict":"pass"}`)}}, nil
		case "submit_implement_result":
			implReqs = append(implReqs, req)
			fname := fmt.Sprintf("work_%d.txt", len(implReqs))
			_ = os.WriteFile(filepath.Join(req.WorkspacePath, fname), []byte(fmt.Sprintf("v%d\n", len(implReqs))), 0o644)
			return runtime.ExecuteResult{
				SessionID: fmt.Sprintf("code-sess-%d", len(implReqs)),
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "pass",
					Payload:  json.RawMessage(fmt.Sprintf(`{"verdict":"pass","summary":"done","changed_files":[%q]}`, fname)),
				},
			}, nil
		case "submit_review_result":
			revReqs = append(revReqs, req)
			n := len(revReqs)
			if n == 1 {
				return runtime.ExecuteResult{
					SessionID: "rev-sess-1",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool,
						Verdict:  "rework",
						Payload:  json.RawMessage(`{"verdict":"rework","review_summary":"首轮P1阻塞","ac_coverage":[],"blocking_issues":["[P1] 缺少空值判断"]}`),
					},
				}, nil
			}
			if n == 2 {
				return runtime.ExecuteResult{
					SessionID: "rev-sess-2",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool,
						Verdict:  "rework",
						Payload:  json.RawMessage(`{"verdict":"rework","review_summary":"二轮复审仍阻断","ac_coverage":[],"prior_issues_check":[{"issue":"[P1] 缺少空值判断","status":"unresolved","evidence":"仍未校验"}],"blocking_issues":["[P1] 缺少空值判断"]}`),
					},
				}, nil
			}
			return runtime.ExecuteResult{
				SessionID: "rev-sess-3",
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "pass",
					Payload:  json.RawMessage(`{"verdict":"pass","review_summary":"已修复通过","ac_coverage":[],"prior_issues_check":[{"issue":"[P1] 缺少空值判断","status":"resolved","evidence":"已补齐"}]}`),
				},
			}, nil
		default:
			return (&runtime.MockExecutor{}).Execute(callCtx, req)
		}
	}}

	eng := workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()
	created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "复审精简与会话重置", BusinessSymptom: "验证会话重置"})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, eng, created.Run.ID, &domain.ExecutionPlan{
		Version: 1,
		Nodes:   []domain.PlanNodeSpec{{ID: "pkg", Title: "接口", SOPKey: "backend"}},
	})

	// Round 1 review must include full agent system prompt and full SOP template.
	if len(revReqs) != 1 {
		t.Fatalf("expected 1 review call, got %d", len(revReqs))
	}
	if !strings.Contains(revReqs[0].Prompt, "FULL_AGENT_SYSTEM_PROMPT_MARKER_ONLY_FOR_FIRST_REVIEW") ||
		!strings.Contains(revReqs[0].Prompt, "FULL_SOP_NODE_TEMPLATE_MARKER_ONLY_FOR_FIRST_REVIEW") {
		t.Fatalf("expected first review prompt to retain full agent & SOP template markers")
	}

	// Retry coding after 1st rework (effectiveReworks=1): coding session MUST resume code-sess-1.
	retryIn := workflow.RetryStageStepInput{
		RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: "pkg", StepKey: "implement", Cascade: true,
	}
	if _, err := eng.RetryStageStep(ctx, retryIn); err != nil {
		t.Fatalf("first rework retry failed: %v", err)
	}
	if len(implReqs) != 2 || len(revReqs) != 2 {
		t.Fatalf("expected 2 impl and 2 review calls, got impl=%d rev=%d", len(implReqs), len(revReqs))
	}
	if implReqs[1].ResumeSession != "code-sess-1" {
		t.Fatalf("expected round-1 rework to resume code-sess-1, got %q", implReqs[1].ResumeSession)
	}

	// Re-review (call 2) must strip both full agentSystemPrompt and full SOP PromptTemplate.
	if strings.Contains(revReqs[1].Prompt, "FULL_AGENT_SYSTEM_PROMPT_MARKER_ONLY_FOR_FIRST_REVIEW") ||
		strings.Contains(revReqs[1].Prompt, "FULL_SOP_NODE_TEMPLATE_MARKER_ONLY_FOR_FIRST_REVIEW") {
		t.Fatalf("expected re-review prompt to strip full agentSystemPrompt and SOP PromptTemplate, got:\n%s", revReqs[1].Prompt)
	}
	if revReqs[1].InjectionMeta != nil && (revReqs[1].InjectionMeta.PromptTemplate != "" || strings.Contains(revReqs[1].InjectionMeta.AgentSystemPrompt, "FULL_AGENT_SYSTEM_PROMPT_MARKER")) {
		t.Fatalf("expected re-review InjectionMeta stripped too, got %+v", revReqs[1].InjectionMeta)
	}

	// Now streak == 2 (circuit broken to waiting_human); human chooses retry implement with directive -> coding session MUST reset (ResumeSession == "").
	retryAfterBreak := retryIn
	retryAfterBreak.PromptOverride = "按人工指导换思路重构"
	if _, err := eng.RetryStageStep(ctx, retryAfterBreak); err != nil {
		t.Fatalf("retry after circuit break failed: %v", err)
	}
	if len(implReqs) != 3 {
		t.Fatalf("expected 3 impl calls, got %d", len(implReqs))
	}
	if implReqs[2].ResumeSession != "" {
		t.Fatalf("expected coding session reset (ResumeSession == \"\") after effectiveReworks >= 2, got %q", implReqs[2].ResumeSession)
	}
	if !strings.Contains(implReqs[2].Prompt, "## 本轮人工裁决与补充指令") {
		t.Fatalf("expected human directive in reset retry prompt, got:\n%s", implReqs[2].Prompt)
	}
}

func TestReReviewSessionSelection(t *testing.T) {
	for _, mode := range []string{"same-reviewer", "same-model-override", "provider-switch", "model-switch", "agent-switch", "missing-session", "missing-identity-evidence"} {
		t.Run(mode, func(t *testing.T) {
			var options []continuityReviewOptions
			if mode == "same-reviewer" || mode == "agent-switch" {
				options = append(options, continuityReviewOptions{agent: &domain.Agent{
					ID: "review-agent-original", Name: "原审查员", ModelAlias: "reviewer",
					SandboxMode: "read-only", CreatedAt: time.Now(), UpdatedAt: time.Now(),
				}})
			}
			if mode == "missing-identity-evidence" {
				options = append(options, continuityReviewOptions{omitContext: true})
			}
			r := startContinuityRun(t, nil, options...)
			ctx := t.Context()
			first := r.reviews[0]
			initial, err := r.store.GetNodeAttempt(ctx, first.AttemptID)
			if err != nil {
				t.Fatal(err)
			}
			input := r.retryInput()
			input.StepKey = "review"
			input.PromptOverride = "按新证据复核原判定"
			switch mode {
			case "same-model-override":
				input.ModelOverride = &first.Model
			case "provider-switch":
				input.ModelOverride = &domain.ModelSpec{Provider: "claude", Model: first.Model.Model}
			case "model-switch":
				input.ModelOverride = &domain.ModelSpec{Provider: first.Model.Provider, Model: first.Model.Model + "-other"}
			case "missing-session":
				initial.SessionID = ""
				if err := r.store.UpdateNodeAttempt(ctx, initial); err != nil {
					t.Fatal(err)
				}
			case "agent-switch":
				agent := *options[0].agent
				agent.ID, agent.Name = "review-agent-replacement", "新审查员"
				if err := r.store.CreateAgent(ctx, agent); err != nil {
					t.Fatal(err)
				}
				activation, err := r.store.GetNodeActivation(ctx, initial.ActivationID)
				if err != nil {
					t.Fatal(err)
				}
				sop := activation.SubSOPSnapshots["backend"]
				sop.Steps = slices.Clone(sop.Steps)
				sop.Steps[2].AgentID = agent.ID
				activation.SubSOPSnapshots["backend"] = sop
				if err := r.store.UpdateNodeActivation(ctx, activation); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := r.engine.RetryStageStep(ctx, input); err != nil {
				t.Fatal(err)
			}
			if len(r.reviews) != 2 {
				t.Fatalf("review calls=%d", len(r.reviews))
			}
			next := r.reviews[1]
			resume := mode == "same-reviewer" || mode == "same-model-override"
			if resume {
				if next.ResumeSession != initial.SessionID || next.ResumeSession == "sess-code-1" || next.ResumePrompt == "" ||
					next.InjectionMeta.ResumedFromAttemptID != initial.ID || next.InjectionMeta.ResumedFromAttemptNum != initial.AttemptNumber {
					t.Fatalf("expected prior reviewer session, got %q", next.ResumeSession)
				}
				for _, want := range []string{firstIssue, secondIssue, input.PromptOverride, "prior_issues_check"} {
					if !strings.Contains(next.ResumePrompt, want) {
						t.Fatalf("resume prompt missing %q", want)
					}
				}
				if strings.Contains(next.ResumePrompt, approvedPlan) {
					t.Fatal("review continuation duplicated the approved plan")
				}
			} else if next.ResumeSession != "" || next.ResumePrompt != "" {
				t.Fatalf("changed reviewer or missing session must start fresh: %q", next.ResumeSession)
			}
			for _, want := range []string{approvedPlan, firstIssue, secondIssue, input.PromptOverride} {
				if !strings.Contains(next.Prompt, want) {
					t.Fatalf("fresh-session prompt missing %q", want)
				}
			}
		})
	}
}

func TestReReviewResumeFailureReplaysFullContext(t *testing.T) {
	backend := &missingCodingSession{gateTool: "submit_review_result"}
	executor := runtime.NewGateEnforcingExecutor(backend, "agentplatform")
	r := startContinuityRun(t, nil, continuityReviewOptions{onReview: func(ctx context.Context, req runtime.ExecuteRequest, round int) (runtime.ExecuteResult, error) {
		if round == 1 {
			return runtime.ExecuteResult{SessionID: "review-original", GateSubmission: &runtime.GateSubmission{
				ToolName: req.GateTool, Verdict: "rework",
				Payload: json.RawMessage(fmt.Sprintf(`{"verdict":"rework","blocking_issues":[%q,%q]}`, firstIssue, secondIssue)),
			}}, nil
		}
		return executor.Execute(ctx, req)
	}})
	input := r.retryInput()
	input.StepKey = "review"
	input.PromptOverride = "本轮只核对原先两项"
	if _, err := r.engine.RetryStageStep(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(backend.sessions, []string{"review-original", ""}) || len(backend.prompts) != 2 {
		t.Fatalf("unexpected resume/fallback calls: %v", backend.sessions)
	}
	if strings.Contains(backend.prompts[0], approvedPlan) || !strings.Contains(backend.prompts[1], approvedPlan) {
		t.Fatal("expected incremental continuation followed by full-context fallback")
	}
	for _, prompt := range backend.prompts {
		for _, want := range []string{firstIssue, secondIssue, input.PromptOverride, "prior_issues_check"} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("review prompt missing %q", want)
			}
		}
	}
}
