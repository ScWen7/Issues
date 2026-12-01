package httpapi_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/httpapi"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

type runRefreshStore struct {
	repo.Store
	eventReads int
}

func (s *runRefreshStore) ListRunEvents(ctx context.Context, runID string, afterSeq int64) ([]domain.AttemptEvent, error) {
	s.eventReads++
	return s.Store.ListRunEvents(ctx, runID, afterSeq)
}

func TestRunRefreshOmitsHistoryAndRunningWorkspaceInspection(t *testing.T) {
	ctx := t.Context()
	store := &runRefreshStore{Store: pgtest.Open(t)}
	k := knowledge.NewService(store)
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, k, runtime.DefaultAliasConfig(), nil)
	project := domain.Project{ID: "refresh", Name: "refresh", DefaultWorkflowID: domain.TemplateIDStandardDelivery, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := store.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: project.ID, Title: "refresh", BusinessSymptom: "refresh"})
	if err != nil {
		t.Fatal(err)
	}
	run := created.Run
	run.Status = domain.RunStatusRunning
	if err := store.UpdateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	server := httpapi.NewServer(store, engine, k, nil)
	get := func(query string) map[string]json.RawMessage {
		t.Helper()
		response := httptest.NewRecorder()
		server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/runs/"+run.ID+query, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET run returned %d: %s", response.Code, response.Body)
		}
		var result map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	workbench := get("?view=workbench")
	if _, exists := workbench["events"]; exists || store.eventReads != 0 {
		t.Fatal("opening workbench read full event history")
	}
	if string(workbench["eventCursor"]) != `""` {
		t.Fatalf("expected empty cursor for a new run, got %s", workbench["eventCursor"])
	}
	light := get("?includeEvents=false")
	if _, exists := light["events"]; exists || store.eventReads != 0 {
		t.Fatal("incremental refresh queried or returned event history")
	}
	if _, exists := light["workspaceState"]; exists {
		t.Fatal("running incremental refresh included live workspace inspection")
	}
	if _, exists := light["progress"]; !exists {
		t.Fatal("incremental refresh omitted current progress")
	}
	full := get("")
	if _, exists := full["events"]; !exists || store.eventReads != 1 {
		t.Fatal("full run API no longer returns historical events")
	}
	if _, exists := full["workspaceState"]; !exists {
		t.Fatal("full run API omitted live workspace inspection")
	}
	run.Status = domain.RunStatusFailed
	if err := store.UpdateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if _, exists := get("?view=workbench")["workspaceState"]; exists {
		t.Fatal("opening a settled run inspected the workspace")
	}
	finished := get("?includeEvents=false")
	if _, exists := finished["workspaceState"]; !exists {
		t.Fatal("settled incremental refresh omitted live workspace inspection")
	}
}

type runReplayStore struct {
	repo.Store
	history  []domain.AttemptEvent
	afterSeq int64
	onRead   func()
}

func (s *runReplayStore) ListRunEvents(_ context.Context, _ string, afterSeq int64) ([]domain.AttemptEvent, error) {
	s.afterSeq = afterSeq
	if s.onRead != nil {
		s.onRead()
	}
	return s.history, nil
}

func (s *runReplayStore) ListRunEventsAfterID(ctx context.Context, runID, afterID string) ([]domain.AttemptEvent, error) {
	events, err := s.ListRunEvents(ctx, runID, 0)
	for i, ev := range events {
		if ev.ID == afterID {
			return events[i+1:], err
		}
	}
	return events, err
}

