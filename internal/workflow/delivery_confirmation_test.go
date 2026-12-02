package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func pendingDraftGate(t *testing.T, store *postgres.Store, runID, stage string) domain.HumanGate {
	t.Helper()
	gates, err := store.ListHumanGatesByRun(t.Context(), runID)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range gates {
		if g.NodeKey == stage && g.Status == domain.HumanGatePending {
			return g
		}
	}
	t.Fatalf("missing pending %s gate", stage)
	return domain.HumanGate{}
}

func draftResult(tool string, fields map[string]any) (runtime.ExecuteResult, error) {
	raw, err := json.Marshal(fields)
	return runtime.ExecuteResult{GateSubmission: &runtime.GateSubmission{ToolName: tool, Verdict: "pass", Payload: raw}}, err
}

func TestDraftConfirmationAndPlanGateAgree(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)
	proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
	q := domain.DecisionQuestion{ID: "q", Prompt: "选择范围", Required: true}
	plan := domain.ExecutionPlan{Version: 1, Nodes: []domain.PlanNodeSpec{{ID: "api", Title: "接口", SOPKey: "backend"}, {ID: "docs", Title: "文档", SOPKey: "frontend", Needs: []string{"api"}}}}
	var firstPlan *domain.ExecutionPlan
	var firstTemplates map[string]domain.StageSOP
	for _, entry := range []string{"confirm", "resolve"} {
		t.Run(entry, func(t *testing.T) {
			mock := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
				switch req.GateTool {
				case "submit_clarify_result":
					return draftResult(req.GateTool, map[string]any{"draft_markdown": "# 需求正文", "upstream_samples": []string{"样例"}, "questions": []domain.DecisionQuestion{q}})
				case "submit_plan_result":
					return draftResult(req.GateTool, map[string]any{"plan_markdown": "# 开发方案", "execution_plan": plan, "questions": []domain.DecisionQuestion{q, {ID: "optional", Prompt: "备注"}}})
				}
				return (&runtime.MockExecutor{}).Execute(ctx, req)
			}}
			engine := workflow.NewEngine(store, mock, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
			engine.WorktreeRoot = t.TempDir()
			created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: entry, BusinessSymptom: entry})
			if err != nil {
				t.Fatal(err)
			}
			for _, stage := range []string{"clarify", "plan"} {
				a, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID})
				if err != nil {
					t.Fatal(err)
				}
				gate := pendingDraftGate(t, store, created.Run.ID, stage)
				in := workflow.ConfirmStageInput{RunID: created.Run.ID, NodeKey: stage, ExpectedAttemptID: a.ID}
				if _, err := engine.ConfirmStage(ctx, in); !errors.Is(err, workflow.ErrInvalidAdvance) {
					t.Fatalf("blank %s: %v", stage, err)
				}
				if _, err := engine.ResolveHumanGate(ctx, workflow.ResolveHumanGateInput{GateID: gate.ID}); !errors.Is(err, workflow.ErrInvalidAdvance) {
					t.Fatalf("blank %s card: %v", stage, err)
				}
				if entry == "confirm" {
					in.AddDecisions = []domain.DecisionRecord{{QuestionID: q.ID, Answer: "本期"}}
					if _, err := engine.ConfirmStage(ctx, in); err != nil {
						t.Fatal(err)
					}
				} else {
					if _, err := engine.ResolveHumanGate(ctx, workflow.ResolveHumanGateInput{GateID: gate.ID, Answers: map[string]string{" 选择范围 ": "本期"}}); err != nil {
						t.Fatal(err)
					}
				}
				g, err := store.GetHumanGate(ctx, gate.ID)
				if err != nil || g.Status != domain.HumanGateResolved || g.Questions[0].Answer != "本期" {
					t.Fatalf("gate %+v, %v", g, err)
				}
				again, err := engine.ConfirmStage(ctx, in)
				if err != nil || again.NextStarted || again.Task.AgreementVersion != created.Task.AgreementVersion+1 {
					t.Fatalf("repeated %s: %+v %v", stage, again, err)
				}
				if again.Task.Agreement.SpecMarkdown != "# 需求正文" || !slices.Equal(again.Task.Agreement.UpstreamSamples, []string{"样例"}) {
					t.Fatalf("agreement %+v", again.Task.Agreement)
				}
				if stage == "plan" && entry == "resolve" && again.Run.Status != domain.RunStatusPending {
					t.Fatal(again.Run.Status)
				}
			}
			acts, err := store.ListNodeActivations(ctx, created.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, act := range acts {
				if act.StageKey != domain.StageImplement {
					continue
				}
				count++
				if act.Round != 1 || act.ExecutionPlan == nil || len(act.ExecutionPlan.Nodes) != 2 || len(act.SubSOPSnapshots[domain.SOPKeyFinalGate].Steps) == 0 {
					t.Fatalf("missing frozen plan: %+v", act)
				}
				if entry == "resolve" && act.Status != domain.NodeStatusPending {
					t.Fatal(act.Status)
				}
				if firstPlan == nil {
					firstPlan, firstTemplates = act.ExecutionPlan, act.SubSOPSnapshots
				} else if !reflect.DeepEqual(firstPlan, act.ExecutionPlan) || !reflect.DeepEqual(firstTemplates, act.SubSOPSnapshots) {
					t.Fatal("approval paths froze different plans/templates")
				}
				for _, key := range []string{"api", "docs", domain.SOPKeyFinalGate} {
					if _, err := store.GetStagePlanNodeByKey(ctx, act.ID, key); err != nil {
						t.Fatalf("missing frozen %s: %v", key, err)
					}
				}
			}
			if count != 1 {
				t.Fatalf("implement activated %d times", count)
			}
		})
	}
}

