package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
	"github.com/google/uuid"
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

func TestStep2ReviewReworkAndAcceptanceRejectRoundIncrement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repoDir := initTempGitRepo(t)
	store := pgtest.Open(t)

	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "proj-rework",
		Name:              "ReworkPilot",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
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
			if req.GateTool == "submit_clarify_result" {
				payload, _ := json.Marshal(map[string]any{
					"verdict":        "pass",
					"draft_markdown": "### 需求目标\n快速修复边界判空",
				})
				return runtime.ExecuteResult{
					SessionID: "s-clarify",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			if req.GateTool == "submit_plan_result" {
				payload, _ := json.Marshal(map[string]any{
					"verdict":       "pass",
					"plan_markdown": "### 技术方案\n补充 fix.txt 边界判空",
				})
				return runtime.ExecuteResult{
					SessionID: "s-plan",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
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
	engine.WorktreeRoot = t.TempDir()
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		BusinessSymptom: "快速修复边界判空",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Walk mandatory 4 stages: clarify -> confirm -> plan -> confirm -> implement receipt!
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	confRes, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan"})
	if err != nil || confRes.Attempt == nil || confRes.Attempt.NodeKey != "implement" || confRes.Attempt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected standard 4-stage implement -> accept receipt to succeed: res=%+v err=%v", confRes, err)
	}
	att := *confRes.Attempt
	_ = att
	_ = reviewCount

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
	if err != nil || attAfterRework.NodeKey != "implement" || attAfterRework.Status != domain.NodeStatusSucceeded {
		t.Fatalf("rework after acceptance reject failed: att=%+v err=%v", attAfterRework, err)
	}
	if !strings.Contains(lastImplPrompt, "空态文案仍不够明确") {
		t.Fatalf("expected acceptance reject reason in rework prompt, got: %s", lastImplPrompt)
	}

	// Verify workspace drift refresh works cleanly even when SOP has no check/review node!
	runNow, _ := store.GetRun(ctx, created.Run.ID)
	if err := os.WriteFile(filepath.Join(runNow.WorkspacePath, "fix.txt"), []byte("manual polish"), 0o644); err != nil {
		t.Fatal(err)
	}
	receiptsBeforeRefresh, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if _, err := engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: receiptsBeforeRefresh[0].ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
		ConfirmAllACs:     true,
	}); !errors.Is(err, workflow.ErrStaleReceipt) {
		t.Fatalf("expected ErrStaleReceipt on manual drift without check node, got %v", err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatalf("expected AdvanceRun to refresh delivery receipt cleanly without check node: %v", err)
	}
	receiptsAfterRefresh, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receiptsAfterRefresh) != 3 || receiptsAfterRefresh[0].Stale {
		t.Fatalf("expected fresh 3rd receipt after drift refresh, got %+v", receiptsAfterRefresh)
	}

	// Verify implement activations have monotonically increasing rounds (>= 2).
	acts, _ := store.ListNodeActivations(ctx, created.Run.ID)
	maxImplRound := 0
	for _, a := range acts {
		if a.NodeKey == "implement" && a.Round > maxImplRound {
			maxImplRound = a.Round
		}
	}
	if maxImplRound < 2 {
		t.Fatalf("expected implement activation rounds >= 2 after reject rework, got %d", maxImplRound)
	}
}

func TestMultiTurnProductNoCodeAndTechConflictReopen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repoDir := initTempGitRepo(t)
	store := pgtest.Open(t)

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
	var planRequests []runtime.ExecuteRequest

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
				planRequests = append(planRequests, req)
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
	if len(planRequests) != 1 || planRequests[0].NoCodeAccess || !planRequests[0].ReadOnly {
		t.Fatal("expected first plan to have read-only repository access")
	}
	if planRequests[0].ResumeSession != "" || planRequests[0].ResumePrompt != "" {
		t.Fatal("expected first plan to start with the full prompt")
	}

	// Multi-turn reply in plan must NOT bump product AgreementVersion!
	const planFeedback = "接受 30s 轮询折中方案，请更新施工步骤"
	planAtt2, err := engine.ReplyStage(ctx, workflow.ReplyStageInput{
		RunID:             created.Run.ID,
		NodeKey:           "plan",
		Message:           planFeedback,
		ExpectedAttemptID: planAtt1.ID,
	})
	if err != nil || planAtt2.ActivationID != planAtt1.ActivationID || planAtt2.AttemptNumber != 2 {
		t.Fatalf("plan reply failed: att=%+v err=%v", planAtt2, err)
	}
	if len(planRequests) != 2 {
		t.Fatalf("expected two plan requests, got %d", len(planRequests))
	}
	revision := planRequests[1]
	if revision.ResumeSession != planAtt1.SessionID || revision.ResumePrompt != planFeedback || !revision.ReadOnly {
		t.Fatalf("expected a read-only plan reply with only the new feedback, got resume=%q prompt=%q readOnly=%t", revision.ResumeSession, revision.ResumePrompt, revision.ReadOnly)
	}
	if !strings.Contains(revision.Prompt, "上一版完整 plan 草案") || !strings.Contains(revision.Prompt, planFeedback) {
		t.Fatal("expected the fresh-session prompt to contain the previous draft and new feedback")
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

func TestExternalMarkdownImportDirectFreezeAndCleansing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repoDir := initTempGitRepo(t)
	store := pgtest.Open(t)

	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "proj-ext-import",
		Name:              "外部导入测试项目",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "fast",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	var capturedPlanPrompt string
	var capturedCleansePrompt string
	var capturedImplementPrompt string

	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				capturedImplementPrompt = req.Prompt
				payload, _ := json.Marshal(map[string]any{
					"verdict":       "pass",
					"summary":       "已完成实现",
					"changed_files": []string{"README.md"},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-impl-import",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			if req.GateTool == "submit_clarify_result" {
				capturedCleansePrompt = req.Prompt
				payload, _ := json.Marshal(map[string]any{
					"verdict":         "need_human",
					"assistant_reply": "已完成清洗，保留了状态对照表并补齐边界验收场景。",
					"draft_markdown":  "### 核心目标\n完成外部导入需求清洗。\n\n| 状态 | 表现 |\n|---|---|\n| empty | 空态 |\n",
					"acs": []map[string]any{
						{"id": "AC-1", "text": "当列表为空时展示空态文案", "source": "original"},
						{"id": "AC-2", "text": "当网络异常时展示重试按钮", "source": "inferred"},
					},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-cleanse-1",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "need_human", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			if req.GateTool == "submit_plan_result" {
				capturedPlanPrompt = req.Prompt
				payload, _ := json.Marshal(map[string]any{
					"verdict":         "pass",
					"assistant_reply": "已基于导入 PRD 输出方案。",
					"plan_markdown":   "### 技术方案\n按表格规则实现空态。\n\n| 字段 | 处理 |\n| --- | --- |\n| data=[] | 返回空切片 |\n\n### 冲突提示\n- 冲突项保留在 Markdown 中即可",
				})
				return runtime.ExecuteResult{
					SessionID: "sess-plan-import",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			return runtime.ExecuteResult{}, nil
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	importedPRD := `# 报表分页空态改造

## 背景
上游接口在无数据时可能返回空数组，需保证展示友好。

| 场景 | 预期文案 |
| --- | --- |
| 空数据 | 暂无数据 |

## 验收场景
- [ ] 当上游返回空数组时展示「暂无数据」
- [ ] 分页器总数归零且不触发报错
`

	// Path A: Import as draft -> freeze directly without running clarify AI!
	createdA, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:    proj.ID,
		SpecMarkdown: importedPRD,
		SeedAsDraft:  true,
		ExternalRef:  &domain.ExternalRef{Adapter: "markdown_import", URL: "https://example.com/prd/1"},
	})
	if err != nil {
		t.Fatalf("import task A failed: %v", err)
	}
	if createdA.Task.Title != "报表分页空态改造" {
		t.Fatalf("expected auto-derived title from markdown heading, got %q", createdA.Task.Title)
	}
	if createdA.Task.Status != domain.TaskStatusWaitingHuman || len(createdA.Task.Agreement.ACs) != 2 {
		t.Fatalf("expected seeded waiting_human task with 2 auto-extracted ACs, got status=%s acs=%d", createdA.Task.Status, len(createdA.Task.Agreement.ACs))
	}
	attemptsA, _ := store.ListNodeAttempts(ctx, createdA.Run.ID)
	if len(attemptsA) != 1 || attemptsA[0].ResolvedProvider != "import" {
		t.Fatalf("expected 1 seeded import attempt, got %+v", attemptsA)
	}

	// Directly confirm & advance into plan!
	confA, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:             createdA.Run.ID,
		NodeKey:           "clarify",
		ExpectedAttemptID: attemptsA[0].ID,
		AutoAdvance:       true,
	})
	if err != nil {
		t.Fatalf("direct freeze of imported draft failed: %v", err)
	}
	if !strings.Contains(confA.Task.Agreement.SpecMarkdown, "| 空数据 | 暂无数据 |") {
		t.Fatalf("expected frozen SpecMarkdown to preserve original table, got: %s", confA.Task.Agreement.SpecMarkdown)
	}
	if !strings.Contains(capturedPlanPrompt, "| 空数据 | 暂无数据 |") {
		t.Fatalf("expected downstream plan prompt to receive full frozen SpecMarkdown table, got: %s", capturedPlanPrompt)
	}

	// Confirm the Markdown-first plan and verify implement receives plan_markdown losslessly!
	planAttA := confA.Attempt
	if planAttA == nil {
		t.Fatalf("expected plan attempt created on clarify autoAdvance")
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:             createdA.Run.ID,
		NodeKey:           "plan",
		ExpectedAttemptID: planAttA.ID,
	}); err != nil {
		t.Fatalf("confirm plan failed: %v", err)
	}
	if !strings.Contains(capturedImplementPrompt, "冲突项保留在 Markdown 中即可") || !strings.Contains(capturedImplementPrompt, "| data=[] | 返回空切片 |") {
		t.Fatalf("expected implement prompt to receive full lossless plan_markdown, got: %s", capturedImplementPrompt)
	}

	// Path B: Import as draft -> 1-click AI cleansing in conversation -> freeze cleansed draft!
	createdB, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:    proj.ID,
		SpecMarkdown: importedPRD,
		SeedAsDraft:  true,
	})
	if err != nil {
		t.Fatalf("import task B failed: %v", err)
	}
	attemptsB, _ := store.ListNodeAttempts(ctx, createdB.Run.ID)
	cleansedAtt, err := engine.ReplyStage(ctx, workflow.ReplyStageInput{
		RunID:             createdB.Run.ID,
		NodeKey:           "clarify",
		Message:           "请按以下已确认的业务决策更新草案：\n- 空数据如何处理？：保留提示：暂无数据\n\n请清洗梳理以上外部导入的需求草案，保留表格并补齐边界验收场景",
		ExpectedAttemptID: attemptsB[0].ID,
	})
	if err != nil {
		t.Fatalf("AI cleansing reply on imported draft failed: %v", err)
	}
	if cleansedAtt.ActivationID != attemptsB[0].ActivationID || cleansedAtt.AttemptNumber != 2 {
		t.Fatalf("expected cleansing turn to reuse activation with AttemptNumber=2, got act=%s num=%d", cleansedAtt.ActivationID, cleansedAtt.AttemptNumber)
	}
	if !strings.Contains(capturedCleansePrompt, "外部导入初始草案") || !strings.Contains(capturedCleansePrompt, "报表分页空态改造") {
		t.Fatalf("expected cleansing prompt to carry imported draft context, got: %s", capturedCleansePrompt)
	}
	confB, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:             createdB.Run.ID,
		NodeKey:           "clarify",
		ExpectedAttemptID: cleansedAtt.ID,
	})
	if err != nil {
		t.Fatalf("freeze after AI cleansing failed: %v", err)
	}
	if len(confB.Task.Agreement.ACs) != 2 || !strings.Contains(confB.Task.Agreement.SpecMarkdown, "完成外部导入需求清洗") {
		t.Fatalf("expected cleansed SpecMarkdown & ACs frozen, got %+v", confB.Task.Agreement)
	}
	decisions := confB.Task.Agreement.Decisions
	if len(decisions) != 1 || decisions[0].Prompt != "空数据如何处理？" || decisions[0].Answer != "保留提示：暂无数据" {
		t.Fatalf("expected the full product decision to be frozen, got %+v", decisions)
	}
}

