package domain

import "time"

// ChatSession stores a persistent Platform Copilot conversation scoped to a Project,
// optionally bound to a specific Agent and/or linked to a promoted SOP Task.
type ChatSession struct {
	ID             string    `json:"id"`
	ProjectID      string    `json:"projectId"`
	Title          string    `json:"title"`
	Pinned         bool      `json:"pinned"`
	AgentID        string    `json:"agentId,omitempty"`
	ModelAlias     string    `json:"modelAlias"`
	CLIProvider    string    `json:"cliProvider,omitempty"`
	CLISessionID   string    `json:"cliSessionId,omitempty"`
	PromotedTaskID string    `json:"promotedTaskId,omitempty"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// ChatMessageStatus represents the lifecycle state of a chat message turn.
type ChatMessageStatus string

const (
	ChatMessageRunning   ChatMessageStatus = "running"
	ChatMessageCompleted ChatMessageStatus = "completed"
	ChatMessageFailed    ChatMessageStatus = "failed"
)

// PlatformAction records a structured platform mutation or collaboration action executed by
// the Copilot via built-in MCP so the UI renders rich, clickable action cards that survive reloads.
type PlatformAction struct {
	ActionID   string `json:"actionId"`
	Status     string `json:"status"`     // completed | failed | pending_confirmation
	EntityType string `json:"entityType"` // project | agent | workflow | task | run | knowledge
	EntityID   string `json:"entityId,omitempty"`
	Title      string `json:"title"`
	Action     string `json:"action"` // create | update | delete | start | advance | return | inspect
	Summary    string `json:"summary,omitempty"`
	LinkTarget string `json:"linkTarget,omitempty"` // workflow:<id> | task:<id> | agent:<id> | project:<id> | knowledge:<id>
}

// ChatStep captures one structured thinking block or tool execution step inside an assistant message,
// persisted with the message so page reloads preserve the execution trace.
type ChatStep struct {
	ID            string          `json:"id"`
	Kind          string          `json:"kind"` // thinking | tool
	Tool          string          `json:"tool,omitempty"`
	CallID        string          `json:"callId,omitempty"`
	InputSummary  string          `json:"inputSummary,omitempty"`
	OutputSummary string          `json:"outputSummary,omitempty"`
	Status        string          `json:"status"` // running | done | error
	DurationMS    int64           `json:"durationMs,omitempty"`
	StartedAt     string          `json:"startedAt,omitempty"`
	Action        *PlatformAction `json:"action,omitempty"`
}

// ChatMessage stores one user or assistant message inside a ChatSession.
type ChatMessage struct {
	ID            string                `json:"id"`
	SessionID     string                `json:"sessionId"`
	Role          string                `json:"role"` // user | assistant | system
	Content       string                `json:"content"`
	WorkspacePath string                `json:"workspacePath,omitempty"`
	Steps         []ChatStep            `json:"steps,omitempty"`
	Usage         map[string]TokenUsage `json:"usage,omitempty"`
	ModelAlias    string                `json:"modelAlias,omitempty"`
	Provider      string                `json:"provider,omitempty"`
	Model         string                `json:"model,omitempty"`
	Status        ChatMessageStatus     `json:"status"`
	ErrorMessage  string                `json:"errorMessage,omitempty"`
	DurationMS    int64                 `json:"durationMs,omitempty"`
	Version       int                   `json:"version"`
	CreatedAt     time.Time             `json:"createdAt"`
}
