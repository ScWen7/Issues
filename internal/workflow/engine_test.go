package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func TestEngineStaleEvidenceAndAcceptanceGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	repoDir := initTempGitRepo(t)
	proj := domain.Project{
		ID:                 "proj-1",
		Name:               "ReportHub",
		RepoPath:           repoDir,
		DefaultWorkflowID:  domain.TemplateIDStandardDelivery,
		DefaultModelAlias:  "implementer",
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
		Tags:           []string{"上游", "分页"},
		Kind:           domain.KnowledgeKindPitfall,
		Title:          "上游响应样例先行",
		Content:        "开工前必须确认上游响应 data 字段是数组还是对象",
		EvidenceAnchor: "commit:5a414b5",
	})
	if err != nil {
		t.Fatal(err)
	}

	var capturedClarifyPrompt string
	reviewRound := 0
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.GateTool == "submit_clarify_result" {
				capturedClarifyPrompt = req.Prompt
				payload, _ := json.Marshal(map[string]any{
					"verdict":     "pass",
					"restatement": "已理解分页空数组需求",
					"acs":         []map[string]any{{"id": "AC-1", "text": "兼容空数组", "source": "original"}},
				})
				return runtime.ExecuteResult{
					SessionID: "sess-clarify",
					GateSubmission: &runtime.GateSubmission{
						ToolName:    req.GateTool,
						Verdict:     "pass",
						Payload:     payload,
						SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			if req.GateTool == "submit_plan_result" {
				payload, _ := json.Marshal(map[string]any{
					"verdict":       "pass",
					"plan_markdown": "### 技术方案\n兼容上游空数组响应并完善单测",
				})
				return runtime.ExecuteResult{
					SessionID: "sess-plan",
					GateSubmission: &runtime.GateSubmission{
						ToolName:    req.GateTool,
						Verdict:     "pass",
						Payload:     payload,
						SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			if req.GateTool == "submit_review_result" {
				reviewRound++
				acCov := []domain.ACVerificationItem{
					{ACID: "AC-1", Text: "兼容空数组", Status: domain.ACStatusVerified},
				}
				if reviewRound >= 2 {
					acCov = append(acCov, domain.ACVerificationItem{
						ACID: "AC-2", Text: "新增未知形态告警中断", Status: domain.ACStatusVerified,
					})
				}
				payload, _ := json.Marshal(map[string]any{
					"verdict":            "pass",
					"review_summary":     "核心路径已覆盖",
					"verifiable_version": "feat/fix-paging abc1234",
					"experience_entry":   "http://127.0.0.1:3000/preview",
					"ac_coverage":        acCov,
				})
				return runtime.ExecuteResult{
					SessionID: "sess-review",
					GateSubmission: &runtime.GateSubmission{
						ToolName:    req.GateTool,
						Verdict:     "pass",
						Payload:     payload,
						SubmittedAt: time.Now().UTC(),
					},
				}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, kSvc, runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	// 1. Minimalist task creation inherits Project defaults.
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "修复上游分页响应兼容",
		BusinessSymptom: "上游返回 data:[] 时翻页报错",
		InitialACs: []domain.AcceptanceCriterion{
			{ID: "AC-1", Text: "兼容空数组"},
		},
	})
	if err != nil {
		t.Fatalf("create task & run: %v", err)
	}
	if created.Run.WorkspacePath != proj.RepoPath || created.Run.WorkflowTemplateID != domain.TemplateIDStandardDelivery {
		t.Fatalf("project defaults not inherited: %+v", created.Run)
	}

	// 2. Clarify node stays purely product-facing: NO unsolicited engineering knowledge pre-injection.
	clarifyAtt, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{
		RunID:   created.Run.ID,
		NodeKey: "clarify",
	})
	if err != nil {
		t.Fatalf("execute clarify: %v", err)
	}
	if strings.Contains(capturedClarifyPrompt, "上游响应样例先行") {
		t.Fatalf("expected clarify prompt NOT to pre-inject engineering knowledge, got: %s", capturedClarifyPrompt)
	}
	ctxReceipts, err := store.ListContextReceiptsByRun(ctx, created.Run.ID)
	if err != nil || len(ctxReceipts) != 0 {
		t.Fatalf("expected 0 unsolicited context receipts during clarify, got %+v err=%v", ctxReceipts, err)
	}

	// Direct bypass to implement before clarify/plan approval MUST be rejected!
	if _, bypassErr := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{
		RunID:   created.Run.ID,
		NodeKey: "implement",
	}); !errors.Is(bypassErr, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected direct implement bypass to fail with ErrInvalidAdvance, got %v", bypassErr)
	}

	// 2b. Confirm clarify -> advance to plan -> confirm plan -> implement produces DeliveryReceipt v1.
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:             created.Run.ID,
		NodeKey:           "clarify",
		ExpectedAttemptID: clarifyAtt.ID,
	}); err != nil {
		t.Fatalf("confirm clarify: %v", err)
	}
	planAtt1, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID})
	if err != nil || planAtt1.EffectiveStageKey() != domain.StagePlan {
		t.Fatalf("advance to plan: att=%+v err=%v", planAtt1, err)
	}
	confPlan1, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:             created.Run.ID,
		NodeKey:           "plan",
		ExpectedAttemptID: planAtt1.ID,
	})
	if err != nil || confPlan1.Attempt == nil || confPlan1.Attempt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("confirm plan into implement v1: res=%+v err=%v", confPlan1, err)
	}
	receiptsV1, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receiptsV1) != 1 || receiptsV1[0].Stale {
		t.Fatalf("expected 1 fresh receipt, got %+v", receiptsV1)
	}

	// Without confirming pending_verification AC-1, strict CanAccept still guards acceptance.
	if _, err := engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: receiptsV1[0].ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
	}); !errors.Is(err, workflow.ErrStaleReceipt) {
		t.Fatalf("expected unconfirmed AC-1 to be guarded before human confirmation, got %v", err)
	}

	// 4. Add AC-2 -> bumps AgreementVersion to v3 & marks prior attempts + DeliveryReceipt stale!
	updatedTask, err := engine.UpdateAgreement(ctx, workflow.UpdateAgreementInput{
		TaskID: created.Task.ID,
		AddACs: []domain.AcceptanceCriterion{
			{ID: "AC-2", Text: "新增未知形态告警中断"},
		},
	})
	if err != nil {
		t.Fatalf("update agreement: %v", err)
	}
	if updatedTask.AgreementVersion != 3 {
		t.Fatalf("expected agreementVersion=3, got %d", updatedTask.AgreementVersion)
	}

	// Stale receipt is preserved readable, marked stale, and CANNOT be accepted even with ConfirmAllACs!
	staleReceipt, _ := store.GetDeliveryReceipt(ctx, receiptsV1[0].ID)
	if !staleReceipt.Stale {
		t.Fatalf("expected old receipt to be marked stale")
	}
	_, err = engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: staleReceipt.ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
		ConfirmAllACs:     true,
	})
	if !errors.Is(err, workflow.ErrStaleReceipt) {
		t.Fatalf("expected ErrStaleReceipt when accepting stale receipt, got %v", err)
	}

	// 5. Retrying implement while approved plan is still on v2 MUST fail -> rework & confirm plan at v3 -> implement runs at v3!
	if _, stalePlanErr := engine.RetryNode(ctx, workflow.RetryNodeInput{
		RunID:   created.Run.ID,
		NodeKey: "implement",
		Mode:    workflow.RetryModeSingle,
	}); !errors.Is(stalePlanErr, workflow.ErrInvalidAdvance) {
		t.Fatalf("expected implement against stale plan agreement version to fail with ErrInvalidAdvance, got %v", stalePlanErr)
	}
	planAtt2, err := engine.ReworkStage(ctx, workflow.ReworkStageInput{
		RunID:    created.Run.ID,
		StageKey: domain.StagePlan,
		Reason:   "按口径 v3 更新技术方案",
	})
	if err != nil {
		t.Fatalf("rework plan at v3: %v", err)
	}
	confPlan2, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:             created.Run.ID,
		NodeKey:           "plan",
		ExpectedAttemptID: planAtt2.ID,
	})
	if err != nil || confPlan2.Attempt == nil {
		t.Fatalf("confirm plan v3: res=%+v err=%v", confPlan2, err)
	}
	retryAtt := *confPlan2.Attempt
	if retryAtt.AgreementVersion != 3 || retryAtt.Status != domain.NodeStatusSucceeded {
		t.Fatalf("re-executed implement did not bind v3 agreement: %+v", retryAtt)
	}

	// All historical attempts are preserved (clarify + plan v1 + implement v1 + plan v2 + implement v2 = 5).
	attempts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
	if len(attempts) != 5 {
		t.Fatalf("expected 5 preserved attempts, got %d", len(attempts))
	}

	// 6. Accepting fresh receipt with explicit AC confirmation succeeds and sets AcceptedAt!
	receiptsV2, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if len(receiptsV2) != 2 || receiptsV2[0].Stale {
		t.Fatalf("expected newest receipt fresh, got %+v", receiptsV2)
	}
	dec, err := engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            created.Task.ID,
		DeliveryReceiptID: receiptsV2[0].ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
		ConfirmedACIDs:    []string{"AC-1", "AC-2"},
		DecidedBy:         "pm-alice",
	})
	if err != nil || dec.Outcome != domain.AcceptanceOutcomeAccepted {
		t.Fatalf("expected acceptance to succeed: dec=%+v err=%v", dec, err)
	}
	engine.WaitForRun(t, created.Run.ID, 8*time.Second)
	finalTask, _ := store.GetTask(ctx, created.Task.ID)
	if finalTask.Status != domain.TaskStatusAccepted || finalTask.AcceptedAt == nil || finalTask.ReadyForAcceptAt == nil {
		t.Fatalf("expected task accepted with timestamps, got %+v", finalTask)
	}
}

