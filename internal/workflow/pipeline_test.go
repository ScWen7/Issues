package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/sqlite"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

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
	runGit("init")
	runGit("config", "user.name", "Test Bot")
	runGit("config", "user.email", "test@example.com")

	// Seed a baseline file and repo-local checker.yaml.
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Pilot Repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	checkerYAML := `id: test-repo-profile
name: Test Repo Deterministic Checks
commands:
  - id: ok-cmd
    name: Smoke Echo Check
    command: "echo checker-ok"
    required: true
diff_rules:
  - id: R1
    name: Service 禁抛 RuntimeException
    description: 禁止新增裸 RuntimeException
    file_globs: ["*Service*.java"]
    pattern: 'throw\s+new\s+RuntimeException\s*\('
    severity: block
    added_lines_only: true
  - id: R4
    name: DDL 变更需人工确认
    description: 检测到建表语句变更
    file_globs: ["*.sql"]
    pattern: '(?i)\bCREATE\s+TABLE\b'
    severity: manual_confirm
    added_lines_only: true
`
	if err := os.MkdirAll(filepath.Join(dir, ".agentplatform"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".agentplatform", "checker.yaml"), []byte(checkerYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "chore: initial commit")
	return dir
}

func TestStep2FullDeliveryPipelineAutoFixAndWorkspaceDriftGuard(t *testing.T) {
	ctx := context.Background()
	repoDir := initTempGitRepo(t)

	store, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	proj := domain.Project{
		ID:                 "proj-step2",
		Name:               "Step2Pilot",
		RepoPath:           repoDir,
		DefaultWorkflowID:  domain.TemplateIDStandardDelivery,
		DefaultModelAlias:  "fast",
		PreviewURLTemplate: "http://127.0.0.1:3000/preview",
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	kSvc := knowledge.NewService(store)
	_, err = kSvc.CreateItem(ctx, domain.KnowledgeItem{
		ProjectID:      proj.ID,
		Tags:           []string{"OrderService", "migration"},
		Kind:           domain.KnowledgeKindArchitecture,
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
						{"title": "新增 OrderService 与建表 SQL", "files": []string{"OrderService.java", "migration.sql"}, "checkpoint": "红线扫描通过"},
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
					// Round 2 fixes R1 after auto-feedback and adds a SQL DDL triggering R4 manual_confirm.
					if !strings.Contains(req.Prompt, "R1") {
						t.Errorf("expected checker R1 failure feedback in implement round 2 prompt, got: %s", req.Prompt)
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

	// 1. Clarify (0 questions -> pass directly)
	clarifyAtt, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{
		RunID:   created.Run.ID,
		NodeKey: "clarify",
	})
	if err != nil || clarifyAtt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("clarify failed: att=%+v err=%v", clarifyAtt, err)
	}

	// 2. Advance -> Plan (pauses waiting human approval)
	planAtt, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{
		RunID:             created.Run.ID,
		ExpectedAttemptID: clarifyAtt.ID,
	})
	if err != nil || planAtt.NodeKey != "plan" || planAtt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("advance to plan failed: att=%+v err=%v", planAtt, err)
	}

	// 3. Approve Plan & Advance with isolated worktree -> implement (R1 fail on untracked file) -> auto-fix -> checker pass -> review -> DeliveryReceipt
	reviewAtt, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{
		RunID:             created.Run.ID,
		ExpectedAttemptID: planAtt.ID,
		UseWorktree:       true,
	})
	if err != nil || reviewAtt.NodeKey != "review" || reviewAtt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("advance delivery pipeline failed: att=%+v err=%v", reviewAtt, err)
	}
	if implRound != 2 {
		t.Fatalf("expected 2 implement rounds (1 fail on untracked R1 + 1 auto-fix), got %d", implRound)
	}
	// Verify review prompt got real diff + deterministic checker report + path-triggered knowledge!
	if !strings.Contains(capturedReviewPrompt, "BizException") || !strings.Contains(capturedReviewPrompt, "OrderService 必须抛出业务异常") {
		t.Fatalf("expected review prompt to include real diff and path-triggered knowledge, got:\n%s", capturedReviewPrompt)
	}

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
	hasR4Manual := false
	for _, m := range rc1.ManualConfirmItems {
		if strings.Contains(m, "R4") {
			hasR4Manual = true
		}
	}
	if !hasR4Manual {
		t.Fatalf("expected R4 DDL manual confirm item merged from checker, got %v", rc1.ManualConfirmItems)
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
	})
	if !errors.Is(err, workflow.ErrStaleReceipt) {
		t.Fatalf("expected ErrStaleReceipt on manually drifted workspace, got %v", err)
	}

	// 5. Re-run review via AdvanceRun to refresh evidence for the manual edit, then accept!
	reviewAtt2, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID})
	if err != nil || reviewAtt2.NodeKey != "review" {
		t.Fatalf("re-run review after manual edit failed: att=%+v err=%v", reviewAtt2, err)
	}
	receipts2, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receipts2) != 2 || receipts2[0].Stale {
		t.Fatalf("expected fresh 2nd receipt after re-review, got %+v", receipts2)
	}
	dec, err := engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: receipts2[0].ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
		DecidedBy:         "lead",
	})
	if err != nil || dec.Outcome != domain.AcceptanceOutcomeAccepted {
		t.Fatalf("expected final acceptance to pass: dec=%+v err=%v", dec, err)
	}

	// Duplicate acceptance verdict must be rejected.
	if _, dupErr := engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: receipts2[0].ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
	}); dupErr == nil {
		t.Fatalf("expected duplicate acceptance to be rejected")
	}
}

