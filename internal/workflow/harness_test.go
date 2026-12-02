package workflow_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/harness"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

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
