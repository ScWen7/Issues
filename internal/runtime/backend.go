package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// BackendExecOptions is the ultra-thin execution contract decoupled from any specific vendor package.
type BackendExecOptions struct {
	Cwd             string
	Model           string
	ResumeSessionID string
	McpConfig       json.RawMessage
	ExtraArgs       []string
	Env             map[string]string
	Timeout         time.Duration
}

// BackendMessage is a normalized streaming event emitted by an AgentBackend.
type BackendMessage struct {
	Type      string // text | thinking | tool-use | tool-result | status | error | log
	Content   string
	Tool      string
	CallID    string
	Input     map[string]any
	Output    string
	Status    string
	SessionID string
}

// BackendResult is the terminal outcome of one backend turn.
type BackendResult struct {
	Status     string
	Output     string
	Error      string
	DurationMs int64
	SessionID  string
	Usage      map[string]domain.TokenUsage
}

// BackendSession streams messages and delivers one terminal result.
type BackendSession struct {
	Messages <-chan BackendMessage
	Result   <-chan BackendResult
}

// AgentBackend is the thin abstraction over local coding-agent runtimes
// (implemented by MulticaAgentBackend wrapping multica/server/pkg/agent).
type AgentBackend interface {
	Execute(ctx context.Context, provider string, prompt string, opts BackendExecOptions) (*BackendSession, error)
}

// GateEnforcingExecutor wraps an AgentBackend to inject AgentPlatform's Built-in Gate MCP
// via ExecOptions.McpConfig, isolate per-attempt runtime config (zero host mutation),
// forward streaming events, and automatically resume the same CLI session via
// ExecOptions.ResumeSessionID if the model exits without invoking the required Gate tool.
type GateEnforcingExecutor struct {
	Backend        AgentBackend
	SelfBinaryPath string // path to `agentplatform` executable; defaults to os.Executable()
	DBPath         string // optional SQLite path forwarded to `gate-mcp` for on-demand knowledge lookup
}

// NewGateEnforcingExecutor creates an AgentExecutor backed by the given AgentBackend.
func NewGateEnforcingExecutor(backend AgentBackend, selfBinaryPath string) *GateEnforcingExecutor {
	return &GateEnforcingExecutor{
		Backend:        backend,
		SelfBinaryPath: selfBinaryPath,
	}
}

