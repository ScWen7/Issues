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

// CopilotMCPConfig injects AgentPlatform's built-in Platform Copilot MCP server into a Chat turn,
// allowing the assistant to safely manage Projects, Agents, Project SOPs, Tasks, Runs, and Knowledge
// via the running server's loopback API with a per-turn ephemeral bearer token.
type CopilotMCPConfig struct {
	APIBaseURL string
	Token      string
	ProjectID  string
	SessionID  string
}

// ExecutionInjectionMeta carries step-level orchestration context for execution observability.
type ExecutionInjectionMeta struct {
	ResumedFromAttemptID  string `json:"resumedFromAttemptId,omitempty"`
	ResumedFromAttemptNum int    `json:"resumedFromAttemptNum,omitempty"`
	CarriedReworkCount    int    `json:"carriedReworkCount,omitempty"`
	StageKey              string `json:"stageKey,omitempty"`
	StepKey               string `json:"stepKey,omitempty"`
	StepName              string `json:"stepName,omitempty"`
	SOPKey                string `json:"sopKey,omitempty"`
	SOPName               string `json:"sopName,omitempty"`
	PlanNodeKey           string `json:"planNodeKey,omitempty"`
	PlanNodeTitle         string `json:"planNodeTitle,omitempty"`
	AgentID               string `json:"agentId,omitempty"`
	AgentName             string `json:"agentName,omitempty"`
	AgentRole             string `json:"agentRole,omitempty"`
	AgentSystemPrompt     string `json:"agentSystemPrompt,omitempty"`
	PromptTemplate        string `json:"promptTemplate,omitempty"`
	PromptOverride        string `json:"promptOverride,omitempty"`
}

// HarnessRuleInput describes one frozen Rule delivered into an execution attempt.
type HarnessRuleInput struct {
	AssetID        string   `json:"assetId"`
	VersionID      string   `json:"versionId"`
	VersionNo      int      `json:"versionNo"`
	Slug           string   `json:"slug"`
	Name           string   `json:"name"`
	ScopeProjectID string   `json:"scopeProjectId,omitempty"`
	ContentSHA256  string   `json:"contentSha256"`
	Body           string   `json:"body"`
	SourceLabels   []string `json:"sourceLabels,omitempty"`
	ReplacedSlugs  []string `json:"replacedSlugs,omitempty"`
}

// HarnessSkillInput describes one frozen Skill attached to an execution attempt.
type HarnessSkillInput struct {
	AssetID        string                    `json:"assetId"`
	VersionID      string                    `json:"versionId"`
	VersionNo      int                       `json:"versionNo"`
	Slug           string                    `json:"slug"`
	Name           string                    `json:"name"`
	Description    string                    `json:"description,omitempty"`
	ScopeProjectID string                    `json:"scopeProjectId,omitempty"`
	ContentSHA256  string                    `json:"contentSha256"`
	Mode           domain.HarnessBindingMode `json:"mode"`
	EntryBody      string                    `json:"entryBody,omitempty"`
	Files          []domain.HarnessFile      `json:"files,omitempty"`
	SourceLabels   []string                  `json:"sourceLabels,omitempty"`
	ReplacedSlugs  []string                  `json:"replacedSlugs,omitempty"`
}

// HarnessExecutionInput bundles frozen Harness Rules and Skills selected for one NodeAttempt.
type HarnessExecutionInput struct {
	SnapshotDigest string              `json:"snapshotDigest,omitempty"`
	Rules          []HarnessRuleInput  `json:"rules,omitempty"`
	Skills         []HarnessSkillInput `json:"skills,omitempty"`
}

// IsEmpty reports whether no Harness Rules or Skills are attached to this execution.
func (h *HarnessExecutionInput) IsEmpty() bool {
	return h == nil || (len(h.Rules) == 0 && len(h.Skills) == 0)
}