func TestReopenedClarifyReplacesSnapshotAndRecoversReply(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)
	proj := seedProjectSubSOPs(t, ctx, store, t.TempDir())
	initial := true
	mock := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		payload := map[string]any{"restatement": "修订后的范围", "questions": []domain.DecisionQuestion{{ID: "q", Prompt: "是否保留草稿", Required: true}}}
		if initial {
			payload["out_of_scope"] = []string{"旧边界"}
			payload["inferred_assumptions"] = []string{"旧假设"}
			payload["upstream_samples"] = []string{"旧样例"}
			payload["acs"] = []domain.AcceptanceCriterion{{ID: "old", Text: "旧标准"}}
		}
		return draftResult(req.GateTool, payload)
	}}
	e := workflow.NewEngine(store, mock, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	c, err := e.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "整版替换", BusinessSymptom: "重开澄清"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: c.Run.ID}); err != nil {
		t.Fatal(err)
	}
	res, err := e.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: c.Run.ID, NodeKey: "clarify", AddDecisions: []domain.DecisionRecord{{Prompt: "是否保留草稿", Answer: "是"}}})
	if err != nil || len(res.Task.Agreement.OutOfScope) != 1 {
		t.Fatalf("initial draft: %+v %v", res, err)
	}
	initial = false
	if _, err = e.ReplyStage(ctx, workflow.ReplyStageInput{RunID: c.Run.ID, NodeKey: "clarify", ReopenClarify: true, Message: "撤销边界与旧假设"}); err != nil {
		t.Fatal(err)
	}
	if _, err = e.ReplyStage(ctx, workflow.ReplyStageInput{RunID: c.Run.ID, NodeKey: "clarify", Message: "已确认的业务决策\n- 是否保留草稿：否"}); err != nil {
		t.Fatal(err)
	}
	gate := pendingDraftGate(t, store, c.Run.ID, "clarify")
	res, err = e.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: c.Run.ID, NodeKey: "clarify"})
	if err != nil {
		t.Fatal(err)
	}
	ag := res.Task.Agreement
	if len(ag.OutOfScope)+len(ag.OpenAssumptions)+len(ag.UpstreamSamples)+len(ag.ACs) != 0 {
		t.Fatalf("withdrawn items remain: %+v", ag)
	}
	gate, err = store.GetHumanGate(ctx, gate.ID)
	if err != nil || gate.Questions[0].Answer != "否" || gate.Status != domain.HumanGateResolved {
		t.Fatalf("historical decision lost: %+v, %v", gate, err)
	}
}

