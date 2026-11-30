package postgres_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
)

func TestPostgresConcurrentWrites(t *testing.T) {
	ctx := context.Background()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	proj := domain.Project{
		ID:                "proj-conc",
		Name:              "ConcurrentPostgres",
		RepoPath:          t.TempDir(),
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	task := domain.Task{
		ID:               "task-conc",
		ProjectID:        proj.ID,
		Title:            "Concurrent Writes",
		AgreementVersion: 1,
		Agreement:        domain.WorkAgreement{Version: 1, UpdatedAt: now},
		Status:           domain.TaskStatusImplementing,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := store.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	tpl := domain.StandardDeliveryTemplate()
	flow, _ := domain.DeliveryFlowByID(domain.TemplateIDStandardDelivery)
	run := domain.Run{
		ID:                 "run-conc",
		TaskID:             task.ID,
		ProjectID:          proj.ID,
		WorkflowTemplateID: tpl.ID,
		TemplateSnapshot:   tpl,
		FlowSnapshot:       &flow,
		WorkspacePath:      proj.RepoPath,
		Status:             domain.RunStatusRunning,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := store.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	act := domain.NodeActivation{
		ID:            "act-conc",
		RunID:         run.ID,
		NodeKey:       string(domain.StageImplement),
		StageKey:      domain.StageImplement,
		BranchKey:     "main",
		WorkspacePath: proj.RepoPath,
		Round:         1,
		Status:        domain.NodeStatusRunning,
		TriggeredBy:   "edge",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := store.CreateNodeActivation(ctx, act); err != nil {
		t.Fatal(err)
	}

	const workers = 8
	const eventsPerWorker = 10

	// Pre-create one StagePlanNode per worker so each worker concurrently updates its own plan node row,
	// inserts attempts, and appends attempt events at the same time across pooled PostgreSQL connections.
	planNodes := make([]domain.StagePlanNode, workers)
	for i := 0; i < workers; i++ {
		pn := domain.StagePlanNode{
			ID:           fmt.Sprintf("pn-conc-%d", i),
			ActivationID: act.ID,
			RunID:        run.ID,
			StageKey:     domain.StageImplement,
			NodeKey:      fmt.Sprintf("pkg-%d", i),
			Spec:         domain.PlanNodeSpec{ID: fmt.Sprintf("pkg-%d", i), Title: fmt.Sprintf("Pkg %d", i), SOPKey: "default"},
			BatchIndex:   0,
			Status:       domain.PlanNodeStatusPending,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := store.CreateStagePlanNode(ctx, pn); err != nil {
			t.Fatal(err)
		}
		planNodes[i] = pn
	}

	startGate := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers*eventsPerWorker)

	for w := 0; w < workers; w++ {
		w := w
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startGate
			pn := planNodes[w]
			pn.Status = domain.PlanNodeStatusRunning
			pn.UpdatedAt = time.Now().UTC()
			if err := store.UpdateStagePlanNode(ctx, pn); err != nil {
				errs <- fmt.Errorf("worker %d update running: %w", w, err)
				return
			}

			att := domain.NodeAttempt{
				ID:               fmt.Sprintf("att-conc-%d", w),
				ActivationID:     act.ID,
				RunID:            run.ID,
				TaskID:           task.ID,
				NodeKey:          "implement",
				StageKey:         domain.StageImplement,
				PlanNodeID:       pn.ID,
				StepKey:          "implement",
				StepKind:         domain.StepKindAgent,
				AttemptNumber:    1,
				AgreementVersion: 1,
				ModelAlias:       "implementer",
				Status:           domain.NodeStatusRunning,
				StartedAt:        time.Now().UTC(),
			}
			if err := store.CreateNodeAttempt(ctx, att); err != nil {
				errs <- fmt.Errorf("worker %d create attempt: %w", w, err)
				return
			}

			for seq := 1; seq <= eventsPerWorker; seq++ {
				ev := domain.AttemptEvent{
					ID:          fmt.Sprintf("ev-%d-%d", w, seq),
					AttemptID:   att.ID,
					RunID:       run.ID,
					Seq:         int64(w*100 + seq),
					Type:        domain.EventTypeSystem,
					PayloadJSON: fmt.Sprintf(`{"worker":%d,"seq":%d}`, w, seq),
					CreatedAt:   time.Now().UTC(),
				}
				if err := store.AppendAttemptEvent(ctx, ev); err != nil {
					errs <- fmt.Errorf("worker %d append event %d: %w", w, seq, err)
					return
				}
			}

			doneAt := time.Now().UTC()
			pn.Status = domain.PlanNodeStatusSucceeded
			pn.PassCount = 1
			pn.FinishedAt = &doneAt
			pn.UpdatedAt = doneAt
			if err := store.UpdateStagePlanNode(ctx, pn); err != nil {
				errs <- fmt.Errorf("worker %d update succeeded: %w", w, err)
			}
		}()
	}

	close(startGate)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatal(err)
	}

	listedPNs, err := store.ListStagePlanNodes(ctx, act.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(listedPNs) != workers {
		t.Fatalf("expected %d plan nodes, got %d", workers, len(listedPNs))
	}
	for _, pn := range listedPNs {
		if pn.Status != domain.PlanNodeStatusSucceeded {
			t.Fatalf("expected plan node %s succeeded, got %s", pn.NodeKey, pn.Status)
		}
	}

	atts, err := store.ListNodeAttempts(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(atts) != workers {
		t.Fatalf("expected %d attempts, got %d", workers, len(atts))
	}

	evs, err := store.ListRunEvents(ctx, run.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != workers*eventsPerWorker {
		t.Fatalf("expected %d events, got %d", workers*eventsPerWorker, len(evs))
	}
}