func TestConfirmClarifyPreservesExplicitACSelection(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	now := time.Now().UTC()
	proj := domain.Project{ID: "p-ac", Name: "AC", RepoPath: t.TempDir(), DefaultWorkflowID: domain.TemplateIDStandardDelivery, DefaultModelAlias: "fast", CreatedAt: now, UpdatedAt: now}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)

	prd := "# 报表\n\n## 验收场景\n- [ ] 场景一\n- [ ] 场景二\n"
	confirmWith := func(ids []string) domain.Task {
		created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, SpecMarkdown: prd, SeedAsDraft: true})
		if err != nil {
			t.Fatal(err)
		}
		atts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
		res, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
			RunID: created.Run.ID, NodeKey: "clarify", ExpectedAttemptID: atts[0].ID, ConfirmedACIDs: ids,
		})
		if err != nil {
			t.Fatal(err)
		}
		return res.Task
	}
	count := func(task domain.Task) int {
		n := 0
		for _, ac := range task.Agreement.ACs {
			if ac.Confirmed {
				n++
			}
		}
		return n
	}
	if n := count(confirmWith(nil)); n != 2 {
		t.Fatalf("nil confirmedAcIds should confirm all, got %d", n)
	}
	if n := count(confirmWith([]string{})); n != 0 {
		t.Fatalf("empty confirmedAcIds should confirm none, got %d", n)
	}
	if n := count(confirmWith([]string{"AC-1"})); n != 1 {
		t.Fatalf("partial confirmedAcIds should confirm 1, got %d", n)
	}
}

