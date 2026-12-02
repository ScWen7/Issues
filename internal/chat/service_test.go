package chat_test

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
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

type inspectChatBackend func(runtime.BackendExecOptions)

func (inspect inspectChatBackend) Execute(_ context.Context, _, _ string, opts runtime.BackendExecOptions) (*runtime.BackendSession, error) {
	inspect(opts)
	messages := make(chan runtime.BackendMessage)
	close(messages)
	result := make(chan runtime.BackendResult, 1)
	result <- runtime.BackendResult{Status: "completed", Output: "ok"}
	close(result)
	return &runtime.BackendSession{Messages: messages, Result: result}, nil
}

func TestChatWorkspaceIsolation(t *testing.T) {
	ctx := t.Context()
	foreign := t.TempDir()
	if err := exec.Command("git", "init", "--quiet", foreign).Run(); err != nil {
		t.Fatal(err)
	}
	t.Chdir(foreign)
	if err := os.WriteFile("AGENTS.md", []byte("foreign project instructions"), 0600); err != nil {
		t.Fatal(err)
	}
	var seen []string
	executor := runtime.NewGateEnforcingExecutor(inspectChatBackend(func(opts runtime.BackendExecOptions) {
		if opts.NoCodeAccess {
			files, err := os.ReadDir(opts.Cwd)
			if opts.Cwd == "" || opts.Cwd == foreign || err != nil || len(files) != 0 {
				t.Fatalf("expected empty sandbox, got %q: %v (%v)", opts.Cwd, files, err)
			}
			seen = append(seen, "sandbox")
		} else {
			seen = append(seen, opts.Cwd)
		}
	}), "")
	svc, store, sess := chatFixture(t, executor)
	proj, err := store.GetProject(ctx, sess.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	proj.RepoPath = ""
	if err := store.UpdateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	send := func(path string) error {
		reply, err := svc.SendMessage(ctx, chat.SendMessageInput{SessionID: sess.ID, Content: "inspect", Provider: "claude", WorkspacePath: path})
		if err == nil && reply.AssistantMessage.Status != domain.ChatMessageCompleted {
			t.Fatalf("turn failed: %s", reply.AssistantMessage.ErrorMessage)
		}
		return err
	}
	if err := send(""); err != nil || len(seen) != 1 || seen[0] != "sandbox" {
		t.Fatalf("unbound chat: %v, %v", seen, err)
	}
	if err := send(foreign); err == nil {
		t.Fatal("accepted foreign workspace")
	}
	if _, err := svc.RegenerateLastAssistant(ctx, chat.RegenerateInput{SessionID: sess.ID, WorkspacePath: foreign}); err == nil {
		t.Fatal("regenerated in foreign workspace")
	}
	bound, worktree := t.TempDir(), t.TempDir()
	proj.Repos = []domain.ProjectRepo{{Name: "backend", Path: bound}}
	if err := store.UpdateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTask(ctx, domain.Task{ID: "task", ProjectID: proj.ID}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRun(ctx, domain.Run{ID: "run", TaskID: "task", ProjectID: proj.ID, WorkflowTemplateID: domain.TemplateIDStandardDelivery, WorkspacePath: worktree}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{bound, worktree} {
		if err := send(path); err != nil || seen[len(seen)-1] != path {
			t.Fatalf("project workspace %q: %v, %v", path, seen, err)
		}
	}
}

func TestChatPromptAdvertisesOnlyMountedCopilot(t *testing.T) {
	var calls []runtime.ExecuteRequest
	svc, _, sess := chatFixture(t, &runtime.MockExecutor{Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		calls = append(calls, req)
		return runtime.ExecuteResult{RawOutput: "ok"}, nil
	}})
	svc.SetCopilotBridge("http://localhost", func(_, _ string) (string, func()) { return "test", func() {} })
	for _, provider := range []string{"claude", "http-llm"} {
		if _, err := svc.SendMessage(t.Context(), chat.SendMessageInput{SessionID: sess.ID, Content: "help", Provider: provider}); err != nil {
			t.Fatal(err)
		}
		req := calls[len(calls)-1]
		want := provider == "claude"
		if (req.CopilotMCP != nil) != want || strings.Contains(req.Prompt, "`task_create`") != want {
			t.Fatalf("tool availability mismatch for %s", provider)
		}
	}
}

func TestChatMessagePairRollsBackBeforeDispatch(t *testing.T) {
	ctx := t.Context()
	var calls atomic.Int32
	svc, store, sess := chatFixture(t, &runtime.MockExecutor{Handler: func(_ context.Context, _ runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		calls.Add(1)
		return runtime.ExecuteResult{RawOutput: "ok"}, nil
	}})
	if _, err := store.Pool().Exec(ctx, "ALTER TABLE chat_messages ADD CONSTRAINT fail_assistant CHECK (role <> 'assistant')"); err != nil {
		t.Fatal(err)
	}
	in := chat.SendMessageInput{SessionID: sess.ID, Content: "question", Provider: "mock", Async: true}
	if _, err := svc.SendMessage(ctx, in); err == nil {
		t.Fatal("expected assistant insert failure")
	}
	if rows, err := store.ListChatMessages(ctx, sess.ID); err != nil || len(rows) != 0 || calls.Load() != 0 {
		t.Fatalf("partial turn: %d messages, %d calls, %v", len(rows), calls.Load(), err)
	}
	if _, err := store.Pool().Exec(ctx, "ALTER TABLE chat_messages DROP CONSTRAINT fail_assistant"); err != nil {
		t.Fatal(err)
	}
	in.Async = false
	if _, err := svc.SendMessage(ctx, in); err != nil {
		t.Fatal(err)
	}
	if rows, err := store.ListChatMessages(ctx, sess.ID); err != nil || len(rows) != 2 || calls.Load() != 1 {
		t.Fatalf("retry: %d messages, %d calls, %v", len(rows), calls.Load(), err)
	}
}

func TestConcurrentChatPromotionDispatchesOnce(t *testing.T) {
	ctx := workflow.WithPreferredMemberID(t.Context(), "promoter")
	_, store, sess := chatFixture(t, nil)
	if err := store.CreateUser(ctx, domain.User{ID: "promoter", Username: "promoter", Role: domain.UserRoleMember, CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	started := make(chan string, 2)
	executor := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		calls.Add(1)
		started <- req.PreferredMemberID
		<-ctx.Done()
		return runtime.ExecuteResult{}, ctx.Err()
	}}
	aliases := runtime.DefaultAliasConfig()
	engine := workflow.NewEngine(store, executor, knowledge.NewService(store), aliases, nil)
	defer engine.StopAllRuns(5 * time.Second)
	svc := chat.NewService(store, executor, engine, aliases)
	type result struct {
		created workflow.CreateTaskResult
		err     error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			created, _, err := svc.PromoteToTask(ctx, sess.ID, "promoted", "", true)
			results <- result{created, err}
		}()
	}
	close(start)
	a, b := awaitChat(t, results), awaitChat(t, results)
	if a.err != nil || b.err != nil || a.created.Task.ID == "" || a.created.Task.ID != b.created.Task.ID || a.created.Run.ID != b.created.Run.ID {
		t.Fatalf("promotion mismatch: %s %s %v %v", a.created.Task.ID, b.created.Task.ID, a.err, b.err)
	}
	if id := awaitChat(t, started); id != "promoter" || a.created.Task.CreatedBy != id || a.created.Task.CurrentAssigneeID != id {
		t.Fatalf("promoted task creator=%q assignee=%q runner preference=%q", a.created.Task.CreatedBy, a.created.Task.CurrentAssigneeID, id)
	}
	tasks, err := store.ListTasks(ctx, sess.ProjectID)
	if err != nil || len(tasks) != 1 || calls.Load() != 1 {
		t.Fatalf("%d tasks, %d dispatches: %v", len(tasks), calls.Load(), err)
	}
}

func TestChatSnapshotCursorSeparatesSameVersionDeltas(t *testing.T) {
	ctx := t.Context()
	ready := make(chan func(runtime.StreamEvent), 1)
	end := make(chan struct{})
	executor := &runtime.MockExecutor{Handler: func(_ context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		ready <- req.OnEvent
		<-end
		return runtime.ExecuteResult{RawOutput: "first second"}, nil
	}}
	svc, store, sess := chatFixture(t, executor)
	events, unsubscribe := svc.Hub().Subscribe(sess.ID)
	defer unsubscribe()
	finished := make(chan error, 1)
	go func() {
		_, err := svc.SendMessage(ctx, chat.SendMessageInput{SessionID: sess.ID, Content: "stream", Provider: "mock"})
		finished <- err
	}()
	defer func() {
		close(end)
		if err := awaitChat(t, finished); err != nil {
			t.Error(err)
		}
	}()
	emit := awaitChat(t, ready)
	// Let the first delta trigger the regular 350ms database flush; the next delta shares its version.
	time.Sleep(360 * time.Millisecond)
	emit(runtime.StreamEvent{Type: domain.EventTypeStdout, Payload: map[string]any{"content": "first"}})
	rows, err := store.ListChatMessages(ctx, sess.ID)
	if err != nil || len(rows) != 2 || rows[1].Content != "first" {
		t.Fatalf("expected first delta persisted before snapshot: %+v, %v", rows, err)
	}
	snap, err := svc.GetSessionDetail(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	emit(runtime.StreamEvent{Type: domain.EventTypeStdout, Payload: map[string]any{"content": " second"}})
	a, b := awaitChat(t, events), awaitChat(t, events)
	if a.Version != b.Version || a.Seq == 0 || a.Seq != snap.SnapshotSeq || b.Seq <= snap.SnapshotSeq || snap.Messages[1].Content+b.Content != "first second" {
		t.Fatalf("snapshot %d: events %+v, %+v", snap.SnapshotSeq, a, b)
	}
}