func TestAcceptanceConfirmationsLeaveEvidenceImmutable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)
	proj := seedProjectSubSOPs(t, ctx, store, t.TempDir())
	e := workflow.NewEngine(store, &runtime.MockExecutor{}, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	c, err := e.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "验收", BusinessSymptom: "人工核对"})
	if err != nil {
		t.Fatal(err)
	}
	flow := c.Run.EffectiveFlow()
	flow.DistillAfterAccept = false
	c.Run.FlowSnapshot = &flow
	if err := store.UpdateRun(ctx, c.Run); err != nil {
		t.Fatal(err)
	}
	rc := domain.DeliveryReceipt{ID: "receipt", TaskID: c.Task.ID, RunID: c.Run.ID, AgreementVersion: c.Task.AgreementVersion, CheckerPassed: true,
		ACCoverage:         []domain.ACVerificationItem{{ACID: "A", Status: domain.ACStatusPendingVerification, Evidence: "研发记录"}, {ACID: "B", Status: domain.ACStatusPendingVerification}},
		ManualConfirmItems: []string{"导出核对", "权限核对"}}
	if err = store.CreateDeliveryReceipt(ctx, rc); err != nil {
		t.Fatal(err)
	}
	original, err := store.GetDeliveryReceipt(ctx, rc.ID)
	if err != nil {
		t.Fatal(err)
	}
	in := workflow.DecideAcceptanceInput{TaskID: rc.TaskID, DeliveryReceiptID: rc.ID, Outcome: domain.AcceptanceOutcomeAccepted, ConfirmedACIDs: []string{"A"}, ActorUserID: "member", DecidedBy: "验收成员"}
	for step := 0; step < 3; step++ {
		_, err = e.DecideAcceptance(ctx, in)
		if step < 2 && !errors.Is(err, workflow.ErrStaleReceipt) || step == 2 && err != nil {
			t.Fatalf("step %d: %v", step, err)
		}
		got, err := store.GetDeliveryReceipt(ctx, rc.ID)
		if err != nil || !reflect.DeepEqual(original, got) {
			t.Fatalf("receipt was modified: %+v %v", got, err)
		}
		ds, err := store.ListAcceptanceDecisionsByTask(ctx, c.Task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if step < 2 && len(ds) != 0 {
			t.Fatal(ds)
		}
		if step == 2 && (len(ds) != 1 || ds[0].DecidedByUserID != "member" || ds[0].DecidedBy != "验收成员" || !slices.Equal(ds[0].ConfirmedManualItems, rc.ManualConfirmItems) || !slices.Equal(ds[0].ConfirmedACIDs, []string{"A", "B"})) {
			t.Fatalf("audit: %+v", ds)
		}
		if step == 2 {
			break
		}
		in.ConfirmAllACs = true
		in.ConfirmedManualItems = rc.ManualConfirmItems[:step+1]
		if step == 1 {
			in.ConfirmAllManualItems = true
		}
	}
}