func TestUpstreamReworkClearsDownstreamBlockedAndKeepsPlanAligned(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	repoDir := initTempGitRepo(t)
	proj := domain.Project{
		ID:                "proj-rework-sync",
		Name:              "ReworkSync",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	// Configure a check step on implement that fails initially.
	implSOP := domain.StageSOP{
		ID:        domain.ProjectStageSOPID(proj.ID, domain.StageImplement),
		ProjectID: proj.ID,
		StageKey:  domain.StageImplement,
		Name:      "实现与单测",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "unit-test", Name: "自定义单测", Kind: domain.StepKindCheck, Commands: []string{"test -f fixed.ok"}},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.UpsertStageSOP(ctx, implSOP); err != nil {
		t.Fatal(err)
	}

	var planRound atomic.Int32
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			switch req.GateTool {
			case "submit_clarify_result":
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "draft_markdown": "### 目标\n支持导出"})
				return runtime.ExecuteResult{SessionID: "s-c", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_plan_result":
				n := planRound.Add(1)
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "plan_markdown": "### 方案 v" + string(rune('0'+n))})
				return runtime.ExecuteResult{SessionID: "s-p", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_implement_result":
				_ = os.WriteFile(filepath.Join(req.WorkspacePath, "code.txt"), []byte("v1\n"), 0o644)
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": "done", "changed_files": []string{"code.txt"}})
				return runtime.ExecuteResult{SessionID: "s-i", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		BusinessSymptom: "验证上游返工后下游 blocked 不抢焦点",
	})
	if err != nil {
		t.Fatal(err)
	}

	// clarify -> confirm -> plan -> confirm -> implement blocks on custom step "unit-test".
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan", AutoAdvance: true, UseWorktree: true}); err != nil {
		t.Fatal(err)
	}

	// Rework plan stage -> downstream implement custom check "unit-test" must become stale,
	// and BuildRunProgress must highlight StagePlan (waiting_human), NOT stale blocked implement!
	reworkAtt, err := engine.ReworkStage(ctx, workflow.ReworkStageInput{
		RunID:    created.Run.ID,
		StageKey: domain.StagePlan,
		Reason:   "切换实现思路",
	})
	if err != nil {
		t.Fatalf("ReworkStage plan failed: %v", err)
	}
	if reworkAtt.EffectiveStageKey() != domain.StagePlan {
		t.Fatalf("expected plan rework attempt, got %+v", reworkAtt)
	}

	run, _ := store.GetRun(ctx, created.Run.ID)
	task, _ := store.GetTask(ctx, created.Task.ID)
	acts, _ := store.ListNodeActivations(ctx, run.ID)
	atts, _ := store.ListNodeAttempts(ctx, run.ID)
	gates, _ := store.ListHumanGatesByRun(ctx, run.ID)
	receipts, _ := store.ListDeliveryReceiptsByTask(ctx, task.ID)

	prog := engine.BuildRunProgress(ctx, task, run, acts, atts, gates, receipts)
	if prog.ActiveStageKey != domain.StagePlan {
		t.Fatalf("expected ActiveStageKey=plan after plan rework, got %s (stages=%+v)", prog.ActiveStageKey, prog.Stages)
	}
	for _, st := range prog.Stages {
		if st.Key == domain.StageImplement && st.Status == domain.NodeStatusBlocked {
			t.Fatalf("stale downstream implement must NOT show blocked status: %+v", st)
		}
	}
	for _, a := range atts {
		if a.EffectiveStageKey() == domain.StageImplement && a.EffectiveStepKey() == "unit-test" && !a.Stale {
			t.Fatalf("expected custom downstream step unit-test to be marked stale")
		}
	}
	// AdvanceRun while waiting_human on reworked plan must reject cleanly (not bypass into implement).
	if _, advErr := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: run.ID}); !errors.Is(advErr, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ErrInvalidAdvance while reworked plan has pending gate, got %v", advErr)
	}
}

func TestMandatoryFourStagesRejectsSkipBypassAndSOPReResolve(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	repoDir := initTempGitRepo(t)
	proj := domain.Project{
		ID:                "proj-mandatory-4stage",
		Name:              "MandatoryFourStage",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	var implCalls atomic.Int32
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			switch req.GateTool {
			case "submit_clarify_result":
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "draft_markdown": "### 口径\n明确"})
				return runtime.ExecuteResult{SessionID: "s-c", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_plan_result":
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "plan_markdown": "### 方案\n完整施工方案"})
				return runtime.ExecuteResult{SessionID: "s-p", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_implement_result":
				implCalls.Add(1)
				_ = os.WriteFile(filepath.Join(req.WorkspacePath, "ok.txt"), []byte("ok\n"), 0o644)
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": "done", "changed_files": []string{"ok.txt"}})
				return runtime.ExecuteResult{SessionID: "s-i", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	// 1. Explicit deprecated workflow creation is rejected.
	if _, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:          proj.ID,
		BusinessSymptom:    "不可绕过",
		WorkflowTemplateID: domain.TemplateIDQuickFix,
	}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ErrInvalidAdvance creating quick-fix task, got %v", err)
	}

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		BusinessSymptom: "测试四阶段强约束与拦截全部绕过入口",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 2. Switching workflow to tech-plan / quick-fix is rejected.
	if _, err := engine.SwitchRunWorkflow(ctx, created.Run.ID, domain.TemplateIDTechPlan); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected SwitchRunWorkflow tech-plan to fail, got %v", err)
	}
	if _, err := engine.SwitchRunWorkflow(ctx, created.Run.ID, domain.TemplateIDQuickFix); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected SwitchRunWorkflow quick-fix to fail, got %v", err)
	}

	// 3. SkipStage on clarify and plan must fail with ErrInvalidAdvance.
	if _, err := engine.SkipStage(ctx, workflow.SkipStageInput{RunID: created.Run.ID, StageKey: domain.StageClarify}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected SkipStage clarify to fail, got %v", err)
	}
	if _, err := engine.SkipStage(ctx, workflow.SkipStageInput{RunID: created.Run.ID, StageKey: domain.StagePlan}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected SkipStage plan to fail, got %v", err)
	}

	// 4. Direct ExecuteNode / ReworkStage into plan or implement before clarify/plan approval MUST fail WITHOUT creating worktrees!
	if _, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{RunID: created.Run.ID, NodeKey: "plan"}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ExecuteNode(plan) before clarify freeze to fail with ErrInvalidAdvance, got %v", err)
	}
	if _, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{RunID: created.Run.ID, NodeKey: "implement"}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ExecuteNode(implement) before clarify/plan to fail with ErrInvalidAdvance, got %v", err)
	}
	if _, err := engine.ReworkStage(ctx, workflow.ReworkStageInput{RunID: created.Run.ID, StageKey: domain.StageImplement, Reason: "bypass"}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ReworkStage(implement) before plan approval to fail, got %v", err)
	}
	runBefore, _ := store.GetRun(ctx, created.Run.ID)
	if runBefore.WorktreeBranch != "" || implCalls.Load() != 0 {
		t.Fatalf("blocked implement entry must NOT create worktree or invoke executor: branch=%q calls=%d", runBefore.WorktreeBranch, implCalls.Load())
	}

	// 5. Walk clarify -> confirm -> plan -> verify ResolveHumanGate on plan passes,
	// AND pre-frozen pending implement activation is NOT silently overwritten when project SOP changes!
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	// Still blocked from direct implement while plan gate is pending!
	if _, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{RunID: created.Run.ID, NodeKey: "implement"}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ExecuteNode(implement) while plan pending approval to fail, got %v", err)
	}
	gates, _ := store.ListHumanGatesByRun(ctx, created.Run.ID)
	var planGate domain.HumanGate
	for _, g := range gates {
		if g.NodeKey == "plan" && g.Status == domain.HumanGatePending {
			planGate = g
		}
	}
	if planGate.ID == "" {
		t.Fatalf("expected pending plan human gate")
	}
	if _, err := engine.ResolveHumanGate(ctx, workflow.ResolveHumanGateInput{GateID: planGate.ID}); err != nil {
		t.Fatalf("ResolveHumanGate on valid plan failed: %v", err)
	}

	// Gate approval freezes the implement activation before any execution begins.
	approved, err := store.ListNodeActivations(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	impl := approved[len(approved)-1]
	if impl.StageKey != domain.StageImplement || impl.ExecutionPlan == nil || len(impl.ExecutionPlan.Nodes) == 0 || len(impl.SubSOPSnapshots) == 0 {
		t.Fatalf("gate did not freeze plan: %+v", impl)
	}
	mutatedSOP := domain.StageSOP{
		ID:        domain.ProjectStageSOPID(proj.ID, domain.StageImplement),
		ProjectID: proj.ID,
		StageKey:  domain.StageImplement,
		Name:      "后改SOP不应污染已冻结激活",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "must-not-run", Name: "不应被注入的检查", Kind: domain.StepKindCheck, Commands: []string{"false"}},
		},
		CreatedAt: now,
		UpdatedAt: time.Now().UTC(),
	}
	if err := store.UpsertStageSOP(ctx, mutatedSOP); err != nil {
		t.Fatal(err)
	}
	implAtt, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID})
	if err != nil || implAtt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected frozen pending implement activation to ignore post-freeze project SOP edits: att=%+v err=%v", implAtt, err)
	}
}

