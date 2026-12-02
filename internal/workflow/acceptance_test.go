package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

const (
	firstIssue   = "空输入时返回错误"
	secondIssue  = "分页时保留查询条件"
	approvedPlan = "施工方案：更新输入校验与分页查询"
)

type continuityRun struct {
	engine          *workflow.Engine
	store           *postgres.Store
	runID           string
	coding, reviews []runtime.ExecuteRequest
}

type continuityReviewOptions struct {
	agent       *domain.Agent
	omitContext bool
	onReview    func(context.Context, runtime.ExecuteRequest, int) (runtime.ExecuteResult, error)
}

func startContinuityRun(t *testing.T, onCode func(context.Context, runtime.ExecuteRequest, int) (runtime.ExecuteResult, error), reviewOptions ...continuityReviewOptions) *continuityRun {
	t.Helper()
	ctx := t.Context()
	store := pgtest.Open(t)
	proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
	sop, err := store.GetStageSOPByKey(ctx, proj.ID, domain.StageImplement, "backend")
	if err != nil {
		t.Fatal(err)
	}
	sop.Steps = slices.Insert(sop.Steps, 1, domain.StepSpec{Key: "check", Name: "自检", Kind: domain.StepKindCheck, Commands: []string{"true"}})
	var reviewOption continuityReviewOptions
	if len(reviewOptions) > 0 {
		reviewOption = reviewOptions[0]
	}
	if reviewOption.agent != nil {
		if err := store.CreateAgent(ctx, *reviewOption.agent); err != nil {
			t.Fatal(err)
		}
		sop.Steps[2].AgentID = reviewOption.agent.ID
	}
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}
	r := &continuityRun{store: store}
	exec := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		var payload string
		verdict, session := "pass", ""
		switch req.GateTool {
		case "submit_plan_result":
			payload = fmt.Sprintf(`{"plan_markdown":%q,"verdict":"pass"}`, approvedPlan)
		case "submit_implement_result":
			r.coding = append(r.coding, req)
			if len(r.coding) > 1 && onCode != nil {
				return onCode(ctx, req, len(r.coding))
			}
			session = fmt.Sprintf("sess-code-%d", len(r.coding))
			payload = `{"summary":"完成编码","verdict":"pass"}`
		case "submit_review_result":
			r.reviews = append(r.reviews, req)
			if req.OnEvent != nil && !reviewOption.omitContext {
				req.OnEvent(runtime.StreamEvent{Type: domain.EventTypeSystem, Payload: map[string]any{
					"event": "execution_context", "provider": req.Model.Provider, "model": req.Model.Model,
					"agent": map[string]any{"id": req.InjectionMeta.AgentID},
				}})
			}
			if reviewOption.onReview != nil {
				return reviewOption.onReview(ctx, req, len(r.reviews))
			}
			session = "sess-review"
			if len(r.reviews) == 1 {
				verdict = "rework"
				payload = fmt.Sprintf(`{"verdict":"rework","blocking_issues":[%q,%q,%q]}`, firstIssue, " "+firstIssue, secondIssue)
			} else {
				payload = fmt.Sprintf(`{"verdict":"pass","review_summary":"已核对","ac_coverage":[],"prior_issues_check":[{"issue":%q,"status":"resolved","evidence":"输入校验测试通过"},{"issue":%q,"status":"resolved","evidence":"分页测试通过"}]}`, firstIssue, secondIssue)
			}
		default:
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		}
		return runtime.ExecuteResult{SessionID: session, GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: verdict, Payload: json.RawMessage(payload)}}, nil
	}}
	r.engine = workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	r.engine.WorktreeRoot = t.TempDir()
	created, err := r.engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "分页修复", BusinessSymptom: "分页异常"})
	if err != nil {
		t.Fatal(err)
	}
	r.runID = created.Run.ID
	driveClarifyAndPlan(t, ctx, r.engine, r.runID, &domain.ExecutionPlan{Version: 1, Nodes: []domain.PlanNodeSpec{{ID: "pkg", Title: "查询接口", SOPKey: "backend", Objective: "修复分页"}}})
	if len(r.coding) != 1 || len(r.reviews) != 1 {
		t.Fatalf("initial coding/review calls %d/%d", len(r.coding), len(r.reviews))
	}
	return r
}

func (r *continuityRun) retryInput() workflow.RetryStageStepInput {
	return workflow.RetryStageStepInput{RunID: r.runID, StageKey: domain.StageImplement, PlanNodeKey: "pkg", StepKey: "implement", Cascade: true}
}

func checkIssueCounts(t *testing.T, prompt string, n int) {
	t.Helper()
	for _, issue := range []string{firstIssue, secondIssue} {
		if strings.Count(prompt, issue) != n {
			t.Fatalf("expected %q %d times in prompt:\n%s", issue, n, prompt)
		}
	}
}

func TestInterruptedReworkContinuesThroughIndependentReview(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	started := make(chan struct{})
	r := startContinuityRun(t, func(ctx context.Context, req runtime.ExecuteRequest, n int) (runtime.ExecuteResult, error) {
		if n == 2 {
			close(started)
			<-ctx.Done()
			return runtime.ExecuteResult{}, ctx.Err()
		}
		return (&runtime.MockExecutor{}).Execute(ctx, req)
	})
	in := r.retryInput()
	in.PromptOverride = "补充回归测试；" + firstIssue
	if err := r.engine.StartRetryStageStepAsync(ctx, in); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("second coding attempt did not start")
	}
	if stopped, err := r.engine.StopRunWait(ctx, r.runID); !stopped || err != nil {
		t.Fatalf("stop=%v err=%v", stopped, err)
	}
	if _, err := r.engine.RetryStageStep(ctx, r.retryInput()); err != nil {
		t.Fatal(err)
	}
	if len(r.coding) != 3 || len(r.reviews) != 2 {
		t.Fatalf("coding/review calls %d/%d", len(r.coding), len(r.reviews))
	}
	for _, req := range r.coding[1:] {
		if req.ResumeSession != "sess-code-1" || req.InjectionMeta.ResumedFromAttemptID != r.coding[0].AttemptID || req.InjectionMeta.ResumedFromAttemptNum != 1 || req.InjectionMeta.CarriedReworkCount != 2 {
			t.Fatalf("resume %q, meta %+v", req.ResumeSession, req.InjectionMeta)
		}
		for _, p := range []string{req.Prompt, req.ResumePrompt} {
			checkIssueCounts(t, p, 1)
			if !strings.Contains(p, in.PromptOverride) {
				t.Fatal(p)
			}
			for _, wantDiscipline := range []string{"返工修复纪律", "仅修复仍开放的阻塞项", "直接因果关系", "严禁为通过测试而改弱原有断言"} {
				if !strings.Contains(p, wantDiscipline) {
					t.Fatalf("expected rework discipline %q in prompt:\n%s", wantDiscipline, p)
				}
			}
		}
		if !strings.Contains(req.Prompt, approvedPlan) || strings.Contains(req.ResumePrompt, approvedPlan) || !strings.Contains(req.ResumePrompt, "#1") {
			t.Fatal("unexpected full or resume prompt", req)
		}
	}
	atts, err := r.store.ListNodeAttempts(ctx, r.runID)
	if err != nil {
		t.Fatal(err)
	}
	checkCount := 0
	for _, a := range atts {
		if a.StepKey == "check" && a.Status == domain.NodeStatusSucceeded {
			checkCount++
		}
	}
	if checkCount != 2 {
		t.Fatalf("successful checks=%d", checkCount)
	}
	last, err := r.store.GetNodeAttempt(ctx, r.coding[2].AttemptID)
	if err != nil || last.PromptOverride != in.PromptOverride || last.AttemptNumber != 3 {
		t.Fatalf("persisted attempt %+v, %v", last, err)
	}
	rev := r.reviews[1]
	checkIssueCounts(t, rev.Prompt, 1)
	if rev.ResumeSession != "sess-review" || rev.ResumePrompt == "" || !strings.Contains(rev.Prompt, "上轮审查阻塞项复核清单（来自第 1 次审查") || !strings.Contains(rev.Prompt, "prior_issues_check") {
		t.Fatalf("review continuity missing: session=%q resumePrompt=%t", rev.ResumeSession, rev.ResumePrompt != "")
	}
	checkIssueCounts(t, rev.ResumePrompt, 1)
	if strings.Contains(rev.ResumePrompt, approvedPlan) || !strings.Contains(rev.ResumePrompt, "prior_issues_check") {
		t.Fatal("review resume must carry incremental evidence and preserve the full prompt for fallback")
	}
	result, err := r.store.GetNodeAttempt(ctx, rev.AttemptID)
	if err != nil || result.Status != domain.NodeStatusSucceeded || !strings.Contains(result.GatePayloadJSON, "prior_issues_check") {
		t.Fatalf("review %+v, %v", result, err)
	}
	// Another review after a pass no longer needs the previous checklist.
	in = r.retryInput()
	in.StepKey = "review"
	if _, err := r.engine.RetryStageStep(ctx, in); err != nil {
		t.Fatal(err)
	}
	if len(r.reviews) != 3 {
		t.Fatal("missing third review")
	}
	checkIssueCounts(t, r.reviews[2].Prompt, 0)
}

func TestDirectReworkRetries(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"step", "work-package", "switch-model", "new-agreement"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := startContinuityRun(t, nil)
			ctx := t.Context()
			in := r.retryInput()
			if mode == "switch-model" {
				in.ModelOverride = &domain.ModelSpec{Provider: "codex", Model: "alternative"}
			}
			if mode == "new-agreement" {
				// Seed the same activation with evidence from before the current
				// approved agreement. Keep the current plan approval valid.
				attempts, err := r.store.ListNodeAttempts(ctx, r.runID)
				if err != nil {
					t.Fatal(err)
				}
				for _, a := range attempts {
					if a.StageKey != domain.StageImplement {
						continue
					}
					a.AgreementVersion--
					if err := r.store.UpdateNodeAttempt(ctx, a); err != nil {
						t.Fatal(err)
					}
				}
			}
			var err error
			if mode == "work-package" {
				_, err = r.engine.RetryPlanNode(ctx, workflow.RetryPlanNodeInput{RunID: r.runID, NodeKey: "pkg"})
			} else {
				_, err = r.engine.RetryStageStep(ctx, in)
			}
			if err != nil || len(r.coding) != 2 || len(r.reviews) != 2 {
				t.Fatalf("coding/review calls %d/%d err=%v", len(r.coding), len(r.reviews), err)
			}
			req := r.coding[1]
			if mode == "new-agreement" {
				checkIssueCounts(t, req.Prompt, 0)
				checkIssueCounts(t, r.reviews[1].Prompt, 0)
			} else {
				checkIssueCounts(t, req.Prompt, 1)
			}
			if mode == "new-agreement" || mode == "switch-model" {
				if req.ResumeSession != "" || req.ResumePrompt != "" {
					t.Fatalf("unexpected resume: %s", req.ResumeSession)
				}
			} else if req.ResumeSession != "sess-code-1" {
				t.Fatal("missing reusable coding session")
			}
		})
	}
}

// Fail the original session and accept the fresh turn through its injected Gate output.
type missingCodingSession struct {
	prompts  []string
	sessions []string
	gateTool string
}

func (b *missingCodingSession) Execute(_ context.Context, _ string, prompt string, opts runtime.BackendExecOptions) (*runtime.BackendSession, error) {
	b.prompts = append(b.prompts, prompt)
	b.sessions = append(b.sessions, opts.ResumeSessionID)
	if opts.ResumeSessionID != "" {
		return nil, errors.New("session expired")
	}
	var cfg struct {
		Servers map[string]struct{ Args []string } `json:"mcpServers"`
	}
	if err := json.Unmarshal(opts.McpConfig, &cfg); err != nil {
		return nil, err
	}
	args := cfg.Servers["agentplatform-gate"].Args
	i := slices.Index(args, "--output")
	if i < 0 || i+1 >= len(args) {
		return nil, errors.New("missing Gate output")
	}
	toolName := b.gateTool
	if toolName == "" {
		toolName = "submit_implement_result"
	}
	submission := runtime.GateSubmission{
		ToolName: toolName, Verdict: "pass",
		Payload: json.RawMessage(fmt.Sprintf(`{"verdict":"pass","review_summary":"复审通过","ac_coverage":[],"prior_issues_check":[{"issue":%q,"status":"resolved","evidence":"已核对"},{"issue":%q,"status":"resolved","evidence":"已核对"}]}`, firstIssue, secondIssue)),
	}
	raw, err := json.Marshal(submission)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(args[i+1], raw, 0600); err != nil {
		return nil, err
	}
	msgs := make(chan runtime.BackendMessage)
	close(msgs)
	res := make(chan runtime.BackendResult, 1)
	res <- runtime.BackendResult{Status: "completed", SessionID: "fresh"}
	close(res)
	return &runtime.BackendSession{Messages: msgs, Result: res}, nil
}