func TestReadOnlyStepDetectsWorkspaceEdits(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"submit_plan_result", "submit_review_result"} {
		t.Run(tool, func(t *testing.T) {
			ctx := t.Context()
			store := pgtest.Open(t)
			proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
			mock := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
				if req.GateTool == tool {
					if err := os.WriteFile(filepath.Join(req.WorkspacePath, "unexpected.txt"), []byte("edit"), 0600); err != nil {
						return runtime.ExecuteResult{}, err
					}
				}
				return (&runtime.MockExecutor{}).Execute(ctx, req)
			}}
			e := workflow.NewEngine(store, mock, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
			e.WorktreeRoot = t.TempDir()
			c, err := e.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "只读步骤", BusinessSymptom: "快照校验"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = e.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: c.Run.ID}); err != nil {
				t.Fatal(err)
			}
			_, err = e.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: c.Run.ID, NodeKey: "clarify", AutoAdvance: true})
			if tool == "submit_review_result" {
				if err != nil {
					t.Fatal(err)
				}
				_, err = e.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: c.Run.ID, NodeKey: "plan", ExecutionPlan: &domain.ExecutionPlan{Version: 1, Nodes: []domain.PlanNodeSpec{{ID: "api", Title: "审查", SOPKey: "backend"}}}})
			} else if _, confirmErr := e.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: c.Run.ID, NodeKey: "plan"}); !errors.Is(confirmErr, workflow.ErrInvalidAdvance) {
				t.Fatalf("changed plan accepted: %v", confirmErr)
			}
			atts, listErr := store.ListNodeAttempts(ctx, c.Run.ID)
			if listErr != nil {
				t.Fatal(listErr)
			}
			last := atts[len(atts)-1]
			if last.Status != domain.NodeStatusFailed || !strings.Contains(last.ErrorMessage, "只读步骤") {
				t.Fatalf("guard: status=%s message=%s execution=%v", last.Status, last.ErrorMessage, err)
			}
			rs, err := store.ListDeliveryReceiptsByTask(ctx, c.Task.ID)
			if err != nil || len(rs) != 0 {
				t.Fatalf("unexpected receipt: %+v %v", rs, err)
			}
		})
	}
}

