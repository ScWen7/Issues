package workflow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/checker"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
	"github.com/ScWen7/AgentPlatform/internal/runner"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func seedProjectSubSOPs(t *testing.T, ctx context.Context, store *postgres.Store, repoPath string) domain.Project {
	t.Helper()
	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "proj-dag-" + t.Name(),
		Name:              "DAGProj",
		RepoPath:          repoPath,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	// Clean project ID for valid slugs/file paths
	proj.ID = strings.ReplaceAll(proj.ID, "/", "_")
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	sops := []domain.StageSOP{
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "backend",
			Name: "后端实现模板", WhenToUse: "Go API/Store",
			Steps: []domain.StepSpec{
				{Key: "implement", Name: "后端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
				{Key: "review", Name: "后端自审", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
			},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "frontend",
			Name: "前端实现模板", WhenToUse: "React UI",
			Steps: []domain.StepSpec{
				{Key: "implement", Name: "前端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: domain.SOPKeyFinalGate,
			Name: "最终集成门禁",
			Steps: []domain.StepSpec{
				{Key: "final-check", Name: "最终脚本检查", Kind: domain.StepKindCheck, Commands: []string{"true"}},
			},
			CreatedAt: now, UpdatedAt: now,
		},
	}
	for _, s := range sops {
		if err := store.UpsertStageSOP(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	return proj
}

func driveClarifyAndPlan(t *testing.T, ctx context.Context, engine *workflow.Engine, runID string, planOverride *domain.ExecutionPlan) workflow.ConfirmStageResult {
	t.Helper()
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: runID}); err != nil {
		t.Fatalf("advance clarify: %v", err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:       runID,
		NodeKey:     "clarify",
		AddACs:      []domain.AcceptanceCriterion{{ID: "AC-1", Text: "功能完整可用", Confirmed: true}},
		AutoAdvance: true,
	}); err != nil {
		t.Fatalf("confirm clarify -> plan: %v", err)
	}
	res, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:         runID,
		NodeKey:       "plan",
		ExecutionPlan: planOverride,
	})
	if err != nil {
		t.Fatalf("confirm plan: %v", err)
	}
	return res
}

func TestDAGOrchestrationNeedsWhenCheckpointFinalGateRetryAndRework(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	repoDir := initTempGitRepo(t)
	proj := seedProjectSubSOPs(t, ctx, store, repoDir)

	var implCalls []string
	var sawUpstreamInPrompt bool
	var reviewCalls int

	mockExec := &runtime.MockExecutor{
		Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				// Distinguish package from prompt
				switch {
				case strings.Contains(req.Prompt, "（`api`）"):
					implCalls = append(implCalls, "api")
					payload, _ := json.Marshal(map[string]any{
						"verdict":       "pass",
						"summary":       "API 完成",
						"changed_files": []string{"api.go"},
						"needDocs":      true,
					})
					return runtime.ExecuteResult{
						SessionID:      "s-api",
						GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
					}, nil
				case strings.Contains(req.Prompt, "（`ui`）"):
					implCalls = append(implCalls, "ui")
					if strings.Contains(req.Prompt, "API 完成") {
						sawUpstreamInPrompt = true
					}
					payload, _ := json.Marshal(map[string]any{
						"verdict":       "pass",
						"summary":       "UI 完成",
						"changed_files": []string{"ui.tsx"},
					})
					return runtime.ExecuteResult{
						SessionID:      "s-ui",
						GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
					}, nil
				case strings.Contains(req.Prompt, "（`docs`）"):
					implCalls = append(implCalls, "docs")
					payload, _ := json.Marshal(map[string]any{
						"verdict":       "pass",
						"summary":       "文档更新完成",
						"changed_files": []string{"README.md"},
					})
					return runtime.ExecuteResult{
						SessionID:      "s-docs",
						GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
					}, nil
				}
			}
			if req.GateTool == "submit_review_result" {
				reviewCalls++
				payload, _ := json.Marshal(map[string]any{
					"verdict":        "pass",
					"review_summary": "后端代码审查通过",
					"ac_coverage": []domain.ACVerificationItem{
						{ACID: "AC-1", Text: "功能完整可用", Status: domain.ACStatusVerified, Evidence: "单元测试通过"},
					},
				})
				return runtime.ExecuteResult{
					SessionID:      "s-rev",
					GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()},
				}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "多模板 DAG 与阶段卡点测试",
		BusinessSymptom: "backend -> checkpoint -> ui & conditional skip/run + final_gate",
	})
	if err != nil {
		t.Fatal(err)
	}

	plan := &domain.ExecutionPlan{
		Version: 1,
		Summary: "后端接口完成后人工确认，再执行前端与文档，跳过 optional_skip",
		Nodes: []domain.PlanNodeSpec{
			{ID: "api", Title: "后端接口", SOPKey: "backend", Objective: "实现 API"},
			{ID: "gate", Title: "接口契约确认", Kind: domain.PlanNodeKindCheckpoint, Needs: []string{"api"}, Checkpoint: &domain.PlanCheckpointSpec{Prompt: "请确认接口定义", Options: []string{"继续", "调整"}}},
			{ID: "ui", Title: "前端联动", SOPKey: "frontend", Needs: []string{"gate"}, Objective: "对接 API"},
			{ID: "docs", Title: "接口文档", SOPKey: "frontend", Needs: []string{"api"}, When: `nodes.api.output.needDocs == true`, Objective: "更新文档"},
			{ID: "skipme", Title: "可选清理", SOPKey: "frontend", Needs: []string{"api"}, When: `nodes.api.output.needDocs == false`, Objective: "条件为假应跳过"},
		},
	}

	// Step 1: confirm clarify + plan -> executes api (+review), docs (when=true), skips skipme, PAUSES on checkpoint `gate`!
	_ = driveClarifyAndPlan(t, ctx, engine, created.Run.ID, plan)

	acts, _ := store.ListNodeActivations(ctx, created.Run.ID)
	var implAct domain.NodeActivation
	for _, a := range acts {
		if a.StageKey == domain.StageImplement {
			implAct = a
		}
	}
	if implAct.Status != domain.NodeStatusWaitingHuman {
		t.Fatalf("expected implement activation paused in waiting_human at checkpoint, got %s", implAct.Status)
	}
	// ZERO receipts should exist before checkpoint completes & _final_gate passes!
	receiptsMid, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receiptsMid) != 0 {
		t.Fatalf("expected 0 receipts while paused at checkpoint, got %d", len(receiptsMid))
	}
	gatePN, _ := store.GetStagePlanNodeByKey(ctx, implAct.ID, "gate")
	skipPN, _ := store.GetStagePlanNodeByKey(ctx, implAct.ID, "skipme")
	if gatePN.Status != domain.PlanNodeStatusWaitingHuman || skipPN.Status != domain.PlanNodeStatusSkipped {
		t.Fatalf("expected gate waiting_human and skipme skipped, got gate=%s skipme=%s", gatePN.Status, skipPN.Status)
	}

	// Step 2: SignalPlanNode(approve) -> resumes ui (seeing api upstream output!) -> runs _final_gate -> publishes ONE unified DeliveryReceipt!
	_, err = engine.SignalPlanNode(ctx, workflow.SignalPlanNodeInput{
		RunID:    created.Run.ID,
		NodeKey:  "gate",
		Decision: "approve",
		Comment:  "契约确认无误",
	})
	if err != nil {
		t.Fatalf("signal approve failed: %v", err)
	}
	if !sawUpstreamInPrompt {
		t.Fatalf("expected ui prompt to receive direct upstream output summary after checkpoint resume")
	}

	fgPN, err := store.GetStagePlanNodeByKey(ctx, implAct.ID, domain.SOPKeyFinalGate)
	if err != nil || fgPN.Status != domain.PlanNodeStatusSucceeded {
		t.Fatalf("expected _final_gate succeeded automatically, got %+v err=%v", fgPN, err)
	}
	receipts, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receipts) != 1 || receipts[0].Stale || len(receipts[0].ACCoverage) != 1 || receipts[0].ACCoverage[0].Status != domain.ACStatusVerified {
		t.Fatalf("expected 1 unified verified DeliveryReceipt, got %+v", receipts)
	}

	// Verify BuildRunProgress projects SOPName snapshots for each PlanNode.
	runSnap, _ := store.GetRun(ctx, created.Run.ID)
	taskSnap, _ := store.GetTask(ctx, created.Task.ID)
	actsSnap, _ := store.ListNodeActivations(ctx, created.Run.ID)
	attsSnap, _ := store.ListNodeAttempts(ctx, created.Run.ID)
	progSnap := engine.BuildRunProgress(ctx, taskSnap, runSnap, actsSnap, attsSnap, nil, receipts)
	sopNames := make(map[string]string)
	for _, st := range progSnap.Stages {
		if st.Key == domain.StageImplement {
			for _, pn := range st.PlanNodes {
				sopNames[pn.NodeKey] = pn.SOPName
			}
		}
	}
	if sopNames["api"] != "后端实现模板" || sopNames["ui"] != "前端实现模板" || sopNames[domain.SOPKeyFinalGate] != "最终集成门禁" {
		t.Fatalf("expected PlanNodeProgress.SOPName projected from snapshots, got %+v", sopNames)
	}

	// Step 3: Local RetryPlanNode("ui") -> MUST NOT re-run api or docs! Only re-runs ui + _final_gate!
	implCountBefore := len(implCalls)
	_, err = engine.RetryPlanNode(ctx, workflow.RetryPlanNodeInput{
		RunID:    created.Run.ID,
		StageKey: domain.StageImplement,
		NodeKey:  "ui",
	})
	if err != nil {
		t.Fatalf("retry plan node ui failed: %v", err)
	}
	if len(implCalls) != implCountBefore+1 || implCalls[len(implCalls)-1] != "ui" {
		t.Fatalf("expected ONLY ui to re-run on RetryPlanNode(ui), calls=%v", implCalls)
	}

	// Step 4: Acceptance reject with ReworkNodeKeys=["docs"] -> preserves api, gate, ui as succeeded; re-runs only docs & _final_gate!
	receipts2, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	var latestRc domain.DeliveryReceipt
	for _, r := range receipts2 {
		if !r.Stale {
			latestRc = r
			break
		}
	}
	_, err = engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: latestRc.ID,
		Outcome:           domain.AcceptanceOutcomeRejected,
		Reason:            "请补充文档样例",
		ReworkNodeKeys:    []string{"docs"},
		AutoStartRework:   false,
	})
	if err != nil {
		t.Fatalf("DecideAcceptance reject with ReworkNodeKeys failed: %v", err)
	}
	implBeforeRework := len(implCalls)
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatalf("advance targeted rework failed: %v", err)
	}
	if len(implCalls) != implBeforeRework+1 || implCalls[len(implCalls)-1] != "docs" {
		t.Fatalf("expected ONLY docs to re-run on targeted acceptance rework, calls=%v", implCalls)
	}
}

