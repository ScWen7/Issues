package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	stdruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/bootstrap"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func TestMain(m *testing.M) {
	// Each integration test can start several Git processes, database sessions
	// and DAG workers. Leave capacity for those workers and their deadlines.
	// Run parses explicit -parallel flags after this package default.
	if stdruntime.GOMAXPROCS(0) > 4 {
		flag.Set("test.parallel", "4")
	}
	os.Exit(m.Run())
}

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init", "--template=")

	// Seed the Git baseline for the SOP check.
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Pilot Repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("-c", "user.name=Test Bot", "-c", "user.email=test@example.com", "commit", "-m", "chore: initial commit")
	return dir
}

func TestStep2FullDeliveryPipelineAutoFixAndWorkspaceDriftGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repoDir := initTempGitRepo(t)

	store := pgtest.Open(t)

	now := time.Now().UTC()
	// Project explicitly configures a `check` node with its own shell commands in its project SOP.
	projectSOP := domain.WorkflowTemplate{
		ID:          "sop-step2-with-check",
		ProjectID:   "proj-step2",
		Name:        "带项目检查节点的 SOP",
		Description: "clarify -> plan -> implement -> check(project commands) -> accept",
		Nodes: []domain.WorkflowNodeSpec{
			{Key: "clarify", Name: "需求澄清", Kind: "clarify", ModelAlias: "fast"},
			{Key: "plan", Name: "技术方案", Kind: "plan", ModelAlias: "strong"},
			{Key: "implement", Name: "编码实现", Kind: "implement", ModelAlias: "implementer"},
			{
				Key:      "check",
				Name:     "项目检查",
				Kind:     "check",
				Commands: []string{"echo checker-ok", "! grep -q 'RuntimeException' OrderService.java"},
			},
			{Key: "accept", Name: "人工验收", Kind: "accept"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := domain.ValidateAndNormalizeWorkflowTemplate(&projectSOP); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertWorkflowTemplate(ctx, projectSOP); err != nil {
		t.Fatal(err)
	}

	proj := domain.Project{
		ID:                 "proj-step2",
		Name:               "Step2Pilot",
		RepoPath:           repoDir,
		DefaultWorkflowID:  projectSOP.ID,
		DefaultModelAlias:  "fast",
		PreviewURLTemplate: "http://127.0.0.1:3000/preview",
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	kSvc := knowledge.NewService(store)
	_, err := kSvc.CreateItem(ctx, domain.KnowledgeItem{
		ProjectID:      proj.ID,
		Tags:           []string{"OrderService", "migration"},
		Kind:           domain.KnowledgeKindTechnical,
		Title:          "OrderService 必须抛出业务异常并附 DDL 评审说明",
		Content:        "新增 OrderService 逻辑时严禁裸抛 RuntimeException，涉及 migration SQL 需写清回滚说明。",
		EvidenceAnchor: "doc:arch-01",
	})
	if err != nil {
		t.Fatal(err)
	}

	implRound := 0
	var capturedReviewPrompt string
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			switch req.GateTool {
			case "submit_clarify_result":
				payload, _ := json.Marshal(map[string]any{
					"verdict":     "pass",
					"restatement": "新增订单服务与初始化表结构",
					"acs": []map[string]any{
						{"id": "AC-1", "text": "新增 OrderService 业务异常封装", "source": "original", "confirmed": true},
					},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-clarify",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil

			case "submit_plan_result":
				payload, _ := json.Marshal(map[string]any{
					"verdict": "pass",
					"summary": "新增 OrderService.java 与 migration.sql",
					"steps": []map[string]any{
						{"title": "新增 OrderService 与建表 SQL", "files": []string{"OrderService.java", "migration.sql"}, "checkpoint": "订单服务检查通过"},
					},
					"adversarial_self_review": []string{"DDL 变更需人工确认"},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-plan",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil

			case "submit_implement_result":
				implRound++
				if implRound == 1 {
					// Round 1 intentionally creates an UNTRACKED file violating R1!
					badJava := "public class OrderService {\n  void fail() { throw new RuntimeException(\"boom\"); }\n}\n"
					if err := os.WriteFile(filepath.Join(req.WorkspacePath, "OrderService.java"), []byte(badJava), 0o644); err != nil {
						return runtime.ExecuteResult{}, err
					}
				} else {
					// Round 2 fixes the failing SOP check command after human return feedback.
					if !strings.Contains(req.Prompt, "RuntimeException") {
						t.Errorf("expected failed SOP check command feedback in implement round 2 prompt, got: %s", req.Prompt)
					}
					goodJava := "public class OrderService {\n  void ok() { throw new BizException(\"handled\"); }\n}\n"
					if err := os.WriteFile(filepath.Join(req.WorkspacePath, "OrderService.java"), []byte(goodJava), 0o644); err != nil {
						return runtime.ExecuteResult{}, err
					}
					sqlDDL := "CREATE TABLE t_order (id BIGINT PRIMARY KEY);\n"
					if err := os.WriteFile(filepath.Join(req.WorkspacePath, "migration.sql"), []byte(sqlDDL), 0o644); err != nil {
						return runtime.ExecuteResult{}, err
					}
				}
				payload, _ := json.Marshal(map[string]any{
					"verdict":       "pass",
					"summary":       "已完成 OrderService 实现",
					"changed_files": []string{"OrderService.java"},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-impl",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil

			case "submit_review_result":
				capturedReviewPrompt = req.Prompt
				payload, _ := json.Marshal(map[string]any{
					"verdict":        "pass",
					"review_summary": "OrderService 已改用 BizException，DDL 提醒已附带",
					"ac_coverage": []map[string]any{
						{"acId": "AC-1", "text": "新增 OrderService 业务异常封装", "status": "verified", "evidence": "OrderService.java:2"},
					},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-review",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			return runtime.ExecuteResult{}, nil
		},
	}

	engine := workflow.NewEngine(store, mockExec, kSvc, runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		BusinessSymptom: "需要新增订单服务与建表脚本",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Clarify (pauses in waiting_human with live draft; does NOT prematurely bump AgreementVersion!)
	clarifyAtt, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{
		RunID:   created.Run.ID,
		NodeKey: "clarify",
	})
	if err != nil || clarifyAtt.Status != domain.NodeStatusWaitingHuman {
		t.Fatalf("clarify expected waiting_human live draft: att=%+v err=%v", clarifyAtt, err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:             created.Run.ID,
		NodeKey:           "clarify",
		ExpectedAttemptID: clarifyAtt.ID,
	}); err != nil {
		t.Fatalf("confirm clarify draft failed: %v", err)
	}

	// 2. Advance -> Plan (pauses in waiting_human for tech plan review/refinement)
	planAtt, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{
		RunID:             created.Run.ID,
		ExpectedAttemptID: clarifyAtt.ID,
	})
	if err != nil || planAtt.NodeKey != "plan" || planAtt.Status != domain.NodeStatusWaitingHuman {
		t.Fatalf("advance to plan failed: att=%+v err=%v", planAtt, err)
	}

	// 3. Approve Plan via ConfirmStage (isolated worktree ON by default!)
	// -> implement (R1 fail on untracked file) -> independent check node FAILS and STAYS on check (no silent auto-bounce!)
	confirmPlanRes, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:             created.Run.ID,
		NodeKey:           "plan",
		ExpectedAttemptID: planAtt.ID,
		UseWorktree:       true,
	})
	if err != nil || confirmPlanRes.Attempt == nil || confirmPlanRes.Attempt.NodeKey != "check" || confirmPlanRes.Attempt.Status != domain.NodeStatusFailed {
		t.Fatalf("expected confirm plan to stop on failed check node for human inspection: res=%+v err=%v", confirmPlanRes, err)
	}
	if implRound != 1 {
		t.Fatalf("expected exactly 1 implement round (no silent auto-bounce), got %d", implRound)
	}

	// Plain AdvanceRun while check is failed MUST refuse with ErrCheckFailedNeedsAction!
	if _, advErr := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); !errors.Is(advErr, workflow.ErrCheckFailedNeedsAction) {
		t.Fatalf("expected ErrCheckFailedNeedsAction on failed check advance, got %v", advErr)
	}

	// Human explicitly clicks "退回编码修复" -> carries R1 failure feedback into implement round 2 -> check passes -> DeliveryReceipt!
	checkPassAtt, err := engine.ReturnCheckToImplement(ctx, workflow.ReturnToImplementInput{
		RunID:          created.Run.ID,
		CheckNodeKey:   "check",
		PromptOverride: "请使用 BizException 替代 RuntimeException",
	})
	if err != nil || checkPassAtt.NodeKey != "check" || checkPassAtt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("return-to-implement failed: att=%+v err=%v", checkPassAtt, err)
	}
	if implRound != 2 {
		t.Fatalf("expected 2 implement rounds after explicit human return, got %d", implRound)
	}
	_ = capturedReviewPrompt

	// Verify Run switched to isolated external worktree & created strict DeliveryReceipt.
	runAfter, _ := store.GetRun(ctx, created.Run.ID)
	if runAfter.WorktreeBranch == "" || !strings.HasPrefix(runAfter.WorkspacePath, engine.WorktreeRoot) {
		t.Fatalf("expected isolated worktree under %s, got path=%s branch=%s", engine.WorktreeRoot, runAfter.WorkspacePath, runAfter.WorktreeBranch)
	}
	receipts, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receipts) != 1 {
		t.Fatalf("expected 1 delivery receipt, got %d", len(receipts))
	}
	rc1 := receipts[0]
	if !rc1.CheckerPassed || rc1.CheckerResultsJSON == "" {
		t.Fatalf("expected real checker evidence on receipt, got %+v", rc1)
	}
	if len(rc1.ChangeScope) != 2 {
		t.Fatalf("expected 2 real changed files (OrderService.java, migration.sql), got %v", rc1.ChangeScope)
	}

	// 4. Simulate developer manually editing a file in IDE without committing!
	if err := os.WriteFile(filepath.Join(runAfter.WorkspacePath, "OrderService.java"), []byte("public class OrderService { /* manual tweak */ }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsState := engine.InspectWorkspaceState(ctx, runAfter, receipts)
	if wsState.MatchesLatestReceipt {
		t.Fatalf("expected InspectWorkspaceState to detect manual IDE edit drift")
	}

	// Clicking Accept MUST fail closed with ErrStaleReceipt and mark receipt stale!
	_, err = engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: rc1.ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
		ConfirmAllACs:     true,
	})
	if !errors.Is(err, workflow.ErrStaleReceipt) {
		t.Fatalf("expected ErrStaleReceipt on manually drifted workspace, got %v", err)
	}

	// 5. Re-run check via AdvanceRun to refresh evidence for the manual edit, then accept!
	checkAtt2, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID})
	if err != nil || checkAtt2.NodeKey != "check" || checkAtt2.Status != domain.NodeStatusSucceeded {
		t.Fatalf("re-run check after manual edit failed: att=%+v err=%v", checkAtt2, err)
	}
	receipts2, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receipts2) != 2 || receipts2[0].Stale {
		t.Fatalf("expected fresh 2nd receipt after re-check, got %+v", receipts2)
	}
	dec, err := engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: receipts2[0].ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
		ConfirmedACIDs:    []string{"AC-1"},
		DecidedBy:         "lead",
	})
	if err != nil || dec.Outcome != domain.AcceptanceOutcomeAccepted {
		t.Fatalf("expected final acceptance to pass: dec=%+v err=%v", dec, err)
	}
	engine.WaitForRun(t, created.Run.ID, 8*time.Second)

	// Duplicate acceptance verdict must be rejected.
	if _, dupErr := engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: receipts2[0].ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
	}); dupErr == nil {
		t.Fatalf("expected duplicate acceptance to be rejected")
	}
}

