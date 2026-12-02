package chat_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/chat"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/repo/postgres"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

func chatFixture(t *testing.T, exec runtime.AgentExecutor) (*chat.Service, *postgres.Store, domain.ChatSession) {
	t.Helper()
	store := pgtest.Open(t)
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

func TestChatStopAllAndDeleteWaitForFinalWrites(t *testing.T) {
	for _, mode := range []string{"stop-all", "delete"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			started, cancelled := make(chan bool, 2), make(chan bool, 2)
			drain := make(chan struct{})
			exec := &runtime.MockExecutor{Handler: func(ctx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
				started <- true
				<-ctx.Done()
				cancelled <- true
				<-drain
				return runtime.ExecuteResult{}, ctx.Err()
			}}
			svc, store, session := chatFixture(t, exec)
			sessions := []domain.ChatSession{session}
			if mode == "stop-all" {
				other, err := svc.CreateSession(ctx, session.ProjectID, "second", "", "")
				if err != nil {
					t.Fatal(err)
				}
				sessions = append(sessions, other)
			}
			for _, sess := range sessions {
				_, err := svc.SendMessage(ctx, chat.SendMessageInput{SessionID: sess.ID, Provider: "mock", Content: "message", Async: true})
				if err != nil {
					t.Fatal(err)
				}
				awaitChat(t, started)
			}
			done := make(chan error, 1)
			go func() {
				if mode == "delete" {
					done <- svc.DeleteSession(ctx, session.ID)
					return
				}
				svc.StopAllSessions(4 * time.Second)
				done <- nil
			}()
			for range sessions {
				awaitChat(t, cancelled)
			}
			select {
			case err := <-done:
				t.Fatalf("returned before final writes: %v", err)
			default:
			}
			if mode == "delete" {
				if _, err := store.GetChatSession(ctx, session.ID); err != nil {
					t.Fatal("deleted before drain", err)
				}
				if _, err := svc.SendMessage(ctx, chat.SendMessageInput{SessionID: session.ID, Provider: "mock", Content: "second"}); !errors.Is(err, chat.ErrSessionBusy) {
					t.Fatalf("new turn while deleting: %v", err)
				}
			} else {
				bounded := make(chan bool, 1)
				go func() { svc.StopAllSessions(10 * time.Millisecond); bounded <- true }()
				awaitChat(t, bounded)
			}
			close(drain)
			if err := awaitChat(t, done); err != nil {
				t.Fatal(err)
			}
			for _, sess := range sessions {
				detail, err := svc.GetSessionDetail(ctx, sess.ID)
				if mode == "delete" {
					if !errors.Is(err, repo.ErrNotFound) {
						t.Fatalf("deleted session still readable: %v", err)
					}
				} else if err != nil || detail.Running || len(detail.Messages) != 2 || detail.Messages[1].Status != domain.ChatMessageFailed {
					t.Fatalf("incomplete drain: %+v %v", detail, err)
				}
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