func initSubGitRepo(t *testing.T, parent, name string) string {
	t.Helper()
	dir := filepath.Join(parent, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
		}
	}
	runGit("init", "--template=")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# "+name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("-c", "user.name=Test Bot", "-c", "user.email=test@example.com", "commit", "-m", "chore: initial "+name)
	return dir
}

func TestPlanApprovalHonorsCommitBoundCheck(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
	sop := domain.DefaultStageSOP(domain.StagePlan)
	sop.ID = domain.ProjectStageSOPID(proj.ID, domain.StagePlan)
	sop.ProjectID = proj.ID
	sop.Steps = append(sop.Steps, domain.StepSpec{Key: "version", Name: "版本检查", Kind: domain.StepKindCheck, Commands: []string{"git rev-parse HEAD"}, BindToCommit: true})
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	c, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "方案版本", BusinessSymptom: "确认方案版本"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: c.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err = engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: c.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "commit", "--allow-empty", "-m", "new release")
	cmd.Dir = proj.RepoPath
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("commit: %s %v", out, err)
	}
	_, err = engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: c.Run.ID, NodeKey: "plan"})
	if !errors.Is(err, workflow.ErrInvalidAdvance) || !strings.Contains(err.Error(), "绑定的 Git 提交") {
		t.Fatalf("expected stale plan version: %v", err)
	}
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for channel")
		panic("unreachable")
	}
}

