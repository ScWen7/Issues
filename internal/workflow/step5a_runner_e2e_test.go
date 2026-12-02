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
	"github.com/ScWen7/AgentPlatform/internal/runner"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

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
