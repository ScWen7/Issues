package workflow_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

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
