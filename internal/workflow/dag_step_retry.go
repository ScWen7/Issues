package workflow

import (
	"context"
	"fmt"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// The active DAG coordinator alone resets nodes and dispatches workers.
type dagStepRetry struct {
	input RetryStageStepInput
	reply chan error
}

type dagStepRetries struct {
	requests chan dagStepRetry
	done     chan struct{}
}

func (e *Engine) openDAGStepRetries(runID string) *dagStepRetries {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.openDAGStepRetriesLocked(runID)
}

func (e *Engine) openDAGStepRetriesLocked(runID string) *dagStepRetries {
	if e.dagStepRetries == nil {
		e.dagStepRetries = make(map[string]*dagStepRetries)
	}
	if existing := e.dagStepRetries[runID]; existing != nil {
		return existing
	}
	retries := &dagStepRetries{requests: make(chan dagStepRetry), done: make(chan struct{})}
	e.dagStepRetries[runID] = retries
	return retries
}

func (e *Engine) closeDAGStepRetries(runID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if retries := e.dagStepRetries[runID]; retries != nil {
		delete(e.dagStepRetries, runID)
		close(retries.done)
	}
}

func (e *Engine) submitParallelStepRetry(ctx context.Context, in RetryStageStepInput) error {
	e.mu.Lock()
	retries := e.dagStepRetries[in.RunID]
	e.mu.Unlock()
	if retries == nil {
		return ErrRunBusy
	}
	req := dagStepRetry{input: in, reply: make(chan error, 1)}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-retries.done:
		return ErrRunBusy
	case retries.requests <- req:
	}
	return <-req.reply
}

func (e *Engine) prepareParallelStepRetry(ctx context.Context, act domain.NodeActivation, in RetryStageStepInput, running map[string]domain.StagePlanNode) (RunStageInput, error) {
	nodes, err := e.store.ListStagePlanNodes(ctx, act.ID)
	if err != nil {
		return RunStageInput{}, err
	}
	for _, pn := range nodes {
		if pn.NodeKey != in.PlanNodeKey {
			continue
		}
		if pn.Status == domain.PlanNodeStatusRunning || pn.Status == domain.PlanNodeStatusPending {
			return RunStageInput{}, ErrRunBusy
		}
		if pn.Status != domain.PlanNodeStatusFailed || pn.ParentNodeKey != "" || pn.NodeKey == domain.SOPKeyFinalGate || pn.Spec.ForEach != nil || pn.Spec.Loop != nil || pn.Spec.EffectiveKind() != domain.PlanNodeKindSubSOP {
			return RunStageInput{}, fmt.Errorf("%w: 并行执行期间仅支持重试已失败的独立工作包步骤", ErrInvalidAdvance)
		}
		affected := computeAffectedPlanNodeKeys(nodes, []string{pn.NodeKey}, true)
		for key := range running {
			if affected[key] {
				return RunStageInput{}, ErrRunBusy
			}
		}
		return e.prepareRetryStageStepLocked(ctx, in)
	}
	return RunStageInput{}, fmt.Errorf("%w: 未找到工作包 %q", ErrInvalidAdvance, in.PlanNodeKey)
}
