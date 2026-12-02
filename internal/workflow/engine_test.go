package workflow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	stdruntime "runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ScWen7/AgentPlatform/internal/bootstrap"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/harness"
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

type approvalFailStore struct {
	repo.Store
	failure string
}

func (s *approvalFailStore) WithTransaction(ctx context.Context, fn func(repo.Store) error) error {
	return s.Store.WithTransaction(ctx, func(tx repo.Store) error { return fn(&approvalFailStore{Store: tx, failure: s.failure}) })
}
func (s *approvalFailStore) CreateStagePlanNode(ctx context.Context, node domain.StagePlanNode) error {
	if s.failure == "plan-node" {
		return errors.New("injected plan node failure")
	}
	return s.Store.CreateStagePlanNode(ctx, node)
}
func (s *approvalFailStore) UpdateRun(ctx context.Context, run domain.Run) error {
	if s.failure == "run" {
		return errors.New("injected run update failure")
	}
	return s.Store.UpdateRun(ctx, run)
}
func (s *approvalFailStore) UpdateHumanGate(ctx context.Context, gate domain.HumanGate) error {
	if s.failure == "gate" {
		return errors.New("injected gate update failure")
	}
	return s.Store.UpdateHumanGate(ctx, gate)
}

func (s *approvalFailStore) ListStageSOPsByStage(ctx context.Context, projectID string, stage domain.StageKey) ([]domain.StageSOP, error) {
	if s.failure == "sop-read" && stage == domain.StageImplement {
		return nil, errors.New("injected SOP read failure")
	}
	return s.Store.ListStageSOPsByStage(ctx, projectID, stage)
}

func TestConfirmPlanAtomicRollback(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"invalid-plan", "invalid-worktree", "invalid-local", "invalid-new-worktree", "plan-node", "run", "gate", "sop-read"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := pgtest.Open(t)
			proj := seedProjectSubSOPs(t, ctx, store, t.TempDir())
			wrapped := &approvalFailStore{Store: store}
			engine := workflow.NewEngine(wrapped, &runtime.MockExecutor{}, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
			created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "atomic approval", BusinessSymptom: "approval rollback"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
				t.Fatal(err)
			}
			if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
				t.Fatal(err)
			}
			beforeAttempts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
			beforeActivations, _ := store.ListNodeActivations(ctx, created.Run.ID)
			beforeGates, _ := store.ListHumanGatesByRun(ctx, created.Run.ID)
			beforeRun, _ := store.GetRun(ctx, created.Run.ID)
			beforeNodes, _ := store.ListStagePlanNodesByRun(ctx, created.Run.ID)
			pendingPlanGate := false
			for _, gate := range beforeGates {
				if gate.NodeKey == "plan" && gate.Status == domain.HumanGatePending {
					pendingPlanGate = true
				}
			}
			if !pendingPlanGate {
				t.Fatal("fixture must contain pending plan gate")
			}
			input := workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan", DisableWorktree: true}
			switch failure {
			case "invalid-plan":
				input.ExecutionPlan = &domain.ExecutionPlan{Version: 1, Nodes: []domain.PlanNodeSpec{{ID: "missing-template", Kind: domain.PlanNodeKindSubSOP, SOPKey: "removed-template"}}}
			case "invalid-worktree":
				input.WorkspaceMode = domain.WorkspaceModeExistingWorktree
				input.WorkspacePath = t.TempDir()
			case "invalid-local":
				input.WorkspaceMode = domain.WorkspaceModeLocal
				input.WorkspacePath = filepath.Join(t.TempDir(), "missing")
			case "invalid-new-worktree":
				input.WorkspaceMode = domain.WorkspaceModeNewWorktree
				input.WorkspacePath = t.TempDir()
			default:
				wrapped.failure = failure
				if failure == "run" {
					input.WorkspaceMode = domain.WorkspaceModeLocal
					input.WorkspacePath = proj.RepoPath
				}
			}
			if _, err := engine.ConfirmStage(ctx, input); err == nil {
				t.Fatal("expected approval failure")
			}
			afterAttempts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
			afterActivations, _ := store.ListNodeActivations(ctx, created.Run.ID)
			afterGates, _ := store.ListHumanGatesByRun(ctx, created.Run.ID)
			afterRun, _ := store.GetRun(ctx, created.Run.ID)
			afterNodes, _ := store.ListStagePlanNodesByRun(ctx, created.Run.ID)
			if !reflect.DeepEqual(beforeAttempts, afterAttempts) {
				t.Fatal("attempts changed after failed approval")
			}
			if !reflect.DeepEqual(beforeActivations, afterActivations) {
				t.Fatal("activations changed after failed approval")
			}
			if !reflect.DeepEqual(beforeGates, afterGates) {
				t.Fatal("human gates changed after failed approval")
			}
			if !reflect.DeepEqual(beforeRun, afterRun) {
				t.Fatal("run changed after failed approval")
			}
			if !reflect.DeepEqual(beforeNodes, afterNodes) {
				t.Fatal("work packages changed after failed approval")
			}
			if failure == "run" {
				wrapped.failure = ""
				if _, err := engine.ConfirmStage(ctx, input); err != nil {
					t.Fatalf("retry approval after rollback: %v", err)
				}
				gates, _ := store.ListHumanGatesByRun(ctx, created.Run.ID)
				for _, gate := range gates {
					if gate.NodeKey == "plan" && gate.Status != domain.HumanGateResolved {
						t.Fatalf("retried approval did not resolve gate: %+v", gate)
					}
				}
			}
		})
	}
}

func TestConfirmPlanMultiRepoContainerWorkspace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)
	container := t.TempDir()
	proj := seedProjectSubSOPs(t, ctx, store, container)
	proj.Repos = []domain.ProjectRepo{{Name: "api", Path: initTempGitRepo(t)}, {Name: "web", Path: initTempGitRepo(t)}}
	if err := store.UpdateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "multi repo container", BusinessSymptom: "approve container workspace"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan", WorkspaceMode: domain.WorkspaceModeNewWorktree, WorkspacePath: container}); err != nil {
		t.Fatalf("approve multi repo container: %v", err)
	}
}

