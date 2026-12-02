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
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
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