func TestStep1ClarifyHumanGateAndRetryCarriesDecisions(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "reporthub",
		Name:              "ReportHub",
		RepoPath:          t.TempDir(),
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "fast",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	var prompts []string
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			prompts = append(prompts, req.Prompt)
			if !req.ReadOnly {
				t.Fatalf("expected clarify attempt to enforce ReadOnly=true")
			}
			payload, _ := json.Marshal(map[string]any{
				"verdict":     "need_human",
				"restatement": "上游响应 data 为空数组或对象时翻页异常处理",
				"acs": []map[string]any{
					{"id": "AC-1", "text": "data=[] 返回空分页列表", "source": "original"},
					{"id": "AC-2", "text": "未知封套结构严格报错", "source": "inferred"},
				},
				"questions": []map[string]any{
					{
						"id":          "q1",
						"kind":        "choice",
						"prompt":      "未知响应结构时如何处理？",
						"required":    true,
						"options":     []string{"严格中断报错", "静默回退空列表"},
						"recommended": "严格中断报错",
					},
				},
			})
			return runtime.ExecuteResult{
				SessionID:  "sess-clarify",
				DurationMS: 1234,
				GateSubmission: &runtime.GateSubmission{
					ToolName:    req.GateTool,
					Verdict:     "need_human",
					Payload:     payload,
					SubmittedAt: time.Now().UTC(),
				},
			}, nil
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)

	// 1. Minimalist creation with ONLY BusinessSymptom (Title auto-derived).
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		BusinessSymptom: "上游分页响应返回空数组时列表页报错，希望先澄清边界和异常策略",
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if created.Task.Title == "" {
		t.Fatalf("expected auto-derived title")
	}

	// 2. Run clarify -> pauses in waiting_human with HumanGate.
	att1, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{
		RunID:   created.Run.ID,
		NodeKey: "clarify",
	})
	if err != nil {
		t.Fatalf("execute clarify: %v", err)
	}
	if att1.Status != domain.NodeStatusWaitingHuman || att1.DurationMS != 1234 {
		t.Fatalf("unexpected clarify attempt: %+v", att1)
	}
	gates, err := store.ListHumanGatesByRun(ctx, created.Run.ID)
	if err != nil || len(gates) != 1 || gates[0].Status != domain.HumanGatePending {
		t.Fatalf("expected 1 pending human gate, got %+v err=%v", gates, err)
	}

	// 3. Human resolves decision card -> freezes decision & bumps AgreementVersion to v2.
	resolvedGate, err := engine.ResolveHumanGate(ctx, workflow.ResolveHumanGateInput{
		GateID:  gates[0].ID,
		Answers: map[string]string{"q1": "严格中断报错"},
		AddACs:  []domain.AcceptanceCriterion{{Text: "日志必须输出 traceId"}},
	})
	if err != nil || resolvedGate.Status != domain.HumanGateResolved {
		t.Fatalf("resolve human gate failed: %+v err=%v", resolvedGate, err)
	}
	taskV2, _ := store.GetTask(ctx, created.Task.ID)
	if taskV2.AgreementVersion != 2 || len(taskV2.Agreement.Decisions) != 1 || len(taskV2.Agreement.ACs) != 3 {
		t.Fatalf("expected agreement v2 with 1 decision and 3 ACs, got %+v", taskV2)
	}
	// AC-1 (original) is confirmed, AC-2 (inferred) must NOT be silently auto-confirmed!
	for _, ac := range taskV2.Agreement.ACs {
		if ac.ID == "AC-1" && !ac.Confirmed {
			t.Fatalf("expected original AC-1 to be confirmed")
		}
		if ac.ID == "AC-2" && ac.Confirmed {
			t.Fatalf("expected inferred AC-2 NOT to be silently auto-confirmed without explicit confirmedAcIds")
		}
	}
	att1After, err := store.GetNodeAttempt(ctx, att1.ID)
	if err != nil {
		t.Fatalf("get att1 after resolve: %v", err)
	}
	if att1After.Status != domain.NodeStatusSucceeded || att1After.AgreementVersion != 2 || att1After.Stale {
		t.Fatalf("expected producing clarify attempt to stay non-stale at v2 and succeeded, got %+v", att1After)
	}
	act1After, err := store.GetNodeActivation(ctx, att1After.ActivationID)
	if err != nil || act1After.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected clarify activation succeeded, got %+v err=%v", act1After, err)
	}

	// 4. Retry clarify -> new prompt explicitly includes frozen human decision + supplement prompt!
	att2, err := engine.RetryNode(ctx, workflow.RetryNodeInput{
		RunID:          created.Run.ID,
		NodeKey:        "clarify",
		Mode:           workflow.RetryModeSingle,
		ModelAlias:     "codex-clarify",
		PromptOverride: "补充核对 traceId 透传要求",
	})
	if err != nil {
		t.Fatalf("retry clarify: %v", err)
	}
	if att2.ResolvedProvider != "codex" || att2.AgreementVersion != 2 {
		t.Fatalf("expected codex retry at v2, got %+v", att2)
	}
	if len(prompts) != 2 || !strings.Contains(prompts[1], "严格中断报错") || !strings.Contains(prompts[1], "补充核对 traceId 透传要求") {
		t.Fatalf("expected retry prompt to carry frozen decisions and override, got: %s", prompts[1])
	}

	// 5. Manual agreement bump to v3 DOES mark both earlier attempts stale.
	if _, err := engine.UpdateAgreement(ctx, workflow.UpdateAgreementInput{
		TaskID: created.Task.ID,
		AddACs: []domain.AcceptanceCriterion{{Text: "新增手动口径约束"}},
	}); err != nil {
		t.Fatalf("manual update agreement v3: %v", err)
	}
	att1V3, _ := store.GetNodeAttempt(ctx, att1.ID)
	att2V3, _ := store.GetNodeAttempt(ctx, att2.ID)
	if !att1V3.Stale || !att2V3.Stale {
		t.Fatalf("expected manual agreement bump to v3 to mark att1 & att2 stale, got att1=%v att2=%v", att1V3.Stale, att2V3.Stale)
	}
}

