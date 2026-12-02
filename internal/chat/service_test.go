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
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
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

func chatFixture(t *testing.T, exec runtime.AgentExecutor) (*chat.Service, *postgres.Store, domain.ChatSession) {
	t.Helper()
	return chatFixtureWithStore(t, pgtest.Open(t), exec)
}

func chatFixtureWithStore(t *testing.T, store *postgres.Store, exec runtime.AgentExecutor) (*chat.Service, *postgres.Store, domain.ChatSession) {
	t.Helper()
	now := time.Now().UTC()
	proj := domain.Project{ID: "p", Name: "Project", RepoPath: t.TempDir(),
		DefaultWorkflowID: domain.TemplateIDStandardDelivery, DefaultModelAlias: "fast", CreatedAt: now, UpdatedAt: now}
	if err := store.CreateProject(t.Context(), proj); err != nil {
		t.Fatal(err)
	}
	svc := chat.NewService(store, exec, nil, runtime.DefaultAliasConfig())
	session, err := svc.CreateSession(t.Context(), proj.ID, "chat", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return svc, store, session
}

func awaitChat[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("chat lifecycle operation timed out")
		var zero T
		return zero
	}
}

func TestChatStopSynchronousTurns(t *testing.T) {
	for _, mode := range []string{"send", "regenerate"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			started := make(chan string, 1)
			blocking := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
				started <- req.WorkspacePath
				<-ctx.Done()
				return runtime.ExecuteResult{}, ctx.Err()
			}}
			svc, store, session := chatFixture(t, blocking)
			proj, err := store.GetProject(ctx, session.ProjectID)
			if err != nil {
				t.Fatal(err)
			}
			workspace := proj.RepoPath
			if mode == "regenerate" {
				original := chat.NewService(store, &runtime.MockExecutor{Handler: func(context.Context, runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
					return runtime.ExecuteResult{RawOutput: "original answer"}, nil
				}}, nil, runtime.DefaultAliasConfig())
				if _, err := original.SendMessage(ctx, chat.SendMessageInput{SessionID: session.ID, Content: "message", Provider: "mock", WorkspacePath: workspace}); err != nil {
					t.Fatal(err)
				}
			}
			finished := make(chan domain.ChatMessage, 1)
			go func() {
				var msg domain.ChatMessage
				var err error
				if mode == "regenerate" {
					msg, err = svc.RegenerateLastAssistant(ctx, chat.RegenerateInput{SessionID: session.ID, Provider: "mock"})
				} else {
					var result chat.SendMessageResult
					result, err = svc.SendMessage(ctx, chat.SendMessageInput{SessionID: session.ID, Content: "message", Provider: "mock", WorkspacePath: workspace})
					msg = result.AssistantMessage
				}
				if err != nil {
					t.Errorf("start turn: %v", err)
				}
				finished <- msg
			}()
			if got := awaitChat(t, started); got != workspace {
				t.Errorf("workspace = %q, want %q", got, workspace)
			}
			if !svc.StopSession(session.ID) {
				t.Fatal("no cancellable turn")
			}
			msg := awaitChat(t, finished)
			if mode == "send" && (msg.Status != domain.ChatMessageFailed || msg.ErrorMessage == "") {
				t.Errorf("stopped send: %+v", msg)
			}
			if mode == "regenerate" && (msg.Status != domain.ChatMessageCompleted || msg.Content != "original answer") {
				t.Errorf("reply lost: %+v", msg)
			}
			detail, err := svc.GetSessionDetail(ctx, session.ID)
			if err != nil || detail.Running || len(detail.Messages) != 2 || detail.Messages[1].Version != msg.Version {
				t.Fatalf("turn not finalized: %+v %v", detail, err)
			}
		})
	}
}

func TestChatReconcileOrphanedMessages(t *testing.T) {
	ctx := t.Context()
	svc, store, session := chatFixture(t, nil)
	second, err := svc.CreateSession(ctx, session.ProjectID, "second", "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, sess := range []domain.ChatSession{session, second} {
		for _, status := range []domain.ChatMessageStatus{domain.ChatMessageRunning, domain.ChatMessageCompleted} {
			msg := domain.ChatMessage{ID: sess.ID + string(status), SessionID: sess.ID, Role: "assistant", Status: status,
				Content: "partial", Steps: []domain.ChatStep{{Kind: "tool", Status: "running"}}, Version: 3, CreatedAt: time.Now().UTC()}
			if err := store.CreateChatMessage(ctx, msg); err != nil {
				t.Fatal(err)
			}
		}
	}
	if n := svc.ReconcileOrphanedMessages(ctx); n != 2 {
		t.Fatalf("recovered %d messages", n)
	}
	if n := svc.ReconcileOrphanedMessages(ctx); n != 0 {
		t.Fatalf("recovered %d messages twice", n)
	}
	for _, sess := range []domain.ChatSession{session, second} {
		msgs, err := store.ListChatMessages(ctx, sess.ID)
		if err != nil || len(msgs) != 2 {
			t.Fatalf("reload: %+v %v", msgs, err)
		}
		for _, msg := range msgs {
			if msg.ID == sess.ID+"running" {
				if msg.Status != domain.ChatMessageFailed || msg.Content != "partial" || msg.Version != 4 || msg.Steps[0].Status != "error" || !strings.Contains(msg.ErrorMessage, "重启") {
					t.Errorf("orphan: %+v", msg)
				}
			} else if msg.Status != domain.ChatMessageCompleted || msg.Version != 3 {
				t.Errorf("completed message altered: %+v", msg)
			}
		}
	}
}