func TestSOPStepAgentResolvesAbstractModelAlias(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	repoDir := initTempGitRepo(t)
	proj := domain.Project{
		ID:                "proj-sop-agent-alias",
		Name:              "SOPAgentAlias",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		ModelAliases: map[string]domain.ModelSpec{
			"reviewer": {
				Provider:       "codex",
				Model:          "gpt-6.2-sol",
				ThinkingLevel:  "high",
				PermissionMode: "acceptEdits",
			},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	// Global abstract agent without hardcoded provider/model: only binds modelAlias="clarify-slot" and "reviewer"
	clarifier := domain.Agent{
		ID:          "agent-custom-clarifier",
		Name:        "需求澄清专家",
		ModelAlias:  "fast",
		SandboxMode: "read-only",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	reviewer := domain.Agent{
		ID:          "agent-custom-reviewer",
		Name:        "双轴审查员",
		ModelAlias:  "reviewer",
		SandboxMode: "read-only",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	for _, ag := range []domain.Agent{clarifier, reviewer} {
		if err := store.CreateAgent(ctx, ag); err != nil {
			t.Fatal(err)
		}
	}

	clarifySOP := domain.StageSOP{
		ID:        domain.ProjectStageSOPID(proj.ID, domain.StageClarify),
		ProjectID: proj.ID,
		StageKey:  domain.StageClarify,
		Name:      "抽象 Agent 澄清 SOP",
		Steps: []domain.StepSpec{
			{Key: "clarify", Name: "澄清", Kind: domain.StepKindAgent, AgentID: clarifier.ID, GateTool: "submit_clarify_result"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := domain.ValidateAndNormalizeStageSOP(&clarifySOP); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertStageSOP(ctx, clarifySOP); err != nil {
		t.Fatal(err)
	}

	implSOP := domain.StageSOP{
		ID:        domain.ProjectStageSOPID(proj.ID, domain.StageImplement),
		ProjectID: proj.ID,
		StageKey:  domain.StageImplement,
		Name:      "抽象 Agent 实施审查 SOP",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "review", Name: "审查", Kind: domain.StepKindReview, AgentID: reviewer.ID, GateTool: "submit_review_result"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := domain.ValidateAndNormalizeStageSOP(&implSOP); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertStageSOP(ctx, implSOP); err != nil {
		t.Fatal(err)
	}

	var requests []runtime.ExecuteRequest
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			requests = append(requests, req)
			switch req.GateTool {
			case "submit_clarify_result":
				payload, _ := json.Marshal(map[string]any{"verdict": "pass", "draft_markdown": "ok"})
				return runtime.ExecuteResult{SessionID: "s1", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_plan_result":
				payload, _ := json.Marshal(map[string]any{"verdict": "pass", "plan_markdown": "ok"})
				return runtime.ExecuteResult{SessionID: "s2", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_implement_result":
				payload, _ := json.Marshal(map[string]any{"verdict": "pass", "summary": "ok"})
				return runtime.ExecuteResult{SessionID: "s3", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
			case "submit_review_result":
				payload, _ := json.Marshal(map[string]any{"verdict": "pass", "review_summary": "clean"})
				return runtime.ExecuteResult{SessionID: "s4", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: time.Now().UTC()}}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	globalCfg := runtime.DefaultAliasConfig()
	globalCfg.Aliases["fast"] = domain.ModelSpec{
		Provider:       "codebuddy",
		Model:          "deepseek-v4.1-flash",
		PermissionMode: "acceptEdits",
	}
	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), globalCfg, nil)
	engine.WorktreeRoot = t.TempDir()

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "验证 Agent 模型别名解析",
		BusinessSymptom: "测试阶段 SOP 绑定抽象 Agent 槽位",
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
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan"}); err != nil {
		t.Fatal(err)
	}

	if len(requests) != 4 {
		t.Fatalf("expected 4 requests (clarify, plan, implement, review), got %d", len(requests))
	}
	// Request 0: clarifier resolved from global "fast" alias, enforcing read-only sandbox (permissionMode cleared)
	if requests[0].Model.Provider != "codebuddy" || requests[0].Model.Model != "deepseek-v4.1-flash" {
		t.Fatalf("expected clarifier resolved via global fast alias, got %+v", requests[0].Model)
	}
	if requests[0].Model.SandboxMode != "read-only" || requests[0].Model.PermissionMode != "" {
		t.Fatalf("expected read-only clarifier to clear acceptEdits permissionMode, got %+v", requests[0].Model)
	}
	// Request 3: reviewer resolved from project "reviewer" override, enforcing read-only sandbox (permissionMode cleared)
	if requests[3].Model.Provider != "codex" || requests[3].Model.Model != "gpt-6.2-sol" || requests[3].Model.ThinkingLevel != "high" {
		t.Fatalf("expected reviewer resolved via project override, got %+v", requests[3].Model)
	}
	if requests[3].Model.SandboxMode != "read-only" || requests[3].Model.PermissionMode != "" {
		t.Fatalf("expected read-only reviewer to clear permissionMode, got %+v", requests[3].Model)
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

func TestAssignmentUpdatesAndAtomicRollback(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	now := time.Now().UTC()
	for _, id := range []string{"owner-a", "owner-b", "disabled"} {
		if err := store.CreateUser(ctx, domain.User{ID: id, Username: id, DisplayName: id, Role: domain.UserRoleMember, Disabled: id == "disabled", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	proj := seedProjectSubSOPs(t, ctx, store, t.TempDir())
	wrapped := &assignmentFailStore{Store: store}
	engine := workflow.NewEngine(wrapped, &runtime.MockExecutor{}, nil, runtime.DefaultAliasConfig(), nil)
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "handoff", CreatedBy: "owner-a"})
	if err != nil {
		t.Fatal(err)
	}
	if created.Task.CurrentAssigneeID != "owner-a" || created.Task.StageOwners[domain.StageAccept] != "owner-a" {
		t.Fatalf("creator defaults missing: %+v", created.Task)
	}
	task, err := engine.AssignTask(ctx, workflow.AssignTaskInput{TaskID: created.Task.ID, AssigneeID: "owner-b", AssignedByID: "owner-a", Note: "请处理实现"})
	if err != nil {
		t.Fatal(err)
	}
	task, err = engine.AssignTask(ctx, workflow.AssignTaskInput{TaskID: task.ID, StageOwners: map[domain.StageKey]string{domain.StagePlan: "owner-a"}, Note: "纯改负责人"})
	if err != nil {
		t.Fatal(err)
	}
	if task.CurrentAssigneeID != "owner-b" || task.HandoffNote != "请处理实现" {
		t.Fatalf("stage-owner update changed live ownership: %+v", task)
	}
	before, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	beforeEvents, _ := store.ListTaskAssignmentEvents(ctx, task.ID)
	beforeNotifications, _ := store.ListNotifications(ctx, "owner-a", false, 30)
	callbacks := 0
	engine.OnNotificationCreated = func(domain.Notification) { callbacks++ }
	wrapped.fail = true
	_, err = engine.AssignTask(ctx, workflow.AssignTaskInput{TaskID: task.ID, AssigneeID: "owner-a", AssignedByID: "owner-b", Note: "write must rollback"})
	if err == nil {
		t.Fatal("expected notification write failure")
	}
	after, _ := store.GetTask(ctx, task.ID)
	afterEvents, _ := store.ListTaskAssignmentEvents(ctx, task.ID)
	afterNotifications, _ := store.ListNotifications(ctx, "owner-a", false, 30)
	if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(beforeEvents, afterEvents) || !reflect.DeepEqual(beforeNotifications, afterNotifications) || callbacks != 0 {
		t.Fatalf("failed assignment persisted partial state or callback: before=%+v after=%+v", before, after)
	}
	wrapped.fail = false
	for _, in := range []workflow.AssignTaskInput{
		{TaskID: task.ID, AssigneeID: "missing"},
		{TaskID: task.ID, AssigneeID: "disabled"},
		{TaskID: task.ID, StageOwners: map[domain.StageKey]string{"unknown": "owner-a"}},
	} {
		if _, err := engine.AssignTask(ctx, in); !errors.Is(err, workflow.ErrInvalidAssignment) {
			t.Fatalf("invalid assignment accepted or wrong error: %v", err)
		}
	}
	task, err = engine.AssignTask(ctx, workflow.AssignTaskInput{TaskID: task.ID, SetAssignee: true, AssignedByID: "owner-a"})
	if err != nil || task.CurrentAssigneeID != "" {
		t.Fatalf("explicit clear failed: %+v %v", task, err)
	}
	if callbacks != 0 {
		t.Fatal("clearing assignee sent a notification")
	}
}

func TestClarifyHandoffFailurePreservesDraftAndAgreement(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	now := time.Now().UTC()
	for _, id := range []string{"product", "developer"} {
		if err := store.CreateUser(ctx, domain.User{ID: id, Username: id, Role: domain.UserRoleMember, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	proj := seedProjectSubSOPs(t, ctx, store, t.TempDir())
	wrapped := &assignmentFailStore{Store: store}
	engine := workflow.NewEngine(wrapped, &runtime.MockExecutor{}, nil, runtime.DefaultAliasConfig(), nil)
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "atomic clarify", CreatedBy: "product"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	beforeTask, _ := store.GetTask(ctx, created.Task.ID)
	beforeAttempts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
	beforeActs, _ := store.ListNodeActivations(ctx, created.Run.ID)
	beforeGates, _ := store.ListHumanGatesByRun(ctx, created.Run.ID)
	wrapped.fail = true
	_, err = engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", NextAssigneeID: "developer", ActorUserID: "product", HandoffNote: "ready"})
	if err == nil {
		t.Fatal("expected failed notification")
	}
	afterTask, _ := store.GetTask(ctx, created.Task.ID)
	afterAttempts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
	afterActs, _ := store.ListNodeActivations(ctx, created.Run.ID)
	afterGates, _ := store.ListHumanGatesByRun(ctx, created.Run.ID)
	events, _ := store.ListTaskAssignmentEvents(ctx, created.Task.ID)
	notifications, _ := store.ListNotifications(ctx, "developer", false, 30)
	if !reflect.DeepEqual(beforeTask, afterTask) || !reflect.DeepEqual(beforeAttempts, afterAttempts) || !reflect.DeepEqual(beforeActs, afterActs) || !reflect.DeepEqual(beforeGates, afterGates) || len(events) != 0 || len(notifications) != 0 {
		t.Fatal("clarify approval failure left partial writes")
	}
}

func TestAcceptanceRejectionActivationFailureRollsBackHandoff(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)
	now := time.Now().UTC()
	for _, id := range []string{"product", "developer"} {
		if err := store.CreateUser(ctx, domain.User{ID: id, Username: id, Role: domain.UserRoleMember, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	proj := seedProjectSubSOPs(t, ctx, store, t.TempDir())
	wrapped := &assignmentFailStore{Store: store}
	engine := workflow.NewEngine(wrapped, &runtime.MockExecutor{}, nil, runtime.DefaultAliasConfig(), nil)
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "atomic rejection", CreatedBy: "product", StageOwners: map[domain.StageKey]string{domain.StagePlan: "developer"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "clarify", AutoAdvance: true, ActorUserID: "product"}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: "plan", DisableWorktree: true, ActorUserID: "developer"}); err != nil {
		t.Fatal(err)
	}
	beforeTask, _ := store.GetTask(ctx, created.Task.ID)
	beforeRun, _ := store.GetRun(ctx, created.Run.ID)
	beforeActs, _ := store.ListNodeActivations(ctx, created.Run.ID)
	beforeReceipts, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	beforeEvents, _ := store.ListTaskAssignmentEvents(ctx, created.Task.ID)
	beforeNotifications, _ := store.ListNotifications(ctx, "developer", false, 30)
	if len(beforeReceipts) == 0 {
		t.Fatal("expected a ready delivery receipt")
	}
	callbacks := 0
	engine.OnNotificationCreated = func(domain.Notification) { callbacks++ }
	wrapped.failure = "activation"
	_, err = engine.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{TaskID: created.Task.ID, DeliveryReceiptID: beforeReceipts[0].ID, Outcome: domain.AcceptanceOutcomeRejected, Reason: "验收场景待完善", ActorUserID: "product"})
	if err == nil {
		t.Fatal("expected rework activation write failure")
	}
	afterTask, _ := store.GetTask(ctx, created.Task.ID)
	afterRun, _ := store.GetRun(ctx, created.Run.ID)
	afterActs, _ := store.ListNodeActivations(ctx, created.Run.ID)
	afterReceipts, _ := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	afterEvents, _ := store.ListTaskAssignmentEvents(ctx, created.Task.ID)
	afterNotifications, _ := store.ListNotifications(ctx, "developer", false, 30)
	decisions, _ := store.ListAcceptanceDecisionsByTask(ctx, created.Task.ID)
	if !reflect.DeepEqual(beforeTask, afterTask) || !reflect.DeepEqual(beforeRun, afterRun) || !reflect.DeepEqual(beforeActs, afterActs) || !reflect.DeepEqual(beforeReceipts, afterReceipts) || !reflect.DeepEqual(beforeEvents, afterEvents) || !reflect.DeepEqual(beforeNotifications, afterNotifications) || len(decisions) != 0 || callbacks != 0 {
		t.Fatal("failed rework activation left partial rejection or sent notification")
	}
}

func TestHarnessRuleFreezeDeliveryAndWorktreePurity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)

	repoPath := initTempGitRepo(t)
	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "proj-wf-harness",
		Name:              "HarnessWF",
		RepoPath:          repoPath,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertStageSOP(ctx, domain.StageSOP{
		ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "backend", Name: "后端",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "check", Name: "自检", Kind: domain.StepKindCheck, Commands: []string{"true"}},
		},
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	hSvc := harness.NewService(store)
	// Create team rule (v1) bound to implement, and a clarify-only rule bound to clarify.
	implRule, err := hSvc.CreateAsset(ctx, harness.CreateAssetInput{
		Kind: domain.HarnessKindRule, Slug: "impl-boundary", Name: "实现红线",
		Content: "IMPL_RULE_V1_MARKER\n仅改指定模块。",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := hSvc.PublishAsset(ctx, implRule.ID, "v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := hSvc.CreateBinding(ctx, harness.CreateBindingInput{
		ProjectID: "", AssetID: implRule.ID, StageKey: domain.StageImplement,
	}); err != nil {
		t.Fatal(err)
	}

	clarifyRule, err := hSvc.CreateAsset(ctx, harness.CreateAssetInput{
		ProjectID: proj.ID, Kind: domain.HarnessKindRule, Slug: "clarify-style", Name: "澄清格式规范",
		Content: "CLARIFY_RULE_MARKER\n问题需聚焦业务边界。",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := hSvc.PublishAsset(ctx, clarifyRule.ID, "v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := hSvc.CreateBinding(ctx, harness.CreateBindingInput{
		ProjectID: proj.ID, AssetID: clarifyRule.ID, StageKey: domain.StageClarify,
	}); err != nil {
		t.Fatal(err)
	}

	var clarifyPrompts []string
	var implPrompts []string
	exec := &runtime.MockExecutor{Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		switch req.GateTool {
		case "submit_clarify_result":
			clarifyPrompts = append(clarifyPrompts, req.Prompt)
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		case "submit_plan_result":
			return runtime.ExecuteResult{
				SessionID:      "sess-plan",
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"plan_markdown":"plan","verdict":"pass"}`)},
			}, nil
		case "submit_implement_result":
			implPrompts = append(implPrompts, req.Prompt)
			// Verify Rule delivery did NOT dirty the worktree with untracked Harness files.
			snap, sErr := runtime.SnapshotWorkspace(ctx, req.WorkspacePath)
			if sErr != nil || !snap.IsGitRepo || snap.Dirty {
				t.Fatalf("expected clean worktree before AI writes (dirty=%v err=%v)", snap.Dirty, sErr)
			}
			return runtime.ExecuteResult{
				SessionID:      "sess-impl-" + string(rune('a'+len(implPrompts))),
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"summary":"done","verdict":"pass"}`)},
			}, nil
		default:
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		}
	}}

	eng := workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()
	created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "Harness 测试任务", BusinessSymptom: "验证 Rule 冻结与投放"})
	if err != nil {
		t.Fatal(err)
	}

	driveClarifyAndPlan(t, ctx, eng, created.Run.ID, &domain.ExecutionPlan{
		Version: 1,
		Nodes:   []domain.PlanNodeSpec{{ID: "pkg-api", Title: "接口包", SOPKey: "backend"}},
	})

	if len(clarifyPrompts) != 1 || !strings.Contains(clarifyPrompts[0], "CLARIFY_RULE_MARKER") || strings.Contains(clarifyPrompts[0], "IMPL_RULE_V1_MARKER") {
		t.Fatalf("expected clarify NoCodeAccess to receive only clarify rule, got prompts=%v", clarifyPrompts)
	}
	if len(implPrompts) != 1 || !strings.Contains(implPrompts[0], "IMPL_RULE_V1_MARKER") || strings.Contains(implPrompts[0], "CLARIFY_RULE_MARKER") {
		t.Fatalf("expected implement to receive v1 rule, got prompts=%v", implPrompts)
	}

	// Verify 4-layer harness_evidence events persisted for the implement attempt.
	events, err := store.ListRunEvents(ctx, created.Run.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	seenLayers := make(map[string]bool)
	for _, ev := range events {
		if ev.Type == domain.EventTypeSystem && strings.Contains(ev.PayloadJSON, `"harness_evidence"`) {
			var p map[string]any
			_ = json.Unmarshal([]byte(ev.PayloadJSON), &p)
			if l, ok := p["layer"].(string); ok {
				seenLayers[l] = true
			}
		}
	}
	for _, wantLayer := range []string{"selected", "prepared", "delivered", "used"} {
		if !seenLayers[wantLayer] {
			t.Fatalf("missing harness_evidence layer %q in run events (got=%v)", wantLayer, seenLayers)
		}
	}

	// Publish v2 AFTER implement activation was frozen -> retry within SAME activation stays on v1!
	v2Body := "IMPL_RULE_V2_MARKER\n新版规范。"
	if _, err := hSvc.UpdateDraft(ctx, harness.UpdateDraftInput{AssetID: implRule.ID, Content: &v2Body}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := hSvc.PublishAsset(ctx, implRule.ID, "v2"); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: "pkg-api", StepKey: "implement", Cascade: true,
	}); err != nil {
		t.Fatal(err)
	}
	if len(implPrompts) != 2 || !strings.Contains(implPrompts[1], "IMPL_RULE_V1_MARKER") || strings.Contains(implPrompts[1], "IMPL_RULE_V2_MARKER") {
		t.Fatalf("expected retry inside frozen activation to keep v1, got:\n%s", implPrompts[1])
	}

	// Rework implement (new Round+1 activation) -> picks up v2!
	if _, err := eng.ReworkStage(ctx, workflow.ReworkStageInput{
		RunID: created.Run.ID, StageKey: domain.StageImplement, Reason: "升级规范到 v2",
	}); err != nil {
		t.Fatal(err)
	}
	if len(implPrompts) != 3 || !strings.Contains(implPrompts[2], "IMPL_RULE_V2_MARKER") {
		t.Fatalf("expected new rework activation to pick up v2, got:\n%s", implPrompts[2])
	}
}

func TestHarnessSkillFreezePinnedDefaultAndClarifyIsolation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)

	repoPath := initTempGitRepo(t)
	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "proj-wf-skill",
		Name:              "HarnessSkillWF",
		RepoPath:          repoPath,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertStageSOP(ctx, domain.StageSOP{
		ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "backend", Name: "后端",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			{Key: "check", Name: "自检", Kind: domain.StepKindCheck, Commands: []string{"true"}},
		},
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	hSvc := harness.NewService(store)
	// 1. Default Skill with reference file bound to implement.
	defSkill, err := hSvc.CreateAsset(ctx, harness.CreateAssetInput{
		ProjectID: proj.ID, Kind: domain.HarnessKindSkill, Slug: "api-skill", Name: "接口设计技巧", Description: "接口兼容原则与校验",
		Bundle: &domain.HarnessBundle{Files: []domain.HarnessFile{
			{Path: "SKILL.md", Content: "DEFAULT_SKILL_FULL_SECRET_TEXT"},
			{Path: "references/compat.md", Content: "Compat ref body"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := hSvc.PublishAsset(ctx, defSkill.ID, "v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := hSvc.CreateBinding(ctx, harness.CreateBindingInput{
		ProjectID: proj.ID, AssetID: defSkill.ID, StageKey: domain.StageImplement, Mode: domain.HarnessModeDefault,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Pinned Skill bound to implement.
	pinSkill, err := hSvc.CreateAsset(ctx, harness.CreateAssetInput{
		Kind: domain.HarnessKindSkill, Slug: "pin-skill", Name: "强制自查清单", Description: "必须先看此清单",
		Bundle: &domain.HarnessBundle{Files: []domain.HarnessFile{
			{Path: "SKILL.md", Content: "PINNED_SKILL_FULL_BODY_MARKER"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := hSvc.PublishAsset(ctx, pinSkill.ID, "v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := hSvc.CreateBinding(ctx, harness.CreateBindingInput{
		ProjectID: "", AssetID: pinSkill.ID, StageKey: domain.StageImplement, Mode: domain.HarnessModePinned,
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Clarify pure-markdown skill (allowed in NoCodeAccess) vs clarify code-script skill (filtered out in NoCodeAccess).
	clarifyPureSkill, err := hSvc.CreateAsset(ctx, harness.CreateAssetInput{
		ProjectID: proj.ID, Kind: domain.HarnessKindSkill, Slug: "clarify-doc-skill", Name: "澄清方法",
		Bundle: &domain.HarnessBundle{Files: []domain.HarnessFile{{Path: "SKILL.md", Content: "Clarify pure markdown"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, _ = hSvc.PublishAsset(ctx, clarifyPureSkill.ID, "v1")
	_, _ = hSvc.CreateBinding(ctx, harness.CreateBindingInput{
		ProjectID: proj.ID, AssetID: clarifyPureSkill.ID, StageKey: domain.StageClarify,
	})

	clarifyCodeSkill, err := hSvc.CreateAsset(ctx, harness.CreateAssetInput{
		ProjectID: proj.ID, Kind: domain.HarnessKindSkill, Slug: "clarify-script-skill", Name: "代码脚本技能",
		Bundle: &domain.HarnessBundle{Files: []domain.HarnessFile{
			{Path: "SKILL.md", Content: "Has code"},
			{Path: "scripts/inspect.sh", Content: "echo hi", Executable: true},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, _ = hSvc.PublishAsset(ctx, clarifyCodeSkill.ID, "v1")
	_, _ = hSvc.CreateBinding(ctx, harness.CreateBindingInput{
		ProjectID: proj.ID, AssetID: clarifyCodeSkill.ID, StageKey: domain.StageClarify,
	})

	var clarifyHarness *runtime.HarnessExecutionInput
	var implPrompt string
	var implHarness *runtime.HarnessExecutionInput

	exec := &runtime.MockExecutor{Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		switch req.GateTool {
		case "submit_clarify_result":
			clarifyHarness = req.Harness
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		case "submit_plan_result":
			return runtime.ExecuteResult{
				SessionID:      "sess-plan",
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"plan_markdown":"plan","verdict":"pass"}`)},
			}, nil
		case "submit_implement_result":
			implHarness = req.Harness
			implPrompt = req.Prompt
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		default:
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		}
	}}

	eng := workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()
	created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "Skill 冻结测试", BusinessSymptom: "验证 Pinned 与按需技能"})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, eng, created.Run.ID, &domain.ExecutionPlan{
		Version: 1,
		Nodes: []domain.PlanNodeSpec{{ID: "pkg-api", Title: "接口包", SOPKey: "backend",
			ForEach: &domain.PlanForEachSpec{Items: []any{"svc-a"}},
		}},
	})

	if clarifyHarness == nil || len(clarifyHarness.Skills) != 1 || clarifyHarness.Skills[0].Slug != "clarify-doc-skill" {
		t.Fatalf("expected clarify NoCodeAccess to include only clarify-doc-skill and exclude script skill, got %+v", clarifyHarness)
	}
	if implHarness == nil || len(implHarness.Skills) != 2 {
		t.Fatalf("expected 2 skills frozen onto implement step, got %+v", implHarness)
	}
	if !strings.Contains(implPrompt, "PINNED_SKILL_FULL_BODY_MARKER") {
		t.Fatalf("expected pinned skill body in implement prompt, got:\n%s", implPrompt)
	}
	if !strings.Contains(implPrompt, "api-skill") || strings.Contains(implPrompt, "DEFAULT_SKILL_FULL_SECRET_TEXT") {
		t.Fatalf("expected default skill index only without pre-injected body, got:\n%s", implPrompt)
	}
}

func TestKnowledgeCatalogReceiptsAndWorkflowFeedback(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		gateOnly, deactivate bool
	}{
		{"mcp_and_gate", false, false}, {"gate_only", true, false}, {"deactivated_after_freeze", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testKnowledgeCatalogReceiptsAndWorkflowFeedback(t, tc.gateOnly, tc.deactivate)
		})
	}
}

func testKnowledgeCatalogReceiptsAndWorkflowFeedback(t *testing.T, gateOnly, deactivate bool) {
	ctx := context.Background()
	store := pgtest.Open(t)
	now := time.Now().UTC()
	project := domain.Project{ID: "knowledge-project", Name: "Knowledge", RepoPath: initTempGitRepo(t), DefaultWorkflowID: domain.TemplateIDStandardDelivery, DefaultModelAlias: "implementer", CreatedAt: now, UpdatedAt: now}
	if err := store.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	svc := knowledge.NewService(store)
	item, err := svc.CreateItem(ctx, domain.KnowledgeItem{ProjectID: project.ID, Kind: domain.KnowledgeKindTechnical, Title: "分页约定", Content: "分页响应使用数组"})
	if err != nil {
		t.Fatal(err)
	}
	executor := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.Knowledge == nil || len(req.Knowledge.Items) != 1 {
			t.Fatalf("missing frozen knowledge: %+v", req.Knowledge)
		}
		if strings.Contains(req.Prompt, item.Title) || strings.Contains(req.Prompt, item.Content) {
			t.Fatal("knowledge pre-injected into prompt")
		}
		server := runtime.NewGateMCPServer("", "")
		server.DisableGateTools = true
		server.Knowledge = req.Knowledge
		server.KnowledgeReceiptPath = filepath.Join(t.TempDir(), "knowledge.jsonl")
		calls := []string{
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_knowledge","arguments":{"query":"分页"}}}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read_knowledge","arguments":{"id":"` + item.ID + `"}}}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"flag_knowledge","arguments":{"id":"` + item.ID + `","reason":"outdated","detail":"接口已更新"}}}`,
			`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read_knowledge","arguments":{"id":"outside"}}}`,
		}
		var output bytes.Buffer
		if err := server.ServeStdio(ctx, strings.NewReader(strings.Join(calls, "\n")+"\n"), &output); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(output.String(), `"isError":true`) {
			t.Fatal("out-of-catalog read accepted")
		}
		events, err := runtime.ReadKnowledgeReceiptsFile(server.KnowledgeReceiptPath)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 3 || events[0].HitCount != 1 || events[1].Version != item.Version {
			t.Fatalf("unexpected receipts: %+v", events)
		}
		payload, _ := json.Marshal(map[string]any{"verdict": "pass", "restatement": "分页需求", "acs": []map[string]any{{"id": "AC-1", "text": "分页可用", "source": "original"}}, "knowledge_feedback": []map[string]any{{"knowledge_item_id": item.ID, "reason": "outdated", "detail": "接口已更新"}}})
		if deactivate {
			if _, err := svc.DeprecateItem(ctx, item.ID); err != nil {
				t.Fatal(err)
			}
		}
		if gateOnly {
			events = nil
		}
		return runtime.ExecuteResult{SessionID: "knowledge-session", KnowledgeEvents: events, GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: payload, SubmittedAt: now}}, nil
	}}
	engine := workflow.NewEngine(store, executor, svc, runtime.DefaultAliasConfig(), nil)
	knowledgeUpdates := 0
	engine.OnEntityChanged = func(entityType, id, projectID, action string) {
		if entityType == "knowledge" && id == item.ID && projectID == project.ID && action == "updated" {
			knowledgeUpdates++
		}
	}
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: project.ID, Title: "分页", BusinessSymptom: "分页异常", InitialACs: []domain.AcceptanceCriterion{{ID: "AC-1", Text: "分页可用"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ExecuteNode(ctx, workflow.ExecuteNodeInput{RunID: created.Run.ID, NodeKey: "clarify"}); err != nil {
		t.Fatal(err)
	}
	logs, err := store.ListKnowledgeAccessLogs(ctx, repo.KnowledgeAccessLogFilter{RunID: created.Run.ID})
	wantLogs, wantSearchRead, wantSource, wantActor := 3, 1, "mcp_flag", "workflow"
	if gateOnly {
		wantLogs, wantSearchRead, wantSource, wantActor = 1, 0, "gate_feedback", "workflow_gate"
	}
	if err != nil || len(logs) != wantLogs {
		t.Fatalf("logs=%+v err=%v", logs, err)
	}
	receipts, err := store.ListContextReceiptsByRun(ctx, created.Run.ID)
	if err != nil || len(receipts) != 1 {
		t.Fatalf("receipts=%+v err=%v", receipts, err)
	}
	receipt := receipts[0]
	if len(receipt.InjectedItems) != 0 || len(receipt.SearchedQueries) != wantSearchRead || len(receipt.ReadItems) != wantSearchRead || len(receipt.FlaggedItems) != 1 || receipt.FlaggedItems[0].Source != wantSource {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	for _, log := range logs {
		if log.Actor != wantActor || log.AttemptID != receipt.AttemptID || (log.Action == "flag" && log.KnowledgeVersion != item.Version) {
			t.Fatalf("unexpected log: %+v", log)
		}
	}
	wantFeedback, wantStatus := 1, domain.KnowledgeStatusNeedsReview
	if deactivate {
		wantFeedback, wantStatus = 0, domain.KnowledgeStatusDeprecated
	}
	if knowledgeUpdates != wantFeedback {
		t.Fatalf("knowledge update events = %d", knowledgeUpdates)
	}
	updated, err := svc.GetItem(ctx, item.ID)
	if err != nil || updated.Status != wantStatus || updated.NegativeFeedbackCount != wantFeedback {
		t.Fatalf("feedback not deduplicated: %+v err=%v", updated, err)
	}
	// An empty snapshot still exposes search and records its zero-hit result.
	empty := runtime.NewGateMCPServer("", "")
	empty.DisableGateTools = true
	empty.Knowledge = &runtime.KnowledgeCatalogFile{}
	empty.KnowledgeReceiptPath = filepath.Join(t.TempDir(), "empty.jsonl")
	var output bytes.Buffer
	if err := empty.ServeStdio(ctx, strings.NewReader(callsForEmptyCatalog()), &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "search_knowledge") {
		t.Fatal("empty catalog hides search")
	}
	events, err := runtime.ReadKnowledgeReceiptsFile(empty.KnowledgeReceiptPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].HitCount != 0 {
		t.Fatalf("missing zero-hit receipt: %+v", events)
	}
}

func callsForEmptyCatalog() string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n" + `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search_knowledge","arguments":{"query":"分页"}}}` + "\n"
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

func startBlockingClarify(t *testing.T) (*workflow.Engine, *postgres.Store, string, *atomic.Bool) {
	t.Helper()
	ctx := context.Background()
	store := pgtest.Open(t)

	knowledgeSvc := knowledge.NewService(store)
	if err := bootstrap.EnsureDefaults(ctx, store, knowledgeSvc); err != nil {
		t.Fatal(err)
	}

	proj := seedStopTestProject(t, ctx, store, t.TempDir())
	entered := make(chan struct{}, 1)
	var allowComplete atomic.Bool

	mockExec := &runtime.MockExecutor{
		Handler: func(runCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if !allowComplete.Load() {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-runCtx.Done()
				return runtime.ExecuteResult{}, runCtx.Err()
			}
			return (&runtime.MockExecutor{}).Execute(runCtx, req)
		},
	}

	engine := workflow.NewEngine(store, mockExec, knowledgeSvc, runtime.DefaultAliasConfig(), nil)
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "需求澄清中断测试",
		BusinessSymptom: "test stop clarify and retry",
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := engine.StartNodeAsync(workflow.ExecuteNodeInput{
		RunID:   created.Run.ID,
		NodeKey: "clarify",
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for clarify attempt to enter execution")
	}

	return engine, store, created.Run.ID, &allowComplete
}

func TestStopAllRuns_ReportsServerShutdownNotManualStop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	engine, store, runID, _ := startBlockingClarify(t)
	engine.StopAllRuns(4 * time.Second)

	attempts, err := store.ListNodeAttempts(ctx, runID)
	if err != nil || len(attempts) != 1 {
		t.Fatalf("expected one persisted attempt, got %v, err=%v", attempts, err)
	}
	assertShutdownMessage := func(message string) {
		t.Helper()
		if !strings.Contains(message, "服务重启中断") || strings.Contains(message, "已手动停止") {
			t.Fatalf("incorrect shutdown message %q", message)
		}
	}
	assertShutdownMessage(attempts[0].ErrorMessage)
	events, err := store.ListRunEvents(ctx, runID, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Type != domain.EventTypeSystem {
			continue
		}
		var payload struct{ Event, Message string }
		if err := json.Unmarshal([]byte(event.PayloadJSON), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Event == "stage_stopped" {
			assertShutdownMessage(payload.Message)
			found = true
		}
	}
	if !found {
		t.Fatal("missing stage_stopped system event")
	}
	if err := engine.StartNodeAsync(workflow.ExecuteNodeInput{RunID: runID, NodeKey: "clarify"}); !errors.Is(err, workflow.ErrEngineShuttingDown) {
		t.Fatalf("expected ErrEngineShuttingDown, got %v", err)
	}
}

func TestStopRunWait_ClarifyCancellationAndRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	engine, store, runID, allowComplete := startBlockingClarify(t)

	stopped, err := engine.StopRunWait(ctx, runID)
	if err != nil {
		t.Fatalf("StopRunWait returned error: %v", err)
	}
	if !stopped {
		t.Fatal("expected StopRunWait to return stopped=true")
	}

	runAfter, err := store.GetRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if runAfter.Status != domain.RunStatusCancelled {
		t.Fatalf("expected run status cancelled, got %s", runAfter.Status)
	}
	acts, _ := store.ListNodeActivations(ctx, runID)
	if len(acts) == 0 || acts[0].Status != domain.NodeStatusBlocked {
		t.Fatalf("expected clarify activation status blocked, got %+v", acts)
	}
	atts, _ := store.ListNodeAttempts(ctx, runID)
	if len(atts) == 0 || atts[len(atts)-1].Status != domain.NodeStatusFailed {
		t.Fatalf("expected clarify attempt status failed, got %+v", atts)
	}

	if got := atts[len(atts)-1].ErrorMessage; got != "已手动停止当前执行" {
		t.Fatalf("unexpected manual stop message %q", got)
	}

	// Verify the stopped task can immediately be retried cleanly without ErrRunBusy.
	allowComplete.Store(true)
	att, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: runID})
	if err != nil {
		t.Fatalf("expected AdvanceRun after stop to succeed, got %v", err)
	}
	if att.Status != domain.NodeStatusWaitingHuman && att.Status != domain.NodeStatusSucceeded {
		t.Fatalf("expected retried attempt waiting_human or succeeded, got %s", att.Status)
	}
}

func TestStopRunWait_CheckCommandProcessGroupCancellation(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	knowledgeSvc := knowledge.NewService(store)
	if err := bootstrap.EnsureDefaults(ctx, store, knowledgeSvc); err != nil {
		t.Fatal(err)
	}

	repoDir := initGitRepoForStopTest(t)
	proj := seedStopTestProject(t, ctx, store, repoDir)
	now := time.Now().UTC()

	// Configure implement stage SOP with a quick agent step followed by a long-running check step.
	if err := store.UpsertStageSOP(ctx, domain.StageSOP{
		ID:        "sop-stop-check",
		ProjectID: proj.ID,
		StageKey:  domain.StageImplement,
		SOPKey:    domain.SOPKeyDefault,
		Name:      "测试检查中断 SOP",
		Steps: []domain.StepSpec{
			{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result", OnFail: domain.StepOnFailBlock},
			{Key: "check", Name: "慢检查", Kind: domain.StepKindCheck, Commands: []string{"sleep 30"}, OnFail: domain.StepOnFailBlock},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, knowledgeSvc, runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()

	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "检查步骤进程组终止测试",
		BusinessSymptom: "kill sleep 30 check process group quickly",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:       created.Run.ID,
		NodeKey:     "clarify",
		AddACs:      []domain.AcceptanceCriterion{{ID: "AC-1", Text: "快速停止检查进程组", Confirmed: true}},
		AutoAdvance: true,
	}); err != nil {
		t.Fatal(err)
	}

	plan := &domain.ExecutionPlan{
		Version: 1,
		Nodes: []domain.PlanNodeSpec{
			{ID: "pkg1", Title: "慢检查工作包", SOPKey: domain.SOPKeyDefault, Objective: "run slow check"},
		},
	}
	if _, err := engine.ConfirmStage(ctx, workflow.ConfirmStageInput{
		RunID:           created.Run.ID,
		NodeKey:         "plan",
		ExecutionPlan:   plan,
		DisableWorktree: true,
		Async:           true,
	}); err != nil {
		t.Fatal(err)
	}

	// Wait until the check attempt enters running state.
	deadline := time.Now().Add(5 * time.Second)
	enteredCheck := false
	for time.Now().Before(deadline) {
		atts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
		for _, a := range atts {
			if a.StepKind == domain.StepKindCheck && a.Status == domain.NodeStatusRunning {
				enteredCheck = true
				break
			}
		}
		if enteredCheck {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !enteredCheck {
		t.Fatal("timed out waiting for check step to enter running")
	}

	stopStart := time.Now()
	stopped, err := engine.StopRunWait(ctx, created.Run.ID)
	if err != nil {
		t.Fatalf("StopRunWait returned error: %v", err)
	}
	if !stopped {
		t.Fatal("expected stopped=true")
	}
	if elapsed := time.Since(stopStart); elapsed > 4*time.Second {
		t.Fatalf("expected process group kill to finish quickly, took %s", elapsed)
	}

	runAfter, _ := store.GetRun(ctx, created.Run.ID)
	if runAfter.Status != domain.RunStatusCancelled {
		t.Fatalf("expected run status cancelled, got %s", runAfter.Status)
	}
	atts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
	for _, a := range atts {
		if a.Status == domain.NodeStatusRunning {
			t.Fatalf("attempt %s (%s) still stuck in running", a.ID, a.StepKey)
		}
	}
	// Ensure no spurious CheckerFail breakpoint was persisted for cancellation.
	bps, _ := store.ListBreakpointEvents(ctx, created.Task.ID)
	for _, bp := range bps {
		if bp.Kind == domain.BreakpointCheckerFail {
			t.Fatalf("unexpected BreakpointCheckerFail recorded on cancellation: %+v", bp)
		}
	}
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

type fakeCancelBackend struct {
	calls atomic.Int32
}

func (b *fakeCancelBackend) Execute(ctx context.Context, provider, prompt string, opts runtime.BackendExecOptions) (*runtime.BackendSession, error) {
	b.calls.Add(1)
	msgCh := make(chan runtime.BackendMessage, 1)
	resCh := make(chan runtime.BackendResult, 1)
	go func() {
		<-ctx.Done()
		close(msgCh)
		resCh <- runtime.BackendResult{
			Status:    "aborted",
			Error:     "execution cancelled",
			SessionID: opts.ResumeSessionID,
		}
		close(resCh)
	}()
	return &runtime.BackendSession{Messages: msgCh, Result: resCh}, nil
}

func TestGateEnforcingExecutor_CancelPreservedNoFreshFallback(t *testing.T) {
	backend := &fakeCancelBackend{}
	exec := runtime.NewGateEnforcingExecutor(backend, "")

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(40*time.Millisecond, cancel)

	_, err := exec.Execute(ctx, runtime.ExecuteRequest{
		AttemptID:     "att-cancel",
		ProjectID:     "proj-1",
		WorkspacePath: t.TempDir(),
		Model:         domain.ModelSpec{Provider: "codebuddy", Model: "glm-5.3"},
		Prompt:        "clarify turn",
		GateTool:      "submit_clarify_result",
		ResumeSession: "prev-sess-123",
	})
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected errors.Is(err, context.Canceled), got %v", err)
	}
	if calls := backend.calls.Load(); calls != 1 {
		t.Fatalf("expected exactly 1 backend call without fresh-session retry on cancel, got %d", calls)
	}
}

var _ = json.Marshal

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