func TestPostAcceptDistillAndCustomFlowUsesDefaultSOPChecks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	repoDir := initTempGitRepo(t)
	proj := domain.Project{
		ID:                "proj-distill-flow",
		Name:              "DistillFlow",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	// Non-4-stage DeliveryFlow (missing clarify/plan) must be rejected cleanly.
	invalidTwoStageFlow := domain.DeliveryFlow{
		ID:                 "flow-invalid-2stage",
		ProjectID:          proj.ID,
		Name:               "非法两阶段流程",
		DistillAfterAccept: true,
		Stages: []domain.StageSpec{
			{Key: domain.StageImplement, Name: "开发实现"},
			{Key: domain.StageAccept, Name: "人工验收"},
		},
	}
	if err := domain.ValidateAndNormalizeDeliveryFlow(&invalidTwoStageFlow); err == nil {
		t.Fatalf("expected ValidateAndNormalizeDeliveryFlow to reject flow missing clarify/plan")
	}

	// Custom 4-stage L1 DeliveryFlow with DistillAfterAccept=true.
	customFlow := domain.DeliveryFlow{
		ID:                 "flow-4stage-distill",
		ProjectID:          proj.ID,
		Name:               "定制四阶段带沉淀",
		DistillAfterAccept: true,
		Stages: []domain.StageSpec{
			{Key: domain.StageClarify, Name: "需求澄清", CanSkip: true},
			{Key: domain.StagePlan, Name: "技术方案", CanSkip: true},
			{Key: domain.StageImplement, Name: "开发实现"},
			{Key: domain.StageAccept, Name: "人工验收"},
		},
	}
	if err := domain.ValidateAndNormalizeDeliveryFlow(&customFlow); err != nil {
		t.Fatal(err)
	}
	if customFlow.Stages[0].CanSkip || customFlow.Stages[1].CanSkip {
		t.Fatalf("expected ValidateAndNormalizeDeliveryFlow to force CanSkip=false, got %+v", customFlow.Stages)
	}
	if err := store.UpsertWorkflowTemplate(ctx, domain.WorkflowTemplateFromDeliveryFlow(customFlow)); err != nil {
		t.Fatal(err)
	}

	// Set a platform default implement SOP with a check step -> custom DeliveryFlow MUST run it (not shadowed!).
	platImplSOP := domain.StageSOP{
		ID:       domain.DefaultStageSOPID(domain.StageImplement),
		StageKey: domain.StageImplement,
		Name:     "平台默认实现+检查",
		BuiltIn:  true,
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "plat-check", Name: "平台默认检查", Kind: domain.StepKindCheck, Commands: []string{"test -f delivered.ok"}},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.UpsertStageSOP(ctx, platImplSOP); err != nil {
		t.Fatal(err)
	}

	var distillCalls atomic.Int32
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			switch req.GateTool {
			case "submit_clarify_result":
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "draft_markdown": "### 目标\n验证四阶段+沉淀"})
				return runtime.ExecuteResult{SessionID: "s-clarify", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_plan_result":
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "plan_markdown": "### 方案\n写入 delivered.ok"})
				return runtime.ExecuteResult{SessionID: "s-plan", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_implement_result":
				_ = os.WriteFile(filepath.Join(req.WorkspacePath, "delivered.ok"), []byte("ok\n"), 0o644)
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": "实现完成", "changed_files": []string{"delivered.ok"}})
				return runtime.ExecuteResult{SessionID: "s-impl", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_distill_result":
				n := distillCalls.Add(1)
				if n == 1 {
					return runtime.ExecuteResult{}, errors.New("simulated distill transient error")
				}
				p, _ := json.Marshal(map[string]any{
					"verdict": "pass",
					"candidates": []map[string]any{
						{
							"kind":            "pitfall",
							"title":           "交付前必须验证 delivered.ok",
							"content":         "所有交付都应包含文件检查。",
							"evidence_anchor": "delivered.ok",
						},
					},
				})
				return runtime.ExecuteResult{SessionID: "s-distill", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	kSvc := knowledge.NewService(store)
	engine := workflow.NewEngine(store, mockExec, kSvc, runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:          proj.ID,
		BusinessSymptom:    "验证自定义四阶段流程使用默认检查+异步沉淀",
		WorkflowTemplateID: customFlow.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	confPlan, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan"})
	if err != nil || confPlan.Attempt == nil || confPlan.Attempt.EffectiveStepKey() != "plat-check" || confPlan.Attempt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected custom DeliveryFlow to run platform check step plat-check, got res=%+v err=%v", confPlan, err)
	}

	receipts, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receipts) == 0 {
		t.Fatalf("expected delivery receipt")
	}

	// Accept -> triggers background distill #1 (which fails), MUST keep task accepted & run completed!
	dec, err := engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: receipts[0].ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
		ConfirmAllACs:     true,
	})
	if err != nil || dec.Outcome != domain.AcceptanceOutcomeAccepted {
		t.Fatalf("DecideAcceptance failed: dec=%+v err=%v", dec, err)
	}

	engine.WaitForRun(t, created.Run.ID, 4*time.Second)
	atts, err := store.ListNodeAttempts(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundFailed := false
	for _, a := range atts {
		if a.NodeKey == "distill" && a.Status == domain.NodeStatusFailed {
			foundFailed = true
			break
		}
	}
	if !foundFailed {
		t.Fatal("missing failed background distill attempt")
	}

	taskAfterFail, _ := store.GetTask(ctx, created.Task.ID)
	runAfterFail, _ := store.GetRun(ctx, created.Run.ID)
	if taskAfterFail.Status != domain.TaskStatusAccepted || runAfterFail.Status != domain.RunStatusCompleted {
		t.Fatalf("distill failure must NEVER alter accepted/completed state: task=%s run=%s", taskAfterFail.Status, runAfterFail.Status)
	}

	// Retry distill synchronously -> succeeds and writes candidate KnowledgeItem!
	res, err := engine.TriggerDistill(ctx, created.Run.ID, false)
	if err != nil || res.Status != "succeeded" || res.CandidateCount != 1 {
		t.Fatalf("expected distill retry to succeed with 1 candidate, got res=%+v err=%v", res, err)
	}
	items, err := store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{
		ProjectID: proj.ID,
		Statuses:  []domain.KnowledgeStatus{domain.KnowledgeStatusCandidate},
	})
	if err != nil || len(items) != 1 || items[0].Status != domain.KnowledgeStatusCandidate {
		t.Fatalf("expected 1 persisted candidate knowledge item, got %+v err=%v", items, err)
	}
	// Idempotent call when already succeeded returns AlreadySucceeded=true without creating duplicate.
	again, err := engine.TriggerDistill(ctx, created.Run.ID, false)
	if err != nil || !again.AlreadySucceeded || again.CandidateCount != 1 {
		t.Fatalf("expected idempotent distill response, got %+v err=%v", again, err)
	}
}