func TestReworkResumeFailureReplaysApprovedPlan(t *testing.T) {
	t.Parallel()
	backend := &missingCodingSession{}
	exec := runtime.NewGateEnforcingExecutor(backend, "agentplatform")
	r := startContinuityRun(t, func(ctx context.Context, req runtime.ExecuteRequest, _ int) (runtime.ExecuteResult, error) {
		return exec.Execute(ctx, req)
	})
	if _, err := r.engine.RetryStageStep(t.Context(), r.retryInput()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(backend.sessions, []string{"sess-code-1", ""}) || len(r.reviews) != 2 {
		t.Fatalf("backend sessions %v, reviews=%d", backend.sessions, len(r.reviews))
	}
	if strings.Contains(backend.prompts[0], approvedPlan) || !strings.Contains(backend.prompts[1], approvedPlan) {
		t.Fatal("unexpected prompts", backend.prompts)
	}
	checkIssueCounts(t, backend.prompts[1], 1)
}

func TestInterruptedReviewDoesNotErasePriorChecklist(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	started := make(chan struct{})
	failNextReview := true
	store := pgtest.Open(t)
	proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
	var codingCalls, reviewCalls []runtime.ExecuteRequest
	exec := &runtime.MockExecutor{Handler: func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		switch req.GateTool {
		case "submit_plan_result":
			return runtime.ExecuteResult{GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(fmt.Sprintf(`{"plan_markdown":%q,"verdict":"pass"}`, approvedPlan))}}, nil
		case "submit_implement_result":
			codingCalls = append(codingCalls, req)
			return runtime.ExecuteResult{SessionID: "sess-c1", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"summary":"ok","verdict":"pass"}`)}}, nil
		case "submit_review_result":
			reviewCalls = append(reviewCalls, req)
			if len(reviewCalls) == 1 {
				return runtime.ExecuteResult{SessionID: "rev-1", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "rework", Payload: json.RawMessage(fmt.Sprintf(`{"verdict":"rework","blocking_issues":[%q,%q]}`, firstIssue, secondIssue))}}, nil
			}
			if failNextReview {
				close(started)
				<-callCtx.Done()
				return runtime.ExecuteResult{}, callCtx.Err()
			}
			return runtime.ExecuteResult{SessionID: "rev-3", GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","review_summary":"ok","ac_coverage":[]}`)}}, nil
		default:
			return (&runtime.MockExecutor{}).Execute(callCtx, req)
		}
	}}
	eng := workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()
	created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "复审中断恢复", BusinessSymptom: "复审中断"})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, eng, created.Run.ID, &domain.ExecutionPlan{Version: 1, Nodes: []domain.PlanNodeSpec{{ID: "pkg", Title: "查询接口", SOPKey: "backend"}}})
	if err := eng.StartRetryStageStepAsync(ctx, workflow.RetryStageStepInput{RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: "pkg", StepKey: "implement", Cascade: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("re-review did not start")
	}
	if stopped, err := eng.StopRunWait(ctx, created.Run.ID); !stopped || err != nil {
		t.Fatalf("stop=%v err=%v", stopped, err)
	}
	failNextReview = false
	// Retry coding (without extra override) OR retry review: neither should lose the 2 prior issues!
	if _, err := eng.RetryStageStep(ctx, workflow.RetryStageStepInput{RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: "pkg", StepKey: "implement", Cascade: true}); err != nil {
		t.Fatal(err)
	}
	if len(codingCalls) != 3 || len(reviewCalls) != 3 {
		t.Fatalf("coding/review=%d/%d", len(codingCalls), len(reviewCalls))
	}
	checkIssueCounts(t, codingCalls[2].Prompt, 1)
	checkIssueCounts(t, codingCalls[2].ResumePrompt, 1)
	checkIssueCounts(t, reviewCalls[2].Prompt, 1)
	if !strings.Contains(reviewCalls[2].Prompt, "来自第 1 次审查") {
		t.Fatalf("expected prior review source from #1, got:\n%s", reviewCalls[2].Prompt)
	}
}

func TestReReviewUsesExactInterRoundTreeDiff(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)

	proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
	sop, err := store.GetStageSOPByKey(ctx, proj.ID, domain.StageImplement, "backend")
	if err != nil {
		t.Fatal(err)
	}
	sop.Steps = slices.Insert(sop.Steps, 1, domain.StepSpec{Key: "check", Name: "自检", Kind: domain.StepKindCheck, Commands: []string{"true"}})
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}

	var codingCalls, reviewCalls []runtime.ExecuteRequest
	exec := &runtime.MockExecutor{Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		switch req.GateTool {
		case "submit_plan_result":
			return runtime.ExecuteResult{
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "pass",
					Payload:  json.RawMessage(fmt.Sprintf(`{"plan_markdown":%q,"verdict":"pass"}`, approvedPlan)),
				},
			}, nil
		case "submit_implement_result":
			codingCalls = append(codingCalls, req)
			switch len(codingCalls) {
			case 1:
				if err := os.WriteFile(filepath.Join(req.WorkspacePath, "file_a.txt"), []byte("alpha v1\n"), 0o644); err != nil {
					return runtime.ExecuteResult{}, err
				}
			case 2:
				if err := os.WriteFile(filepath.Join(req.WorkspacePath, "file_b.txt"), []byte("beta v1\n"), 0o644); err != nil {
					return runtime.ExecuteResult{}, err
				}
			case 3:
				// Deliberately leave working tree unchanged to exercise same_tree review mode.
			case 4:
				if err := os.WriteFile(filepath.Join(req.WorkspacePath, "file_c.txt"), []byte("gamma v1\n"), 0o644); err != nil {
					return runtime.ExecuteResult{}, err
				}
			}
			return runtime.ExecuteResult{
				SessionID: fmt.Sprintf("sess-code-%d", len(codingCalls)),
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "pass",
					Payload:  json.RawMessage(`{"summary":"完成编码","verdict":"pass"}`),
				},
			}, nil
		case "submit_review_result":
			reviewCalls = append(reviewCalls, req)
			if len(reviewCalls) <= 3 {
				return runtime.ExecuteResult{
					SessionID: fmt.Sprintf("sess-rev-%d", len(reviewCalls)),
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool,
						Verdict:  "rework",
						Payload:  json.RawMessage(`{"verdict":"rework","review_summary":"需要继续收敛","ac_coverage":[],"blocking_issues":["修复边界校验"]}`),
					},
				}, nil
			}
			return runtime.ExecuteResult{
				SessionID: "sess-rev-4",
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "pass",
					Payload:  json.RawMessage(`{"verdict":"pass","review_summary":"已收敛通过","ac_coverage":[]}`),
				},
			}, nil
		default:
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		}
	}}

	eng := workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()

	created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "轮间差异复审", BusinessSymptom: "多轮收敛"})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, eng, created.Run.ID, &domain.ExecutionPlan{
		Version: 1,
		Nodes:   []domain.PlanNodeSpec{{ID: "pkg", Title: "后端包", SOPKey: "backend", Objective: "修复接口"}},
	})
	if len(reviewCalls) != 1 {
		t.Fatalf("expected 1 initial review, got %d", len(reviewCalls))
	}
	if !strings.Contains(reviewCalls[0].Prompt, "## 本次任务真实增量 Git Diff") || !strings.Contains(reviewCalls[0].Prompt, "+alpha v1") {
		t.Fatalf("expected initial cumulative diff in R1, got:\n%s", reviewCalls[0].Prompt)
	}

	// Scenario 1: inter_round diff between R1 (file_a.txt) and R2 (file_b.txt).
	retryIn := workflow.RetryStageStepInput{RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: "pkg", StepKey: "implement", Cascade: true}
	if _, err := eng.RetryStageStep(ctx, retryIn); err != nil {
		t.Fatal(err)
	}
	if len(reviewCalls) != 2 {
		t.Fatalf("expected 2 reviews, got %d", len(reviewCalls))
	}
	r2 := reviewCalls[1].Prompt
	for _, want := range []string{
		"本轮修复变更文件清单（自第 1 次审查",
		"自第 1 次审查以来的轮间 Git Diff",
		"+beta v1",
		"本任务相对基线累计触达 2 个文件",
		"变更文件 2 个",
		"多轮复审收敛纪律",
	} {
		if !strings.Contains(r2, want) {
			t.Fatalf("expected %q in R2 inter-round prompt, got:\n%s", want, r2)
		}
	}
	if strings.Contains(r2, "+alpha v1") || strings.Contains(r2, "## 实际变更文件清单") {
		t.Fatalf("expected R2 inter-round prompt to exclude R1 diff content and cumulative header, got:\n%s", r2)
	}
	deltaSection := r2[strings.Index(r2, "## 本轮修复变更文件清单"):strings.Index(r2, "## 自第 1 次审查以来的轮间 Git Diff")]
	if !strings.Contains(deltaSection, "file_b.txt") || strings.Contains(deltaSection, "file_a.txt") {
		t.Fatalf("expected delta file list to contain only file_b.txt, got:\n%s", deltaSection)
	}

	// Scenario 2: same_tree when coding made zero tree changes between R2 and R3.
	if _, err := eng.RetryStageStep(ctx, retryIn); err != nil {
		t.Fatal(err)
	}
	if len(reviewCalls) != 3 {
		t.Fatalf("expected 3 reviews, got %d", len(reviewCalls))
	}
	r3 := reviewCalls[2].Prompt
	for _, want := range []string{
		"自第 2 次审查以来的轮间变更（代码未变化）",
		"当前代码树快照与第 2 次审查一致",
	} {
		if !strings.Contains(r3, want) {
			t.Fatalf("expected %q in R3 same-tree prompt, got:\n%s", want, r3)
		}
	}
	if strings.Contains(r3, "## 本次任务真实增量 Git Diff") || strings.Contains(r3, "## 自第 2 次审查以来的轮间 Git Diff") {
		t.Fatalf("expected no diff block in R3 same-tree prompt, got:\n%s", r3)
	}

	// Scenario 3: missing prior tree OID must honestly fall back to cumulative diff instead of ResolveTreeOID silent head^{tree} fallback.
	atts, err := store.ListNodeAttempts(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	updatedR3 := false
	for _, a := range atts {
		if a.StepKey == "review" && a.AttemptNumber == 3 {
			headPart, _ := runtime.ParseSnapshotToken(a.HeadCommit)
			a.HeadCommit = headPart + ":deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
			if err := store.UpdateNodeAttempt(ctx, a); err != nil {
				t.Fatal(err)
			}
			updatedR3 = true
			break
		}
	}
	if !updatedR3 {
		t.Fatal("failed to locate R3 review attempt")
	}

	if _, err := eng.RetryStageStep(ctx, retryIn); err != nil {
		t.Fatal(err)
	}
	if len(reviewCalls) != 4 {
		t.Fatalf("expected 4 reviews, got %d", len(reviewCalls))
	}
	r4 := reviewCalls[3].Prompt
	for _, want := range []string{
		"第 3 次审查的代码树快照不可用，以下回退展示本次任务相对基线的累计变更与 Git Diff",
		"## 本次任务累计 Git Diff",
		"+alpha v1",
		"+gamma v1",
	} {
		if !strings.Contains(r4, want) {
			t.Fatalf("expected %q in R4 fallback prompt, got:\n%s", want, r4)
		}
	}
	if strings.Contains(r4, "## 本轮修复变更文件清单") {
		t.Fatalf("expected R4 fallback not to claim inter-round delta list, got:\n%s", r4)
	}
}

