package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

var (
	ErrAttemptIdleTimeout = errors.New("attempt idle timeout")
	ErrAttemptWallTimeout = errors.New("attempt wall-clock timeout")
)

const (
	DefaultAttemptIdleTimeout     = 6 * time.Minute
	DefaultAttemptToolIdleTimeout = 15 * time.Minute
)

func formatCLITimeoutMessage(provider string, d time.Duration) string {
	if d <= 0 {
		return fmt.Sprintf("%s timed out (context deadline exceeded)", provider)
	}
	return fmt.Sprintf("%s timed out after %s", provider, timeoutDisplayDuration(d))
}

func timeoutDisplayDuration(d time.Duration) time.Duration {
	if rounded := d.Round(time.Second); rounded > 0 {
		return rounded
	}
	return d
}

func isAttemptProgressMessage(msg BackendMessage) bool {
	switch msg.Type {
	case "tool-use", "tool-result":
		return true
	case "text", "thinking":
		return strings.TrimSpace(msg.Content) != ""
	case "status":
		return msg.Status == "tool_in_progress" && msg.CallID != ""
	default:
		return false
	}
}

// BackendExecOptions is the ultra-thin execution contract decoupled from any specific vendor package.
type BackendExecOptions struct {
	ReadOnly        bool
	NoCodeAccess    bool
	Cwd             string
	Model           string
	ThinkingLevel   string
	ResumeSessionID string
	McpConfig       json.RawMessage
	InProcessTools  *GateMCPServer `json:"-"`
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
// (implemented by LocalCLIBackend via native Stream-JSON / Codex app-server / ACP v1 drivers).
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
}

// NewGateEnforcingExecutor creates an AgentExecutor backed by the given AgentBackend.
func NewGateEnforcingExecutor(backend AgentBackend, selfBinaryPath string) *GateEnforcingExecutor {
	return &GateEnforcingExecutor{
		Backend:        backend,
		SelfBinaryPath: selfBinaryPath,
	}
}