func TestLegacyPreR1FlowSnapshotCanFinishAndIsReadOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	repoDir := initTempGitRepo(t)
	// Legacy project still pointing to deprecated DefaultWorkflowID="quick-fix" falls back gracefully on new Tasks!
	proj := domain.Project{
		ID:                "proj-legacy-compat",
		Name:              "LegacyCompat",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDQuickFix,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_implement_result" {
				_ = os.WriteFile(filepath.Join(req.WorkspacePath, "legacy.txt"), []byte("ok\n"), 0o644)
				p, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": "done", "changed_files": []string{"legacy.txt"}})
				return runtime.ExecuteResult{SessionID: "s-i", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: p, SubmittedAt: time.Now().UTC()}}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	// 1. New Task inheriting legacy quick-fix default falls back automatically to mandatory 4-stage flow!
	newTaskRes, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		BusinessSymptom: "继承旧配置项目的新任务",
	})
	if err != nil {
		t.Fatal(err)
	}
	if newTaskRes.Run.WorkflowTemplateID != domain.TemplateIDStandardDelivery || len(newTaskRes.Run.EffectiveFlow().Stages) != 4 {
		t.Fatalf("expected new task from legacy project default to fall back to 4-stage standard-delivery, got %+v", newTaskRes.Run)
	}

	// 2. Historical in-flight quick-fix Run created BEFORE R1 can finish gracefully using its frozen FlowSnapshot.
	histTask := domain.Task{
		ID:               uuid.NewString(),
		ProjectID:        proj.ID,
		Title:            "历史在途快速修复单",
		BusinessSymptom:  "上线前创建的旧 Run",
		AgreementVersion: 1,
		Status:           domain.TaskStatusDraft,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := store.CreateTask(ctx, histTask); err != nil {
		t.Fatal(err)
	}
	legacyTpl := domain.QuickFixTemplate()
	histFlow := domain.DeliveryFlowFromTemplate(legacyTpl)
	histRun := domain.Run{
		ID:                 uuid.NewString(),
		TaskID:             histTask.ID,
		ProjectID:          proj.ID,
		WorkflowTemplateID: domain.TemplateIDQuickFix,
		TemplateSnapshot:   legacyTpl,
		FlowSnapshot:       &histFlow,
		WorkspacePath:      repoDir,
		Status:             domain.RunStatusPending,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := store.CreateRun(ctx, histRun); err != nil {
		t.Fatal(err)
	}
	att, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: histRun.ID})
	if err != nil || att.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected in-flight pre-R1 quick-fix Run to finish gracefully under frozen FlowSnapshot: att=%+v err=%v", att, err)
	}

	// 3. Historical skipped clarify state remains readable in BuildRunProgress while CanSkip stays false.
	skippedAct := domain.NodeActivation{
		ID:          uuid.NewString(),
		RunID:       newTaskRes.Run.ID,
		NodeKey:     "clarify",
		StageKey:    domain.StageClarify,
		Round:       1,
		Status:      domain.NodeStatusSkipped,
		TriggeredBy: "skip",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := store.CreateNodeActivation(ctx, skippedAct); err != nil {
		t.Fatal(err)
	}
	prog := engine.BuildRunProgress(ctx, newTaskRes.Task, newTaskRes.Run, []domain.NodeActivation{skippedAct}, nil, nil, nil)
	if prog.Stages[0].Status != domain.NodeStatusSkipped || prog.Stages[0].CanSkip || prog.Stages[1].CanSkip {
		t.Fatalf("expected historical skipped stage readable and CanSkip=false, got %+v", prog.Stages)
	}
}

type failDistillStore struct {
	repo.Store
	fail   bool
	writes int
}

var errSecondDistillInsert = errors.New("second candidate insert failed")

func (s *failDistillStore) WithTransaction(ctx context.Context, fn func(repo.Store) error) error {
	return s.Store.WithTransaction(ctx, func(tx repo.Store) error {
		return fn(&failDistillStore{Store: tx, fail: s.fail})
	})
}
func (s *failDistillStore) CreateKnowledgeItem(ctx context.Context, item domain.KnowledgeItem) error {
	s.writes++
	if s.fail && s.writes == 2 {
		return errSecondDistillInsert
	}
	return s.Store.CreateKnowledgeItem(ctx, item)
}