func TestReturnedWorkPackagesKeepTemplatesAndEvidence(t *testing.T) {
	t.Parallel()
	for _, targeted := range []bool{false, true} {
		name := "single-full"
		if targeted {
			name = "docs-only"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			store := pgtest.Open(t)
			dir := initTempGitRepo(t)
			var proj domain.Project
			if targeted {
				proj = seedMultiRepoProject(t, ctx, store, dir, initTempGitRepo(t))
			} else {
				proj = seedProjectSubSOPs(t, ctx, store, dir)
			}
			mock := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
				if req.GateTool == "submit_review_result" {
					return draftResult(req.GateTool, map[string]any{"review_summary": "接口通过", "ac_coverage": []domain.ACVerificationItem{
						{ACID: "AC-1", Text: "功能完整可用", Status: domain.ACStatusVerified, Evidence: "接口测试通过"},
					}})
				}
				return (&runtime.MockExecutor{}).Execute(ctx, req)
			}}
			e := workflow.NewEngine(store, mock, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
			e.WorktreeRoot = t.TempDir()
			c, err := e.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: name, BusinessSymptom: "仅退回文档"})
			if err != nil {
				t.Fatal(err)
			}
			plan := &domain.ExecutionPlan{Version: 1, Nodes: []domain.PlanNodeSpec{{ID: "api", Title: "后端", SOPKey: "backend"}}}
			var keys []string
			if targeted {
				plan.Nodes = append(plan.Nodes, domain.PlanNodeSpec{ID: "docs", Title: "文档", SOPKey: "frontend", Needs: []string{"api"}})
				keys = []string{"docs"}
			}
			driveClarifyAndPlan(t, ctx, e, c.Run.ID, plan)
			fresh := func() domain.DeliveryReceipt {
				t.Helper()
				rs, err := store.ListDeliveryReceiptsByTask(ctx, c.Task.ID)
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range rs {
					if !r.Stale {
						return r
					}
				}
				t.Fatal("missing fresh receipt")
				return domain.DeliveryReceipt{}
			}
			reject := func(receipt domain.DeliveryReceipt) {
				t.Helper()
				_, err := e.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{TaskID: c.Task.ID, DeliveryReceiptID: receipt.ID, Outcome: domain.AcceptanceOutcomeRejected, Reason: "退回", ReworkNodeKeys: keys})
				if err != nil {
					t.Fatal(err)
				}
			}
			first := fresh()
			reject(first)
			if _, err := e.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: c.Run.ID}); err != nil {
				t.Fatal(err)
			}
			second := fresh()
			if second.ID == first.ID || len(second.ACCoverage) != 1 || second.ACCoverage[0].Status != domain.ACStatusVerified || len(second.ACCoverage[0].PackageResults) != 1 || second.ACCoverage[0].PackageResults[0].PlanNodeKey != "api" || second.ACCoverage[0].PackageResults[0].Evidence != "接口测试通过" {
				t.Fatalf("missing package evidence: %+v", second)
			}
			acts, err := store.ListNodeActivations(ctx, c.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			last := acts[len(acts)-1]
			api, err := store.GetStagePlanNodeByKey(ctx, last.ID, "api")
			if err != nil || last.Round != 2 || len(last.ExecutionPlan.Nodes) != len(plan.Nodes) || api.Spec.SOPKey != "backend" || len(last.SubSOPSnapshots["backend"].Steps) != 2 || api.Status != domain.PlanNodeStatusSucceeded {
				t.Fatalf("incorrect Round 2: %+v, %+v, %v", last, api, err)
			}
			if !targeted {
				fg, err := store.GetStagePlanNodeByKey(ctx, last.ID, domain.SOPKeyFinalGate)
				if err != nil || fg.Status != domain.PlanNodeStatusSucceeded || len(last.SubSOPSnapshots[domain.SOPKeyFinalGate].Steps) == 0 {
					t.Fatalf("missing final gate: %+v, %v", fg, err)
				}
				return
			}
			if api.SourcePlanNodeID == "" || second.RepoSnapshots["backend"] == "" || second.RepoSnapshots["backend"] != first.RepoSnapshots["backend"] {
				t.Fatalf("lost backend provenance: %+v %+v", api, second)
			}
			reject(second)
			acts, err = store.ListNodeActivations(ctx, c.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			third := acts[len(acts)-1]
			carried, err := store.GetStagePlanNodeByKey(ctx, third.ID, "api")
			if err != nil || carried.SourcePlanNodeID != api.SourcePlanNodeID {
				t.Fatalf("source chain broken: %+v", carried)
			}
			run, err := store.GetRun(ctx, c.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(run.RepoWorkspaces["backend"].WorkspacePath, "drift.txt"), []byte("new content"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = e.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: c.Run.ID}); err == nil || !strings.Contains(err.Error(), "快照") {
				t.Fatalf("expected snapshot rejection: %v", err)
			}
			carried, err = store.GetStagePlanNodeByKey(ctx, third.ID, "api")
			if err != nil || carried.SourcePlanNodeID != "" || carried.Status != domain.PlanNodeStatusFailed {
				t.Fatalf("stale source retained: %+v", carried)
			}
			rs, err := store.ListDeliveryReceiptsByTask(ctx, c.Task.ID)
			if err != nil || len(rs) != 2 {
				t.Fatalf("published drifted evidence: %+v %v", rs, err)
			}
		})
	}
}