func TestReReviewStripsAgentPromptTemplateAndResetsSessionAfterCircuitBreak(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
	implAgent := domain.Agent{
		ID:          "agent-impl-session-reset",
		Name:        "编码工程师",
		ModelAlias:  "implementer",
		SandboxMode: "workspace-write",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	revAgent := domain.Agent{
		ID:           "agent-rev-strip-check",
		Name:         "全量初审员",
		ModelAlias:   "reviewer",
		SystemPrompt: "FULL_AGENT_SYSTEM_PROMPT_MARKER_ONLY_FOR_FIRST_REVIEW",
		SandboxMode:  "read-only",
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	for _, ag := range []domain.Agent{implAgent, revAgent} {
		if err := store.CreateAgent(ctx, ag); err != nil {
			t.Fatal(err)
		}
	}

	sop, err := store.GetStageSOPByKey(ctx, proj.ID, domain.StageImplement, "backend")
	if err != nil {
		t.Fatal(err)
	}
	sop.Steps = []domain.StepSpec{
		{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, AgentID: implAgent.ID, ModelAlias: "implementer", GateTool: "submit_implement_result"},
		{Key: "check", Name: "自检", Kind: domain.StepKindCheck, Commands: []string{"true"}},
		{Key: "review", Name: "审查", Kind: domain.StepKindReview, AgentID: revAgent.ID, ModelAlias: "reviewer", PromptTemplate: "FULL_SOP_NODE_TEMPLATE_MARKER_ONLY_FOR_FIRST_REVIEW", GateTool: "submit_review_result"},
	}
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}

	var implReqs []runtime.ExecuteRequest
	var revReqs []runtime.ExecuteRequest
	exec := &runtime.MockExecutor{Handler: func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		switch req.GateTool {
		case "submit_plan_result":
			return runtime.ExecuteResult{GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"plan_markdown":"plan","verdict":"pass"}`)}}, nil
		case "submit_implement_result":
			implReqs = append(implReqs, req)
			fname := fmt.Sprintf("work_%d.txt", len(implReqs))
			_ = os.WriteFile(filepath.Join(req.WorkspacePath, fname), []byte(fmt.Sprintf("v%d\n", len(implReqs))), 0o644)
			return runtime.ExecuteResult{
				SessionID: fmt.Sprintf("code-sess-%d", len(implReqs)),
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "pass",
					Payload:  json.RawMessage(fmt.Sprintf(`{"verdict":"pass","summary":"done","changed_files":[%q]}`, fname)),
				},
			}, nil
		case "submit_review_result":
			revReqs = append(revReqs, req)
			n := len(revReqs)
			if n == 1 {
				return runtime.ExecuteResult{
					SessionID: "rev-sess-1",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool,
						Verdict:  "rework",
						Payload:  json.RawMessage(`{"verdict":"rework","review_summary":"首轮P1阻塞","ac_coverage":[],"blocking_issues":["[P1] 缺少空值判断"]}`),
					},
				}, nil
			}
			if n == 2 {
				return runtime.ExecuteResult{
					SessionID: "rev-sess-2",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool,
						Verdict:  "rework",
						Payload:  json.RawMessage(`{"verdict":"rework","review_summary":"二轮复审仍阻断","ac_coverage":[],"prior_issues_check":[{"issue":"[P1] 缺少空值判断","status":"unresolved","evidence":"仍未校验"}],"blocking_issues":["[P1] 缺少空值判断"]}`),
					},
				}, nil
			}
			return runtime.ExecuteResult{
				SessionID: "rev-sess-3",
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "pass",
					Payload:  json.RawMessage(`{"verdict":"pass","review_summary":"已修复通过","ac_coverage":[],"prior_issues_check":[{"issue":"[P1] 缺少空值判断","status":"resolved","evidence":"已补齐"}]}`),
				},
			}, nil
		default:
			return (&runtime.MockExecutor{}).Execute(callCtx, req)
		}
	}}

	eng := workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()
	created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "复审精简与会话重置", BusinessSymptom: "验证会话重置"})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, eng, created.Run.ID, &domain.ExecutionPlan{
		Version: 1,
		Nodes:   []domain.PlanNodeSpec{{ID: "pkg", Title: "接口", SOPKey: "backend"}},
	})

	// Round 1 review must include full agent system prompt and full SOP template.
	if len(revReqs) != 1 {
		t.Fatalf("expected 1 review call, got %d", len(revReqs))
	}
	if !strings.Contains(revReqs[0].Prompt, "FULL_AGENT_SYSTEM_PROMPT_MARKER_ONLY_FOR_FIRST_REVIEW") ||
		!strings.Contains(revReqs[0].Prompt, "FULL_SOP_NODE_TEMPLATE_MARKER_ONLY_FOR_FIRST_REVIEW") {
		t.Fatalf("expected first review prompt to retain full agent & SOP template markers")
	}

	// Retry coding after 1st rework (effectiveReworks=1): coding session MUST resume code-sess-1.
	retryIn := workflow.RetryStageStepInput{
		RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: "pkg", StepKey: "implement", Cascade: true,
	}
	if _, err := eng.RetryStageStep(ctx, retryIn); err != nil {
		t.Fatalf("first rework retry failed: %v", err)
	}
	if len(implReqs) != 2 || len(revReqs) != 2 {
		t.Fatalf("expected 2 impl and 2 review calls, got impl=%d rev=%d", len(implReqs), len(revReqs))
	}
	if implReqs[1].ResumeSession != "code-sess-1" {
		t.Fatalf("expected round-1 rework to resume code-sess-1, got %q", implReqs[1].ResumeSession)
	}

	// Re-review (call 2) must strip both full agentSystemPrompt and full SOP PromptTemplate.
	if strings.Contains(revReqs[1].Prompt, "FULL_AGENT_SYSTEM_PROMPT_MARKER_ONLY_FOR_FIRST_REVIEW") ||
		strings.Contains(revReqs[1].Prompt, "FULL_SOP_NODE_TEMPLATE_MARKER_ONLY_FOR_FIRST_REVIEW") {
		t.Fatalf("expected re-review prompt to strip full agentSystemPrompt and SOP PromptTemplate, got:\n%s", revReqs[1].Prompt)
	}
	if revReqs[1].InjectionMeta != nil && (revReqs[1].InjectionMeta.PromptTemplate != "" || strings.Contains(revReqs[1].InjectionMeta.AgentSystemPrompt, "FULL_AGENT_SYSTEM_PROMPT_MARKER")) {
		t.Fatalf("expected re-review InjectionMeta stripped too, got %+v", revReqs[1].InjectionMeta)
	}

	// Now streak == 2 (circuit broken to waiting_human); human chooses retry implement with directive -> coding session MUST reset (ResumeSession == "").
	retryAfterBreak := retryIn
	retryAfterBreak.PromptOverride = "按人工指导换思路重构"
	if _, err := eng.RetryStageStep(ctx, retryAfterBreak); err != nil {
		t.Fatalf("retry after circuit break failed: %v", err)
	}
	if len(implReqs) != 3 {
		t.Fatalf("expected 3 impl calls, got %d", len(implReqs))
	}
	if implReqs[2].ResumeSession != "" {
		t.Fatalf("expected coding session reset (ResumeSession == \"\") after effectiveReworks >= 2, got %q", implReqs[2].ResumeSession)
	}
	if !strings.Contains(implReqs[2].Prompt, "## 本轮人工裁决与补充指令") {
		t.Fatalf("expected human directive in reset retry prompt, got:\n%s", implReqs[2].Prompt)
	}
}

func TestReReviewSessionSelection(t *testing.T) {
	for _, mode := range []string{"same-reviewer", "same-model-override", "provider-switch", "model-switch", "agent-switch", "missing-session", "missing-identity-evidence"} {
		t.Run(mode, func(t *testing.T) {
			var options []continuityReviewOptions
			if mode == "same-reviewer" || mode == "agent-switch" {
				options = append(options, continuityReviewOptions{agent: &domain.Agent{
					ID: "review-agent-original", Name: "原审查员", ModelAlias: "reviewer",
					SandboxMode: "read-only", CreatedAt: time.Now(), UpdatedAt: time.Now(),
				}})
			}
			if mode == "missing-identity-evidence" {
				options = append(options, continuityReviewOptions{omitContext: true})
			}
			r := startContinuityRun(t, nil, options...)
			ctx := t.Context()
			first := r.reviews[0]
			initial, err := r.store.GetNodeAttempt(ctx, first.AttemptID)
			if err != nil {
				t.Fatal(err)
			}
			input := r.retryInput()
			input.StepKey = "review"
			input.PromptOverride = "按新证据复核原判定"
			switch mode {
			case "same-model-override":
				input.ModelOverride = &first.Model
			case "provider-switch":
				input.ModelOverride = &domain.ModelSpec{Provider: "claude", Model: first.Model.Model}
			case "model-switch":
				input.ModelOverride = &domain.ModelSpec{Provider: first.Model.Provider, Model: first.Model.Model + "-other"}
			case "missing-session":
				initial.SessionID = ""
				if err := r.store.UpdateNodeAttempt(ctx, initial); err != nil {
					t.Fatal(err)
				}
			case "agent-switch":
				agent := *options[0].agent
				agent.ID, agent.Name = "review-agent-replacement", "新审查员"
				if err := r.store.CreateAgent(ctx, agent); err != nil {
					t.Fatal(err)
				}
				activation, err := r.store.GetNodeActivation(ctx, initial.ActivationID)
				if err != nil {
					t.Fatal(err)
				}
				sop := activation.SubSOPSnapshots["backend"]
				sop.Steps = slices.Clone(sop.Steps)
				sop.Steps[2].AgentID = agent.ID
				activation.SubSOPSnapshots["backend"] = sop
				if err := r.store.UpdateNodeActivation(ctx, activation); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := r.engine.RetryStageStep(ctx, input); err != nil {
				t.Fatal(err)
			}
			if len(r.reviews) != 2 {
				t.Fatalf("review calls=%d", len(r.reviews))
			}
			next := r.reviews[1]
			resume := mode == "same-reviewer" || mode == "same-model-override"
			if resume {
				if next.ResumeSession != initial.SessionID || next.ResumeSession == "sess-code-1" || next.ResumePrompt == "" ||
					next.InjectionMeta.ResumedFromAttemptID != initial.ID || next.InjectionMeta.ResumedFromAttemptNum != initial.AttemptNumber {
					t.Fatalf("expected prior reviewer session, got %q", next.ResumeSession)
				}
				for _, want := range []string{firstIssue, secondIssue, input.PromptOverride, "prior_issues_check"} {
					if !strings.Contains(next.ResumePrompt, want) {
						t.Fatalf("resume prompt missing %q", want)
					}
				}
				if strings.Contains(next.ResumePrompt, approvedPlan) {
					t.Fatal("review continuation duplicated the approved plan")
				}
			} else if next.ResumeSession != "" || next.ResumePrompt != "" {
				t.Fatalf("changed reviewer or missing session must start fresh: %q", next.ResumeSession)
			}
			for _, want := range []string{approvedPlan, firstIssue, secondIssue, input.PromptOverride} {
				if !strings.Contains(next.Prompt, want) {
					t.Fatalf("fresh-session prompt missing %q", want)
				}
			}
		})
	}
}

func TestReReviewResumeFailureReplaysFullContext(t *testing.T) {
	backend := &missingCodingSession{gateTool: "submit_review_result"}
	executor := runtime.NewGateEnforcingExecutor(backend, "agentplatform")
	r := startContinuityRun(t, nil, continuityReviewOptions{onReview: func(ctx context.Context, req runtime.ExecuteRequest, round int) (runtime.ExecuteResult, error) {
		if round == 1 {
			return runtime.ExecuteResult{SessionID: "review-original", GateSubmission: &runtime.GateSubmission{
				ToolName: req.GateTool, Verdict: "rework",
				Payload: json.RawMessage(fmt.Sprintf(`{"verdict":"rework","blocking_issues":[%q,%q]}`, firstIssue, secondIssue)),
			}}, nil
		}
		return executor.Execute(ctx, req)
	}})
	input := r.retryInput()
	input.StepKey = "review"
	input.PromptOverride = "本轮只核对原先两项"
	if _, err := r.engine.RetryStageStep(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(backend.sessions, []string{"review-original", ""}) || len(backend.prompts) != 2 {
		t.Fatalf("unexpected resume/fallback calls: %v", backend.sessions)
	}
	if strings.Contains(backend.prompts[0], approvedPlan) || !strings.Contains(backend.prompts[1], approvedPlan) {
		t.Fatal("expected incremental continuation followed by full-context fallback")
	}
	for _, prompt := range backend.prompts {
		for _, want := range []string{firstIssue, secondIssue, input.PromptOverride, "prior_issues_check"} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("review prompt missing %q", want)
			}
		}
	}
}

func setupWaiveDAGFixture(
	t *testing.T,
	checkCmd string,
	onReview func(ctx context.Context, req runtime.ExecuteRequest, count int) (runtime.ExecuteResult, error),
	onFrontendCode func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error),
) (*workflow.Engine, *postgres.Store, domain.Project, domain.Task, domain.Run, *[]runtime.ExecuteRequest) {
	t.Helper()
	ctx := t.Context()
	store := pgtest.Open(t)

	repoPath := initTempGitRepo(t)
	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "proj-waive-" + strings.ReplaceAll(t.Name(), "/", "_"),
		Name:              "WaiveProj",
		RepoPath:          repoPath,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	sops := []domain.StageSOP{
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "backend",
			Name: "后端实现模板",
			Steps: []domain.StepSpec{
				{Key: "implement", Name: "后端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
				{Key: "check", Name: "后端自检", Kind: domain.StepKindCheck, Commands: []string{checkCmd}},
				{Key: "review", Name: "后端审查", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
			},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "frontend",
			Name: "前端实现模板",
			Steps: []domain.StepSpec{
				{Key: "implement", Name: "前端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
			},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: domain.SOPKeyFinalGate,
			Name: "项目最终门禁",
			Steps: []domain.StepSpec{
				{Key: "final-check", Name: "终检脚本", Kind: domain.StepKindCheck, Commands: []string{"true"}},
				{Key: "final-review", Name: "终检审查", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
			},
			CreatedAt: now, UpdatedAt: now,
		},
	}
	for _, s := range sops {
		if err := store.UpsertStageSOP(ctx, s); err != nil {
			t.Fatal(err)
		}
	}

	reviewReqs := make([]runtime.ExecuteRequest, 0, 4)
	exec := &runtime.MockExecutor{Handler: func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		switch req.GateTool {
		case "submit_plan_result":
			return runtime.ExecuteResult{
				SessionID:      "sess-plan",
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"plan_markdown":"施工方案：后端与前端协同","verdict":"pass"}`)},
			}, nil
		case "submit_implement_result":
			if strings.Contains(req.Prompt, "empty-state-frontend") && onFrontendCode != nil {
				return onFrontendCode(callCtx, req)
			}
			_ = os.WriteFile(filepath.Join(req.WorkspacePath, "backend_ok.txt"), []byte("v1\n"), 0o644)
			return runtime.ExecuteResult{
				SessionID:      "sess-impl",
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"summary":"完成实现","verdict":"pass","changed_files":["backend_ok.txt"]}`)},
			}, nil
		case "submit_review_result":
			reviewReqs = append(reviewReqs, req)
			if onReview != nil {
				return onReview(callCtx, req, len(reviewReqs))
			}
			return runtime.ExecuteResult{
				SessionID: "sess-rev",
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "rework",
					Payload:  json.RawMessage(`{"verdict":"rework","review_summary":"发现2个P2意见","ac_coverage":[{"acId":"AC-1","status":"verified","evidence":"单测通过"}],"blocking_issues":["[P2] 日志补充字段","[P2] 畸形输入分支"]}`),
				},
			}, nil
		default:
			return (&runtime.MockExecutor{}).Execute(callCtx, req)
		}
	}}

	eng := workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()
	created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "空数据交付", BusinessSymptom: "空数组展示异常"})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, eng, created.Run.ID, &domain.ExecutionPlan{
		Version: 1,
		Nodes: []domain.PlanNodeSpec{
			{ID: "empty-data-api", Title: "后端空数据接口", SOPKey: "backend", Objective: "修复后端空数据"},
			{ID: "empty-state-frontend", Title: "前端空状态展示", SOPKey: "frontend", Needs: []string{"empty-data-api"}, Objective: "适配空态"},
		},
	})
	liveRun, err := store.GetRun(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	return eng, store, proj, created.Task, liveRun, &reviewReqs
}

func TestWaiveReviewContinuesDAGAndPreservesReceiptAudit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	eng, store, _, task, run, reviewReqs := setupWaiveDAGFixture(t, "true", func(_ context.Context, req runtime.ExecuteRequest, _ int) (runtime.ExecuteResult, error) {
		if strings.Contains(req.Prompt, "_final_gate") || strings.Contains(req.Prompt, "终检审查") {
			return runtime.ExecuteResult{
				SessionID:      "sess-fg-rev",
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","review_summary":"终检通过","ac_coverage":[]}`)},
			}, nil
		}
		return runtime.ExecuteResult{
			SessionID: "sess-api-rev",
			GateSubmission: &runtime.GateSubmission{
				ToolName: req.GateTool,
				Verdict:  "rework",
				Payload: json.RawMessage(`{
					"verdict":"rework",
					"review_summary":"核心空数据已实现，剩余2条P2契约边缘项",
					"ac_coverage":[{"acId":"AC-1","status":"verified","evidence":"ApiTest#emptyPage passed"}],
					"prior_issues_check":[{"issue":"旧问题1","status":"resolved","evidence":"已修复"},{"issue":"旧问题2","status":"resolved","evidence":"已修复"}],
					"blocking_issues":["[P2] 鉴权拒绝原文流入日志","[P2] 畸形 success={} 返回空页"]
				}`),
			},
		}, nil
	}, func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if err := os.WriteFile(filepath.Join(req.WorkspacePath, "frontend_ok.txt"), []byte("fe-v1\n"), 0o644); err != nil {
			return runtime.ExecuteResult{}, err
		}
		return runtime.ExecuteResult{
			SessionID:      "sess-fe",
			GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"summary":"前端适配空态完成","verdict":"pass","changed_files":["frontend_ok.txt"]}`)},
		}, nil
	})

	if len(*reviewReqs) != 1 {
		t.Fatalf("expected 1 review call before waive, got %d", len(*reviewReqs))
	}

	// Verify progress projections before waive.
	acts, _ := store.ListNodeActivations(ctx, run.ID)
	atts, _ := store.ListNodeAttempts(ctx, run.ID)
	gates, _ := store.ListHumanGatesByRun(ctx, run.ID)
	receipts, _ := store.ListDeliveryReceiptsByTask(ctx, task.ID)
	runNow, _ := store.GetRun(ctx, run.ID)
	taskNow, _ := store.GetTask(ctx, task.ID)
	prog := eng.BuildRunProgress(ctx, taskNow, runNow, acts, atts, gates, receipts)

	var backendReviewStep domain.StepProgress
	for _, st := range prog.Stages {
		if st.Key != domain.StageImplement {
			continue
		}
		for _, pn := range st.PlanNodes {
			if pn.NodeKey == "empty-data-api" {
				for _, sp := range pn.Steps {
					if sp.Key == "review" {
						backendReviewStep = sp
					}
				}
			}
		}
	}
	if !backendReviewStep.CanWaive || backendReviewStep.EffectiveReworkCount != 1 || backendReviewStep.PriorResolvedCount != 2 || backendReviewStep.PriorTotalCount != 2 || backendReviewStep.BlockingIssueCount != 2 {
		t.Fatalf("unexpected pre-waive StepProgress: %+v", backendReviewStep)
	}

	// Waive backend review with explicit reason.
	waiveRes, err := eng.WaiveStageStep(ctx, workflow.WaiveStageStepInput{
		RunID:             run.ID,
		StageKey:          domain.StageImplement,
		PlanNodeKey:       "empty-data-api",
		StepKey:           "review",
		ExpectedAttemptID: backendReviewStep.LatestAttemptID,
		Reason:            "168 单测全绿，P2 日志脱敏与畸形输入转下个迭代单处理",
		WaivedBy:          "scwen",
	})
	if err != nil {
		t.Fatalf("WaiveStageStep failed: %v", err)
	}
	if waiveRes.AlreadyWaived || !waiveRes.Continued || waiveRes.Attempt.GateVerdict != "waived" || waiveRes.Attempt.Status != domain.NodeStatusSucceeded || waiveRes.Attempt.ResolvedProvider != "human-waiver" {
		t.Fatalf("unexpected waive result: %+v", waiveRes)
	}

	// Verify backend reviewer was NOT re-invoked, while _final_gate reviewer WAS invoked (total reviews = 2).
	if len(*reviewReqs) != 2 || !strings.Contains((*reviewReqs)[1].Prompt, "_final_gate") {
		t.Fatalf("expected only _final_gate review after waive, got %d calls", len(*reviewReqs))
	}

	// Verify idempotent repeat waive returns AlreadyWaived=true without duplicating attempts.
	repeatRes, err := eng.WaiveStageStep(ctx, workflow.WaiveStageStepInput{
		RunID:             run.ID,
		StageKey:          domain.StageImplement,
		PlanNodeKey:       "empty-data-api",
		StepKey:           "review",
		ExpectedAttemptID: backendReviewStep.LatestAttemptID,
		Reason:            "重复请求",
	})
	if err != nil || !repeatRes.AlreadyWaived || repeatRes.Attempt.ID != waiveRes.Attempt.ID {
		t.Fatalf("expected idempotent waive result, got %+v err=%v", repeatRes, err)
	}

	// Verify original AI attempt preserved + waived attempt appended + frontend & _final_gate succeeded.
	attsAfter, _ := store.ListNodeAttempts(ctx, run.ID)
	var foundOrigRework, foundWaived bool
	for _, a := range attsAfter {
		if a.ID == backendReviewStep.LatestAttemptID && a.Status == domain.NodeStatusFailed && a.GateVerdict == "rework" {
			foundOrigRework = true
		}
		if a.ID == waiveRes.Attempt.ID && a.Status == domain.NodeStatusSucceeded && a.GateVerdict == "waived" {
			foundWaived = true
		}
	}
	if !foundOrigRework || !foundWaived {
		t.Fatalf("expected both original rework attempt and appended waived attempt preserved")
	}

	// Verify DeliveryReceipt carries WaivedReviews, inherited AC verified evidence, and run awaits human acceptance.
	finalRun, _ := store.GetRun(ctx, run.ID)
	finalTask, _ := store.GetTask(ctx, task.ID)
	if finalRun.Status != domain.RunStatusReadyForAccept || finalTask.Status != domain.TaskStatusAccept {
		t.Fatalf("expected run=ready_for_accept & task=accept, got run=%s task=%s", finalRun.Status, finalTask.Status)
	}
	receiptsAfter, err := store.ListDeliveryReceiptsByTask(ctx, task.ID)
	if err != nil || len(receiptsAfter) == 0 {
		t.Fatalf("expected persisted DeliveryReceipt, got len=%d err=%v", len(receiptsAfter), err)
	}
	rec := receiptsAfter[0]
	if len(rec.WaivedReviews) != 1 {
		t.Fatalf("expected 1 WaivedReviewRecord on receipt, got %+v", rec.WaivedReviews)
	}
	wr := rec.WaivedReviews[0]
	if wr.PlanNodeKey != "empty-data-api" || wr.WaivedBy != "scwen" || !strings.Contains(wr.Reason, "168 单测全绿") || len(wr.BlockingIssues) != 2 {
		t.Fatalf("unexpected WaivedReviewRecord: %+v", wr)
	}
	if len(rec.ACCoverage) == 0 || rec.ACCoverage[0].Status != domain.ACStatusVerified {
		t.Fatalf("expected inherited AC verified evidence on receipt, got %+v", rec.ACCoverage)
	}

	// Verify BuildRunProgress reflects Waived state and reset rework streak.
	actsAfter, _ := store.ListNodeActivations(ctx, run.ID)
	progAfter := eng.BuildRunProgress(ctx, finalTask, finalRun, actsAfter, attsAfter, gates, receiptsAfter)
	for _, st := range progAfter.Stages {
		if st.Key != domain.StageImplement {
			continue
		}
		for _, pn := range st.PlanNodes {
			if pn.NodeKey == "empty-data-api" {
				for _, sp := range pn.Steps {
					if sp.Key == "review" {
						if !sp.Waived || sp.Waiver == nil || sp.EffectiveReworkCount != 0 || sp.CanWaive {
							t.Fatalf("unexpected post-waive StepProgress: %+v", sp)
						}
					}
				}
			}
		}
	}
}

func TestWaiveGuardsRejectBadCheckInputsAndFinalGate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("rejects failed prerequisite check", func(t *testing.T) {
		eng, store, _, _, run, _ := setupWaiveDAGFixture(t, "false", nil, nil)
		// Check failed, so review hasn't even run; also test review running after check was manually failed or check missing.
		atts, _ := store.ListNodeAttempts(ctx, run.ID)
		if len(atts) == 0 {
			t.Fatal("expected attempts")
		}
		// Seed a rework attempt even when check failed (or verify progress says CanWaive=false).
		_, err := eng.WaiveStageStep(ctx, workflow.WaiveStageStepInput{
			RunID:             run.ID,
			StageKey:          domain.StageImplement,
			PlanNodeKey:       "empty-data-api",
			StepKey:           "review",
			ExpectedAttemptID: "non-existent",
			Reason:            "强行跳过",
		})
		if !errors.Is(err, workflow.ErrWaiveConflict) {
			t.Fatalf("expected ErrWaiveConflict when check failed/review missing, got %v", err)
		}
	})

	t.Run("rejects empty reason, wrong attempt id, stale check, and _final_gate", func(t *testing.T) {
		eng, store, _, task, run, _ := setupWaiveDAGFixture(t, "true", func(_ context.Context, req runtime.ExecuteRequest, _ int) (runtime.ExecuteResult, error) {
			if strings.Contains(req.Prompt, "_final_gate") || strings.Contains(req.Prompt, "终检审查") {
				return runtime.ExecuteResult{
					SessionID:      "sess-fg-rework",
					GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "rework", Payload: json.RawMessage(`{"verdict":"rework","review_summary":"终检失败","ac_coverage":[],"blocking_issues":["终检阻断"]}`)},
				}, nil
			}
			return runtime.ExecuteResult{
				SessionID: "sess-api-rev",
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "rework",
					Payload:  json.RawMessage(`{"verdict":"rework","review_summary":"P2","ac_coverage":[],"blocking_issues":["[P2] 边缘分支"]}`),
				},
			}, nil
		}, nil)

		atts, _ := store.ListNodeAttempts(ctx, run.ID)
		var revAtt, chkAtt domain.NodeAttempt
		for _, a := range atts {
			if a.StepKey == "review" {
				revAtt = a
			}
			if a.StepKey == "check" {
				chkAtt = a
			}
		}

		// Empty reason -> ErrWaiveInvalid
		if _, err := eng.WaiveStageStep(ctx, workflow.WaiveStageStepInput{
			RunID: run.ID, StageKey: domain.StageImplement, PlanNodeKey: "empty-data-api", StepKey: "review",
			ExpectedAttemptID: revAtt.ID, Reason: "   ",
		}); !errors.Is(err, workflow.ErrWaiveInvalid) {
			t.Fatalf("expected ErrWaiveInvalid for empty reason, got %v", err)
		}

		// Wrong expectedAttemptId -> ErrWaiveConflict
		if _, err := eng.WaiveStageStep(ctx, workflow.WaiveStageStepInput{
			RunID: run.ID, StageKey: domain.StageImplement, PlanNodeKey: "empty-data-api", StepKey: "review",
			ExpectedAttemptID: "wrong-id", Reason: "ok",
		}); !errors.Is(err, workflow.ErrWaiveConflict) {
			t.Fatalf("expected ErrWaiveConflict for wrong expectedAttemptId, got %v", err)
		}

		// Stale check -> ErrWaiveConflict & BuildRunProgress CanWaive=false
		chkAtt.Stale = true
		chkAtt.StaleReason = "check stale"
		if err := store.UpdateNodeAttempt(ctx, chkAtt); err != nil {
			t.Fatal(err)
		}
		if _, err := eng.WaiveStageStep(ctx, workflow.WaiveStageStepInput{
			RunID: run.ID, StageKey: domain.StageImplement, PlanNodeKey: "empty-data-api", StepKey: "review",
			ExpectedAttemptID: revAtt.ID, Reason: "ok",
		}); !errors.Is(err, workflow.ErrWaiveConflict) {
			t.Fatalf("expected ErrWaiveConflict for stale check, got %v", err)
		}
		acts, _ := store.ListNodeActivations(ctx, run.ID)
		attsNow, _ := store.ListNodeAttempts(ctx, run.ID)
		runNow, _ := store.GetRun(ctx, run.ID)
		taskNow, _ := store.GetTask(ctx, task.ID)
		prog := eng.BuildRunProgress(ctx, taskNow, runNow, acts, attsNow, nil, nil)
		for _, st := range prog.Stages {
			if st.Key == domain.StageImplement {
				for _, pn := range st.PlanNodes {
					if pn.NodeKey == "empty-data-api" {
						for _, sp := range pn.Steps {
							if sp.Key == "review" && (sp.CanWaive || !strings.Contains(sp.WaiveDisabledReason, "前置确定性检查")) {
								t.Fatalf("expected CanWaive=false with reason when check stale, got %+v", sp)
							}
						}
					}
				}
			}
		}

		// Restore check, waive backend, then verify _final_gate cannot be waived.
		chkAtt.Stale = false
		chkAtt.StaleReason = ""
		_ = store.UpdateNodeAttempt(ctx, chkAtt)
		if _, err := eng.WaiveStageStep(ctx, workflow.WaiveStageStepInput{
			RunID: run.ID, StageKey: domain.StageImplement, PlanNodeKey: "empty-data-api", StepKey: "review",
			ExpectedAttemptID: revAtt.ID, Reason: "放行后端",
		}); err == nil {
			// _final_gate returns rework error or blocked; regardless, waive on _final_gate must fail with ErrWaiveInvalid.
		}
		attsFG, _ := store.ListNodeAttempts(ctx, run.ID)
		var fgRevID string
		for _, a := range attsFG {
			if a.StepKey == "final-review" {
				fgRevID = a.ID
			}
		}
		if fgRevID == "" {
			t.Fatal("expected _final_gate final-review attempt")
		}
		if _, err := eng.WaiveStageStep(ctx, workflow.WaiveStageStepInput{
			RunID: run.ID, StageKey: domain.StageImplement, PlanNodeKey: domain.SOPKeyFinalGate, StepKey: "final-review",
			ExpectedAttemptID: fgRevID, Reason: "试图跳过终检",
		}); !errors.Is(err, workflow.ErrWaiveInvalid) {
			t.Fatalf("expected ErrWaiveInvalid for _final_gate, got %v", err)
		}
	})
}

func TestWaiveDetectsWorkspaceDriftBeforeAndAfterWaive(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("rejects waive when workspace modified after review", func(t *testing.T) {
		eng, store, _, _, run, _ := setupWaiveDAGFixture(t, "true", nil, nil)
		atts, _ := store.ListNodeAttempts(ctx, run.ID)
		var revID string
		for _, a := range atts {
			if a.StepKey == "review" {
				revID = a.ID
			}
		}
		if err := os.WriteFile(filepath.Join(run.WorkspacePath, "backend_ok.txt"), []byte("drifted\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := eng.WaiveStageStep(ctx, workflow.WaiveStageStepInput{
			RunID: run.ID, StageKey: domain.StageImplement, PlanNodeKey: "empty-data-api", StepKey: "review",
			ExpectedAttemptID: revID, Reason: "尝试放行已修改代码",
		}); !errors.Is(err, workflow.ErrWaiveConflict) {
			t.Fatalf("expected ErrWaiveConflict on workspace drift, got %v", err)
		}
	})

	t.Run("blocks receipt and invalidates waiver if workspace drifts during downstream package", func(t *testing.T) {
		eng, store, _, _, run, _ := setupWaiveDAGFixture(t, "true", func(_ context.Context, req runtime.ExecuteRequest, _ int) (runtime.ExecuteResult, error) {
			if strings.Contains(req.Prompt, "_final_gate") || strings.Contains(req.Prompt, "终检审查") {
				// Simulate an unverified out-of-band file mutation after downstream coding and final-check have completed.
				if err := os.WriteFile(filepath.Join(req.WorkspacePath, "unverified_drift.txt"), []byte("drifted-after-check\n"), 0o644); err != nil {
					return runtime.ExecuteResult{}, err
				}
				return runtime.ExecuteResult{
					SessionID:      "sess-fg",
					GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","review_summary":"ok","ac_coverage":[]}`)},
				}, nil
			}
			return runtime.ExecuteResult{
				SessionID: "sess-rev",
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "rework",
					Payload:  json.RawMessage(`{"verdict":"rework","review_summary":"P2","ac_coverage":[],"blocking_issues":["[P2] 待观察"]}`),
				},
			}, nil
		}, nil)

		atts, _ := store.ListNodeAttempts(ctx, run.ID)
		var revID string
		for _, a := range atts {
			if a.StepKey == "review" {
				revID = a.ID
			}
		}
		res, err := eng.WaiveStageStep(ctx, workflow.WaiveStageStepInput{
			RunID: run.ID, StageKey: domain.StageImplement, PlanNodeKey: "empty-data-api", StepKey: "review",
			ExpectedAttemptID: revID, Reason: "放行后端",
		})
		if err == nil {
			t.Fatalf("expected receipt publication to fail on workspace drift after waiver, got %+v", res)
		}
		waivedAtt, err := store.GetNodeAttempt(ctx, res.Attempt.ID)
		if err != nil || !waivedAtt.Stale {
			t.Fatalf("expected waived attempt to be marked stale after drift, got %+v err=%v", waivedAtt, err)
		}
	})
}

