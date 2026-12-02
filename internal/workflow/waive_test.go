package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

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
