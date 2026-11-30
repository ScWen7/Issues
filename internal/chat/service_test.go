package chat_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/chat"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func TestChatReadOnlyProviderSafeResumeAndPromoteToTask(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "proj-chat",
		Name:              "ReportHub",
		RepoPath:          t.TempDir(),
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "fast",
		ModelAliases: map[string]domain.ModelSpec{
			"fast":          {Provider: "codebuddy", Model: "glm-5.3-flash"},
			"codex-clarify": {Provider: "codex", Model: "", SandboxMode: "read-only"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	var calls []runtime.ExecuteRequest
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			calls = append(calls, req)
			if req.GateTool == "" {
				if !req.ReadOnly {
					t.Errorf("expected chatbot turn to enforce ReadOnly=true")
				}
				return runtime.ExecuteResult{
					SessionID: "cli-sess-" + req.Model.Provider,
					RawOutput: "只读分析完成：" + req.Model.Provider,
				}, nil
			}
			return (&runtime.MockExecutor{}).Execute(ctx, req)
		},
	}

	kSvc := knowledge.NewService(store)
	engine := workflow.NewEngine(store, mockExec, kSvc, runtime.DefaultAliasConfig(), nil)
	chatSvc := chat.NewService(store, mockExec, engine, runtime.DefaultAliasConfig())

	sess, err := chatSvc.CreateSession(ctx, proj.ID, "", "fast", "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	// Turn 1 with codebuddy
	r1, err := chatSvc.SendMessage(ctx, chat.SendMessageInput{
		SessionID:  sess.ID,
		Content:    "分页查询接口在哪里定义的？",
		ModelAlias: "fast",
	})
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if r1.Session.CLIProvider != "codebuddy" || r1.Session.CLISessionID != "cli-sess-codebuddy" {
		t.Fatalf("expected persisted codebuddy session, got %+v", r1.Session)
	}

	// Turn 2 with same provider (codebuddy) -> MUST pass ResumeSession
	_, err = chatSvc.SendMessage(ctx, chat.SendMessageInput{
		SessionID:  sess.ID,
		Content:    "它如何处理空数组？",
		ModelAlias: "fast",
	})
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	if calls[1].ResumeSession != "cli-sess-codebuddy" {
		t.Fatalf("expected same-provider turn 2 to resume cli-sess-codebuddy, got %q", calls[1].ResumeSession)
	}

	// Turn 3 switches provider to codex -> MUST NOT leak codebuddy SessionID, MUST inject stored history!
	r3, err := chatSvc.SendMessage(ctx, chat.SendMessageInput{
		SessionID:  sess.ID,
		Content:    "换 Codex 帮我再确认一下边界风险",
		ModelAlias: "codex-clarify",
	})
	if err != nil {
		t.Fatalf("turn 3: %v", err)
	}
	if calls[2].ResumeSession != "" {
		t.Fatalf("expected provider switch to clear ResumeSession, got %q", calls[2].ResumeSession)
	}
	if !strings.Contains(calls[2].Prompt, "分页查询接口在哪里定义的") {
		t.Fatalf("expected provider switch to recover transcript in prompt, got: %s", calls[2].Prompt)
	}
	if r3.Session.CLIProvider != "codex" || r3.Session.CLISessionID != "cli-sess-codex" {
		t.Fatalf("expected updated codex provider/session, got %+v", r3.Session)
	}

	// 1-click PromoteToTask -> creates Task with project's default SOP + bi-directional links!
	created, updatedSess, err := chatSvc.PromoteToTask(ctx, sess.ID, "", "", false)
	if err != nil {
		t.Fatalf("promote to task: %v", err)
	}
	if updatedSess.PromotedTaskID != created.Task.ID {
		t.Fatalf("expected session.PromotedTaskID=%s, got %s", created.Task.ID, updatedSess.PromotedTaskID)
	}
	if created.Task.ExternalRef == nil || created.Task.ExternalRef.Adapter != "chat_session" || created.Task.ExternalRef.ExternalID != sess.ID {
		t.Fatalf("expected bi-directional ExternalRef back to chat session, got %+v", created.Task.ExternalRef)
	}
	if created.Run.WorkflowTemplateID != domain.TemplateIDStandardDelivery {
		t.Fatalf("expected project default workflow, got %s", created.Run.WorkflowTemplateID)
	}
	if !strings.Contains(created.Task.BusinessSymptom, "分页查询接口在哪里定义的") {
		t.Fatalf("expected promoted task to carry chat transcript, got: %s", created.Task.BusinessSymptom)
	}

	// Rename & Pin session without clobbering CLI credentials
	newTitle := "分页问题排查"
	pinned := true
	renamed, err := chatSvc.UpdateSession(ctx, sess.ID, &newTitle, &pinned, nil, nil)
	if err != nil || renamed.Title != newTitle || !renamed.Pinned || renamed.CLISessionID != "cli-sess-codex" {
		t.Fatalf("expected UpdateSession to keep CLI credentials, got %+v err=%v", renamed, err)
	}

	// Regenerate last assistant message starts fresh CLI session (no ResumeSession)
	regenMsg, err := chatSvc.RegenerateLastAssistant(ctx, chat.RegenerateInput{
		SessionID:  sess.ID,
		ModelAlias: "fast",
	})
	if err != nil || regenMsg.Status != domain.ChatMessageCompleted {
		t.Fatalf("regenerate failed: %+v err=%v", regenMsg, err)
	}
	if calls[len(calls)-1].ResumeSession != "" {
		t.Fatalf("expected regenerate to start a fresh CLI session, got resume=%q", calls[len(calls)-1].ResumeSession)
	}
}