func TestDistillBatchRollbackAndAdmission(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	now := time.Now().UTC()
	project := domain.Project{ID: "distill", Name: "distill", RepoPath: t.TempDir(), DefaultModelAlias: "implementer", CreatedAt: now, UpdatedAt: now}
	if err := store.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	task := domain.Task{ID: "distill", ProjectID: project.ID, Status: domain.TaskStatusDraft, CreatedAt: now, UpdatedAt: now}
	if err := store.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := domain.Run{ID: "distill", TaskID: task.ID, ProjectID: project.ID, Status: domain.RunStatusCompleted, CreatedAt: now, UpdatedAt: now,
		TemplateSnapshot: domain.WorkflowTemplate{Nodes: []domain.WorkflowNodeSpec{{Key: "distill", Kind: "distill", ModelAlias: "implementer", GateTool: "submit_distill_result"}}}}
	if err := store.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	candidate := map[string]any{"kind": "pitfall", "title": "valid", "content": "content", "evidence_anchor": "anchor"}
	invalid := map[string]any{"kind": "invalid", "title": "invalid", "content": "content", "evidence_anchor": "anchor"}
	candidates := []map[string]any{candidate, invalid}
	executor := &runtime.MockExecutor{Handler: func(context.Context, runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		payload, _ := json.Marshal(map[string]any{"verdict": "pass", "candidates": candidates})
		return runtime.ExecuteResult{GateSubmission: &runtime.GateSubmission{Verdict: "pass", Payload: payload}}, nil
	}}
	wrapped := &failDistillStore{Store: store}
	engine := workflow.NewEngine(wrapped, executor, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	execute := func() error {
		_, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{RunID: run.ID, NodeKey: "distill"})
		return err
	}
	if err := execute(); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("unaccepted distill: %v", err)
	}
	task.Status = domain.TaskStatusAccepted
	if err := store.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	assertEmpty := func() {
		t.Helper()
		items, err := store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{ProjectID: project.ID})
		if err != nil || len(items) != 0 {
			t.Fatalf("partial candidates: %+v (%v)", items, err)
		}
	}
	if err := execute(); err == nil {
		t.Fatal("invalid candidate accepted")
	}
	assertEmpty()
	// Distinct titles reach both inserts even with candidate deduplication.
	candidates = []map[string]any{
		candidate,
		{"kind": "pitfall", "title": "second", "content": "content", "evidence_anchor": "anchor"},
	}
	wrapped.fail = true
	if err := execute(); !errors.Is(err, errSecondDistillInsert) {
		t.Fatalf("expected second candidate insert failure, got %v", err)
	}
	assertEmpty()
	wrapped.fail = false
	if err := execute(); err != nil {
		t.Fatal(err)
	}
	if err := execute(); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("successful distill repeated: %v", err)
	}
	if _, err := engine.RetryNode(ctx, workflow.RetryNodeInput{RunID: run.ID, NodeKey: "distill"}); !errors.Is(err, workflow.ErrInvalidAdvance) {
		t.Fatalf("successful distill retried: %v", err)
	}
	items, _ := store.ListKnowledgeItems(ctx, repo.KnowledgeFilter{ProjectID: project.ID})
	if len(items) != 2 {
		t.Fatalf("retry wrote duplicate candidates: %d", len(items))
	}

	// Subsequent runs reuse prior candidates and active knowledge. Only fresh IDs belong in their receipts.
	newCandidate := map[string]any{"kind": "pitfall", "title": "unique this run", "content": "content", "evidence_anchor": "anchor"}
	if _, err := knowledge.NewService(store).CreateItem(ctx, domain.KnowledgeItem{ProjectID: project.ID, Kind: "pitfall", Title: "adopted", Content: "existing", EvidenceAnchor: "original"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id    string
		items []map[string]any
		want  int
	}{
		{"duplicate", []map[string]any{newCandidate, newCandidate}, 1},
		{"existing", []map[string]any{candidate, {"kind": "pitfall", "title": "adopted", "content": "content", "evidence_anchor": "anchor"}}, 0},
	} {
		next := run
		next.ID = tc.id
		if err := store.CreateRun(ctx, next); err != nil {
			t.Fatal(err)
		}
		candidates = tc.items
		att, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{RunID: next.ID, NodeKey: "distill"})
		if err != nil {
			t.Fatal(err)
		}
		var receipt struct {
			CandidateCount int
			CandidateIDs   []string
		}
		if err := json.Unmarshal([]byte(att.ArtifactsJSON), &receipt); err != nil {
			t.Fatal(err)
		}
		if receipt.CandidateCount != tc.want || len(receipt.CandidateIDs) != tc.want {
			t.Fatalf("%s: %s", tc.id, att.ArtifactsJSON)
		}
		for _, id := range receipt.CandidateIDs {
			item, err := store.GetKnowledgeItem(ctx, id)
			if err != nil || item.SourceRunID != next.ID || item.Status != domain.KnowledgeStatusCandidate {
				t.Fatalf("candidate %+v, %v", item, err)
			}
		}
	}

	if err := store.CreateNodeActivation(ctx, domain.NodeActivation{ID: "running", RunID: run.ID, NodeKey: "distill", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateNodeAttempt(ctx, domain.NodeAttempt{ID: "running", ActivationID: "running", RunID: run.ID, TaskID: task.ID, NodeKey: "distill", Status: domain.NodeStatusRunning, StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := execute(); !errors.Is(err, workflow.ErrRunBusy) {
		t.Fatalf("running distill repeated: %v", err)
	}
}

func TestTwoLayerFlowAndStageSOPArchitecture(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	// 1. Validate that human acceptance stage strictly refuses StageSOP configuration.
	badSOP := domain.StageSOP{
		StageKey: domain.StageAccept,
		Name:     "illegal accept sop",
		Steps: []domain.StepSpec{
			{Key: "auto", Name: "auto", Kind: domain.StepKindCheck, Commands: []string{"echo hi"}},
		},
	}
	if err := domain.ValidateAndNormalizeStageSOP(&badSOP); err == nil {
		t.Fatalf("expected StageAccept SOP validation to fail")
	}

	now := time.Now().UTC()
	repoA := initTempGitRepo(t)
	repoB := initTempGitRepo(t)

	// Project A uses built-in 4-stage flow with default implement SOP (1 step: implement).
	projA := domain.Project{
		ID:                "proj-a",
		Name:              "ProjectA",
		RepoPath:          repoA,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	// Project B uses the EXACT same 4-stage flow, but configures a multi-step L2 implement SOP:
	// implement -> tsc-check -> go-test -> codex-review.
	projB := domain.Project{
		ID:                "proj-b",
		Name:              "ProjectB",
		RepoPath:          repoB,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, projA); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateProject(ctx, projB); err != nil {
		t.Fatal(err)
	}

	sopB := domain.StageSOP{
		ID:        domain.ProjectStageSOPID(projB.ID, domain.StageImplement),
		ProjectID: projB.ID,
		StageKey:  domain.StageImplement,
		Name:      "ProjectB 严选实现 SOP",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码实现", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "tsc-check", Name: "TS 类型检查", Kind: domain.StepKindCheck, Commands: []string{"echo tsc-ok"}},
			{Key: "go-test", Name: "单元测试", Kind: domain.StepKindCheck, Commands: []string{"test -f go_test.ok"}},
			{Key: "codex-review", Name: "异构代码审查", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := domain.ValidateAndNormalizeStageSOP(&sopB); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertStageSOP(ctx, sopB); err != nil {
		t.Fatal(err)
	}

	var implCountA, implCountB, reviewCountB atomic.Int32
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			switch req.GateTool {
			case "submit_clarify_result":
				payload, _ := json.Marshal(map[string]any{"verdict": "pass", "draft_markdown": "### 需求\n对齐需求"})
				return runtime.ExecuteResult{SessionID: "sess-clarify", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_plan_result":
				payload, _ := json.Marshal(map[string]any{"verdict": "pass", "plan_markdown": "### 方案\n按分层 SOP 实现"})
				return runtime.ExecuteResult{SessionID: "sess-plan", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_implement_result":
				if strings.Contains(req.Prompt, "ProjectA") || strings.Contains(req.Prompt, "项目 A") {
					implCountA.Add(1)
					_ = os.WriteFile(filepath.Join(req.WorkspacePath, "a.txt"), []byte("done-a\n"), 0o644)
				} else {
					n := implCountB.Add(1)
					_ = os.WriteFile(filepath.Join(req.WorkspacePath, "b.txt"), []byte(time.Now().String()+"\n"), 0o644)
					if n == 2 {
						_ = os.WriteFile(filepath.Join(req.WorkspacePath, "extra.ok"), []byte("ok\n"), 0o644)
					}
				}
				payload, _ := json.Marshal(map[string]any{
					"verdict":       "pass",
					"summary":       "已完成实现",
					"changed_files": []string{"b.txt"},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-impl",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil

			case "submit_review_result":
				reviewCountB.Add(1)
				if !strings.Contains(req.Prompt, "确定性机器自检") || !strings.Contains(req.Prompt, "TS 类型检查") || !strings.Contains(req.Prompt, "单元测试") {
					t.Errorf("expected aggregated multi-check report inside codex-review prompt, got: %s", req.Prompt)
				}
				payload, _ := json.Marshal(map[string]any{
					"verdict":        "pass",
					"review_summary": "双检查与代码变更核验通过",
					"ac_coverage":    []map[string]any{},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-rev",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	// Scenario 1: Project A runs clarify -> confirm -> plan -> confirm -> implement immediately publishes receipt (1 step only).
	createdA, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       projA.ID,
		Title:           "项目 A 单步实现",
		BusinessSymptom: "项目 A 无需额外检查",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: createdA.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: createdA.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	confA, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: createdA.Run.ID, NodeKey: "plan"})
	if err != nil || confA.Attempt == nil || confA.Attempt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("project A implement failed: res=%+v err=%v", confA, err)
	}
	receiptsA, _ := store.ListDeliveryReceiptsByTask(ctx, createdA.Task.ID)
	if len(receiptsA) != 1 || implCountA.Load() != 1 {
		t.Fatalf("expected 1 receipt for project A, receipts=%d impl=%d", len(receiptsA), implCountA.Load())
	}

	// Scenario 2: Project B runs same 4-stage flow -> clarify -> confirm -> plan -> confirm -> implement -> tsc-check (pass) -> go-test (FAIL).
	createdB, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       projB.ID,
		Title:           "项目 B 多步实现与门禁",
		BusinessSymptom: "验证分层 SOP 顺序与局部重查",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: createdB.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: createdB.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	confB, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: createdB.Run.ID, NodeKey: "plan"})
	if err != nil {
		t.Fatalf("expected blocked stage to return gracefully, got err=%v", err)
	}
	if confB.Attempt == nil || confB.Attempt.EffectiveStepKey() != "go-test" || confB.Attempt.Status != domain.NodeStatusFailed {
		t.Fatalf("expected stop on failed go-test step, got %+v", confB.Attempt)
	}
	if reviewCountB.Load() != 0 {
		t.Fatalf("codex-review must NOT run when go-test failed")
	}
	receiptsB0, _ := store.ListDeliveryReceiptsByTask(ctx, createdB.Task.ID)
	if len(receiptsB0) != 0 {
		t.Fatalf("expected zero receipts when blocked on go-test, got %d", len(receiptsB0))
	}

	// Check L1 + L2 progress while blocked on go-test.
	runB, _ := store.GetRun(ctx, createdB.Run.ID)
	taskB, _ := store.GetTask(ctx, createdB.Task.ID)
	actsB, _ := store.ListNodeActivations(ctx, runB.ID)
	attsB, _ := store.ListNodeAttempts(ctx, runB.ID)
	progBlocked := engine.BuildRunProgress(ctx, taskB, runB, actsB, attsB, nil, nil)
	if progBlocked.ActiveStageKey != domain.StageImplement || progBlocked.ActiveStepKey != "go-test" {
		t.Fatalf("expected active stage=implement step=go-test, got stage=%s step=%s", progBlocked.ActiveStageKey, progBlocked.ActiveStepKey)
	}
	implProgIdx := 2
	if progBlocked.Stages[implProgIdx].Key != domain.StageImplement || progBlocked.Stages[implProgIdx].Status != domain.NodeStatusBlocked || progBlocked.Stages[implProgIdx].Round != 1 {
		t.Fatalf("expected implement stage blocked round 1, got %+v", progBlocked.Stages[implProgIdx])
	}

	// Scenario 3: Fix go-test condition in worktree and RetryStageStep(go-test, cascade=true)
	// MUST NOT re-run implement or tsc-check, MUST stay in StageActivation Round 1, MUST run go-test -> codex-review -> single Receipt!
	if err := os.WriteFile(filepath.Join(runB.WorkspacePath, "go_test.ok"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	revAtt, err := engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:    runB.ID,
		StageKey: domain.StageImplement,
		StepKey:  "go-test",
		Cascade:  true,
	})
	if err != nil || revAtt.EffectiveStepKey() != "codex-review" || revAtt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected cascade retry from go-test to finish codex-review: att=%+v err=%v", revAtt, err)
	}
	if implCountB.Load() != 1 {
		t.Fatalf("implement agent MUST NOT re-run on go-test retry (count=%d)", implCountB.Load())
	}
	if reviewCountB.Load() != 1 {
		t.Fatalf("expected codex-review to run once, got %d", reviewCountB.Load())
	}
	actsAfterRetry, _ := store.ListNodeActivations(ctx, runB.ID)
	implActs := 0
	for _, a := range actsAfterRetry {
		if a.EffectiveStageKey() == domain.StageImplement {
			implActs++
			if a.Round != 1 {
				t.Fatalf("expected retry step to remain inside implement activation round 1, got %+v", a)
			}
		}
	}
	if implActs != 1 {
		t.Fatalf("expected 1 implement activation, got %+v", actsAfterRetry)
	}
	receiptsB1, _ := store.ListDeliveryReceiptsByTask(ctx, createdB.Task.ID)
	if len(receiptsB1) != 1 || receiptsB1[0].Stale || !receiptsB1[0].CheckerPassed {
		t.Fatalf("expected 1 fresh passed receipt, got %+v", receiptsB1)
	}
	var checkerRep domain.CheckerReport
	if err := json.Unmarshal([]byte(receiptsB1[0].CheckerResultsJSON), &checkerRep); err != nil || len(checkerRep.CommandResults) != 2 {
		t.Fatalf("expected receipt CheckerResultsJSON to aggregate 2 check steps, got %+v err=%v", checkerRep.CommandResults, err)
	}

	// Scenario 4: Single-step retry with cascade=false on "implement" marks downstream steps stale
	// and does NOT run them or publish a premature receipt!
	singleAtt, err := engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:    runB.ID,
		StageKey: domain.StageImplement,
		StepKey:  "implement",
		Cascade:  false,
	})
	if err != nil || singleAtt.Status != domain.NodeStatusSucceeded || implCountB.Load() != 2 {
		t.Fatalf("expected non-cascading implement step retry to succeed once: att=%+v count=%d err=%v", singleAtt, implCountB.Load(), err)
	}
	receiptsAfterSingle, _ := store.ListDeliveryReceiptsByTask(ctx, createdB.Task.ID)
	for _, rc := range receiptsAfterSingle {
		if !rc.Stale {
			t.Fatalf("expected prior receipt to become stale and NO premature receipt created on single-step implement retry")
		}
	}
	runBAfterSingle, _ := store.GetRun(ctx, runB.ID)
	attsAfterSingle, _ := store.ListNodeAttempts(ctx, runB.ID)
	actsAfterSingle, _ := store.ListNodeActivations(ctx, runB.ID)
	progAfterSingle := engine.BuildRunProgress(ctx, taskB, runBAfterSingle, actsAfterSingle, attsAfterSingle, nil, receiptsAfterSingle)
	if !progAfterSingle.Stages[implProgIdx].Steps[1].Stale || !progAfterSingle.Stages[implProgIdx].Steps[3].Stale {
		t.Fatalf("expected downstream steps marked stale in BuildRunProgress after non-cascading implement retry: %+v", progAfterSingle.Stages[implProgIdx].Steps)
	}

	// Complete verification steps so we have a fresh receipt for acceptance reject test.
	_, err = engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:    runB.ID,
		StageKey: domain.StageImplement,
		StepKey:  "tsc-check",
		Cascade:  true,
	})
	if err != nil {
		t.Fatalf("complete cascade verification failed: %v", err)
	}
	receiptsFresh, _ := store.ListDeliveryReceiptsByTask(ctx, createdB.Task.ID)
	if len(receiptsFresh) == 0 || receiptsFresh[0].Stale {
		t.Fatalf("expected fresh receipt before acceptance reject, got %+v", receiptsFresh)
	}

	// Scenario 5: Acceptance reject opens Round 2 StageActivation, marks Round 1 receipt stale,
	// AND picks up newly updated Project B StageSOP in Round 2 while keeping Round 1 SOPSnapshot untouched!
	_, err = engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            createdB.Task.ID,
		DeliveryReceiptID: receiptsFresh[0].ID,
		Outcome:           domain.AcceptanceOutcomeRejected,
		Reason:            "补充 Round 2 校验",
		TargetReworkNode:  "implement",
	})
	if err != nil {
		t.Fatalf("acceptance reject failed: %v", err)
	}
	updatedSOPB := domain.StageSOP{
		ID:        domain.ProjectStageSOPID(projB.ID, domain.StageImplement),
		ProjectID: projB.ID,
		StageKey:  domain.StageImplement,
		Name:      "ProjectB Round2 新版 SOP",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码实现", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "extra-lint", Name: "新增Lint检查", Kind: domain.StepKindCheck, Commands: []string{"test -f extra.ok"}},
		},
		CreatedAt: now,
		UpdatedAt: time.Now().UTC(),
	}
	if err := store.UpsertStageSOP(ctx, updatedSOPB); err != nil {
		t.Fatal(err)
	}

	// Round 2 implement
	_ = os.WriteFile(filepath.Join(runB.WorkspacePath, "extra.ok"), []byte("ok\n"), 0o644)
	r2Att, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: runB.ID})
	if err != nil || r2Att.EffectiveStepKey() != "extra-lint" || r2Att.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected Round 2 to run newly updated SOP step extra-lint: att=%+v err=%v", r2Att, err)
	}
	actsFinal, _ := store.ListNodeActivations(ctx, runB.ID)
	var implActsFinal []domain.NodeActivation
	for _, a := range actsFinal {
		if a.EffectiveStageKey() == domain.StageImplement {
			implActsFinal = append(implActsFinal, a)
		}
	}
	if len(implActsFinal) != 2 || implActsFinal[0].Round != 1 || implActsFinal[1].Round != 2 {
		t.Fatalf("expected Round 1 and Round 2 implement activations, got %+v", implActsFinal)
	}
	if len(implActsFinal[0].SOPSnapshot.Steps) != 4 || len(implActsFinal[1].SOPSnapshot.Steps) != 2 || implActsFinal[1].SOPSnapshot.Steps[1].Key != "extra-lint" {
		t.Fatalf("expected Round 1 SOPSnapshot preserved (4 steps) and Round 2 frozen with new SOP (2 steps): r1=%+v r2=%+v", implActsFinal[0].SOPSnapshot, implActsFinal[1].SOPSnapshot)
	}
}