// Execute runs a node attempt with Built-in Gate MCP injection and same-session resume on missed gate.
func (e *GateEnforcingExecutor) Execute(ctx context.Context, req ExecuteRequest) (ExecuteResult, error) {
	if e.Backend == nil {
		return ExecuteResult{}, fmt.Errorf("agent backend is nil")
	}

	tmpDir, err := os.MkdirTemp("", "agentplatform-attempt-*")
	if err != nil {
		return ExecuteResult{}, fmt.Errorf("create attempt temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	var (
		gateOutPath string
		mcpConfig   json.RawMessage
	)
	if req.GateTool != "" {
		gateOutPath = filepath.Join(tmpDir, "gate-submission.json")
		selfBin := e.SelfBinaryPath
		if selfBin == "" {
			if exe, err := os.Executable(); err == nil {
				selfBin = exe
			} else {
				selfBin = "agentplatform"
			}
		}
		mcpConfig, err = buildGateMCPConfig(selfBin, req.GateTool, gateOutPath, e.DBPath, req.ProjectID)
		if err != nil {
			return ExecuteResult{}, fmt.Errorf("build gate mcp config: %w", err)
		}
	}

	env := make(map[string]string)
	if req.Model.Provider == "codex" && len(mcpConfig) > 0 {
		codexHome, err := prepareIsolatedCodexHome(tmpDir)
		if err != nil {
			return ExecuteResult{}, fmt.Errorf("prepare isolated codex home: %w", err)
		}
		env["CODEX_HOME"] = codexHome
	}

	cwd := req.WorkspacePath
	if req.NoCodeAccess {
		// Product-layer clarify runs in an isolated empty directory with zero repository access.
		// Using a stable per-activation sandbox dir lets CLI native --resume find the prior session cleanly.
		var emptyDir string
		if req.SandboxKey != "" {
			emptyDir = filepath.Join(os.TempDir(), "agentplatform-product-sandboxes", req.SandboxKey)
		} else {
			emptyDir = filepath.Join(tmpDir, "product-sandbox")
		}
		if mkErr := os.MkdirAll(emptyDir, 0o700); mkErr != nil {
			return ExecuteResult{}, fmt.Errorf("create product sandbox dir: %w", mkErr)
		}
		cwd = emptyDir
	}

	extraArgs := append([]string(nil), req.Model.ExtraArgs...)
	if req.NoCodeAccess {
		switch req.Model.Provider {
		case "codebuddy":
			// Block ALL file reading, searching, shell, and editing tools so product clarify stays purely business-focused.
			extraArgs = append(extraArgs,
				"--disallowedTools",
				"AskUserQuestion", "EnterPlanMode", "ExitPlanMode",
				"Edit", "Write", "MultiEdit", "NotebookEdit",
				"Read", "Glob", "Grep", "Bash", "LS",
			)
		case "codex":
			extraArgs = append(extraArgs, "-c", `sandbox_mode="read-only"`)
		}
	} else if req.ReadOnly {
		switch req.Model.Provider {
		case "codebuddy":
			// Preserve multica's headless disallowedTools and also block all file-editing tools
			// so plan/review strictly never mutate the target repository.
			extraArgs = append(extraArgs,
				"--disallowedTools",
				"AskUserQuestion", "EnterPlanMode", "ExitPlanMode",
				"Edit", "Write", "MultiEdit", "NotebookEdit",
			)
		case "codex":
			extraArgs = append(extraArgs, "-c", `sandbox_mode="read-only"`)
		}
	}

	maxRetries := req.MaxGateRetries
	if maxRetries < 0 {
		maxRetries = 0
	}

	sessionID := req.ResumeSession
	prompt := req.Prompt
	var (
		lastOutput    string
		totalDuration int64
		totalUsage    map[string]domain.TokenUsage
	)

	if req.OnEvent != nil {
		modelDisplay := req.Model.Model
		if modelDisplay == "" {
			modelDisplay = "(CLI 默认)"
		}
		req.OnEvent(StreamEvent{
			Type: domain.EventTypeSystem,
			Payload: map[string]any{
				"message":  fmt.Sprintf("正在启动本机 %s（模型：%s，只读=%v）", req.Model.Provider, modelDisplay, req.ReadOnly),
				"provider": req.Model.Provider,
				"model":    modelDisplay,
				"readOnly": req.ReadOnly,
				"gateTool": req.GateTool,
			},
		})
	}

	retriedFreshSession := false
	for turn := 0; turn <= maxRetries; turn++ {
		if turn > 0 {
			if req.OnEvent != nil {
				req.OnEvent(StreamEvent{
					Type: domain.EventTypeGateRetry,
					Payload: map[string]any{
						"retry":     turn,
						"sessionId": sessionID,
						"gateTool":  req.GateTool,
						"reason":    "模型未调用内置 Gate MCP 工具，自动复用原会话续跑追讨",
					},
				})
			}
			prompt = fmt.Sprintf(
				"你上一轮尚未调用内置 Gate MCP 工具 `%s` 提交结构化结果。请立即调用 `%s` 提交完整的结构化结果，不要只回复纯文本。",
				req.GateTool, req.GateTool,
			)
		}

		usedResume := turn == 0 && sessionID != ""
		turnStart := time.Now()
		sess, err := e.Backend.Execute(ctx, req.Model.Provider, prompt, BackendExecOptions{
			Cwd:             cwd,
			Model:           req.Model.Model,
			ResumeSessionID: sessionID,
			McpConfig:       mcpConfig,
			ExtraArgs:       extraArgs,
			Env:             env,
		})
		if err != nil && usedResume && !retriedFreshSession {
			// Seamless fallback when CLI rejects resume synchronously.
			retriedFreshSession = true
			sessionID = ""
			usedResume = false
			sess, err = e.Backend.Execute(ctx, req.Model.Provider, prompt, BackendExecOptions{
				Cwd:       cwd,
				Model:     req.Model.Model,
				McpConfig: mcpConfig,
				ExtraArgs: extraArgs,
				Env:       env,
			})
		}
		if err != nil {
			return ExecuteResult{
				SessionID:      sessionID,
				GateRetryCount: turn,
				DurationMS:     totalDuration,
				Usage:          totalUsage,
			}, fmt.Errorf("backend execute (turn %d): %w", turn+1, err)
		}

		for msg := range sess.Messages {
			if msg.SessionID != "" {
				sessionID = msg.SessionID
			}
			if req.OnEvent != nil {
				req.OnEvent(convertBackendMessage(msg))
			}
		}

		res := <-sess.Result
		if res.SessionID != "" {
			sessionID = res.SessionID
		}
		lastOutput = res.Output
		if res.DurationMs > 0 {
			totalDuration += res.DurationMs
		} else {
			totalDuration += time.Since(turnStart).Milliseconds()
		}
		totalUsage = mergeUsage(totalUsage, res.Usage)

		if res.Status != "" && res.Status != "completed" {
			// Seamless fallback when CLI reports session-not-found asynchronously via sess.Result!
			if usedResume && !retriedFreshSession {
				retriedFreshSession = true
				sessionID = ""
				if req.OnEvent != nil {
					req.OnEvent(StreamEvent{
						Type: domain.EventTypeSystem,
						Payload: map[string]any{
							"message": "原 CLI 会话不可用，已自动开启全新会话并携带完整历史上下文继续执行…",
						},
					})
				}
				turn--
				continue
			}
			errText := res.Error
			if errText == "" {
				errText = fmt.Sprintf("backend finished with status %q", res.Status)
			}
			return ExecuteResult{
				SessionID:      sessionID,
				GateRetryCount: turn,
				DurationMS:     totalDuration,
				Usage:          totalUsage,
				RawOutput:      lastOutput,
			}, fmt.Errorf("agent execution failed: %s", errText)
		}

		// If no GateTool required for this node, turn completion is sufficient.
		if req.GateTool == "" {
			return ExecuteResult{
				SessionID:      sessionID,
				GateRetryCount: turn,
				DurationMS:     totalDuration,
				Usage:          totalUsage,
				RawOutput:      lastOutput,
			}, nil
		}

		sub, err := ReadGateSubmission(gateOutPath)
		if err != nil {
			return ExecuteResult{
				SessionID:      sessionID,
				GateRetryCount: turn,
				DurationMS:     totalDuration,
				Usage:          totalUsage,
				RawOutput:      lastOutput,
			}, fmt.Errorf("read gate submission: %w", err)
		}
		if sub != nil {
			if req.OnEvent != nil {
				req.OnEvent(StreamEvent{
					Type: domain.EventTypeGateSubmit,
					Payload: map[string]any{
						"tool":       sub.ToolName,
						"verdict":    sub.Verdict,
						"retryCount": turn,
					},
				})
			}
			return ExecuteResult{
				SessionID:      sessionID,
				GateSubmission: sub,
				GateRetryCount: turn,
				DurationMS:     totalDuration,
				Usage:          totalUsage,
				RawOutput:      lastOutput,
			}, nil
		}

		// Missed Gate MCP submission: only resume if we have a sessionID and retries left.
		if sessionID == "" {
			break
		}
	}

	return ExecuteResult{
		SessionID:      sessionID,
		GateRetryCount: maxRetries,
		DurationMS:     totalDuration,
		Usage:          totalUsage,
		RawOutput:      lastOutput,
	}, fmt.Errorf("required gate tool %q was not called after %d same-session retries", req.GateTool, maxRetries)
}

func buildGateMCPConfig(selfBin, gateTool, outputPath, dbPath, projectID string) (json.RawMessage, error) {
	args := []string{"gate-mcp", "--tool", gateTool, "--output", outputPath}
	if dbPath != "" && dbPath != ":memory:" {
		args = append(args, "--db", dbPath)
		if projectID != "" {
			args = append(args, "--project", projectID)
		}
	}
	cfg := map[string]any{
		"mcpServers": map[string]any{
			"agentplatform-gate": map[string]any{
				"command": selfBin,
				"args":    args,
			},
		},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

// prepareIsolatedCodexHome creates a per-attempt CODEX_HOME directory that copies
// host config.toml (never symlinked so host ~/.codex/config.toml stays untouched)
// and symlinks auth/catalog files read-only.
func prepareIsolatedCodexHome(tmpDir string) (string, error) {
	codexHome := filepath.Join(tmpDir, "codex-home")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		return "", err
	}
	hostHome, err := os.UserHomeDir()
	if err == nil && hostHome != "" {
		hostCodex := filepath.Join(hostHome, ".codex")
		if rawCfg, readErr := os.ReadFile(filepath.Join(hostCodex, "config.toml")); readErr == nil {
			_ = os.WriteFile(filepath.Join(codexHome, "config.toml"), rawCfg, 0o600)
		}
		for _, authFile := range []string{"auth.json", "credentials.json", "models_cache.json"} {
			src := filepath.Join(hostCodex, authFile)
			if _, statErr := os.Stat(src); statErr == nil {
				_ = os.Symlink(src, filepath.Join(codexHome, authFile))
			}
		}
	}
	return codexHome, nil
}

func mergeUsage(dst, src map[string]domain.TokenUsage) map[string]domain.TokenUsage {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[string]domain.TokenUsage, len(src))
	}
	for model, u := range src {
		cur := dst[model]
		cur.InputTokens += u.InputTokens
		cur.OutputTokens += u.OutputTokens
		cur.CacheReadTokens += u.CacheReadTokens
		cur.CacheWriteTokens += u.CacheWriteTokens
		cur.CostUSDTicks += u.CostUSDTicks
		dst[model] = cur
	}
	return dst
}

func convertBackendMessage(msg BackendMessage) StreamEvent {
	switch msg.Type {
	case "thinking":
		return StreamEvent{Type: domain.EventTypeThinking, Payload: map[string]any{"content": msg.Content}}
	case "tool-use":
		return StreamEvent{Type: domain.EventTypeToolCall, Payload: map[string]any{"tool": msg.Tool, "callId": msg.CallID, "input": msg.Input}}
	case "tool-result":
		return StreamEvent{Type: domain.EventTypeToolResult, Payload: map[string]any{"tool": msg.Tool, "callId": msg.CallID, "output": msg.Output}}
	case "error":
		return StreamEvent{Type: domain.EventTypeStderr, Payload: map[string]any{"content": msg.Content}}
	case "status", "log":
		return StreamEvent{Type: domain.EventTypeSystem, Payload: map[string]any{"status": msg.Status, "content": msg.Content, "sessionId": msg.SessionID}}
	default:
		text := msg.Content
		if text == "" {
			text = strings.TrimSpace(msg.Status)
		}
		return StreamEvent{Type: domain.EventTypeStdout, Payload: map[string]any{"content": text}}
	}
}