// PromptBreakdown measures the rendered sections of the first turn.
type PromptBreakdown struct {
	RulesChars           int `json:"rulesChars,omitempty"`
	PinnedSkillsChars    int `json:"pinnedSkillsChars,omitempty"`
	SkillCatalogChars    int `json:"skillCatalogChars,omitempty"`
	TaskContextChars     int `json:"taskContextChars,omitempty"`
	AgentPromptChars     int `json:"agentPromptChars,omitempty"`
	StageDisciplineChars int `json:"stageDisciplineChars,omitempty"`
	ReviewEvidenceChars  int `json:"reviewEvidenceChars,omitempty"`
	TotalChars           int `json:"totalChars,omitempty"`
	TotalBytes           int `json:"totalBytes,omitempty"`
}

// TaskContextSnapshot freezes the agreement and approved plan for one execution attempt.
type TaskContextSnapshot struct {
	TaskID           string                       `json:"taskId"`
	Title            string                       `json:"title"`
	AgreementVersion int                          `json:"agreementVersion"`
	Summary          string                       `json:"summary,omitempty"`
	BusinessSymptom  string                       `json:"businessSymptom,omitempty"`
	SpecMarkdown     string                       `json:"specMarkdown,omitempty"`
	UserStories      []string                     `json:"userStories,omitempty"`
	Scope            []string                     `json:"scope,omitempty"`
	OutOfScope       []string                     `json:"outOfScope,omitempty"`
	PlanMarkdown     string                       `json:"planMarkdown,omitempty"`
	PlanNodeKey      string                       `json:"planNodeKey,omitempty"`
	AssignedACIDs    []string                     `json:"assignedAcIds,omitempty"`
	ACs              []domain.AcceptanceCriterion `json:"acs,omitempty"`
	Decisions        []domain.DecisionRecord      `json:"decisions,omitempty"`
}

// ExecuteRequest defines the isolated parameters for running a single node attempt.
type ExecuteRequest struct {
	TaskContext       *TaskContextSnapshot
	AttemptTimeout    time.Duration
	IdleTimeout       time.Duration
	ToolIdleTimeout   time.Duration
	PromptBreakdown   *PromptBreakdown
	ResumeBreakdown   *PromptBreakdown // Sections of the optional compact ResumePrompt.
	Knowledge         *KnowledgeExecutionInput
	AttemptID         string
	ProjectID         string
	WorkspacePath     string
	Model             domain.ModelSpec
	Prompt            string
	ResumePrompt      string // Optional first turn when resuming; fresh sessions always receive Prompt.
	GateTool          string
	PlanCatalogJSON   []byte
	ReviewContextJSON []byte
	CopilotMCP        *CopilotMCPConfig
	InjectionMeta     *ExecutionInjectionMeta
	Harness           *HarnessExecutionInput
	ReadOnly          bool
	NoCodeAccess      bool   // true for product-layer clarify: runs in an empty isolated dir with code/shell tools disabled
	SandboxKey        string // stable per-activation key so multi-turn NoCodeAccess resumes in the same empty sandbox dir
	ResumeSession     string
	MaxGateRetries    int
	OnEvent           StreamSink `json:"-"`
	RunnerID          string     `json:"runnerId,omitempty"`
	PreferredMemberID string     `json:"preferredMemberId,omitempty"`
}

// ExecuteResult captures the CLI session, structured gate output, duration, usage, and status.
type ExecuteResult struct {
	KnowledgeEvents []KnowledgeReceiptEvent
	SessionID       string
	GateSubmission  *GateSubmission
	GateRetryCount  int
	DurationMS      int64
	Usage           map[string]domain.TokenUsage
	RawOutput       string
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
	hasHarness, hChannel, hErr := PrepareHarnessExecution(req.OnEvent, req.Model.Provider, &req)
	if hErr != nil {
		return ExecuteResult{}, hErr
	}
	if m.Handler != nil {
		res, err := m.Handler(ctx, req)
		if hasHarness {
			errMsg := ""
			if err != nil {
				errMsg = err.Error()
			}
			EmitHarnessDeliveryOutcome(req.OnEvent, req.Harness, hChannel, err == nil, req.ResumeSession != "", errMsg, nil)
		}
		return res, err
	}
	if hasHarness {
		EmitHarnessDeliveryOutcome(req.OnEvent, req.Harness, hChannel, true, req.ResumeSession != "", "", nil)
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