func TestWorkspaceLockerFIFOAndCancellation(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	for _, cancelMiddle := range []bool{false, true} {
		var l workflow.WorkspaceLocker
		holder := workflow.WorkspaceLockHolder{RunID: "owner", TaskTitle: "owner title"}
		release, waited, err := l.Acquire(t.Context(), dir, holder, nil)
		if err != nil || waited {
			t.Fatalf("first acquire: waited=%v err=%v", waited, err)
		}
		inner, waited, err := l.Acquire(t.Context(), link, holder, nil)
		if err != nil || waited {
			t.Fatalf("reentrant acquire: waited=%v err=%v", waited, err)
		}
		release()
		release()

		type result struct {
			id      string
			release func()
			err     error
		}
		results := make(chan result, 3)
		ctx, cancel := context.WithCancel(t.Context())
		for i, id := range []string{"1", "2", "3"} {
			c := t.Context()
			if i == 1 {
				c = ctx
			}
			queued := make(chan workflow.WorkspaceWaitState, 1)
			go func() {
				unlock, _, err := l.Acquire(c, link, workflow.WorkspaceLockHolder{RunID: id}, func(ws workflow.WorkspaceWaitState) { queued <- ws })
				results <- result{id, unlock, err}
			}()
			ws := receive(t, queued)
			if ws.Position != i+1 || ws.HolderTaskTitle != holder.TaskTitle || ws.CanonicalPath == link {
				t.Fatalf("unexpected wait state: %+v", ws)
			}
		}
		want := []string{"1", "2", "3"}
		if cancelMiddle {
			cancel()
			res := receive(t, results)
			if res.id != "2" || res.release != nil || !errors.Is(res.err, context.Canceled) || l.WaitState("2") != nil || l.WaitState("3").Position != 2 {
				t.Fatalf("cancelled waiter not removed: %+v", res)
			}
			want = []string{"1", "3"}
		}
		inner()
		for i, id := range want {
			res := receive(t, results)
			if res.id != id || res.err != nil || l.WaitState(id) != nil {
				t.Fatalf("grant: got %+v, want %s", res, id)
			}
			if i+1 < len(want) {
				if ws := l.WaitState(want[i+1]); ws == nil || ws.Position != 1 || ws.HolderRunID != id {
					t.Fatalf("stale live state: %+v", ws)
				}
			}
			res.release()
			res.release()
		}
		cancel()
	}
}