func TestPlanStageWithHeterogeneousReviewAndNoPrematureReceipt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	repoDir := initTempGitRepo(t)
	proj := domain.Project{
		ID:                "proj-plan-rev",
		Name:              "PlanReviewProj",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "strong",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	// Configure multi-step L2 StageSOP on `plan`: [plan -> plan-review].
	planSOP := domain.StageSOP{
		ID:        domain.ProjectStageSOPID(proj.ID, domain.StagePlan),
		ProjectID: proj.ID,
		StageKey:  domain.StagePlan,
		Name:      "双模型方案评审 SOP",
		Steps: []domain.StepSpec{
			{Key: "plan", Name: "编写技术方案", Kind: domain.StepKindAgent, ModelAlias: "strong", GateTool: "submit_plan_result"},
			{Key: "plan-review", Name: "方案架构评审", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := domain.ValidateAndNormalizeStageSOP(&planSOP); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertStageSOP(ctx, planSOP); err != nil {
		t.Fatal(err)
	}

	var planReviewCount atomic.Int32
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			switch req.GateTool {
			case "submit_clarify_result":
				payload, _ := json.Marshal(map[string]any{
					"verdict":        "pass",
					"draft_markdown": "### 需求\n完成需求澄清",
				})
				return runtime.ExecuteResult{
					SessionID: "sess-clarify",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			case "submit_plan_result":
				payload, _ := json.Marshal(map[string]any{
					"verdict":         "need_human",
					"assistant_reply": "方案草案已生成",
					"plan_markdown":   "### 方案概述\n支持分层 SOP 执行引擎",
				})
				return runtime.ExecuteResult{
					SessionID: "sess-plan",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "need_human", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			case "submit_review_result":
				n := planReviewCount.Add(1)
				if n == 1 {
					payload, _ := json.Marshal(map[string]any{
						"verdict":         "rework",
						"review_summary":  "方案缺少回滚策略说明",
						"blocking_issues": []string{"补充回滚方案"},
						"ac_coverage":     []map[string]any{},
					})
					return runtime.ExecuteResult{
						SessionID: "sess-prev",
						GateSubmission: &runtime.GateSubmission{
							ToolName: req.GateTool, Verdict: "rework", Payload: payload, SubmittedAt: time.Now().UTC(),
						},
					}, nil
				}
				payload, _ := json.Marshal(map[string]any{
					"verdict":        "pass",
					"review_summary": "方案评审通过",
					"ac_coverage":    []map[string]any{},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-prev",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			case "submit_implement_result":
				_ = os.WriteFile(filepath.Join(req.WorkspacePath, "impl.txt"), []byte("ok\n"), 0o644)
				payload, _ := json.Marshal(map[string]any{
					"verdict":       "pass",
					"summary":       "编码完成",
					"changed_files": []string{"impl.txt"},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-impl",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "验证方案阶段评审不会误发交付回执",
		BusinessSymptom: "plan stage review must pause in waiting_human without delivery receipt",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 0. Run clarify -> confirm clarify -> enter plan.
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify"}); err != nil {
		t.Fatal(err)
	}

	// 1. First run blocks on plan-review verdict="rework".
	att1, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID})
	if err != nil || att1.EffectiveStepKey() != "plan-review" || att1.Status != domain.NodeStatusFailed {
		t.Fatalf("expected block on plan-review rework: att=%+v err=%v", att1, err)
	}
	gates0, _ := store.ListHumanGatesByRun(ctx, created.Run.ID)
	for _, g := range gates0 {
		if g.NodeKey == "plan" || g.Status == domain.HumanGatePending {
			t.Fatalf("expected no plan or pending HumanGate while plan-review rejected, got %+v", gates0)
		}
	}
	// R1 Guard: ConfirmStage("plan") MUST reject while configured plan-review step failed!
	if _, blockConfirmErr := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan"}); !errors.Is(blockConfirmErr, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected ConfirmStage(plan) to reject failed plan-review with ErrInvalidAdvance, got %v", blockConfirmErr)
	}

	// 2. Cascade retry from "plan" -> plan-review passes -> pauses in waiting_human with HumanGate and ZERO premature receipts!
	att2, err := engine.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:          created.Run.ID,
		StageKey:       domain.StagePlan,
		StepKey:        "plan",
		Cascade:        true,
		PromptOverride: "已补充回滚策略",
	})
	if err != nil || att2.EffectiveStepKey() != "plan-review" || att2.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected plan cascade retry to pass plan-review: att=%+v err=%v", att2, err)
	}
	receiptsAfterPlan, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receiptsAfterPlan) != 0 {
		t.Fatalf("BUG REGRESSION: plan-review pass must NEVER publish premature DeliveryReceipt! got %+v", receiptsAfterPlan)
	}
	gates1, _ := store.ListHumanGatesByRun(ctx, created.Run.ID)
	var pendingPlanGates []domain.HumanGate
	for _, g := range gates1 {
		if g.Status == domain.HumanGatePending || g.NodeKey == "plan" {
			pendingPlanGates = append(pendingPlanGates, g)
		}
	}
	if len(pendingPlanGates) != 1 || pendingPlanGates[0].Status != domain.HumanGatePending || pendingPlanGates[0].NodeKey != "plan" {
		t.Fatalf("expected 1 pending HumanGate on plan stage, got %+v (all=%+v)", pendingPlanGates, gates1)
	}

	// 3. Confirming plan approves draft and proceeds cleanly to implement -> publishes 1 DeliveryReceipt!
	confirmRes, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:   created.Run.ID,
		NodeKey: "plan",
	})
	if err != nil || confirmRes.Attempt == nil || confirmRes.Attempt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("confirm plan into implement failed: res=%+v err=%v", confirmRes, err)
	}
	receiptsFinal, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receiptsFinal) != 1 {
		t.Fatalf("expected 1 DeliveryReceipt after implement completes, got %d", len(receiptsFinal))
	}
}