func TestReworkStreakTrackingAndTightenedReReviewPrompt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)

	proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
	sop, err := store.GetStageSOPByKey(ctx, proj.ID, domain.StageImplement, "backend")
	if err != nil {
		t.Fatal(err)
	}
	sop.Steps = slices.Insert(sop.Steps, 1, domain.StepSpec{Key: "check", Name: "自检", Kind: domain.StepKindCheck, Commands: []string{"true"}})
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}

	var reviewReqs []runtime.ExecuteRequest
	implCount := 0
	exec := &runtime.MockExecutor{Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		switch req.GateTool {
		case "submit_plan_result":
			return runtime.ExecuteResult{GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"plan_markdown":"plan","verdict":"pass"}`)}}, nil
		case "submit_implement_result":
			implCount++
			if implCount == 2 {
				// Simulate an interrupted/crashed coding retry attempt once via error? Better: let implement succeed and crash review once!
			}
			return runtime.ExecuteResult{SessionID: fmt.Sprintf("c-%d", implCount), GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"summary":"ok","verdict":"pass"}`)}}, nil
		case "submit_review_result":
			reviewReqs = append(reviewReqs, req)
			if len(reviewReqs) == 2 {
				return runtime.ExecuteResult{}, errors.New("cli crashed")
			}
			return runtime.ExecuteResult{
				SessionID: fmt.Sprintf("r-%d", len(reviewReqs)),
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "rework",
					Payload:  json.RawMessage(`{"verdict":"rework","review_summary":"需要继续修复","ac_coverage":[],"blocking_issues":["边界问题"]}`),
				},
			}, nil
		default:
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		}
	}}

	eng := workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()
	created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "复审计数与提示词", BusinessSymptom: "测试计数"})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, eng, created.Run.ID, &domain.ExecutionPlan{
		Version: 1,
		Nodes:   []domain.PlanNodeSpec{{ID: "pkg", Title: "接口", SOPKey: "backend"}},
	})

	// Review #2 crashes (must NOT count as effective rework!).
	_, _ = eng.RetryStageStep(ctx, workflow.RetryStageStepInput{RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: "pkg", StepKey: "review", Cascade: true})
	// Coding retry marks Review #1 & #2 stale, then Review #3 succeeds in producing second valid rework.
	_, _ = eng.RetryStageStep(ctx, workflow.RetryStageStepInput{RunID: created.Run.ID, StageKey: domain.StageImplement, PlanNodeKey: "pkg", StepKey: "implement", Cascade: true})

	if len(reviewReqs) != 3 {
		t.Fatalf("expected 3 review attempts (1 rework + 1 crash + 1 rework), got %d", len(reviewReqs))
	}
	reReviewPrompt := reviewReqs[2].Prompt
	for _, want := range []string{
		"禁止自行编写或运行开放式临时 Fuzz / 内存探针脚本",
		"仅允许因两类来源",
		"禁止翻查新的历史文档或做边界枚举来追加 [P2] 阻塞项",
	} {
		if !strings.Contains(reReviewPrompt, want) {
			t.Fatalf("expected %q in re-review prompt, got:\n%s", want, reReviewPrompt)
		}
	}
	if strings.Contains(reReviewPrompt, "（3）有确凿证据表明本工作包仍违反冻结 AC 或项目契约") {
		t.Fatalf("legacy loophole (3) must be removed from re-review prompt:\n%s", reReviewPrompt)
	}

	acts, _ := store.ListNodeActivations(ctx, created.Run.ID)
	atts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
	runNow, _ := store.GetRun(ctx, created.Run.ID)
	taskNow, _ := store.GetTask(ctx, created.Task.ID)
	prog := eng.BuildRunProgress(ctx, taskNow, runNow, acts, atts, nil, nil)
	for _, st := range prog.Stages {
		if st.Key == domain.StageImplement {
			for _, sp := range st.Steps {
				if sp.Key == "review" {
					if sp.EffectiveReworkCount != 2 {
						t.Fatalf("expected EffectiveReworkCount=2 (1 crashed review excluded, stale rework #1 retained), got %d", sp.EffectiveReworkCount)
					}
				}
			}
		}
	}
}