func TestRestartRunEventCursor(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	proj := seedStopTestProject(t, ctx, store, t.TempDir())
	engine := workflow.NewEngine(store, nil, nil, runtime.DefaultAliasConfig(), nil)
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "cursor", BusinessSymptom: "restart"})
	if err != nil {
		t.Fatal(err)
	}
	advance := func(e *workflow.Engine) {
		t.Helper()
		_, err := e.SwitchRunWorkflow(ctx, created.Run.ID, domain.TemplateIDStandardDelivery)
		if err != nil {
			t.Fatal(err)
		}
	}
	advance(engine)
	history, err := store.ListRunEvents(ctx, created.Run.ID, 0)
	if err != nil || len(history) != 1 {
		t.Fatalf("history=%v err=%v", history, err)
	}
	restarted := workflow.NewEngine(store, nil, nil, runtime.DefaultAliasConfig(), nil)
	live, unsubscribe := restarted.Hub().Subscribe(created.Run.ID)
	defer unsubscribe()
	advance(restarted)
	event := receive(t, live)
	delta, err := store.ListRunEvents(ctx, created.Run.ID, history[0].Seq)
	if err != nil || len(delta) != 1 || delta[0].ID != event.ID || delta[0].Seq != event.Seq || delta[0].Seq <= history[0].Seq {
		t.Fatalf("replay=%v live=%v err=%v", delta, event, err)
	}
}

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