func TestStep5aRunnerDelivery(t *testing.T) {
	ctx := workflow.WithPreferredMemberID(t.Context(), "requester")
	store := pgtest.Open(t)
	proj := seedProjectSubSOPs(t, ctx, store, "")
	sop := domain.StageSOP{ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "remote", Name: "Runner delivery", Steps: []domain.StepSpec{
		{Key: "implement", Name: "Write", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
		{Key: "check", Name: "Verify delivery", Kind: domain.StepKindCheck, Commands: []string{"test -f delivered.ok"}},
	}}
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}
	hostRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repoDir := initSubGitRepo(t, hostRoot, "repo")
	memberRoot := filepath.Join(t.TempDir(), "member-only")
	hub := runner.NewHub(runner.HubOptions{LeaseTimeout: time.Second, SweepInterval: 50 * time.Millisecond})
	defer hub.Close()
	handler := hub.HTTPHandler(func(r *http.Request) (string, bool) {
		return "machine-owner", r.Header.Get("Authorization") == "Bearer test-runner"
	})
	// The center and runner share a test process. Translate its temporary mount at the HTTP boundary
	// so every repository/worktree path seen by the center genuinely does not exist there.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(bytes.ReplaceAll(body, []byte(hostRoot), []byte(memberRoot))))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		w.Write(bytes.ReplaceAll(rec.Body.Bytes(), []byte(memberRoot), []byte(hostRoot)))
	}))
	defer server.Close()

	const runnerID = "member-runner"
	var clarifyCalls, planCalls, implementCalls, distillCalls, checkCalls atomic.Int32
	worktrees := filepath.Join(hostRoot, "worktrees")
	client := runner.Client{
		Server: server.URL,
		Token:  "test-runner",
		Hello: runner.HelloRequest{
			RunnerID: runnerID, ShareNoCode: true,
			Providers: []string{"codex", "codebuddy"},
			Repos:     map[string]string{proj.ID: repoDir},
		},
		Workspace: runner.LocalWorkspace{WorktreeRoot: worktrees},
	}
	client.Workspace.CheckFunc = func(ctx context.Context, dir string, spec runner.CheckSpec, base string, round int) (domain.CheckerReport, string, error) {
		if slices.ContainsFunc(spec.Commands, func(c domain.CheckerCommand) bool { return c.Command == "test -f delivered.ok" }) {
			checkCalls.Add(1)
		}
		return checker.Run(ctx, dir, checker.Spec{ID: spec.ID, Name: spec.Name, Commands: spec.Commands}, base, round)
	}
	client.Executor = &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.PreferredMemberID != "requester" {
			return runtime.ExecuteResult{}, fmt.Errorf("lost preferred member at %s", req.GateTool)
		}
		switch req.GateTool {
		case "submit_clarify_result", "submit_distill_result":
			if !req.NoCodeAccess || req.WorkspacePath != "" || req.RunnerID != "" {
				return runtime.ExecuteResult{}, fmt.Errorf("unexpected code binding at %s", req.GateTool)
			}
			if req.GateTool == "submit_distill_result" {
				distillCalls.Add(1)
				return runtime.ExecuteResult{GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","candidates":[]}`),
				}}, nil
			}
			clarifyCalls.Add(1)
		case "submit_plan_result":
			if req.RunnerID != runnerID || req.WorkspacePath != repoDir || !req.ReadOnly {
				return runtime.ExecuteResult{}, fmt.Errorf("unexpected plan workspace %q", req.WorkspacePath)
			}
			planCalls.Add(1)
		case "submit_implement_result":
			if req.RunnerID != runnerID || !strings.HasPrefix(req.WorkspacePath, worktrees+string(filepath.Separator)) {
				return runtime.ExecuteResult{}, fmt.Errorf("unexpected implementation workspace %q", req.WorkspacePath)
			}
			if err := os.WriteFile(filepath.Join(req.WorkspacePath, "delivered.ok"), []byte("done"), 0600); err != nil {
				return runtime.ExecuteResult{}, err
			}
			implementCalls.Add(1)
		}
		return (&runtime.MockExecutor{}).Execute(ctx, req)
	}}
	waitOnline := func(want bool) {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			if (len(hub.ListOnlineRunners()) > 0) == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("runner online did not become %v", want)
	}
	connect := func() func() {
		cctx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- client.Run(cctx) }()
		stop := sync.OnceFunc(func() {
			cancel()
			if err := receive(t, done); err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("runner: %v", err)
			}
		})
		t.Cleanup(stop)
		waitOnline(true)
		return stop
	}
	disconnect := connect()
	defer disconnect()
	engine := workflow.NewEngine(store, runner.RoutingExecutor{Hub: hub}, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.SetRunnerHub(hub)
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "remote delivery", WorkspaceMode: domain.WorkspaceModeNewWorktree})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	frozen, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true})
	if err != nil || !frozen.NextStarted || frozen.Task.AgreementVersion <= created.Task.AgreementVersion {
		t.Fatalf("freeze and plan: version=%d, %v", frozen.Task.AgreementVersion, err)
	}
	bound, err := store.GetRun(ctx, created.Run.ID)
	if err != nil || bound.RunnerID != runnerID || bound.WorkspacePath != filepath.Join(memberRoot, "repo") {
		t.Fatalf("PG runner binding=%q path=%q, %v", bound.RunnerID, bound.WorkspacePath, err)
	}
	plan := &domain.ExecutionPlan{Version: 1, Nodes: []domain.PlanNodeSpec{
		{ID: "delivery", Title: "Deliver", Objective: "create delivered.ok", SOPKey: "remote"},
	}}
	_, err = engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: bound.ID, NodeKey: "plan", ExecutionPlan: plan})
	if err != nil {
		t.Fatal(err)
	}
	run, err := store.GetRun(ctx, bound.ID)
	if err != nil || run.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("run status %s: %v", run.Status, err)
	}
	if _, err := os.Stat(run.WorkspacePath); !os.IsNotExist(err) {
		t.Fatalf("center can see worktree %q: %v", run.WorkspacePath, err)
	}
	if _, err := os.Stat(filepath.Join(repoDir, "delivered.ok")); !os.IsNotExist(err) {
		t.Fatalf("implementation wrote to primary checkout: %v", err)
	}
	receipts, err := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if err != nil || len(receipts) != 1 || !receipts[0].CheckerPassed || receipts[0].HeadCommit == "" || !slices.Contains(receipts[0].ChangeScope, "delivered.ok") {
		t.Fatalf("delivery receipts: %+v, %v", receipts, err)
	}
	accept := workflow.DecideAcceptanceInput{TaskID: created.Task.ID, DeliveryReceiptID: receipts[0].ID, Outcome: domain.AcceptanceOutcomeAccepted, ConfirmAllACs: true}
	disconnect()
	waitOnline(false)
	if _, err := engine.DecideAcceptance(ctx, accept); !errors.Is(err, runner.ErrRunnerOffline) {
		t.Fatalf("offline acceptance: %v", err)
	}
	// Record the already-tested tree on the runner while it is offline.
	rel, err := filepath.Rel(memberRoot, run.WorkspacePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "delivered.ok"}, {"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "record tested delivery"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = filepath.Join(hostRoot, rel)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
	}
	stop := connect()
	defer stop()
	if _, err := engine.DecideAcceptance(ctx, accept); err != nil {
		t.Fatal(err)
	}
	engine.WaitForRun(t, run.ID, 8*time.Second)
	run, err = store.GetRun(ctx, run.ID)
	if err != nil || run.Status != domain.RunStatusCompleted {
		t.Fatalf("accepted run = %s, %v", run.Status, err)
	}
	attempts, err := store.ListNodeAttempts(ctx, run.ID)
	if err != nil || !slices.ContainsFunc(attempts, func(a domain.NodeAttempt) bool {
		return a.NodeKey == "distill" && a.Status == domain.NodeStatusSucceeded
	}) {
		t.Fatalf("distill not settled: %v", err)
	}
	if clarifyCalls.Load() != 1 || planCalls.Load() != 1 || implementCalls.Load() != 1 || checkCalls.Load() == 0 || distillCalls.Load() != 1 {
		t.Fatalf("remote calls clarify=%d plan=%d implement=%d check=%d distill=%d", clarifyCalls.Load(), planCalls.Load(), implementCalls.Load(), checkCalls.Load(), distillCalls.Load())
	}
}