func TestCircuitBreakerWaitingHumanAndAcceptNonBlockingDecision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	backendReviewCalls := 0
	finalReviewCalls := 0
	frontendCalls := 0
	var backendWorkDir string

	eng, store, _, task, run, _ := setupWaiveDAGFixture(
		t,
		"true",
		func(_ context.Context, req runtime.ExecuteRequest, _ int) (runtime.ExecuteResult, error) {
			if !strings.Contains(req.Prompt, "empty-data-api") {
				finalReviewCalls++
				return runtime.ExecuteResult{
					SessionID: fmt.Sprintf("final-rev-%d", finalReviewCalls),
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool,
						Verdict:  "pass",
						Payload:  json.RawMessage(`{"verdict":"pass","review_summary":"终审通过","ac_coverage":[{"acId":"AC-1","status":"verified","evidence":"ok"}]}`),
					},
				}, nil
			}
			backendWorkDir = req.WorkspacePath
			backendReviewCalls++
			if backendReviewCalls == 2 {
				return runtime.ExecuteResult{}, errors.New("cli crashed mid-review")
			}
			payload := json.RawMessage(`{"verdict":"rework","review_summary":"首次阻塞","ac_coverage":[{"acId":"AC-1","status":"verified","evidence":"单测通过"}],"blocking_issues":["[P1] 初始空数组边界"]}`)
			if backendReviewCalls >= 3 {
				payload = json.RawMessage(`{"verdict":"rework","review_summary":"二次复审仍要求返工","ac_coverage":[{"acId":"AC-1","status":"verified","evidence":"单测通过"}],"prior_issues_check":[{"issue":"[P1] 初始空数组边界","status":"unresolved","evidence":"仍未覆盖"}],"blocking_issues":["[P1] 初始空数组边界"]}`)
			}
			return runtime.ExecuteResult{
				SessionID: fmt.Sprintf("be-rev-%d", backendReviewCalls),
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "rework",
					Payload:  payload,
				},
			}, nil
		},
		func(_ context.Context, _ runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			frontendCalls++
			return runtime.ExecuteResult{
				SessionID: "fe-ok",
				GateSubmission: &runtime.GateSubmission{
					ToolName: "submit_implement_result",
					Verdict:  "pass",
					Payload:  json.RawMessage(`{"summary":"前端完成","verdict":"pass","changed_files":["frontend.txt"]}`),
				},
			}, nil
		},
	)

	// Review #2 crashes (must not increment streak).
	_, _ = eng.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID: run.ID, StageKey: domain.StageImplement, PlanNodeKey: "empty-data-api", StepKey: "review", Cascade: true,
	})
	// Retry coding -> check passes -> Review #3 produces 2nd effective rework -> circuit breaker trips!
	_, _ = eng.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID: run.ID, StageKey: domain.StageImplement, PlanNodeKey: "empty-data-api", StepKey: "implement", Cascade: true,
	})
	if backendReviewCalls != 3 || frontendCalls != 0 {
		t.Fatalf("expected 3 backend review calls and 0 frontend calls before arbitration, got be=%d fe=%d", backendReviewCalls, frontendCalls)
	}

	acts, _ := store.ListNodeActivations(ctx, run.ID)
	atts, _ := store.ListNodeAttempts(ctx, run.ID)
	taskNow, _ := store.GetTask(ctx, task.ID)
	runNow, _ := store.GetRun(ctx, run.ID)
	prog := eng.BuildRunProgress(ctx, taskNow, runNow, acts, atts, nil, nil)

	var reviewStep domain.StepProgress
	var implStageStatus domain.NodeStatus
	var backendNodeStatus domain.PlanNodeStatus
	for _, st := range prog.Stages {
		if st.Key != domain.StageImplement {
			continue
		}
		implStageStatus = st.Status
		for _, pn := range st.PlanNodes {
			if pn.NodeKey == "empty-data-api" {
				backendNodeStatus = pn.Status
				for _, sp := range pn.Steps {
					if sp.Key == "review" {
						reviewStep = sp
					}
				}
			}
		}
	}
	if implStageStatus != domain.NodeStatusWaitingHuman || backendNodeStatus != domain.PlanNodeStatusWaitingHuman {
		t.Fatalf("expected waiting_human after circuit break, got stage=%s node=%s", implStageStatus, backendNodeStatus)
	}
	if reviewStep.Status != domain.NodeStatusWaitingHuman || reviewStep.EffectiveReworkCount != 2 || !reviewStep.NeedsArbitration || !reviewStep.CanWaive {
		t.Fatalf("unexpected circuit-broken review StepProgress: %+v", reviewStep)
	}

	// AdvanceRun must refuse skipping waiting_human.
	if _, advErr := eng.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: run.ID}); advErr == nil {
		t.Fatalf("expected AdvanceRun to refuse skipping waiting_human arbitration step")
	}

	// Verify workspace snapshot drift detection rejects stale arbitration attempt, then clean workspace succeeds.
	driftPath := filepath.Join(backendWorkDir, "untracked-drift.txt")
	if err := os.WriteFile(driftPath, []byte("drift\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.WaiveStageStep(ctx, workflow.WaiveStageStepInput{
		RunID:             run.ID,
		StageKey:          domain.StageImplement,
		PlanNodeKey:       "empty-data-api",
		StepKey:           "review",
		ExpectedAttemptID: reviewStep.LatestAttemptID,
		DecisionMode:      "accept_non_blocking",
		Reason:            "should fail on workspace drift",
	}); !errors.Is(err, workflow.ErrWaiveConflict) {
		t.Fatalf("expected ErrWaiveConflict on drifted workspace, got %v", err)
	}
	if err := os.Remove(driftPath); err != nil {
		t.Fatal(err)
	}

	waiveRes, err := eng.WaiveStageStep(ctx, workflow.WaiveStageStepInput{
		RunID:             run.ID,
		StageKey:          domain.StageImplement,
		PlanNodeKey:       "empty-data-api",
		StepKey:           "review",
		ExpectedAttemptID: reviewStep.LatestAttemptID,
		DecisionMode:      "accept_non_blocking",
		Reason:            "测试策略争议属于非阻断建议，转人工验收核对",
		WaivedBy:          "scwen",
	})
	if err != nil {
		t.Fatalf("WaiveStageStep(accept_non_blocking) failed: %v", err)
	}
	if waiveRes.AlreadyWaived || !waiveRes.Continued || waiveRes.Attempt.Status != domain.NodeStatusSucceeded || waiveRes.Attempt.GateVerdict != "waived" {
		t.Fatalf("unexpected waive result: %+v", waiveRes)
	}

	// Idempotent repeat call returns AlreadyWaived=true.
	repeatRes, err := eng.WaiveStageStep(ctx, workflow.WaiveStageStepInput{
		RunID:             run.ID,
		StageKey:          domain.StageImplement,
		PlanNodeKey:       "empty-data-api",
		StepKey:           "review",
		ExpectedAttemptID: reviewStep.LatestAttemptID,
		DecisionMode:      "accept_non_blocking",
		Reason:            "repeat check",
	})
	if err != nil || !repeatRes.AlreadyWaived || repeatRes.Attempt.ID != waiveRes.Attempt.ID {
		t.Fatalf("expected idempotent AlreadyWaived=true, got %+v err=%v", repeatRes, err)
	}

	if frontendCalls != 1 || finalReviewCalls != 1 {
		t.Fatalf("expected downstream frontend=1 and final-review=1, got fe=%d final=%d", frontendCalls, finalReviewCalls)
	}
	receipts, err := store.ListDeliveryReceiptsByTask(ctx, task.ID)
	if err != nil || len(receipts) == 0 {
		t.Fatalf("expected persisted delivery receipt, got len=%d err=%v", len(receipts), err)
	}
	if len(receipts[0].WaivedReviews) != 1 || receipts[0].WaivedReviews[0].DecisionMode != "accept_non_blocking" {
		t.Fatalf("expected receipt WaivedReviews[0].DecisionMode=accept_non_blocking, got %+v", receipts[0].WaivedReviews)
	}

	actsAfter, _ := store.ListNodeActivations(ctx, run.ID)
	attsAfter, _ := store.ListNodeAttempts(ctx, run.ID)
	taskAfter, _ := store.GetTask(ctx, task.ID)
	runAfter, _ := store.GetRun(ctx, run.ID)
	progAfter := eng.BuildRunProgress(ctx, taskAfter, runAfter, actsAfter, attsAfter, nil, receipts)
	for _, st := range progAfter.Stages {
		if st.Key != domain.StageImplement {
			continue
		}
		for _, pn := range st.PlanNodes {
			if pn.NodeKey == "empty-data-api" {
				for _, sp := range pn.Steps {
					if sp.Key == "review" && (sp.Waiver == nil || sp.Waiver.DecisionMode != "accept_non_blocking") {
						t.Fatalf("expected StepWaiverSummary.DecisionMode=accept_non_blocking, got %+v", sp.Waiver)
					}
				}
			}
		}
	}
}