func TestReplyStageClearsResumeSessionWhenAliasModelChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "proj-reply-model-switch",
		Name:              "ReplyModelSwitchProj",
		RepoPath:          initTempGitRepo(t),
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	var calls []runtime.ExecuteRequest
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			calls = append(calls, req)
			payload, _ := json.Marshal(map[string]any{
				"verdict":         "need_human",
				"assistant_reply": "已收到，草案更新如下",
				"draft_markdown":  "### 核心目标\n测试模型切换后不复用旧会话",
			})
			return runtime.ExecuteResult{
				SessionID: "sess-" + req.Model.Model,
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool, Verdict: "need_human", Payload: payload, SubmittedAt: time.Now().UTC(),
				},
			}, nil
		},
	}

	aliases := runtime.DefaultAliasConfig()
	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), aliases, nil)

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "验证切换全局别名模型后不复用旧 CLI 会话",
		BusinessSymptom: "clarify reply after alias model edit must open fresh CLI session",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Turn 1: fast -> codebuddy / glm-5.3-flash
	att1, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID})
	if err != nil || att1.ResolvedModel != "glm-5.3-flash" {
		t.Fatalf("turn 1 unexpected: att=%+v err=%v", att1, err)
	}

	// Turn 2: same model -> MUST resume prior SessionID
	if _, err := engine.ReplyStage(ctx, workflow.ReplyStageInput{
		RunID:   created.Run.ID,
		NodeKey: "clarify",
		Message: "补充第一条细节",
	}); err != nil {
		t.Fatalf("turn 2 reply failed: %v", err)
	}
	if calls[1].ResumeSession != "sess-glm-5.3-flash" {
		t.Fatalf("expected same-model reply to resume sess-glm-5.3-flash, got %q", calls[1].ResumeSession)
	}

	// Update global alias `fast` from glm-5.3-flash -> hy4flash-free
	updated := aliases.Clone()
	updated.Aliases["fast"] = domain.ModelSpec{
		Provider:       "codebuddy",
		Model:          "hy4flash-free",
		PermissionMode: "acceptEdits",
	}
	engine.UpdateAliases(updated)

	// Turn 3: fast now resolves to hy4flash-free -> MUST NOT pass old glm-5.3-flash SessionID!
	att3, err := engine.ReplyStage(ctx, workflow.ReplyStageInput{
		RunID:   created.Run.ID,
		NodeKey: "clarify",
		Message: "切换模型后补充第二条细节",
	})
	if err != nil {
		t.Fatalf("turn 3 reply failed: %v", err)
	}
	if att3.ResolvedModel != "hy4flash-free" || calls[2].Model.Model != "hy4flash-free" {
		t.Fatalf("expected resolved model hy4flash-free, got attempt=%q req=%q", att3.ResolvedModel, calls[2].Model.Model)
	}
	if calls[2].ResumeSession != "" {
		t.Fatalf("expected model change to clear ResumeSession, got %q", calls[2].ResumeSession)
	}
	if !strings.Contains(calls[2].Prompt, "补充第一条细节") {
		t.Fatalf("expected fresh session prompt to carry conversation context, got: %s", calls[2].Prompt)
	}
}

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
