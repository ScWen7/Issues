package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// StreamEvent represents a live execution event emitted by a local agent CLI.
type StreamEvent struct {
	Type    domain.AttemptEventType
	Payload map[string]any
}

// StreamSink receives real-time streaming events during an agent execution.
type StreamSink func(StreamEvent)

// ExecuteRequest defines the isolated parameters for running a single node attempt.
type ExecuteRequest struct {
	AttemptID      string
	ProjectID      string
	WorkspacePath  string
	Model          domain.ModelSpec
	Prompt         string
	GateTool       string
	ReadOnly       bool
	NoCodeAccess   bool   // true for product-layer clarify: runs in an empty isolated dir with code/shell tools disabled
	SandboxKey     string // stable per-activation key so multi-turn NoCodeAccess resumes in the same empty sandbox dir
	ResumeSession  string
	MaxGateRetries int
	OnEvent        StreamSink
}

// ExecuteResult captures the CLI session, structured gate output, duration, usage, and status.
type ExecuteResult struct {
	SessionID      string
	GateSubmission *GateSubmission
	GateRetryCount int
	DurationMS     int64
	Usage          map[string]domain.TokenUsage
	RawOutput      string
}

// AgentExecutor abstracts local CLI providers (codebuddy, codex, mock) with
// zero host configuration mutation and built-in Gate MCP enforcement.
type AgentExecutor interface {
	Execute(ctx context.Context, req ExecuteRequest) (ExecuteResult, error)
}

// MockExecutor provides deterministic execution for unit tests and local dry-runs.
type MockExecutor struct {
	Handler func(ctx context.Context, req ExecuteRequest) (ExecuteResult, error)
}

// Execute invokes the custom Handler or synthesizes a passing GateSubmission.
func (m *MockExecutor) Execute(ctx context.Context, req ExecuteRequest) (ExecuteResult, error) {
	if req.OnEvent != nil {
		req.OnEvent(StreamEvent{
			Type: domain.EventTypeSystem,
			Payload: map[string]any{
				"message": fmt.Sprintf("mock executor started provider=%s model=%s gate=%s", req.Model.Provider, req.Model.Model, req.GateTool),
			},
		})
	}
	if m.Handler != nil {
		return m.Handler(ctx, req)
	}
	payload, _ := json.Marshal(map[string]any{
		"verdict": "pass",
		"summary": "mock execution succeeded",
	})
	sub := &GateSubmission{
		ToolName:    req.GateTool,
		Verdict:     "pass",
		Payload:     payload,
		SubmittedAt: time.Now().UTC(),
	}
	if req.OnEvent != nil {
		req.OnEvent(StreamEvent{
			Type: domain.EventTypeGateSubmit,
			Payload: map[string]any{
				"tool":    sub.ToolName,
				"verdict": sub.Verdict,
			},
		})
	}
	return ExecuteResult{
		SessionID:      "mock-session-" + req.AttemptID,
		GateSubmission: sub,
		RawOutput:      "mock execution succeeded",
	}, nil
}