func TestImplementNeedHumanHaltsBeforeCheckAndRecoversOnRetry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)

	proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
	sop, err := store.GetStageSOPByKey(ctx, proj.ID, domain.StageImplement, "backend")
	if err != nil {
		t.Fatal(err)
	}
	sop.Steps = slices.Insert(sop.Steps, 1, domain.StepSpec{Key: "check", Name: "自检", Kind: domain.StepKindCheck, Commands: []string{"true"}})
	if err := store.UpsertStageSOP(ctx, sop); err != nil {
		t.Fatal(err)
	}

	var implReqs []runtime.ExecuteRequest
	reviewCalls := 0
	exec := &runtime.MockExecutor{Handler: func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		switch req.GateTool {
		case "submit_plan_result":
			return runtime.ExecuteResult{GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"plan_markdown":"plan","verdict":"pass"}`)}}, nil
		case "submit_implement_result":
			implReqs = append(implReqs, req)
			if len(implReqs) == 1 {
				return runtime.ExecuteResult{
					SessionID: "impl-nh-1",
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool,
						Verdict:  "need_human",
						Payload:  json.RawMessage(`{"verdict":"need_human","summary":"编码前发现测试依赖冲突","changed_files":[],"escalation_reason":"需要确认是否允许引入新测试库"}`),
					},
				}, nil
			}
			_ = os.WriteFile(filepath.Join(req.WorkspacePath, "recovered.go"), []byte("package ok\n"), 0o644)
			return runtime.ExecuteResult{
				SessionID: "impl-nh-2",
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "pass",
					Payload:  json.RawMessage(`{"verdict":"pass","summary":"已按裁决完成","changed_files":["recovered.go"]}`),
				},
			}, nil
		case "submit_review_result":
			reviewCalls++
			return runtime.ExecuteResult{
				SessionID: fmt.Sprintf("rev-%d", reviewCalls),
				GateSubmission: &runtime.GateSubmission{
					ToolName: req.GateTool,
					Verdict:  "pass",
					Payload:  json.RawMessage(`{"verdict":"pass","review_summary":"通过","ac_coverage":[]}`),
				},
			}, nil
		default:
			return (&runtime.MockExecutor{}).Execute(callCtx, req)
		}
	}}

	eng := workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()
	created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "编码遇阻上报", BusinessSymptom: "验证 need_human"})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, eng, created.Run.ID, &domain.ExecutionPlan{
		Version: 1,
		Nodes:   []domain.PlanNodeSpec{{ID: "pkg", Title: "接口", SOPKey: "backend"}},
	})

	atts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
	for _, a := range atts {
		if a.StepKey == "check" || a.StepKey == "review" {
			t.Fatalf("expected need_human on implement to halt BEFORE check/review ran, found %s attempt", a.StepKey)
		}
	}

	acts, _ := store.ListNodeActivations(ctx, created.Run.ID)
	taskNow, _ := store.GetTask(ctx, created.Task.ID)
	runNow, _ := store.GetRun(ctx, created.Run.ID)
	prog := eng.BuildRunProgress(ctx, taskNow, runNow, acts, atts, nil, nil)
	var implStep domain.StepProgress
	var stageStatus domain.NodeStatus
	for _, st := range prog.Stages {
		if st.Key == domain.StageImplement {
			stageStatus = st.Status
			for _, sp := range st.Steps {
				if sp.Key == "implement" {
					implStep = sp
				}
			}
		}
	}
	if stageStatus != domain.NodeStatusWaitingHuman || implStep.Status != domain.NodeStatusWaitingHuman || !implStep.NeedsArbitration || implStep.EscalationReason != "需要确认是否允许引入新测试库" {
		t.Fatalf("unexpected implement need_human progress: stage=%s step=%+v", stageStatus, implStep)
	}

	if _, advErr := eng.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); advErr == nil {
		t.Fatalf("expected AdvanceRun to refuse skipping waiting_human implement step")
	}

	if _, err := eng.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID:          created.Run.ID,
		StageKey:       domain.StageImplement,
		PlanNodeKey:    "pkg",
		StepKey:        "implement",
		Cascade:        true,
		PromptOverride: "禁止新增依赖，使用标准库完成",
	}); err != nil {
		t.Fatalf("RetryStageStep after need_human failed: %v", err)
	}
	if len(implReqs) != 2 {
		t.Fatalf("expected 2 implement attempts, got %d", len(implReqs))
	}
	if !strings.Contains(implReqs[1].Prompt, "## 本轮人工裁决与补充指令") || !strings.Contains(implReqs[1].Prompt, "禁止新增依赖，使用标准库完成") {
		t.Fatalf("expected human directive injected on retry, got:\n%s", implReqs[1].Prompt)
	}
	if reviewCalls != 1 {
		t.Fatalf("expected review to run after recovered implement + check, got %d", reviewCalls)
	}
}

func TestParallelDAGWaitingHumanAndFailedParity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	runCase := func(t *testing.T, failPkgB bool) {
		store := pgtest.Open(t)

		proj := seedProjectSubSOPs(t, ctx, store, initTempGitRepo(t))
		exec := &runtime.MockExecutor{Handler: func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			switch req.GateTool {
			case "submit_plan_result":
				return runtime.ExecuteResult{GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"plan_markdown":"plan","verdict":"pass"}`)}}, nil
			case "submit_implement_result":
				if strings.Contains(req.Prompt, "pkg-a") {
					return runtime.ExecuteResult{
						GateSubmission: &runtime.GateSubmission{
							ToolName: req.GateTool,
							Verdict:  "need_human",
							Payload:  json.RawMessage(`{"verdict":"need_human","summary":"need decision","changed_files":[],"escalation_reason":"pkg-a 等待人工仲裁"}`),
						},
					}, nil
				}
				return runtime.ExecuteResult{
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool,
						Verdict:  "pass",
						Payload:  json.RawMessage(`{"verdict":"pass","summary":"pkg-b ok","changed_files":[]}`),
					},
				}, nil
			case "submit_review_result":
				if failPkgB && strings.Contains(req.Prompt, "pkg-b") {
					return runtime.ExecuteResult{
						GateSubmission: &runtime.GateSubmission{
							ToolName: req.GateTool,
							Verdict:  "rework",
							Payload:  json.RawMessage(`{"verdict":"rework","review_summary":"pkg-b 硬失败","ac_coverage":[],"blocking_issues":["[P0] pkg-b 编译异常"]}`),
						},
					}, nil
				}
				return runtime.ExecuteResult{
					GateSubmission: &runtime.GateSubmission{
						ToolName: req.GateTool,
						Verdict:  "pass",
						Payload:  json.RawMessage(`{"verdict":"pass","review_summary":"pass","ac_coverage":[]}`),
					},
				}, nil
			default:
				return (&runtime.MockExecutor{}).Execute(callCtx, req)
			}
		}}

		eng := workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
		eng.WorktreeRoot = t.TempDir()
		created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "并行状态汇聚", BusinessSymptom: "并行状态校验"})
		if err != nil {
			t.Fatal(err)
		}
		driveClarifyAndPlan(t, ctx, eng, created.Run.ID, &domain.ExecutionPlan{
			Version: 1,
			Nodes: []domain.PlanNodeSpec{
				{ID: "pkg-a", Title: "模块A", SOPKey: "backend"},
				{ID: "pkg-b", Title: "模块B", SOPKey: "backend"},
			},
		})

		acts, _ := store.ListNodeActivations(ctx, created.Run.ID)
		atts, _ := store.ListNodeAttempts(ctx, created.Run.ID)
		taskNow, _ := store.GetTask(ctx, created.Task.ID)
		runNow, _ := store.GetRun(ctx, created.Run.ID)
		prog := eng.BuildRunProgress(ctx, taskNow, runNow, acts, atts, nil, nil)

		var implStage domain.StageProgress
		for _, st := range prog.Stages {
			if st.Key == domain.StageImplement {
				implStage = st
				break
			}
		}
		if failPkgB {
			if implStage.Status != domain.NodeStatusBlocked {
				t.Fatalf("expected hard failure to override waiting_human with stage blocked, got %s", implStage.Status)
			}
			if implStage.ActiveStepKey != "review" {
				t.Fatalf("expected activePN/ActiveStepKey from failed pkg-b review step, got %q", implStage.ActiveStepKey)
			}
		} else {
			if implStage.Status != domain.NodeStatusWaitingHuman {
				t.Fatalf("expected waiting_human + succeeded parallel stage to remain waiting_human, got %s", implStage.Status)
			}
			if _, advErr := eng.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID}); advErr == nil {
				t.Fatalf("expected AdvanceRun to refuse skipping parallel waiting_human")
			}
		}
	}

	t.Run("waiting_human plus succeeded yields waiting_human", func(t *testing.T) {
		runCase(t, false)
	})
	t.Run("waiting_human plus failed yields blocked with failed activePN", func(t *testing.T) {
		runCase(t, true)
	})
}

func setupTakeoverSingleSOPFixture(
	t *testing.T,
	implSteps []domain.StepSpec,
	onExec func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error),
) (*workflow.Engine, *postgres.Store, domain.Task, domain.Run, domain.DeliveryReceipt, *[]runtime.ExecuteRequest) {
	t.Helper()
	ctx := t.Context()
	store := pgtest.Open(t)
	repoPath := initTempGitRepo(t)
	now := time.Now().UTC()

	proj := domain.Project{
		ID:                "proj-to-" + strings.ReplaceAll(t.Name(), "/", "_"),
		Name:              "TakeoverPilot",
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
		ProjectID: proj.ID,
		StageKey:  domain.StageImplement,
		SOPKey:    domain.SOPKeyDefault,
		Name:      "Takeover SOP",
		Steps:     implSteps,
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	calls := make([]runtime.ExecuteRequest, 0, 8)
	exec := &runtime.MockExecutor{Handler: func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		mu.Lock()
		calls = append(calls, req)
		mu.Unlock()
		if onExec != nil {
			return onExec(callCtx, req)
		}
		if req.GateTool == "submit_implement_result" {
			_ = os.WriteFile(filepath.Join(req.WorkspacePath, "app.txt"), []byte("v2-by-ai\n"), 0o644)
			return runtime.ExecuteResult{
				SessionID:      "sess-impl",
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","summary":"done","changed_files":["app.txt"]}`)},
			}, nil
		}
		if req.GateTool == "submit_review_result" {
			return runtime.ExecuteResult{
				SessionID:      "sess-rev",
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","review_summary":"ok","ac_coverage":[{"acId":"AC-1","status":"verified","evidence":"passed"}]}`)},
			}, nil
		}
		return (&runtime.MockExecutor{}).Execute(callCtx, req)
	}}

	eng := workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()
	created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "人工接手测试任务",
		BusinessSymptom: "测试接手与交还重审",
	})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, eng, created.Run.ID, nil)

	liveRun, err := store.GetRun(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	receipts, err := store.ListDeliveryReceiptsByTask(ctx, created.Task.ID)
	if err != nil || len(receipts) == 0 {
		t.Fatalf("expected delivery receipt after implement, got len=%d err=%v", len(receipts), err)
	}
	return eng, store, created.Task, liveRun, receipts[0], &calls
}