func TestChatThinkingDeltasConcatenateAndCloseOnStdout(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "proj-think",
		Name:              "ThinkProj",
		RepoPath:          t.TempDir(),
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "fast",
		ModelAliases: map[string]domain.ModelSpec{
			"fast": {Provider: "codebuddy", Model: "glm-5.3-flash"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			if req.OnEvent != nil {
				req.OnEvent(runtime.StreamEvent{Type: domain.EventTypeThinking, Payload: map[string]any{"content": "Step "}})
				req.OnEvent(runtime.StreamEvent{Type: domain.EventTypeThinking, Payload: map[string]any{"content": "one "}})
				req.OnEvent(runtime.StreamEvent{Type: domain.EventTypeThinking, Payload: map[string]any{"content": "analysis."}})
				req.OnEvent(runtime.StreamEvent{Type: domain.EventTypeStdout, Payload: map[string]any{"content": "Done answer."}})
			}
			return runtime.ExecuteResult{SessionID: "s-think", RawOutput: "Done answer."}, nil
		},
	}

	kSvc := knowledge.NewService(store)
	engine := workflow.NewEngine(store, mockExec, kSvc, runtime.DefaultAliasConfig(), nil)
	chatSvc := chat.NewService(store, mockExec, engine, runtime.DefaultAliasConfig())

	sess, err := chatSvc.CreateSession(ctx, proj.ID, "", "fast", "")
	if err != nil {
		t.Fatal(err)
	}
	res, err := chatSvc.SendMessage(ctx, chat.SendMessageInput{
		SessionID:  sess.ID,
		Content:    "测试流式思考拼接",
		ModelAlias: "fast",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.AssistantMessage.Steps) != 1 {
		t.Fatalf("expected 1 coalesced thinking step, got %+v", res.AssistantMessage.Steps)
	}
	st := res.AssistantMessage.Steps[0]
	if st.Kind != "thinking" || st.Status != "done" || st.OutputSummary != "Step one analysis." {
		t.Fatalf("expected seamless concatenated thinking step with status=done, got %+v", st)
	}
}

func TestChatSameProviderModelChangeStartsFreshSession(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "proj-model-switch",
		Name:              "ModelSwitchProj",
		RepoPath:          t.TempDir(),
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "fast",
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
			return runtime.ExecuteResult{
				SessionID: "sess-" + req.Model.Model,
				RawOutput: "ok:" + req.Model.Model,
			}, nil
		},
	}

	kSvc := knowledge.NewService(store)
	engine := workflow.NewEngine(store, mockExec, kSvc, runtime.DefaultAliasConfig(), nil)
	chatSvc := chat.NewService(store, mockExec, engine, runtime.DefaultAliasConfig())

	sess, err := chatSvc.CreateSession(ctx, proj.ID, "", "fast", "")
	if err != nil {
		t.Fatal(err)
	}

	// Turn 1: codebuddy / glm-5.3-flash
	if _, err := chatSvc.SendMessage(ctx, chat.SendMessageInput{
		SessionID: sess.ID,
		Content:   "第一轮问题",
		Provider:  "codebuddy",
		Model:     "glm-5.3-flash",
	}); err != nil {
		t.Fatal(err)
	}

	// Turn 2: same provider, same model -> MUST resume prior session
	if _, err := chatSvc.SendMessage(ctx, chat.SendMessageInput{
		SessionID: sess.ID,
		Content:   "同模型第二轮",
		Provider:  "codebuddy",
		Model:     "glm-5.3-flash",
	}); err != nil {
		t.Fatal(err)
	}
	if calls[1].ResumeSession != "sess-glm-5.3-flash" {
		t.Fatalf("expected same provider+model to resume prior session, got %q", calls[1].ResumeSession)
	}

	// Turn 3: same provider (codebuddy), different model (hy4flash-free) -> MUST NOT reuse prior CLI session!
	if _, err := chatSvc.SendMessage(ctx, chat.SendMessageInput{
		SessionID: sess.ID,
		Content:   "切换同 CLI 新模型",
		Provider:  "codebuddy",
		Model:     "hy4flash-free",
	}); err != nil {
		t.Fatal(err)
	}
	if calls[2].Model.Model != "hy4flash-free" {
		t.Fatalf("expected model hy4flash-free, got %q", calls[2].Model.Model)
	}
	if calls[2].ResumeSession != "" {
		t.Fatalf("expected model switch under same provider to start fresh session, got %q", calls[2].ResumeSession)
	}
	if !strings.Contains(calls[2].Prompt, "第一轮问题") {
		t.Fatalf("expected fresh session prompt to carry prior history, got: %s", calls[2].Prompt)
	}
}