func TestStep2ReviewReworkAndAcceptanceRejectRoundIncrement(t *testing.T) {
	ctx := context.Background()
	repoDir := initTempGitRepo(t)
	store, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "proj-rework",
		Name:              "ReworkPilot",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDQuickFix,
		DefaultModelAlias: "fast",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	reviewCount := 0
	var lastImplPrompt string
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				lastImplPrompt = req.Prompt
				_ = os.WriteFile(filepath.Join(req.WorkspacePath, "fix.txt"), []byte(time.Now().String()), 0o644)
				payload, _ := json.Marshal(map[string]any{
					"verdict":       "pass",
					"summary":       "已修改",
					"changed_files": []string{"fix.txt"},
				})
				return runtime.ExecuteResult{
					SessionID: "s-impl",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			if req.GateTool == "submit_review_result" {
				reviewCount++
				if reviewCount == 1 {
					// First review requests rework -> must trigger auto-fix round rather than succeeding!
					payload, _ := json.Marshal(map[string]any{
						"verdict":         "rework",
						"review_summary":  "缺少边界判空",
						"blocking_issues": []string{"fix.txt 未处理空输入"},
						"ac_coverage":     []map[string]any{},
					})
					return runtime.ExecuteResult{
						SessionID: "s-rev",
						GateSubmission: &runtime.GateSubmission{
							ToolName: req.GateTool, Verdict: "rework", Payload: payload, SubmittedAt: time.Now().UTC(),
						},
					}, nil
				}
				payload, _ := json.Marshal(map[string]any{
					"verdict":        "pass",
					"review_summary": "边界判空已补齐",
					"ac_coverage":    []map[string]any{},
				})
				return runtime.ExecuteResult{
					SessionID: "s-rev",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			return runtime.ExecuteResult{}, nil
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		BusinessSymptom: "快速修复边界判空",
	})
	if err != nil {
		t.Fatal(err)
	}

	// QuickFix starts at implement -> review(rework) -> auto-fix implement -> review(pass) -> receipt!
	att, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID})
	if err != nil || att.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected rework to auto-recover and succeed: att=%+v err=%v", att, err)
	}
	if !strings.Contains(lastImplPrompt, "fix.txt 未处理空输入") {
		t.Fatalf("expected review blocking issue in rework prompt, got: %s", lastImplPrompt)
	}

	// Reject acceptance -> old receipt invalidated + pending activation gets incremented round!
	receipts, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receipts) != 1 {
		t.Fatalf("expected 1 receipt, got %d", len(receipts))
	}
	rej, err := engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: receipts[0].ID,
		Outcome:           domain.AcceptanceOutcomeRejected,
		Reason:            "空态文案仍不够明确",
		TargetReworkNode:  "implement",
	})
	if err != nil || rej.Outcome != domain.AcceptanceOutcomeRejected {
		t.Fatalf("reject acceptance failed: %+v err=%v", rej, err)
	}

	// Rejected receipt must be stale and cannot be accepted.
	rcAfterRej, _ := store.GetDeliveryReceipt(ctx, receipts[0].ID)
	if !rcAfterRej.Stale {
		t.Fatalf("expected rejected receipt to be marked stale")
	}

	// AdvanceRun picks up the pending acceptance_reject activation with the rejection reason!
	attAfterRework, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID})
	if err != nil || attAfterRework.Status != domain.NodeStatusSucceeded {
		t.Fatalf("rework after acceptance reject failed: %+v err=%v", attAfterRework, err)
	}
	if !strings.Contains(lastImplPrompt, "空态文案仍不够明确") {
		t.Fatalf("expected acceptance reject reason in rework prompt, got: %s", lastImplPrompt)
	}

	// Verify implement activations have monotonically increasing rounds (1 -> 2 -> 3, never stuck at 2).
	acts, _ := store.ListNodeActivations(ctx, created.Run.ID)
	maxImplRound := 0
	for _, a := range acts {
		if a.NodeKey == "implement" && a.Round > maxImplRound {
			maxImplRound = a.Round
		}
	}
	if maxImplRound < 3 {
		t.Fatalf("expected implement activation rounds >= 3 after rework + reject, got %d", maxImplRound)
	}
}