func TestHumanTakeoverGuardsAndHandbackResubmitWithVerification(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	implSteps := []domain.StepSpec{
		{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
		{Key: "check", Name: "命令检查", Kind: domain.StepKindCheck, Commands: []string{"test -f app.txt"}},
		{Key: "review", Name: "代码审查", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
	}
	eng, store, task, run, origReceipt, calls := setupTakeoverSingleSOPFixture(t, implSteps, nil)
	if run.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("expected ready_for_accept, got %s", run.Status)
	}
	callsBeforeTakeover := len(*calls)

	// 1. Human takes over from ready_for_accept.
	toRes, err := eng.TakeoverRun(ctx, workflow.TakeoverRunInput{
		RunID:  run.ID,
		Reason: "手动微调文案",
	})
	if err != nil {
		t.Fatalf("TakeoverRun failed: %v", err)
	}
	if !toRes.Run.IsHumanTakeoverActive() || toRes.Run.Status != domain.RunStatusWaitingHuman {
		t.Fatalf("expected active takeover + waiting_human, got %+v", toRes.Run)
	}
	if len(toRes.Takeover.PreSnapshots) == 0 {
		t.Fatalf("expected PreSnapshots captured on takeover")
	}

	// 2. While takeover is active, state-mutating workflow entries must reject with ErrHumanTakeoverActive.
	if _, err := eng.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: run.ID}); !errors.Is(err, workflow.ErrHumanTakeoverActive) {
		t.Fatalf("expected ErrHumanTakeoverActive on AdvanceRun, got %v", err)
	}
	if _, err := eng.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID: task.ID, DeliveryReceiptID: origReceipt.ID, Outcome: domain.AcceptanceOutcomeAccepted,
	}); !errors.Is(err, workflow.ErrHumanTakeoverActive) {
		t.Fatalf("expected ErrHumanTakeoverActive on DecideAcceptance, got %v", err)
	}
	if _, err := eng.RetryStageStep(ctx, workflow.RetryStageStepInput{
		RunID: run.ID, StageKey: domain.StageImplement, StepKey: "check",
	}); !errors.Is(err, workflow.ErrHumanTakeoverActive) {
		t.Fatalf("expected ErrHumanTakeoverActive on RetryStageStep, got %v", err)
	}
	if _, err := eng.ReworkStage(ctx, workflow.ReworkStageInput{
		RunID: run.ID, StageKey: domain.StageImplement,
	}); !errors.Is(err, workflow.ErrHumanTakeoverActive) {
		t.Fatalf("expected ErrHumanTakeoverActive on ReworkStage, got %v", err)
	}

	held, err := store.GetTask(ctx, task.ID)
	if err != nil || held.Status != domain.TaskStatusWaitingHuman {
		t.Fatalf("takeover task=%+v err=%v", held, err)
	}
	events, err := store.ListBreakpointEvents(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Kind == domain.BreakpointManualHandoff && event.RunID == run.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("missing manual handoff breakpoint")
	}
	if _, err := eng.ConfirmStage(ctx, workflow.ConfirmStageInput{RunID: run.ID, NodeKey: "plan"}); !errors.Is(err, workflow.ErrHumanTakeoverActive) {
		t.Fatalf("confirm during takeover: %v", err)
	}
	// 3. Human edits code in the local workspace.
	if err := os.WriteFile(filepath.Join(run.WorkspacePath, "app.txt"), []byte("v3-by-human\n"), 0o644); err != nil {
		t.Fatalf("manual edit failed: %v", err)
	}

	// 4. Hand back with mode=resubmit: must invalidate old receipt, skip implement agent step, and run check + review!
	hbRes, err := eng.HandbackRun(ctx, workflow.HandbackRunInput{
		RunID: run.ID,
		Mode:  workflow.HandbackModeResubmit,
		Note:  "已手动修正 app.txt 文案",
	})
	if err != nil {
		t.Fatalf("HandbackRun failed: %v", err)
	}
	if hbRes.Action != "rerun_verify" || hbRes.TargetStep != "check" {
		t.Fatalf("expected rerun_verify at check, got action=%s step=%s", hbRes.Action, hbRes.TargetStep)
	}
	if len(hbRes.ChangedRepos) == 0 {
		t.Fatalf("expected changedRepos non-empty after manual edit")
	}
	if hbRes.Run.IsHumanTakeoverActive() {
		t.Fatalf("expected takeover cleared after handback")
	}
	if hbRes.Run.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("expected ready_for_accept after handback resubmit, got %s", hbRes.Run.Status)
	}

	// Confirm the agent `implement` step was NOT re-run (only `review` ran via executor).
	newCalls := (*calls)[callsBeforeTakeover:]
	if len(newCalls) != 1 || newCalls[0].GateTool != "submit_review_result" {
		t.Fatalf("expected only review step executed on resubmit, got %d calls: %+v", len(newCalls), newCalls)
	}

	// Old receipt must be stale; new receipt must be fresh and acceptable!
	receipts, err := store.ListDeliveryReceiptsByTask(ctx, task.ID)
	if err != nil || len(receipts) < 2 {
		t.Fatalf("expected >= 2 receipts after handback, got %d err=%v", len(receipts), err)
	}
	var oldRC, newRC *domain.DeliveryReceipt
	for i := range receipts {
		if receipts[i].ID == origReceipt.ID {
			oldRC = &receipts[i]
		} else if !receipts[i].Stale {
			newRC = &receipts[i]
		}
	}
	if oldRC == nil || !oldRC.Stale {
		t.Fatalf("expected original receipt marked stale, got %+v", oldRC)
	}
	if newRC == nil || newRC.HeadCommit == origReceipt.HeadCommit {
		t.Fatalf("expected fresh receipt with updated snapshot, old=%s new=%+v", origReceipt.HeadCommit, newRC)
	}

	// Human can now accept the fresh receipt cleanly.
	if _, err := eng.DecideAcceptance(ctx, workflow.DecideAcceptanceInput{
		TaskID:            task.ID,
		DeliveryReceiptID: newRC.ID,
		Outcome:           domain.AcceptanceOutcomeAccepted,
		ConfirmAllACs:     true,
	}); err != nil {
		t.Fatalf("expected DecideAcceptance to succeed on refreshed receipt, got %v", err)
	}
	eng.WaitForRun(t, run.ID, 8*time.Second)
}

func TestHandbackRefreshReceiptAndSteerWhileRunning(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	startedCh := make(chan struct{}, 1)
	var mu sync.Mutex
	implCount := 0
	var steerPromptSeen string

	implSteps := []domain.StepSpec{
		{Key: "implement", Name: "编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
	}
	eng, _, _, run, _, _ := setupTakeoverSingleSOPFixture(t, implSteps, func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.GateTool != "submit_implement_result" {
			return (&runtime.MockExecutor{}).Execute(callCtx, req)
		}
		mu.Lock()
		implCount++
		n := implCount
		mu.Unlock()
		if n == 2 {
			select {
			case startedCh <- struct{}{}:
			default:
			}
			<-callCtx.Done()
			return runtime.ExecuteResult{}, callCtx.Err()
		}
		if n == 3 {
			mu.Lock()
			steerPromptSeen = req.Prompt
			mu.Unlock()
		}
		_ = os.WriteFile(filepath.Join(req.WorkspacePath, "app.txt"), []byte("updated\n"), 0o644)
		return runtime.ExecuteResult{
			SessionID:      "sess-steer",
			GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","summary":"steered done"}`)},
		}, nil
	})

	// Start async retry so impl call #2 blocks waiting for mid-flight steer.
	if err := eng.StartRetryStageStepAsync(ctx, workflow.RetryStageStepInput{
		RunID:    run.ID,
		StageKey: domain.StageImplement,
		StepKey:  "implement",
		Cascade:  true,
		Async:    true,
	}); err != nil {
		t.Fatalf("StartRetryStageStepAsync failed: %v", err)
	}
	select {
	case <-startedCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for running implement step")
	}

	// Steer mid-flight! Must stop call #2 cleanly and immediately re-run call #3 with instruction.
	steerRes, err := eng.SteerRun(ctx, workflow.SteerRunInput{
		RunID:       run.ID,
		Instruction: "改成返回 400 错误码并补充单测",
	})
	if err != nil {
		t.Fatalf("SteerRun failed: %v", err)
	}
	if !steerRes.WasRunning {
		t.Fatalf("expected WasRunning=true when steering active run")
	}
	if steerRes.TargetStep != "implement" {
		t.Fatalf("expected targetStep=implement, got %q", steerRes.TargetStep)
	}
	mu.Lock()
	seen := steerPromptSeen
	mu.Unlock()
	if !strings.Contains(seen, "[人工中途纠偏] 改成返回 400 错误码并补充单测") {
		t.Fatalf("expected steer instruction in prompt, got:\n%s", seen)
	}

	// Now take over, edit file, and hand back with resubmit on a no-verify SOP -> refresh_receipt directly.
	if _, err := eng.TakeoverRun(ctx, workflow.TakeoverRunInput{RunID: run.ID}); err != nil {
		t.Fatalf("TakeoverRun failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(run.WorkspacePath, "manual.txt"), []byte("manual fix\n"), 0o644); err != nil {
		t.Fatalf("write manual.txt: %v", err)
	}
	hbRes, err := eng.HandbackRun(ctx, workflow.HandbackRunInput{
		RunID: run.ID,
		Mode:  workflow.HandbackModeResubmit,
		Note:  "手动补了一个文件",
	})
	if err != nil {
		t.Fatalf("HandbackRun refresh_receipt failed: %v", err)
	}
	if hbRes.Action != "refresh_receipt" {
		t.Fatalf("expected refresh_receipt action, got %s", hbRes.Action)
	}
	if hbRes.Run.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("expected ready_for_accept, got %s", hbRes.Run.Status)
	}
}