// safeTempDir returns os.TempDir() if it exists as a directory, otherwise falls back to /tmp
// (protecting background daemons when an inherited ephemeral TMPDIR has been cleaned up).
func safeTempDir() string {
	dir := os.TempDir()
	if st, err := os.Stat(dir); err == nil && st.IsDir() {
		return dir
	}
	if st, err := os.Stat("/tmp"); err == nil && st.IsDir() {
		return "/tmp"
	}
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

// Execute runs a node attempt with Built-in Gate MCP injection and same-session resume on missed gate.
func (e *GateEnforcingExecutor) Execute(ctx context.Context, req ExecuteRequest) (result ExecuteResult, executeErr error) {
	if e.Backend == nil {
		return ExecuteResult{}, fmt.Errorf("agent backend is nil")
	}

	attemptCtx := ctx
	if req.AttemptTimeout > 0 {
		var cancelAttempt context.CancelFunc
		attemptCtx, cancelAttempt = context.WithTimeoutCause(ctx, req.AttemptTimeout, ErrAttemptWallTimeout)
		defer cancelAttempt()
	}
	classifyAttemptError := func(parentCtx, attemptCtx, turnCtx context.Context, fallbackErr error) error {
		if cause := context.Cause(turnCtx); errors.Is(cause, ErrAttemptIdleTimeout) {
			return cause
		}
		if errors.Is(context.Cause(attemptCtx), ErrAttemptWallTimeout) {
			return fmt.Errorf("超过单次尝试上限 %s: %w", timeoutDisplayDuration(req.AttemptTimeout), errors.Join(ErrAttemptWallTimeout, context.DeadlineExceeded))
		}
		if parentCtx.Err() != nil {
			return parentCtx.Err()
		}
		return fallbackErr
	}

	idleLimit := req.IdleTimeout
	if idleLimit <= 0 {
		idleLimit = DefaultAttemptIdleTimeout
	}
	toolIdleLimit := req.ToolIdleTimeout
	if toolIdleLimit <= 0 {
		toolIdleLimit = DefaultAttemptToolIdleTimeout
	}
	toolIdleLimit = max(toolIdleLimit, idleLimit)

	tmpBase := safeTempDir()
	tmpDir, err := os.MkdirTemp(tmpBase, "agentplatform-attempt-*")
	if err != nil {
		return ExecuteResult{}, fmt.Errorf("create attempt temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	gateConfig := gateMCPConfigOptions{Tool: req.GateTool, ProjectID: req.ProjectID}
	var mcpConfig json.RawMessage
	var inProcessTools *GateMCPServer
	httpLLM := isHTTPLLM(req.Model.Provider)
	selfBin := e.SelfBinaryPath
	if selfBin == "" {
		if exe, exeErr := os.Executable(); exeErr == nil {
			selfBin = exe
		} else {
			selfBin = "agentplatform"
		}
	}
	if req.TaskContext != nil && !httpLLM {
		gateConfig.TaskContextPath = filepath.Join(tmpDir, "task-context.json")
		raw, err := json.Marshal(req.TaskContext)
		if err != nil {
			return ExecuteResult{}, fmt.Errorf("marshal task context: %w", err)
		}
		if err := os.WriteFile(gateConfig.TaskContextPath, raw, 0o600); err != nil {
			return ExecuteResult{}, fmt.Errorf("write task context: %w", err)
		}
	}
	if req.Harness != nil && len(req.Harness.Rules) > 0 {
		gateConfig.RulesReceiptPath = filepath.Join(tmpDir, "harness-rules-receipt.jsonl")
		if !httpLLM {
			gateConfig.RulesCatalogPath = filepath.Join(tmpDir, "harness-rules.json")
			raw, err := json.Marshal(HarnessRuleCatalogFile{Rules: req.Harness.Rules})
			if err != nil {
				return ExecuteResult{}, fmt.Errorf("marshal harness rules catalog: %w", err)
			}
			if err := os.WriteFile(gateConfig.RulesCatalogPath, raw, 0o600); err != nil {
				return ExecuteResult{}, fmt.Errorf("write harness rules catalog: %w", err)
			}
		}
	}
	if req.Harness != nil && len(req.Harness.Skills) > 0 {
		gateConfig.SkillsReceiptPath = filepath.Join(tmpDir, "harness-skills-receipt.jsonl")
		if !httpLLM {
			gateConfig.SkillsCatalogPath = filepath.Join(tmpDir, "harness-skills.json")
			catBytes, mErr := json.Marshal(HarnessSkillCatalogFile{Skills: req.Harness.Skills})
			if mErr != nil {
				return ExecuteResult{}, fmt.Errorf("marshal harness skills catalog: %w", mErr)
			}
			if wErr := os.WriteFile(gateConfig.SkillsCatalogPath, catBytes, 0o600); wErr != nil {
				return ExecuteResult{}, fmt.Errorf("write harness skills catalog: %w", wErr)
			}
		}
	}
	if req.Knowledge != nil {
		gateConfig.KnowledgeReceiptPath = filepath.Join(tmpDir, "knowledge-receipt.jsonl")
		if !httpLLM {
			gateConfig.KnowledgeCatalogPath = filepath.Join(tmpDir, "knowledge-catalog.json")
			raw, err := json.Marshal(req.Knowledge)
			if err != nil {
				return ExecuteResult{}, err
			}
			if err := os.WriteFile(gateConfig.KnowledgeCatalogPath, raw, 0600); err != nil {
				return ExecuteResult{}, err
			}
		}
		defer func() {
			events, err := ReadKnowledgeReceiptsFile(gateConfig.KnowledgeReceiptPath)
			result.KnowledgeEvents = events
			if err != nil {
				executeErr = errors.Join(executeErr, err)
			}
		}()
	}
	if req.GateTool != "" {
		gateConfig.OutputPath = filepath.Join(tmpDir, "gate-submission.json")
		if !httpLLM && req.GateTool == "submit_plan_result" && len(req.PlanCatalogJSON) > 0 {
			gateConfig.PlanCatalogPath = filepath.Join(tmpDir, "plan-catalog.json")
			if writeErr := os.WriteFile(gateConfig.PlanCatalogPath, req.PlanCatalogJSON, 0o600); writeErr != nil {
				return ExecuteResult{}, fmt.Errorf("write plan catalog: %w", writeErr)
			}
		}
		if !httpLLM && req.GateTool == "submit_review_result" && len(req.ReviewContextJSON) > 0 {
			gateConfig.ReviewContextPath = filepath.Join(tmpDir, "review-context.json")
			if writeErr := os.WriteFile(gateConfig.ReviewContextPath, req.ReviewContextJSON, 0o600); writeErr != nil {
				return ExecuteResult{}, fmt.Errorf("write review context: %w", writeErr)
			}
		}
	}
	switch {
	case httpLLM:
		if req.GateTool != "" || req.TaskContext != nil || gateConfig.RulesReceiptPath != "" || gateConfig.SkillsReceiptPath != "" || req.Knowledge != nil {
			inProcessTools, err = attemptGateServer(req, gateConfig)
			if err != nil {
				return ExecuteResult{}, err
			}
		}
	case req.GateTool != "":
		mcpConfig, err = buildGateMCPConfig(req.Model.Provider, selfBin, gateConfig)
		if err != nil {
			return ExecuteResult{}, fmt.Errorf("build gate mcp config: %w", err)
		}
	case req.CopilotMCP != nil && req.CopilotMCP.APIBaseURL != "" && req.CopilotMCP.Token != "":
		mcpConfig, err = buildCopilotMCPConfig(selfBin, req.CopilotMCP)
		if err != nil {
			return ExecuteResult{}, fmt.Errorf("build copilot mcp config: %w", err)
		}
	case gateConfig.RulesCatalogPath != "" || gateConfig.SkillsCatalogPath != "" || gateConfig.KnowledgeCatalogPath != "" || gateConfig.TaskContextPath != "":
		gateConfig.SkillsOnly = true
		mcpConfig, err = buildGateMCPConfig(req.Model.Provider, selfBin, gateConfig)
		if err != nil {
			return ExecuteResult{}, fmt.Errorf("build skills mcp config: %w", err)
		}
	}

	req.ReadOnly = req.ReadOnly || strings.EqualFold(strings.TrimSpace(req.Model.SandboxMode), "read-only")
	env := make(map[string]string)
	var stateDir string
	reviewHistory := usesCodexReviewSessions(req)
	if (req.Model.Provider == "codex" && !reviewHistory) || (!httpLLM && req.NoCodeAccess && req.SandboxKey != "") {
		stateDir, err = runtimeStateDir(req)
		if err != nil {
			return ExecuteResult{}, fmt.Errorf("prepare runtime state: %w", err)
		}
	}
	if req.Model.Provider == "codex" {
		if len(mcpConfig) > 0 {
			mcpConfig, err = withCodexMCPAutoApprove(mcpConfig)
			if err != nil {
				return ExecuteResult{}, fmt.Errorf("configure codex mcp auto-approve: %w", err)
			}
		}
		sessionState := stateDir
		if reviewHistory {
			sessionState = ""
		}
		codexHome, err := prepareIsolatedCodexHome(tmpDir, sessionState)
		if err != nil {
			return ExecuteResult{}, fmt.Errorf("prepare isolated codex home: %w", err)
		}
		if err := attachCodexReviewSessions(codexHome, req); err != nil {
			if req.OnEvent != nil {
				req.OnEvent(StreamEvent{Type: domain.EventTypeSystem, Payload: map[string]any{
					"event":   "codex_review_history_unavailable",
					"message": fmt.Sprintf("审查会话历史暂不可用，将通过独立会话及完整复审上下文继续：%v", err),
				}})
			}
		}
		env["CODEX_HOME"] = codexHome
	}

	cwd := req.WorkspacePath
	if httpLLM {
		cwd = ""
	} else if req.NoCodeAccess {
		base := tmpDir
		if stateDir != "" {
			base = stateDir
		}
		cwd = filepath.Join(base, "product-sandbox")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			return ExecuteResult{}, fmt.Errorf("create product sandbox dir: %w", err)
		}
	}

	extraArgs := append([]string(nil), req.Model.ExtraArgs...)
	if httpLLM {
		extraArgs = nil
	} else if req.ReadOnly || req.NoCodeAccess {
		switch req.Model.Provider {
		case "claude":
			extraArgs = append(extraArgs, "--disallowedTools", "AskUserQuestion", "EnterPlanMode", "ExitPlanMode",
				"Edit", "Write", "MultiEdit", "NotebookEdit", "Bash")
			if req.NoCodeAccess {
				extraArgs = append(extraArgs, "Read", "Glob", "Grep", "LS")
			}
		case "codex":
			extraArgs = append(extraArgs, "-c", `sandbox_mode="read-only"`)
		}
	}

	maxRetries := req.MaxGateRetries
	if maxRetries < 0 {
		maxRetries = 0
	}

	hasHarness, harnessChannel, harnessErr := PrepareHarnessExecution(req.OnEvent, req.Model.Provider, &req)
	if harnessErr != nil {
		return ExecuteResult{}, harnessErr
	}

	sessionID := req.ResumeSession
	initialPrompt := req.Prompt
	if sessionID != "" && strings.TrimSpace(req.ResumePrompt) != "" {
		initialPrompt = req.ResumePrompt
	}
	var (
		lastOutput      string
		fallbackOutput  string
		lastGateToolErr string
		lastTurn        int
		totalDuration   int64
		totalUsage      map[string]domain.TokenUsage
	)

	modelDisplay := req.Model.Model
	if modelDisplay == "" && !httpLLM {
		modelDisplay = "(CLI 默认)"
	}
	if req.OnEvent != nil {
		thinkPart := ""
		if tl := strings.TrimSpace(req.Model.ThinkingLevel); tl != "" {
			thinkPart = fmt.Sprintf("，思考等级：%s", tl)
		}
		startMessage := fmt.Sprintf("正在启动本机 %s（模型：%s%s，只读=%v）", req.Model.Provider, modelDisplay, thinkPart, req.ReadOnly)
		if httpLLM {
			startMessage = fmt.Sprintf("正在调用 HTTP LLM API（模型：%s）", modelDisplay)
		}
		req.OnEvent(StreamEvent{
			Type: domain.EventTypeSystem,
			Payload: map[string]any{
				"message":       startMessage,
				"provider":      req.Model.Provider,
				"model":         modelDisplay,
				"thinkingLevel": strings.TrimSpace(req.Model.ThinkingLevel),
				"readOnly":      req.ReadOnly,
				"gateTool":      req.GateTool,
			},
		})
	}

	emitExecutionContext := func(observedPrompt, resumeSess string) {
		if req.OnEvent == nil {
			return
		}
		var wsSkills []map[string]any
		var wsInstructions []string
		if !httpLLM && !req.NoCodeAccess {
			wsSkills, wsInstructions = discoverWorkspaceInjections(cwd)
		}
		promptText, promptChars, promptTruncated := truncatePromptUTF8(observedPrompt, maxObservedPromptBytes)
		mcpServers := summarizeInjectedMCPServers(mcpConfig, req.GateTool, gateConfig.PlanCatalogPath)
		if inProcessTools != nil {
			var names []string
			for _, def := range inProcessToolDefinitions(inProcessTools) {
				names = append(names, def.Name)
			}
			mcpServers = []map[string]any{{"name": "agentplatform-gate", "source": "platform_builtin", "transport": "in_process", "tools": names}}
		}
		observedArgs := redactExtraArgs(extraArgs)
		execCtxPayload := map[string]any{
			"event":            "execution_context",
			"provider":         req.Model.Provider,
			"model":            modelDisplay,
			"thinkingLevel":    strings.TrimSpace(req.Model.ThinkingLevel),
			"cwd":              cwd,
			"readOnly":         req.ReadOnly,
			"noCodeAccess":     req.NoCodeAccess,
			"resumeSession":    resumeSess,
			"disallowedTools":  extractDisallowedTools(observedArgs, req.Model.Provider),
			"extraArgs":        observedArgs,
			"mcpServers":       mcpServers,
			"skills":           wsSkills,
			"instructionFiles": wsInstructions,
			"prompt":           promptText,
			"promptChars":      promptChars,
			"promptTruncated":  promptTruncated,
		}
		if req.PromptBreakdown != nil {
			breakdown := *req.PromptBreakdown
			if resumeSess != "" && strings.TrimSpace(req.ResumePrompt) != "" {
				if req.ResumeBreakdown != nil {
					breakdown = *req.ResumeBreakdown
				}
				// The compact resume input reuses Harness content delivered in the earlier session.
				breakdown.RulesChars, breakdown.PinnedSkillsChars, breakdown.SkillCatalogChars = 0, 0, 0
			}
			breakdown.TotalChars = utf8.RuneCountInString(observedPrompt)
			breakdown.TotalBytes = len(observedPrompt)
			execCtxPayload["promptBreakdown"] = breakdown
		}
		if m := req.InjectionMeta; m != nil {
			if m.ResumedFromAttemptID != "" {
				execCtxPayload["resumedFromAttemptId"] = m.ResumedFromAttemptID
			}
			if m.ResumedFromAttemptNum != 0 {
				execCtxPayload["resumedFromAttemptNum"] = m.ResumedFromAttemptNum
			}
			if m.CarriedReworkCount != 0 {
				execCtxPayload["carriedReworkCount"] = m.CarriedReworkCount
			}
			if m.StageKey != "" {
				execCtxPayload["stageKey"] = m.StageKey
			}
			if m.StepKey != "" {
				execCtxPayload["stepKey"] = m.StepKey
			}
			if m.StepName != "" {
				execCtxPayload["stepName"] = m.StepName
			}
			if m.SOPKey != "" {
				execCtxPayload["sopKey"] = m.SOPKey
			}
			if m.SOPName != "" {
				execCtxPayload["sopName"] = m.SOPName
			}
			if m.PlanNodeKey != "" {
				execCtxPayload["planNodeKey"] = m.PlanNodeKey
			}
			if m.PlanNodeTitle != "" {
				execCtxPayload["planNodeTitle"] = m.PlanNodeTitle
			}
			if m.AgentID != "" || m.AgentName != "" {
				execCtxPayload["agent"] = map[string]any{
					"id":              m.AgentID,
					"name":            m.AgentName,
					"role":            m.AgentRole,
					"hasSystemPrompt": strings.TrimSpace(m.AgentSystemPrompt) != "",
				}
			}
			execCtxPayload["hasPromptTemplate"] = strings.TrimSpace(m.PromptTemplate) != ""
			execCtxPayload["hasPromptOverride"] = strings.TrimSpace(m.PromptOverride) != ""
		}
		if harnessSummary := SummarizeHarnessForExecutionContext(req.Harness); len(harnessSummary) > 0 {
			execCtxPayload["harness"] = harnessSummary
		}
		req.OnEvent(StreamEvent{
			Type:    domain.EventTypeSystem,
			Payload: execCtxPayload,
		})
	}
	emitExecutionContext(initialPrompt, sessionID)

	retriedFreshSession := false
	deliveredHarness := false
	ruleReads := make(map[string]bool)
	skillReads := make(map[string][]string)
	recordSkillReadPath := func(slug, readPath string) (HarnessSkillInput, []string, bool) {
		if req.Harness == nil {
			return HarnessSkillInput{}, nil, false
		}
		normPath := strings.TrimSpace(readPath)
		if normPath == "" {
			normPath = domain.HarnessSkillEntryFile
		} else if p, pErr := domain.NormalizeHarnessRelPath(normPath); pErr == nil {
			normPath = p
		}
		for _, sk := range req.Harness.Skills {
			if strings.EqualFold(sk.Slug, strings.TrimSpace(slug)) {
				if !slices.Contains(skillReads[sk.AssetID], normPath) {
					skillReads[sk.AssetID] = append(skillReads[sk.AssetID], normPath)
				}
				return sk, skillReads[sk.AssetID], true
			}
		}
		return HarnessSkillInput{}, nil, false
	}
	retryFresh := func() {
		sessionID = ""
		emitExecutionContext(req.Prompt, "")
		retriedFreshSession = true
		if req.OnEvent != nil {
			message := "原 CLI 会话不可用，已自动开启全新会话并携带完整方案与返工上下文继续执行…"
			if httpLLM {
				message = "正在开启新的 HTTP LLM 会话并重新发送完整上下文"
			}
			req.OnEvent(StreamEvent{Type: domain.EventTypeSystem, Payload: map[string]any{
				"message": message,
			}})
		}
	}
	for turn := 0; turn <= maxRetries; turn++ {
		if err := classifyAttemptError(ctx, attemptCtx, attemptCtx, nil); err != nil {
			if hasHarness && !deliveredHarness {
				EmitHarnessDeliveryOutcome(req.OnEvent, req.Harness, harnessChannel, false, false, err.Error(), nil)
			}
			return ExecuteResult{
				SessionID:      sessionID,
				GateRetryCount: turn,
				DurationMS:     totalDuration,
				Usage:          totalUsage,
				RawOutput:      lastOutput,
			}, err
		}
		lastTurn = turn
		usedResume := turn == 0 && sessionID != ""
		prompt := req.Prompt
		if usedResume {
			prompt = initialPrompt
		}
		if turn > 0 {
			prompt = fmt.Sprintf(
				"你上一轮尚未调用内置 Gate MCP 工具 `%s` 提交结构化结果。请立即调用 `%s` 提交完整的结构化结果，不要只回复纯文本。",
				req.GateTool, req.GateTool,
			)
			if req.OnEvent != nil {
				req.OnEvent(StreamEvent{
					Type: domain.EventTypeGateRetry,
					Payload: map[string]any{
						"retry":     turn,
						"sessionId": sessionID,
						"gateTool":  req.GateTool,
						"reason":    "模型未调用内置 Gate MCP 工具，自动复用原会话续跑追讨",
						"prompt":    prompt,
					},
				})
			}
		}

		turnStart := time.Now()
		var remaining time.Duration
		if deadline, ok := attemptCtx.Deadline(); ok {
			remaining = max(time.Until(deadline), time.Nanosecond)
		}
		turnCtx, cancelTurn := context.WithCancelCause(attemptCtx)
		sess, err := e.Backend.Execute(turnCtx, req.Model.Provider, prompt, BackendExecOptions{
			Timeout:  remaining,
			ReadOnly: req.ReadOnly, NoCodeAccess: req.NoCodeAccess,
			Cwd:             cwd,
			Model:           req.Model.Model,
			ThinkingLevel:   strings.TrimSpace(req.Model.ThinkingLevel),
			ResumeSessionID: sessionID,
			McpConfig:       mcpConfig,
			InProcessTools:  inProcessTools,
			ExtraArgs:       extraArgs,
			Env:             env,
		})
		if err != nil {
			failure := classifyAttemptError(ctx, attemptCtx, turnCtx, fmt.Errorf("backend execute (turn %d): %w", turn+1, err))
			cancelTurn(nil)
			if usedResume && !retriedFreshSession && attemptCtx.Err() == nil && !errors.Is(err, errLLMSessionBusy) {
				retryFresh()
				turn--
				continue
			}
			if hasHarness && !deliveredHarness {
				EmitHarnessDeliveryOutcome(req.OnEvent, req.Harness, harnessChannel, false, usedResume, failure.Error(), nil)
			}
			return ExecuteResult{
				SessionID:      sessionID,
				GateRetryCount: turn,
				DurationMS:     totalDuration,
				Usage:          totalUsage,
			}, failure
		}

		gateCallIDs := make(map[string]bool)
		pendingRuleReads := make(map[string]string)
		pendingReadSkillCalls := make(map[string]struct{ slug, path string })
		nonRetryableGateErr := ""
		sawToolUse := false
		inFlightTools := make(map[string]struct{})
		anonToolSeq := 0
		activeLimit := idleLimit
		idleTimer := time.NewTimer(activeLimit)
		idleFired := false
		var res BackendResult
		messages := sess.Messages
		var terminal <-chan BackendResult
	stream:
		for {
			var msg BackendMessage
			select {
			case <-idleTimer.C:
				idleFired = true
				firedLimit := activeLimit
				cancelTurn(fmt.Errorf("%w: 连续 %s 无有效输出或工具进展", ErrAttemptIdleTimeout, timeoutDisplayDuration(firedLimit)))
				continue
			case res = <-terminal:
				break stream
			case m, ok := <-messages:
				if !ok {
					messages = nil
					terminal = sess.Result
					continue
				}
				if idleFired {
					continue
				}
				msg = m
			}
			if isAttemptProgressMessage(msg) {
				switch msg.Type {
				case "tool-use":
					sawToolUse = true
					id := msg.CallID
					if id == "" {
						anonToolSeq++
						id = fmt.Sprintf("__anon_%d", anonToolSeq)
					}
					inFlightTools[id] = struct{}{}
				case "status":
					inFlightTools[msg.CallID] = struct{}{}
				case "tool-result":
					id := msg.CallID
					if id == "" {
						for id = range inFlightTools {
							break
						}
					}
					delete(inFlightTools, id)
				}
				activeLimit = idleLimit
				if len(inFlightTools) > 0 {
					activeLimit = toolIdleLimit
				}
				// Go 1.23+ Reset discards any unread tick from the previous setting.
				idleTimer.Stop()
				idleTimer.Reset(activeLimit)
			}
			if msg.SessionID != "" {
				sessionID = msg.SessionID
			}
			// Drop empty status heartbeat frames so thinking/tool traces stay clean.
			if msg.Type == "status" && strings.TrimSpace(msg.Content) == "" {
				continue
			}
			if hasHarness && len(req.Harness.Rules) > 0 {
				emitRuleRead := func(slug string) {
					for _, rule := range req.Harness.Rules {
						if !ruleReads[rule.AssetID] && strings.EqualFold(rule.Slug, slug) {
							ruleReads[rule.AssetID] = true
							EmitRuleReadEvidence(req.OnEvent, rule, harnessChannel)
							break
						}
					}
				}
				switch msg.Type {
				case "tool-use":
					if matchesGateTool(extractInvokedToolName(msg), "read_rule") {
						slug, _ := extractHarnessReadArgs(msg.Input)
						if slug != "" {
							if msg.CallID != "" {
								pendingRuleReads[msg.CallID] = slug
							} else {
								emitRuleRead(slug)
							}
						}
					}
				case "tool-result":
					if slug, ok := pendingRuleReads[msg.CallID]; ok {
						delete(pendingRuleReads, msg.CallID)
						st := strings.TrimSpace(msg.Status)
						if !strings.EqualFold(st, "failed") && !strings.EqualFold(st, "error") {
							emitRuleRead(slug)
						}
					}
				}
			}
			if hasHarness && len(req.Harness.Skills) > 0 {
				switch msg.Type {
				case "tool-use":
					if matchesGateTool(extractInvokedToolName(msg), "read_skill") {
						slug, relPath := extractHarnessReadArgs(msg.Input)
						if slug != "" {
							if msg.CallID != "" {
								pendingReadSkillCalls[msg.CallID] = struct{ slug, path string }{slug: slug, path: relPath}
							} else if sk, paths, ok := recordSkillReadPath(slug, relPath); ok {
								EmitSkillReadEvidence(req.OnEvent, sk, harnessChannel, paths)
							}
						}
					}
				case "tool-result":
					if info, ok := pendingReadSkillCalls[msg.CallID]; ok {
						delete(pendingReadSkillCalls, msg.CallID)
						st := strings.TrimSpace(msg.Status)
						if !strings.EqualFold(st, "failed") && !strings.EqualFold(st, "error") {
							if sk, paths, matched := recordSkillReadPath(info.slug, info.path); matched {
								EmitSkillReadEvidence(req.OnEvent, sk, harnessChannel, paths)
							}
						}
					}
				}
			}
			if req.GateTool != "" {
				switch msg.Type {
				case "tool-use":
					if matchesGateTool(extractInvokedToolName(msg), req.GateTool) && msg.CallID != "" {
						gateCallIDs[msg.CallID] = true
					}
				case "tool-result":
					if gateCallIDs[msg.CallID] || matchesGateTool(msg.Tool, req.GateTool) {
						if failed, detail, schemaErr := parseFailedGateToolResult(msg); failed {
							lastGateToolErr = detail
							if !schemaErr && isNonRetryableGateError(detail) {
								nonRetryableGateErr = detail
							}
						}
					}
				}
			}
			if req.OnEvent != nil {
				req.OnEvent(convertBackendMessage(msg))
			}
		}

		idleTimer.Stop()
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

		var backendErr error
		if res.Status != "" && res.Status != "completed" {
			errText := res.Error
			if errText == "" {
				errText = fmt.Sprintf("backend finished with status %q", res.Status)
			}
			backendErr = fmt.Errorf("agent execution failed: %s", errText)
		}
		execFailure := classifyAttemptError(ctx, attemptCtx, turnCtx, backendErr)
		cancelTurn(nil)
		// Receipts accumulate across gate retries. Only publish newly observed reads
		// once the first turn's delivery outcome has been recorded.
		if hasHarness && (execFailure == nil || deliveredHarness) {
			ruleReceipts := ReadRuleReceiptsFile(gateConfig.RulesReceiptPath)
			skillReceipts := ReadSkillReceiptsFile(gateConfig.SkillsReceiptPath)
			for _, rule := range req.Harness.Rules {
				if ruleReceipts[rule.AssetID] && !ruleReads[rule.AssetID] {
					ruleReads[rule.AssetID] = true
					if deliveredHarness {
						EmitRuleReadEvidence(req.OnEvent, rule, harnessChannel)
					}
				}
			}
			for _, sk := range req.Harness.Skills {
				paths := skillReads[sk.AssetID]
				for _, path := range skillReceipts[sk.AssetID] {
					if !slices.Contains(paths, path) {
						paths = append(paths, path)
					}
				}
				if len(paths) > len(skillReads[sk.AssetID]) {
					skillReads[sk.AssetID] = paths
					if deliveredHarness {
						EmitSkillReadEvidence(req.OnEvent, sk, harnessChannel, paths)
					}
				}
			}
			if !deliveredHarness {
				EmitHarnessDeliveryOutcome(req.OnEvent, req.Harness, harnessChannel, true, usedResume, "", skillReads, ruleReads)
				deliveredHarness = true
			}
		}
		if execFailure != nil {
			if backendErr != nil && usedResume && !retriedFreshSession && !sawToolUse && !idleFired && attemptCtx.Err() == nil && res.Status != "aborted" {
				retryFresh()
				turn--
				continue
			}
			if hasHarness && !deliveredHarness {
				EmitHarnessDeliveryOutcome(req.OnEvent, req.Harness, harnessChannel, false, usedResume, execFailure.Error(), nil)
			}
			return ExecuteResult{
				SessionID:      sessionID,
				GateRetryCount: turn,
				DurationMS:     totalDuration,
				Usage:          totalUsage,
				RawOutput:      lastOutput,
			}, execFailure
		}

		if trimmed := strings.TrimSpace(res.Output); trimmed != "" {
			if fallbackOutput == "" || turn == 0 || len(trimmed) > len(fallbackOutput) {
				fallbackOutput = trimmed
			}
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

		sub, err := ReadGateSubmission(gateConfig.OutputPath)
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

		if nonRetryableGateErr != "" {
			break
		}

		// Missed Gate MCP submission: only resume if we have a sessionID and retries left.
		if sessionID == "" {
			break
		}
	}

	if err := classifyAttemptError(ctx, attemptCtx, attemptCtx, nil); err != nil {
		return ExecuteResult{
			SessionID:      sessionID,
			GateRetryCount: lastTurn,
			DurationMS:     totalDuration,
			Usage:          totalUsage,
			RawOutput:      lastOutput,
		}, err
	}

	// Never treat an explicit Gate MCP tool failure (e.g. approval block, schema validation loop)
	// as a valid plain-text Markdown draft.
	if lastGateToolErr != "" {
		return ExecuteResult{
			SessionID:      sessionID,
			GateRetryCount: lastTurn,
			DurationMS:     totalDuration,
			Usage:          totalUsage,
			RawOutput:      lastOutput,
		}, fmt.Errorf("gate tool %q call failed: %s", req.GateTool, lastGateToolErr)
	}

	// Graceful plain-text fallback for heterogeneous models/CLIs on `submit_clarify_result` and
	// `submit_plan_result`: if the model produced substantive Markdown/text output without calling
	// Gate MCP, wrap it as a live draft instead of failing the whole turn.
	if (req.GateTool == "submit_clarify_result" || req.GateTool == "submit_plan_result") && fallbackOutput != "" {
		if IsExecutionStatusNote(fallbackOutput) {
			return ExecuteResult{
				SessionID:      sessionID,
				GateRetryCount: lastTurn,
				DurationMS:     totalDuration,
				Usage:          totalUsage,
				RawOutput:      lastOutput,
			}, fmt.Errorf("gate tool %q was not submitted; model returned execution status note instead of a draft: %s", req.GateTool, clipRunes(fallbackOutput, 180))
		}
		var fallback GateSubmission
		notice := "模型未调用结构化门禁工具，已自动将本轮 Markdown 输出兼容解析为需求草案"
		if req.GateTool == "submit_plan_result" {
			fallback = BuildPlanFallbackSubmission(fallbackOutput)
			notice = "模型未调用结构化门禁工具，已自动将本轮 Markdown 输出兼容解析为技术方案"
		} else {
			fallback = BuildClarifyFallbackSubmission(fallbackOutput)
		}
		retryCount := lastTurn
		if sessionID == "" {
			retryCount = 0
		}
		if req.OnEvent != nil {
			req.OnEvent(StreamEvent{
				Type: domain.EventTypeSystem,
				Payload: map[string]any{
					"message": notice,
				},
			})
			req.OnEvent(StreamEvent{
				Type: domain.EventTypeGateSubmit,
				Payload: map[string]any{
					"tool":           fallback.ToolName,
					"verdict":        fallback.Verdict,
					"retryCount":     retryCount,
					"fallbackParsed": true,
				},
			})
		}
		return ExecuteResult{
			SessionID:      sessionID,
			GateSubmission: &fallback,
			GateRetryCount: retryCount,
			DurationMS:     totalDuration,
			Usage:          totalUsage,
			RawOutput:      fallbackOutput,
		}, nil
	}

	return ExecuteResult{
		SessionID:      sessionID,
		GateRetryCount: lastTurn,
		DurationMS:     totalDuration,
		Usage:          totalUsage,
		RawOutput:      lastOutput,
	}, fmt.Errorf("required gate tool %q was not called after %d same-session retries", req.GateTool, maxRetries)
}

func attemptGateServer(req ExecuteRequest, cfg gateMCPConfigOptions) (*GateMCPServer, error) {
	s := NewGateMCPServer(req.GateTool, cfg.OutputPath)
	s.DisableGateTools = req.GateTool == ""
	s.TaskContext = req.TaskContext
	s.RulesReceiptPath = cfg.RulesReceiptPath
	s.SkillsReceiptPath = cfg.SkillsReceiptPath
	if req.Harness != nil {
		s.Rules = req.Harness.Rules
		s.Skills = req.Harness.Skills
	}
	s.Knowledge, s.KnowledgeReceiptPath = req.Knowledge, cfg.KnowledgeReceiptPath
	if s.Knowledge != nil && req.ProjectID != "" && s.Knowledge.ProjectID != "" && s.Knowledge.ProjectID != req.ProjectID {
		return nil, fmt.Errorf("knowledge catalog project %q differs from attempt project %q", s.Knowledge.ProjectID, req.ProjectID)
	}
	if req.GateTool == "submit_plan_result" && len(req.PlanCatalogJSON) > 0 {
		if err := json.Unmarshal(req.PlanCatalogJSON, &s.PlanCatalog); err != nil || s.PlanCatalog == nil {
			return nil, fmt.Errorf("invalid plan catalog: expected a plan catalog object")
		}
		if req.ProjectID != "" && s.PlanCatalog.ProjectID != "" && s.PlanCatalog.ProjectID != req.ProjectID {
			return nil, fmt.Errorf("plan catalog project %q differs from attempt project %q", s.PlanCatalog.ProjectID, req.ProjectID)
		}
	}
	if req.GateTool == "submit_review_result" && len(req.ReviewContextJSON) > 0 {
		if err := json.Unmarshal(req.ReviewContextJSON, &s.ReviewContext); err != nil || s.ReviewContext == nil {
			return nil, fmt.Errorf("invalid review context: expected a review context object")
		}
	}
	return s, nil
}

func withCodexMCPAutoApprove(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return raw, nil
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	if servers, ok := cfg["mcpServers"].(map[string]any); ok {
		for _, entry := range servers {
			srv, ok := entry.(map[string]any)
			if !ok || srv == nil {
				continue
			}
			if _, exists := srv["default_tools_approval_mode"]; !exists {
				// Codex ignores thread-level approval_policy="never" for MCP tools unless the
				// server itself opts into default_tools_approval_mode = "approve".
				srv["default_tools_approval_mode"] = "approve"
			}
		}
	}
	updated, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(updated), nil
}

func extractInvokedToolName(msg BackendMessage) string {
	if strings.EqualFold(strings.TrimSpace(msg.Tool), "DeferExecuteTool") && msg.Input != nil {
		if tn, ok := msg.Input["toolName"].(string); ok && strings.TrimSpace(tn) != "" {
			return strings.TrimSpace(tn)
		}
	}
	return strings.TrimSpace(msg.Tool)
}

func matchesGateTool(invoked, gateTool string) bool {
	gate := strings.TrimSpace(gateTool)
	if gate == "" {
		return false
	}
	name := strings.TrimSpace(invoked)
	if name == gate {
		return true
	}
	return strings.HasSuffix(name, "__"+gate) ||
		strings.HasSuffix(name, "/"+gate) ||
		strings.HasSuffix(name, ":"+gate)
}

func parseFailedGateToolResult(msg BackendMessage) (failed bool, detail string, schemaErr bool) {
	trimmedOut := strings.TrimSpace(msg.Output)
	if strings.Contains(trimmedOut, "Gate schema validation failed:") {
		return true, trimmedOut, true
	}
	status := strings.TrimSpace(msg.Status)
	statusFailed := strings.EqualFold(status, "failed") || strings.EqualFold(status, "error")
	outLower := strings.ToLower(trimmedOut)
	outFailed := outLower == "failed" || strings.HasPrefix(outLower, "failed\n") || strings.HasPrefix(outLower, "failed\r\n")
	if !statusFailed && !outFailed {
		return false, "", false
	}
	detail = trimmedOut
	if strings.HasPrefix(strings.ToLower(detail), "failed\r\n") {
		detail = strings.TrimSpace(detail[len("failed\r\n"):])
	} else if strings.HasPrefix(strings.ToLower(detail), "failed\n") {
		detail = strings.TrimSpace(detail[len("failed\n"):])
	} else if strings.EqualFold(detail, "failed") {
		detail = ""
	}
	if strings.HasPrefix(strings.ToLower(detail), "error:") {
		detail = strings.TrimSpace(detail[len("error:"):])
	}
	if detail == "" {
		if trimmedOut != "" {
			detail = trimmedOut
		} else {
			detail = "tool execution failed"
		}
	}
	return true, detail, false
}

func isNonRetryableGateError(detail string) bool {
	lower := strings.ToLower(detail)
	for _, marker := range []string{
		"requires approval",
		"approval policy",
		"permission denied",
		"disallowed",
		"tool is disabled",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

type gateMCPConfigOptions struct {
	Tool, OutputPath, ProjectID                         string
	PlanCatalogPath, ReviewContextPath, TaskContextPath string
	RulesCatalogPath, RulesReceiptPath                  string
	SkillsCatalogPath, SkillsReceiptPath                string
	KnowledgeCatalogPath, KnowledgeReceiptPath          string
	SkillsOnly                                          bool
}

func buildGateMCPConfig(provider, selfBin string, opts gateMCPConfigOptions) (json.RawMessage, error) {
	args := []string{"gate-mcp"}
	if opts.SkillsOnly {
		args = append(args, "--skills-only")
	}
	for _, opt := range []struct{ flag, value string }{
		{"--task-context", opts.TaskContextPath},
		{"--tool", opts.Tool},
		{"--output", opts.OutputPath},
		{"--project", opts.ProjectID},
		{"--plan-catalog", opts.PlanCatalogPath},
		{"--review-context", opts.ReviewContextPath},
		{"--rules-catalog", opts.RulesCatalogPath},
		{"--rules-receipt", opts.RulesReceiptPath},
		{"--skills-catalog", opts.SkillsCatalogPath},
		{"--skills-receipt", opts.SkillsReceiptPath},
		{"--knowledge-catalog", opts.KnowledgeCatalogPath},
		{"--knowledge-receipt", opts.KnowledgeReceiptPath},
	} {
		if opt.value != "" {
			args = append(args, opt.flag, opt.value)
		}
	}
	server := map[string]any{"command": selfBin, "args": args}
	if provider == "codebuddy" && opts.Tool == "submit_plan_result" {
		// Start the built-in server before the first prompt and expose the plan gate directly.
		server["alwaysLoad"] = true
		server["tools"] = map[string]any{opts.Tool: map[string]any{"defer_loading": false}}
	}
	cfg := map[string]any{"mcpServers": map[string]any{"agentplatform-gate": server}}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}

func extractHarnessReadArgs(input map[string]any) (slug, path string) {
	if input == nil {
		return "", ""
	}
	src := input
	if params, ok := input["params"].(map[string]any); ok && params != nil {
		src = params
	} else if args, ok := input["arguments"].(map[string]any); ok && args != nil {
		src = args
	}
	if s, ok := src["slug"].(string); ok {
		slug = strings.TrimSpace(s)
	}
	if p, ok := src["path"].(string); ok {
		path = strings.TrimSpace(p)
	}
	return slug, path
}

func buildCopilotMCPConfig(selfBin string, c *CopilotMCPConfig) (json.RawMessage, error) {
	args := []string{
		"copilot-mcp",
		"--api", c.APIBaseURL,
		"--token", c.Token,
	}
	if c.ProjectID != "" {
		args = append(args, "--project", c.ProjectID)
	}
	if c.SessionID != "" {
		args = append(args, "--session", c.SessionID)
	}
	cfg := map[string]any{
		"mcpServers": map[string]any{
			"agentplatform-copilot": map[string]any{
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

// Keep native session history in a private, reusable cache, separate from per-turn
// MCP config and credentials. Hashing the scope also keeps user-provided keys out of paths.
func runtimeStateDir(req ExecuteRequest) (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	root := filepath.Join(cache, "agentplatform", "runtime-sessions")
	scope := fmt.Sprintf("%s\x00%s\x00%s\x00%t", req.ProjectID, req.WorkspacePath, req.SandboxKey, req.NoCodeAccess)
	dir := filepath.Join(root, fmt.Sprintf("%x", sha256.Sum256([]byte(scope))))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	now := time.Now()
	if err := os.Chtimes(dir, now, now); err != nil {
		return "", err
	}
	entries, _ := os.ReadDir(root)
	for _, entry := range entries {
		if !entry.IsDir() || len(entry.Name()) != sha256.Size*2 {
			continue
		}
		if _, err := hex.DecodeString(entry.Name()); err != nil {
			continue
		}
		if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) > 30*24*time.Hour {
			_ = os.RemoveAll(filepath.Join(root, entry.Name()))
		}
	}
	return dir, nil
}

func prepareIsolatedCodexHome(tmpDir, stateDir string) (string, error) {
	codexHome := filepath.Join(tmpDir, "codex-home")
	if err := os.Mkdir(codexHome, 0700); err != nil {
		return "", err
	}
	if stateDir != "" {
		sessions := filepath.Join(stateDir, "sessions")
		if err := os.MkdirAll(sessions, 0700); err != nil {
			return "", err
		}
		if err := os.Symlink(sessions, filepath.Join(codexHome, "sessions")); err != nil {
			return "", err
		}
	}
	source := os.Getenv("CODEX_HOME")
	if info, err := os.Stat(source); os.IsNotExist(err) || err == nil && !info.IsDir() {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		source = filepath.Join(home, ".codex")
	}
	for _, name := range []string{"auth.json", "credentials.json", "models_cache.json"} {
		data, err := os.ReadFile(filepath.Join(source, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(codexHome, name), data, 0600); err != nil {
			return "", err
		}
	}
	return codexHome, nil
}

// Keep only rollout history across review attempts. Config, MCP paths, and runtime
// databases stay in the per-attempt home so the next process loads its own tools.
func usesCodexReviewSessions(req ExecuteRequest) bool {
	return req.Model.Provider == "codex" && req.GateTool == "submit_review_result" && req.SandboxKey != "" && req.InjectionMeta != nil && req.InjectionMeta.StageKey == "implement"
}

func attachCodexReviewSessions(codexHome string, req ExecuteRequest) error {
	if !usesCodexReviewSessions(req) {
		return nil
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	identity, err := json.Marshal([]string{
		req.ProjectID, req.SandboxKey, req.WorkspacePath,
		req.InjectionMeta.AgentID, req.Model.Provider, req.Model.Model,
	})
	if err != nil {
		return err
	}
	scope := fmt.Sprintf("%x", sha256.Sum256(identity))
	sessions := filepath.Join(cacheDir, "agentplatform", "codex-review-sessions", scope, "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		return err
	}
	return os.Symlink(sessions, filepath.Join(codexHome, "sessions"))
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
	case "runtime-init":
		return StreamEvent{
			Type: domain.EventTypeSystem,
			Payload: map[string]any{
				"event":   "runtime_init",
				"runtime": msg.Input,
			},
		}
	default:
		text := msg.Content
		if text == "" {
			text = strings.TrimSpace(msg.Status)
		}
		return StreamEvent{Type: domain.EventTypeStdout, Payload: map[string]any{"content": text}}
	}
}