func TestRunSSEUUIDCursorSurvivesSequenceResetAndSubscribesBeforeReplay(t *testing.T) {
	for _, header := range []bool{false, true} {
		t.Run(fmt.Sprintf("last-event-header=%t", header), func(t *testing.T) {
			base := pgtest.Open(t)
			hub := workflow.NewEventHub()
			now := time.Now().Truncate(time.Microsecond)
			cursor := domain.AttemptEvent{CreatedAt: now, ID: uuid.NewString(), RunID: "run", Seq: 80, Type: domain.EventTypeSystem, PayloadJSON: "{}"}
			newEvent := domain.AttemptEvent{CreatedAt: now.Add(time.Second), ID: uuid.NewString(), RunID: "run", Seq: 1, Type: domain.EventTypeSystem, PayloadJSON: "{}"}
			liveEvent := domain.AttemptEvent{CreatedAt: now.Add(-time.Second), ID: uuid.NewString(), RunID: "run", Seq: 2, Type: domain.EventTypeSystem, PayloadJSON: "{}"}
			store := &runReplayStore{Store: base, history: []domain.AttemptEvent{cursor, newEvent}}
			store.onRead = func() {
				hub.Publish(newEvent)  // The browser deduplicates subscription overlap by event ID.
				hub.Publish(liveEvent) // Created earlier, committed during replay, and must survive.
			}
			k := knowledge.NewService(store)
			engine := workflow.NewEngine(store, &runtime.MockExecutor{}, k, runtime.DefaultAliasConfig(), hub)
			server := httptest.NewServer(httpapi.NewServer(store, engine, k, nil))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			request, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/runs/run/events?afterEventId="+cursor.ID, nil)
			if header {
				request.URL.RawQuery = "afterEventId=" + uuid.NewString()
				request.Header.Set("Last-Event-ID", cursor.ID)
			}
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			scanner := bufio.NewScanner(response.Body)
			var ids []string
			for scanner.Scan() {
				if strings.HasPrefix(scanner.Text(), "id: ") {
					ids = append(ids, strings.TrimPrefix(scanner.Text(), "id: "))
					if len(ids) == 3 {
						break
					}
				}
			}
			if !slices.Equal(ids, []string{newEvent.ID, newEvent.ID, liveEvent.ID}) || store.afterSeq != 0 {
				t.Fatalf("expected replay overlap and out-of-order live events, ids=%v afterSeq=%d", ids, store.afterSeq)
			}
		})
	}
}

func TestRunEventUUIDCursorQuerySurvivesRestartAndStaysWithinRun(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	k := knowledge.NewService(store)
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, k, runtime.DefaultAliasConfig(), nil)
	project := domain.Project{ID: "cursor-query", Name: "cursor-query", DefaultWorkflowID: domain.TemplateIDStandardDelivery, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := store.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: project.ID, Title: "cursor", BusinessSymptom: "cursor"})
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := engine.AdvanceRun(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID})
	if err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(time.Hour)
	cursor := domain.AttemptEvent{ID: uuid.NewString(), RunID: created.Run.ID, AttemptID: attempt.ID, Seq: 100, CreatedAt: stamp, Type: domain.EventTypeSystem, PayloadJSON: "{}"}
	after := cursor
	after.ID, after.Seq, after.CreatedAt = uuid.NewString(), 1, stamp.Add(time.Second)
	for _, event := range []domain.AttemptEvent{cursor, after} {
		if err := store.AppendAttemptEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	history, err := store.ListAttemptEvents(ctx, attempt.ID, 0)
	if err != nil || len(history) < 2 || history[len(history)-2].ID != cursor.ID || history[len(history)-1].ID != after.ID {
		t.Fatalf("step history lost its chronological order across sequence reset: %v", err)
	}
	latest, err := store.LatestRunEventID(ctx, created.Run.ID)
	if err != nil || latest != after.ID {
		t.Fatalf("expected workbench cursor after sequence reset %s, got %s: %v", after.ID, latest, err)
	}
	events, err := store.ListRunEventsAfterID(ctx, created.Run.ID, cursor.ID)
	if err != nil || len(events) != 1 || events[0].ID != after.ID {
		t.Fatalf("UUID query lost lower sequence event after restart: %+v %v", events, err)
	}
	all, err := store.ListRunEvents(ctx, created.Run.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := store.ListRunEventsAfterID(ctx, created.Run.ID, uuid.NewString())
	if err != nil || len(replayed) != len(all) {
		t.Fatalf("missing cursor must replay current run: got %d want %d: %v", len(replayed), len(all), err)
	}
	foreign, err := store.ListRunEventsAfterID(ctx, "another-run", cursor.ID)
	if err != nil || len(foreign) != 0 {
		t.Fatalf("cursor leaked another run: %+v %v", foreign, err)
	}
}

func TestRunEventSubscriberReconnectsOnOverflow(t *testing.T) {
	hub := workflow.NewEventHub()
	ch, closeSubscription := hub.Subscribe("run")
	defer closeSubscription()
	for i := 0; i <= cap(ch); i++ {
		hub.Publish(domain.AttemptEvent{RunID: "run", Seq: int64(i + 1)})
	}
	for i := 0; i < cap(ch); i++ {
		if ev := <-ch; ev.Seq != int64(i+1) {
			t.Fatalf("unexpected event sequence %d", ev.Seq)
		}
	}
	select {
	case _, open := <-ch:
		if open {
			t.Fatal("expected slow subscriber to reconnect")
		}
	default:
		t.Fatal("subscriber silently lost a persisted event")
	}
}