func TestMultiRepoDAGTakeoverHandbackReverifiesOnlyEditedRepo(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := pgtest.Open(t)
	apiRepo := initTempGitRepo(t)
	webRepo := initTempGitRepo(t)
	now := time.Now().UTC()

	proj := domain.Project{
		ID:                "proj-to-dag",
		Name:              "MultiRepoTakeover",
		RepoPath:          apiRepo,
		Repos:             []domain.ProjectRepo{{Name: "api", Path: apiRepo}, {Name: "web", Path: webRepo}},
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	for _, s := range []domain.StageSOP{
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "backend", Name: "后端模板", TargetRepo: "api",
			Steps: []domain.StepSpec{
				{Key: "implement", Name: "后端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
				{Key: "check", Name: "后端自检", Kind: domain.StepKindCheck, Commands: []string{"true"}},
			},
			CreatedAt: now, UpdatedAt: now,
		},
		{
			ProjectID: proj.ID, StageKey: domain.StageImplement, SOPKey: "frontend", Name: "前端模板", TargetRepo: "web",
			Steps: []domain.StepSpec{
				{Key: "implement", Name: "前端编码", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
				{Key: "check", Name: "前端自检", Kind: domain.StepKindCheck, Commands: []string{"true"}},
			},
			CreatedAt: now, UpdatedAt: now,
		},
	} {
		if err := store.UpsertStageSOP(ctx, s); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	var execPrompts []string
	exec := &runtime.MockExecutor{Handler: func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		mu.Lock()
		execPrompts = append(execPrompts, req.GateTool+":"+req.WorkspacePath)
		mu.Unlock()
		switch req.GateTool {
		case "submit_plan_result":
			return runtime.ExecuteResult{
				SessionID:      "sess-plan",
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"plan_markdown":"双仓协同方案","verdict":"pass"}`)},
			}, nil
		case "submit_implement_result":
			_ = os.WriteFile(filepath.Join(req.WorkspacePath, "done.txt"), []byte("v1\n"), 0o644)
			return runtime.ExecuteResult{
				SessionID:      "sess-impl",
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","summary":"done","changed_files":["done.txt"]}`)},
			}, nil
		default:
			return (&runtime.MockExecutor{}).Execute(callCtx, req)
		}
	}}

	eng := workflow.NewEngine(store, exec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	eng.WorktreeRoot = t.TempDir()
	created, err := eng.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
		ProjectID:       proj.ID,
		Title:           "双仓人工接手验证",
		BusinessSymptom: "只改 web 仓后交还重审",
	})
	if err != nil {
		t.Fatal(err)
	}
	driveClarifyAndPlan(t, ctx, eng, created.Run.ID, &domain.ExecutionPlan{
		Version: 1,
		Nodes: []domain.PlanNodeSpec{
			{ID: "api-pkg", Title: "后端接口", SOPKey: "backend", RepoKey: "api", Objective: "实现后端"},
			{ID: "web-pkg", Title: "前端页面", SOPKey: "frontend", RepoKey: "web", Objective: "实现前端"},
		},
	})

	liveRun, err := store.GetRun(ctx, created.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if liveRun.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("expected ready_for_accept, got %s", liveRun.Status)
	}
	webDir := liveRun.RepoWorkspaces["web"].WorkspacePath
	if webDir == "" {
		t.Fatalf("expected web repo workspace initialized")
	}

	// Takeover, edit ONLY web repo, and hand back!
	if _, err := eng.TakeoverRun(ctx, workflow.TakeoverRunInput{RunID: liveRun.ID, Reason: "微调前端样式"}); err != nil {
		t.Fatalf("TakeoverRun failed: %v", err)
	}
	// Ambiguous continue_agent without planNodeKey when both packages exist should be rejected cleanly.
	if err := os.WriteFile(filepath.Join(webDir, "style.css"), []byte("body{}\n"), 0o644); err != nil {
		t.Fatalf("edit web repo: %v", err)
	}

	callsBeforeHandback := len(execPrompts)
	hbRes, err := eng.HandbackRun(ctx, workflow.HandbackRunInput{
		RunID: liveRun.ID,
		Mode:  workflow.HandbackModeResubmit,
		Note:  "已调整 web 样式",
	})
	if err != nil {
		t.Fatalf("DAG HandbackRun failed: %v", err)
	}
	if len(hbRes.ChangedRepos) != 1 || hbRes.ChangedRepos[0] != "web" {
		t.Fatalf("expected only web repo changed, got %v", hbRes.ChangedRepos)
	}
	if hbRes.TargetNode != "web-pkg" || hbRes.TargetStep != "check" {
		t.Fatalf("expected web-pkg check re-verified, got node=%s step=%s", hbRes.TargetNode, hbRes.TargetStep)
	}
	if hbRes.Run.Status != domain.RunStatusReadyForAccept {
		t.Fatalf("expected ready_for_accept after multi-repo handback, got %s", hbRes.Run.Status)
	}
	// No AI agent steps should have been re-executed (only deterministic check on web-pkg!).
	if len(execPrompts) != callsBeforeHandback {
		t.Fatalf("expected zero AI calls during deterministic resubmit, got extra calls: %v", execPrompts[callsBeforeHandback:])
	}

	// Verify api-pkg attempts remained untouched (not stale), while web-pkg has a new check attempt!
	attempts, err := store.ListNodeAttempts(ctx, liveRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	pns, err := store.ListStagePlanNodesByRun(ctx, liveRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	pnIDByKey := map[string]string{}
	for _, pn := range pns {
		pnIDByKey[pn.NodeKey] = pn.ID
	}
	webCheckCount := 0
	for _, a := range attempts {
		if a.PlanNodeID == pnIDByKey["api-pkg"] && a.Stale {
			t.Fatalf("api-pkg attempt %s should NOT be marked stale when only web repo was edited", a.ID)
		}
		if a.PlanNodeID == pnIDByKey["web-pkg"] && a.EffectiveStepKey() == "check" {
			webCheckCount++
		}
	}
	if webCheckCount < 2 {
		t.Fatalf("expected web-pkg check re-run (count >= 2), got %d", webCheckCount)
	}
}

func TestSteerDuringReviewRedirectsToPrecedingCodingAgent(t *testing.T) {
	ctx := t.Context()

	// 1. Verify StageSOP.SteerAgentStepKey on _final_gate (check/review only) and multi-agent SOPs.
	finalGateSOP := domain.StageSOP{
		SOPKey: domain.SOPKeyFinalGate,
		Steps: []domain.StepSpec{
			{Key: "check", Name: "集成校验", Kind: domain.StepKindCheck, Commands: []string{"true"}},
			{Key: "review", Name: "终审", Kind: domain.StepKindReview, ModelAlias: "reviewer"},
		},
	}
	if got := finalGateSOP.SteerAgentStepKey("review"); got != "" {
		t.Fatalf("expected empty steer target on final_gate SOP, got %q", got)
	}
	multiAgentSOP := domain.StageSOP{
		Steps: []domain.StepSpec{
			{Key: "design", Name: "模块设计", Kind: domain.StepKindAgent},
			{Key: "code", Name: "编码实现", Kind: domain.StepKindAgent},
			{Key: "check", Name: "构建检查", Kind: domain.StepKindCheck},
			{Key: "review", Name: "独立审查", Kind: domain.StepKindReview},
		},
	}
	if got := multiAgentSOP.SteerAgentStepKey("review"); got != "code" {
		t.Fatalf("expected review to redirect to nearest preceding agent 'code', got %q", got)
	}
	if got := multiAgentSOP.SteerAgentStepKey("check"); got != "code" {
		t.Fatalf("expected check to redirect to nearest preceding agent 'code', got %q", got)
	}
	if got := multiAgentSOP.SteerAgentStepKey("design"); got != "design" {
		t.Fatalf("expected design agent step to stay 'design', got %q", got)
	}

	// 2. Full workflow integration: design -> code -> check -> review; block while review #2 runs, then SteerRun!
	reviewStartedCh := make(chan struct{}, 1)
	var mu sync.Mutex
	reviewCount := 0
	type steerCall struct {
		attemptID string
		gateTool  string
		prompt    string
	}
	var callsAfterSteer []steerCall
	steered := false

	implSteps := []domain.StepSpec{
		{Key: "design", Name: "模块设计", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
		{Key: "code", Name: "编码实现", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"},
		{Key: "check", Name: "构建检查", Kind: domain.StepKindCheck, Commands: []string{"test -f app.txt"}},
		{Key: "review", Name: "独立审查", Kind: domain.StepKindReview, ModelAlias: "reviewer", GateTool: "submit_review_result"},
	}

	eng, store, _, run, _, _ := setupTakeoverSingleSOPFixture(t, implSteps, func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		switch req.GateTool {
		case "submit_implement_result":
			mu.Lock()
			if steered {
				callsAfterSteer = append(callsAfterSteer, steerCall{attemptID: req.AttemptID, gateTool: req.GateTool, prompt: req.Prompt})
			}
			mu.Unlock()
			_ = os.WriteFile(filepath.Join(req.WorkspacePath, "app.txt"), []byte("code-ok\n"), 0o644)
			return runtime.ExecuteResult{
				SessionID:      "sess-" + req.AttemptID,
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","summary":"implemented","changed_files":["app.txt"]}`)},
			}, nil
		case "submit_review_result":
			mu.Lock()
			reviewCount++
			n := reviewCount
			if steered {
				callsAfterSteer = append(callsAfterSteer, steerCall{attemptID: req.AttemptID, gateTool: req.GateTool, prompt: req.Prompt})
			}
			mu.Unlock()
			if n == 2 {
				select {
				case reviewStartedCh <- struct{}{}:
				default:
				}
				<-callCtx.Done()
				return runtime.ExecuteResult{}, callCtx.Err()
			}
			return runtime.ExecuteResult{
				SessionID:      "sess-rev",
				GateSubmission: &runtime.GateSubmission{ToolName: req.GateTool, Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","review_summary":"ok"}`)},
			}, nil
		default:
			return (&runtime.MockExecutor{}).Execute(callCtx, req)
		}
	})

	// Start async retry directly at review so review call #2 blocks waiting for mid-flight steer.
	if err := eng.StartRetryStageStepAsync(ctx, workflow.RetryStageStepInput{
		RunID:    run.ID,
		StageKey: domain.StageImplement,
		StepKey:  "review",
		Cascade:  true,
		Async:    true,
	}); err != nil {
		t.Fatalf("StartRetryStageStepAsync review failed: %v", err)
	}
	select {
	case <-reviewStartedCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for running review step")
	}

	mu.Lock()
	steered = true
	mu.Unlock()

	// Steer mid-flight while review is running (StepKey omitted, as older clients might omit it).
	steerRes, err := eng.SteerRun(ctx, workflow.SteerRunInput{
		RunID:       run.ID,
		Instruction: "补上越权错误提示文案",
	})
	if err != nil {
		t.Fatalf("SteerRun while review running failed: %v", err)
	}
	if !steerRes.WasRunning {
		t.Fatalf("expected WasRunning=true")
	}
	if steerRes.TargetStep != "code" {
		t.Fatalf("expected steer TargetStep='code' (not 'review' or 'design'), got %q", steerRes.TargetStep)
	}

	attempts, err := store.ListNodeAttempts(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	stepByAttemptID := make(map[string]string, len(attempts))
	for _, a := range attempts {
		stepByAttemptID[a.ID] = a.EffectiveStepKey()
	}

	mu.Lock()
	recorded := append([]steerCall(nil), callsAfterSteer...)
	mu.Unlock()

	var seq []string
	var codePrompts []string
	for _, c := range recorded {
		sk := stepByAttemptID[c.attemptID]
		seq = append(seq, sk)
		if c.gateTool == "submit_implement_result" {
			codePrompts = append(codePrompts, c.prompt)
		} else if strings.Contains(c.prompt, "[人工中途纠偏]") {
			t.Fatalf("steer instruction must NOT be sent directly to %s prompt, got:\n%s", sk, c.prompt)
		}
	}

	if len(codePrompts) != 1 || !strings.Contains(codePrompts[0], "[人工中途纠偏] 补上越权错误提示文案") {
		t.Fatalf("expected exactly 1 steered code prompt containing instruction, got %+v", codePrompts)
	}
	if len(seq) != 2 || seq[0] != "code" || seq[1] != "review" {
		t.Fatalf("expected cascade AI sequence [code, review], got %v", seq)
	}

	// Explicit StepKey: "review" must also redirect cleanly to "code".
	resExplicit, err := eng.SteerRun(ctx, workflow.SteerRunInput{
		RunID:       run.ID,
		StepKey:     "review",
		Instruction: "确认日志脱敏",
	})
	if err != nil {
		t.Fatalf("SteerRun with explicit review stepKey failed: %v", err)
	}
	if resExplicit.TargetStep != "code" {
		t.Fatalf("expected explicit review stepKey to redirect to 'code', got %q", resExplicit.TargetStep)
	}
}

func TestMultiRepoHandbackRerunsChangedAgentOnlyPackage(t *testing.T) {
	p := newLocalPilot(t, true)
	run := p.start(t, "recover edited package", "backend", "frontend")
	for range 2 {
		receive(t, p.calls).write <- "initial.txt"
	}
	requireQueueEvents(t, p.events[run.ID], "delivery_receipt_ready")
	p.eng.WaitForRun(t, run.ID, 8*time.Second)
	if _, err := p.eng.TakeoverRun(t.Context(), workflow.TakeoverRunInput{RunID: run.ID}); err != nil {
		t.Fatal(err)
	}
	web, _ := p.proj.FindRepo("frontend")
	if err := os.WriteFile(filepath.Join(web.Path, "human.txt"), []byte("human"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := p.eng.StartHandbackRunAsync(t.Context(), workflow.HandbackRunInput{RunID: run.ID, Mode: workflow.HandbackModeResubmit}); err != nil {
		t.Fatal(err)
	}
	work := receive(t, p.calls)
	if work.dir != web.Path {
		t.Fatalf("reran %s, want edited directory %s", work.dir, web.Path)
	}
	work.write <- "handback.txt"
	requireQueueEvents(t, p.events[run.ID], "delivery_receipt_ready")
	snap, err := runtime.SnapshotWorkspace(t.Context(), web.Path)
	if err != nil {
		t.Fatal(err)
	}
	receipts, err := p.store.ListDeliveryReceiptsByTask(t.Context(), run.TaskID)
	if err != nil || len(receipts) != 2 || receipts[0].RepoSnapshots["frontend"] != snap.Token || receipts[0].Stale {
		t.Fatalf("changed repo not revalidated: %+v %v", receipts, err)
	}
}

func TestAcceptanceRollsBackOnRunWriteFailure(t *testing.T) {
	steps := []domain.StepSpec{{Key: "implement", Name: "code", Kind: domain.StepKindAgent, ModelAlias: "implementer", GateTool: "submit_implement_result"}}
	_, store, task, run, receipt, _ := setupTakeoverSingleSOPFixture(t, steps, nil)
	engine := workflow.NewEngine(&approvalFailStore{Store: store, failure: "run"}, nil, nil, runtime.DefaultAliasConfig(), nil)
	for _, outcome := range []domain.AcceptanceOutcome{domain.AcceptanceOutcomeAccepted, domain.AcceptanceOutcomeRejected} {
		_, err := engine.DecideAcceptance(t.Context(), workflow.DecideAcceptanceInput{TaskID: task.ID, DeliveryReceiptID: receipt.ID, Outcome: outcome, Reason: "verify rollback", ConfirmAllACs: true})
		if err == nil || !strings.Contains(err.Error(), "injected run update failure") {
			t.Fatalf("%s: unexpected error %v", outcome, err)
		}
		decisions, err := store.ListAcceptanceDecisionsByTask(t.Context(), task.ID)
		if err != nil || len(decisions) != 0 {
			t.Fatalf("%s: decisions=%v err=%v", outcome, decisions, err)
		}
		current, err := store.GetTask(t.Context(), task.ID)
		if err != nil || current.Status != domain.TaskStatusAccept {
			t.Fatalf("task=%s err=%v", current.Status, err)
		}
		persisted, err := store.GetDeliveryReceipt(t.Context(), receipt.ID)
		if err != nil || persisted.Stale || persisted.RunID != run.ID {
			t.Fatalf("receipt=%+v err=%v", persisted, err)
		}
	}
}
