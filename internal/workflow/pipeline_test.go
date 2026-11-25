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

	// 3. Approve Plan via ConfirmStage with isolated worktree -> implement (R1 fail on untracked file) -> auto-fix -> checker pass -> review -> DeliveryReceipt
	confirmPlanRes, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:             created.Run.ID,
		NodeKey:           "plan",
		ExpectedAttemptID: planAtt.ID,
		UseWorktree:       true,
	})
	if err != nil || confirmPlanRes.Attempt == nil || confirmPlanRes.Attempt.NodeKey != "review" || confirmPlanRes.Attempt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("confirm plan delivery pipeline failed: res=%+v err=%v", confirmPlanRes, err)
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

func TestMultiTurnProductNoCodeAndTechConflictReopen(t *testing.T) {
	ctx := context.Background()
	repoDir := initTempGitRepo(t)
	store, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	// Project starts WITHOUT a code repo path (pure product planning stage!).
	proj := domain.Project{
		ID:                "proj-product-first",
		Name:              "新产品规划",
		RepoPath:          "",
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "fast",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	clarifyTurns := 0
	var resumedSessions []string
	var clarifyNoCodeFlags []bool
	var planNoCodeFlags []bool

	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_clarify_result" {
				clarifyTurns++
				clarifyNoCodeFlags = append(clarifyNoCodeFlags, req.NoCodeAccess)
				resumedSessions = append(resumedSessions, req.ResumeSession)
				payload, _ := json.Marshal(map[string]any{
					"verdict":         "need_human",
					"assistant_reply": "已整理产品目标与边界，请确认是否包含导出功能。",
					"restatement":     "运营人员查看月度报表列表时具备清晰的空态与异常提示",
					"user_stories":    []string{"作为运营人员，我想在报表无数据时看到明确空态提示，以便确认筛选条件"},
					"in_scope":        []string{"空态提示", "异常友好文案"},
					"out_of_scope":    []string{"导出功能改造"},
					"acs": []map[string]any{
						{"id": "AC-1", "text": "当报表列表为空时，页面展示明确空态文案而非报错", "source": "original"},
					},
					"questions": []map[string]any{
						{"id": "q1", "kind": "choice", "prompt": "是否需要同步支持导出进度提示？", "options": []string{"本期不做", "本期一起做"}, "recommended": "本期不做"},
					},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-clarify-1",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "need_human", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			if req.GateTool == "submit_plan_result" {
				planNoCodeFlags = append(planNoCodeFlags, req.NoCodeAccess)
				payload, _ := json.Marshal(map[string]any{
					"verdict":              "pass",
					"assistant_reply":      "已只读分析源码，发现实时刷新能力受上游限制。",
					"summary":              "前端补齐空态组件并做 30s 轮询兜底",
					"technical_boundaries": []string{"上游接口不支持 WebSocket 推送"},
					"product_conflicts": []map[string]any{
						{
							"product_item":        "实时刷新列表",
							"technical_reality":   "上游无推送接口，仅支持 30s 轮询",
							"tradeoff_suggestion": "改为 30s 自动轮询 + 手动刷新按钮",
						},
					},
					"steps": []map[string]any{
						{"title": "补充空态组件", "files": []string{"README.md"}, "checkpoint": "单测通过"},
					},
					"adversarial_self_review": []string{"轮询需注意页面切后台暂停"},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-plan-1",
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
		BusinessSymptom: "运营查看月度报表列表经常遇到报错或空白，希望能优化体验",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Round 1 clarify: runs with NoCodeAccess=true and does NOT mutate Task.Agreement before confirm!
	att1, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{
		RunID:   created.Run.ID,
		NodeKey: "clarify",
	})
	if err != nil || att1.Status != domain.NodeStatusWaitingHuman {
		t.Fatalf("round 1 clarify failed: att=%+v err=%v", att1, err)
	}
	if len(clarifyNoCodeFlags) != 1 || !clarifyNoCodeFlags[0] {
		t.Fatalf("expected clarify to run with NoCodeAccess=true, got %v", clarifyNoCodeFlags)
	}
	taskBeforeConfirm, _ := store.GetTask(ctx, created.Task.ID)
	if taskBeforeConfirm.AgreementVersion != 1 || len(taskBeforeConfirm.Agreement.UserStories) != 0 {
		t.Fatalf("clarify draft must NOT mutate frozen Task.Agreement before confirm: %+v", taskBeforeConfirm)
	}

	// 2. Round 2 conversational reply: reuses same NodeActivation, increments AttemptNumber, resumes CLI session!
	att2, err := engine.ReplyStage(ctx, workflow.ReplyStageInput{
		RunID:             created.Run.ID,
		NodeKey:           "clarify",
		Message:           "导出本期不做，只聚焦列表空态与异常提示",
		ExpectedAttemptID: att1.ID,
	})
	if err != nil {
		t.Fatalf("round 2 reply failed: %v", err)
	}
	if att2.ActivationID != att1.ActivationID || att2.AttemptNumber != 2 {
		t.Fatalf("expected multi-turn reply to reuse activation with AttemptNumber=2, got act=%s num=%d", att2.ActivationID, att2.AttemptNumber)
	}
	if len(resumedSessions) != 2 || resumedSessions[1] != "sess-clarify-1" {
		t.Fatalf("expected round 2 to resume previous clarify session, got %v", resumedSessions)
	}

	// Stale tab attempting to reply or confirm against att1 must get ErrStageConflict!
	if _, err := engine.ReplyStage(ctx, workflow.ReplyStageInput{
		RunID:             created.Run.ID,
		NodeKey:           "clarify",
		Message:           "stale tab edit",
		ExpectedAttemptID: att1.ID,
	}); !errors.Is(err, workflow.ErrStageConflict) {
		t.Fatalf("expected ErrStageConflict on stale expectedAttemptId reply, got %v", err)
	}

	// 3. Freeze product requirement WITHOUT any repo bound yet!
	confRes, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:             created.Run.ID,
		NodeKey:           "clarify",
		ExpectedAttemptID: att2.ID,
	})
	if err != nil {
		t.Fatalf("confirm clarify without repo failed: %v", err)
	}
	if confRes.Task.AgreementVersion != 2 || len(confRes.Task.Agreement.UserStories) != 1 || len(confRes.Task.Agreement.OutOfScope) != 1 {
		t.Fatalf("expected frozen product agreement v2 with userStories & scope, got %+v", confRes.Task.Agreement)
	}

	// Advancing to technical plan before binding repo MUST return ErrRepoRequired!
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); !errors.Is(err, workflow.ErrRepoRequired) {
		t.Fatalf("expected ErrRepoRequired when advancing to plan without repoPath, got %v", err)
	}

	// 4. Bind repo path -> advance to technical plan (NoCodeAccess=false, reads source code!).
	proj.RepoPath = repoDir
	if err := store.UpdateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	planAtt1, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID})
	if err != nil || planAtt1.NodeKey != "plan" || planAtt1.Status != domain.NodeStatusWaitingHuman {
		t.Fatalf("advance to plan after binding repo failed: att=%+v err=%v", planAtt1, err)
	}
	if len(planNoCodeFlags) != 1 || planNoCodeFlags[0] {
		t.Fatalf("expected plan to have repository read access (NoCodeAccess=false), got %v", planNoCodeFlags)
	}

	// Multi-turn reply in plan must NOT bump product AgreementVersion!
	planAtt2, err := engine.ReplyStage(ctx, workflow.ReplyStageInput{
		RunID:             created.Run.ID,
		NodeKey:           "plan",
		Message:           "接受 30s 轮询折中方案，请更新施工步骤",
		ExpectedAttemptID: planAtt1.ID,
	})
	if err != nil || planAtt2.ActivationID != planAtt1.ActivationID || planAtt2.AttemptNumber != 2 {
		t.Fatalf("plan reply failed: att=%+v err=%v", planAtt2, err)
	}
	taskAfterPlanReply, _ := store.GetTask(ctx, created.Task.ID)
	if taskAfterPlanReply.AgreementVersion != 2 {
		t.Fatalf("plan reply must not bump product AgreementVersion, got v%d", taskAfterPlanReply.AgreementVersion)
	}

	// 5. Reopen clarify from technical conflict -> marks plan stale & rejects approving old plan!
	reopenAtt, err := engine.ReplyStage(ctx, workflow.ReplyStageInput{
		RunID:         created.Run.ID,
		NodeKey:       "clarify",
		Message:       "技术看源码发现冲突：上游无推送，只能 30s 轮询，请调整产品需求",
		ReopenClarify: true,
	})
	if err != nil || reopenAtt.NodeKey != "clarify" {
		t.Fatalf("reopen clarify failed: att=%+v err=%v", reopenAtt, err)
	}
	planAfterReopen, _ := store.GetNodeAttempt(ctx, planAtt2.ID)
	if !planAfterReopen.Stale {
		t.Fatalf("expected plan attempt to be marked stale when clarify is reopened")
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:             created.Run.ID,
		NodeKey:           "plan",
		ExpectedAttemptID: planAtt2.ID,
	}); err == nil {
		t.Fatalf("expected confirming stale plan attempt after clarify reopen to be rejected")
	}
}