func seedStopTestProject(t *testing.T, ctx context.Context, store *postgres.Store, repoDir string) domain.Project {
	t.Helper()
	now := time.Now().UTC()
	id := strings.ReplaceAll("proj-stop-"+t.Name(), "/", "_")
	proj := domain.Project{
		ID:                id,
		Name:              "StopRunTestProj",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	return proj
}

func initGitRepoForStopTest(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init", "--template=")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("-c", "user.name=Test", "-c", "user.email=test@agentplatform.local", "commit", "-m", "init")
	return dir
}

func TestStopRunWait_And_ReconcileOrphanedRuns_AfterRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	knowledgeSvc := knowledge.NewService(store)
	if err := bootstrap.EnsureDefaults(ctx, store, knowledgeSvc); err != nil {
		t.Fatal(err)
	}

	proj := seedStopTestProject(t, ctx, store, t.TempDir())
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, knowledgeSvc, runtime.DefaultAliasConfig(), nil)

	seedStuckRun := func(title string) domain.Run {
		created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
			ProjectID:       proj.ID,
			Title:           title,
			BusinessSymptom: title,
		})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		r := created.Run
		r.Status = domain.RunStatusRunning
		r.UpdatedAt = now
		if err := store.UpdateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		act := domain.NodeActivation{
			ID:          "act-" + r.ID,
			RunID:       r.ID,
			NodeKey:     string(domain.StageImplement),
			StageKey:    domain.StageImplement,
			BranchKey:   "main",
			Round:       1,
			Status:      domain.NodeStatusRunning,
			TriggeredBy: "edge",
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := store.CreateNodeActivation(ctx, act); err != nil {
			t.Fatal(err)
		}
		pn := domain.StagePlanNode{
			ID:           "pn-" + r.ID,
			ActivationID: act.ID,
			RunID:        r.ID,
			StageKey:     domain.StageImplement,
			NodeKey:      "pkg-a",
			Spec:         domain.PlanNodeSpec{ID: "pkg-a", Title: "孤儿工作包", Objective: "test"},
			Status:       domain.PlanNodeStatusRunning,
			StartedAt:    &now,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := store.CreateStagePlanNode(ctx, pn); err != nil {
			t.Fatal(err)
		}
		att := domain.NodeAttempt{
			ID:            "att-" + r.ID,
			ActivationID:  act.ID,
			RunID:         r.ID,
			TaskID:        created.Task.ID,
			NodeKey:       "implement",
			StageKey:      domain.StageImplement,
			PlanNodeID:    pn.ID,
			StepKey:       "implement",
			StepKind:      domain.StepKindAgent,
			AttemptNumber: 1,
			Status:        domain.NodeStatusRunning,
			StartedAt:     now,
		}
		if err := store.CreateNodeAttempt(ctx, att); err != nil {
			t.Fatal(err)
		}
		return r
	}

	// Case A: Manual StopRunWait cleans orphaned running state with no in-memory goroutine.
	runA := seedStuckRun("孤儿任务 A")
	stopped, err := engine.StopRunWait(ctx, runA.ID)
	if err != nil {
		t.Fatalf("StopRunWait orphan failed: %v", err)
	}
	if !stopped {
		t.Fatal("expected StopRunWait to reconcile orphan run and return stopped=true")
	}
	taskA, err := store.GetTask(ctx, runA.TaskID)
	if err != nil || taskA.Status != domain.TaskStatusCancelled {
		t.Fatalf("orphan task=%s err=%v", taskA.Status, err)
	}
	// Second call is idempotent -> false.
	stoppedAgain, err := engine.StopRunWait(ctx, runA.ID)
	if err != nil || stoppedAgain {
		t.Fatalf("expected second StopRunWait on stopped run to return false, got stopped=%v err=%v", stoppedAgain, err)
	}

	runAGot, _ := store.GetRun(ctx, runA.ID)
	if runAGot.Status != domain.RunStatusCancelled {
		t.Fatalf("expected cancelled, got %s", runAGot.Status)
	}

	// Case B: ReconcileOrphanedRuns recovers stuck run B on simulated server startup.
	runB := seedStuckRun("孤儿任务 B")
	// A newer run of the same task must not hide the orphan or lose its task status.
	newer := runB
	newer.ID += "-newer"
	newer.CreatedAt = newer.CreatedAt.Add(time.Minute)
	newer.Status = domain.RunStatusPending
	if err := store.CreateRun(ctx, newer); err != nil {
		t.Fatal(err)
	}
	taskBefore, err := store.GetTask(ctx, newer.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	count := engine.ReconcileOrphanedRuns(ctx)
	if count != 1 {
		t.Fatalf("expected ReconcileOrphanedRuns=1, got %d", count)
	}
	taskAfter, err := store.GetTask(ctx, newer.TaskID)
	if err != nil || taskAfter.Status != taskBefore.Status {
		t.Fatalf("historical recovery changed current task: %+v err=%v", taskAfter, err)
	}
	runBGot, _ := store.GetRun(ctx, runB.ID)
	if runBGot.Status != domain.RunStatusCancelled {
		t.Fatalf("expected runB cancelled, got %s", runBGot.Status)
	}
	pnsB, _ := store.ListStagePlanNodesByRun(ctx, runB.ID)
	if len(pnsB) != 1 || pnsB[0].Status != domain.PlanNodeStatusFailed {
		t.Fatalf("expected plan node failed, got %+v", pnsB)
	}
	attsB, _ := store.ListNodeAttempts(ctx, runB.ID)
	if len(attsB) != 1 || attsB[0].Status != domain.NodeStatusFailed {
		t.Fatalf("expected attempt failed, got %+v", attsB)
	}
}