func TestChatAgentModelAliasResolutionAndProjectOverride(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	projGlobal := domain.Project{
		ID:                "proj-ag-global",
		Name:              "GlobalMappedProj",
		RepoPath:          t.TempDir(),
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	projOverride := domain.Project{
		ID:                "proj-ag-override",
		Name:              "OverrideProj",
		RepoPath:          t.TempDir(),
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		ModelAliases: map[string]domain.ModelSpec{
			"reviewer": {Provider: "codex", Model: "gpt-6.2-astra", ThinkingLevel: "high", PermissionMode: "acceptEdits"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	for _, p := range []domain.Project{projGlobal, projOverride} {
		if err := store.CreateProject(ctx, p); err != nil {
			t.Fatal(err)
		}
	}

	ag := domain.Agent{
		ID:                 "agent-alias-ro",
		Name:               "审查专家",
		ModelAlias:         "reviewer",
		SandboxMode:        "read-only",
		AllowPlatformTools: false,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := store.CreateAgent(ctx, ag); err != nil {
		t.Fatal(err)
	}

	var calls []runtime.ExecuteRequest
	mockExec := &runtime.MockExecutor{
		Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
			calls = append(calls, req)
			return runtime.ExecuteResult{SessionID: "sess-ag", RawOutput: "ok"}, nil
		},
	}

	globalCfg := runtime.DefaultAliasConfig()
	globalCfg.Aliases["reviewer"] = domain.ModelSpec{
		Provider:       "codebuddy",
		Model:          "deepseek-v4.1-flash",
		PermissionMode: "acceptEdits",
	}
	kSvc := knowledge.NewService(store)
	engine := workflow.NewEngine(store, mockExec, kSvc, globalCfg, nil)
	chatSvc := chat.NewService(store, mockExec, engine, globalCfg)

	// 1. Global alias resolution when project has no override
	sess1, err := chatSvc.CreateSession(ctx, projGlobal.ID, "", "", ag.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chatSvc.SendMessage(ctx, chat.SendMessageInput{
		SessionID: sess1.ID,
		Content:   "审查一下",
		AgentID:   ag.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].Model.Provider != "codebuddy" || calls[0].Model.Model != "deepseek-v4.1-flash" {
		t.Fatalf("expected global alias resolution for agent, got %+v", calls)
	}
	if calls[0].Model.SandboxMode != "read-only" || calls[0].Model.PermissionMode != "" {
		t.Fatalf("expected read-only agent sandbox & cleared acceptEdits, got %+v", calls[0].Model)
	}

	// 2. Project-level alias override wins for same abstract agent
	sess2, err := chatSvc.CreateSession(ctx, projOverride.ID, "", "", ag.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chatSvc.SendMessage(ctx, chat.SendMessageInput{
		SessionID: sess2.ID,
		Content:   "按项目覆盖审查一下",
		AgentID:   ag.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[1].Model.Provider != "codex" || calls[1].Model.Model != "gpt-6.2-astra" || calls[1].Model.ThinkingLevel != "high" {
		t.Fatalf("expected project alias override codex/gpt-6.2-astra/high, got %+v", calls[1].Model)
	}
}