func TestAcceptAfterWorkspaceCommit(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		pinned, editAfter, legacy bool
	}{
		{name: "same tested files"},
		{name: "different files", editAfter: true},
		{name: "commit-bound build", pinned: true},
		{name: "legacy clean commit", legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store := pgtest.Open(t)
			proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
			fg, err := store.GetStageSOPByKey(ctx, proj.ID, domain.StageImplement, domain.SOPKeyFinalGate)
			if err != nil {
				t.Fatal(err)
			}
			fg.Steps[0].BindToCommit = tc.pinned
			if err = store.UpsertStageSOP(ctx, fg); err != nil {
				t.Fatal(err)
			}
			ex := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
				if req.GateTool == "submit_implement_result" && !tc.legacy {
					if err := os.WriteFile(filepath.Join(req.WorkspacePath, "feature.txt"), []byte("verified"), 0600); err != nil {
						return runtime.ExecuteResult{}, err
					}
				}
				return (&runtime.MockExecutor{}).Execute(ctx, req)
			}}
			e := workflow.NewEngine(store, ex, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
			e.WorktreeRoot = t.TempDir()
			c, err := e.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "内容验证", BusinessSymptom: "按检查口径验收"})
			if err != nil {
				t.Fatal(err)
			}
			flow := c.Run.EffectiveFlow()
			flow.DistillAfterAccept = false
			c.Run.FlowSnapshot = &flow
			if err = store.UpdateRun(ctx, c.Run); err != nil {
				t.Fatal(err)
			}
			driveClarifyAndPlan(t, ctx, e, c.Run.ID, &domain.ExecutionPlan{Version: 1, Nodes: []domain.PlanNodeSpec{{ID: "ui", Title: "实现", SOPKey: "frontend"}}})
			run, err := store.GetRun(ctx, c.Run.ID)
			if err != nil {
				t.Fatal(err)
			}
			receipts, err := store.ListDeliveryReceiptsByTask(ctx, c.Task.ID)
			if err != nil || len(receipts) != 1 {
				t.Fatalf("receipts=%d err=%v", len(receipts), err)
			}
			rc := receipts[0]
			if tc.legacy {
				rc.ID += "-legacy"
				rc.HeadCommit, _, _ = strings.Cut(rc.HeadCommit, ":")
				for k, v := range rc.RepoSnapshots {
					rc.RepoSnapshots[k], _, _ = strings.Cut(v, ":")
				}
				if err := store.CreateDeliveryReceipt(ctx, rc); err != nil {
					t.Fatal(err)
				}
			}
			if tc.editAfter {
				if err := os.WriteFile(filepath.Join(run.WorkspacePath, "feature.txt"), []byte("different"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			for _, args := range [][]string{{"add", "-A"}, {"commit", "--allow-empty", "-m", "record work"}} {
				cmd := exec.Command("git", args...)
				cmd.Dir = run.WorkspacePath
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git: %s %v", out, err)
				}
			}
			wantFresh := !tc.editAfter && !tc.pinned
			state := e.InspectWorkspaceState(ctx, run, []domain.DeliveryReceipt{rc})
			if state.MatchesLatestReceipt != wantFresh {
				t.Fatalf("workspace state %+v", state)
			}
			decision, err := e.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{TaskID: c.Task.ID, DeliveryReceiptID: rc.ID, Outcome: domain.AcceptanceOutcomeAccepted, ConfirmAllACs: true})
			if wantFresh {
				if err != nil {
					t.Fatal(err)
				}
				if decision.HeadCommit == rc.HeadCommit {
					t.Fatal("acceptance did not capture the new HEAD")
				}
			} else if !errors.Is(err, workflow.ErrStaleReceipt) {
				t.Fatalf("expected stale receipt, got %v", err)
			}
			original, err := store.GetDeliveryReceipt(ctx, rc.ID)
			if err != nil || original.HeadCommit != rc.HeadCommit {
				t.Fatalf("original evidence changed: %v %v", original.HeadCommit, err)
			}
			if tc.pinned {
				if _, err = e.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: run.ID}); err != nil {
					t.Fatal(err)
				}
				fresh, err := store.ListDeliveryReceiptsByTask(ctx, c.Task.ID)
				if err != nil || len(fresh) != 2 {
					t.Fatalf("verification receipts=%d: %v", len(fresh), err)
				}
				pins := fresh[0].CommitChecks()
				if len(pins) != 1 || !pins[0].Matches(state.CurrentSnapshot) {
					t.Fatalf("verification did not bind the new commit: %+v", pins)
				}
				if _, err = e.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{TaskID: c.Task.ID, DeliveryReceiptID: fresh[0].ID, Outcome: domain.AcceptanceOutcomeAccepted, ConfirmAllACs: true}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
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