func TestConcurrentAgreementEditsSurviveRunningDAG(t *testing.T) {
	t.Parallel()
	p := newLocalPilot(t, false)
	run := p.start(t, "concurrent changes")
	writer := receive(t, p.calls)
	before, err := p.store.GetTask(t.Context(), run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	const edits = 6
	done := make(chan error, edits)
	start := make(chan struct{})
	for i := range edits {
		go func() {
			<-start
			label := fmt.Sprintf("change-%d", i)
			_, err := p.eng.UpdateAgreement(t.Context(), workflow.UpdateAgreementInput{TaskID: run.TaskID, AddACs: []domain.AcceptanceCriterion{{Text: label}}, AddDecisions: []domain.DecisionRecord{{Prompt: label, Answer: label}}})
			done <- err
		}()
	}
	close(start)
	for range edits {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	writer.write <- "changed.txt"
	requireQueueEvents(t, p.events[run.ID], "attempt_failed")
	after, err := p.store.GetTask(t.Context(), run.TaskID)
	if err != nil || after.AgreementVersion != before.AgreementVersion+edits || len(after.Agreement.ACs) != len(before.Agreement.ACs)+edits || len(after.Agreement.Decisions) != len(before.Agreement.Decisions)+edits {
		t.Fatalf("lost edits: %+v err=%v", after, err)
	}
	receipts, err := p.store.ListDeliveryReceiptsByTask(t.Context(), run.TaskID)
	if err != nil || len(receipts) != 0 {
		t.Fatalf("obsolete delivery: %v %v", receipts, err)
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
