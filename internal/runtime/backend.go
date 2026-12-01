package runtime

import (
	"context"
	"encoding/json"
	"errors"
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
	ThinkingLevel   string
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

	tmpBase := safeTempDir()
	tmpDir, err := os.MkdirTemp(tmpBase, "agentplatform-attempt-*")
	if err != nil {
		return ExecuteResult{}, fmt.Errorf("create attempt temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	var (
		gateOutPath          string
		planCatalogPath      string
		reviewContextPath    string
		skillsCatalogPath    string
		skillsReceiptPath    string
		knowledgeCatalogPath string
		knowledgeReceiptPath string
		mcpConfig            json.RawMessage
	)
	selfBin := e.SelfBinaryPath
	if selfBin == "" {
		if exe, exeErr := os.Executable(); exeErr == nil {
			selfBin = exe
		} else {
			selfBin = "agentplatform"
		}
	}
	if req.Harness != nil && len(req.Harness.Skills) > 0 {
		skillsCatalogPath = filepath.Join(tmpDir, "harness-skills.json")
		skillsReceiptPath = filepath.Join(tmpDir, "harness-skills-receipt.jsonl")
		catBytes, mErr := json.Marshal(HarnessSkillCatalogFile{Skills: req.Harness.Skills})
		if mErr != nil {
			return ExecuteResult{}, fmt.Errorf("marshal harness skills catalog: %w", mErr)
		}
		if wErr := os.WriteFile(skillsCatalogPath, catBytes, 0o600); wErr != nil {
			return ExecuteResult{}, fmt.Errorf("write harness skills catalog: %w", wErr)
		}
	}
	if req.Knowledge != nil {
		knowledgeCatalogPath = filepath.Join(tmpDir, "knowledge-catalog.json")
		knowledgeReceiptPath = filepath.Join(tmpDir, "knowledge-receipt.jsonl")
		raw, err := json.Marshal(req.Knowledge)
		if err != nil {
			return ExecuteResult{}, err
		}
		if err := os.WriteFile(knowledgeCatalogPath, raw, 0600); err != nil {
			return ExecuteResult{}, err
		}
		defer func() {
			events, err := ReadKnowledgeReceiptsFile(knowledgeReceiptPath)
			result.KnowledgeEvents = events
			if err != nil {
				executeErr = errors.Join(executeErr, err)
			}
		}()
	}
	if req.GateTool != "" {
		gateOutPath = filepath.Join(tmpDir, "gate-submission.json")
		if req.GateTool == "submit_plan_result" && len(req.PlanCatalogJSON) > 0 {
			planCatalogPath = filepath.Join(tmpDir, "plan-catalog.json")
			if writeErr := os.WriteFile(planCatalogPath, req.PlanCatalogJSON, 0o600); writeErr != nil {
				return ExecuteResult{}, fmt.Errorf("write plan catalog: %w", writeErr)
			}
		}
		if req.GateTool == "submit_review_result" && len(req.ReviewContextJSON) > 0 {
			reviewContextPath = filepath.Join(tmpDir, "review-context.json")
			if writeErr := os.WriteFile(reviewContextPath, req.ReviewContextJSON, 0o600); writeErr != nil {
				return ExecuteResult{}, fmt.Errorf("write review context: %w", writeErr)
			}
		}
		mcpConfig, err = buildGateMCPConfig(selfBin, req.GateTool, gateOutPath, req.ProjectID, planCatalogPath, reviewContextPath, skillsCatalogPath, skillsReceiptPath, knowledgeCatalogPath, knowledgeReceiptPath, false)
		if err != nil {
			return ExecuteResult{}, fmt.Errorf("build gate mcp config: %w", err)
		}
	} else if req.CopilotMCP != nil && req.CopilotMCP.APIBaseURL != "" && req.CopilotMCP.Token != "" {
		mcpConfig, err = buildCopilotMCPConfig(selfBin, req.CopilotMCP)
		if err != nil {
			return ExecuteResult{}, fmt.Errorf("build copilot mcp config: %w", err)
		}
	} else if skillsCatalogPath != "" || knowledgeCatalogPath != "" {
		mcpConfig, err = buildGateMCPConfig(selfBin, "", "", req.ProjectID, "", "", skillsCatalogPath, skillsReceiptPath, knowledgeCatalogPath, knowledgeReceiptPath, true)
		if err != nil {
			return ExecuteResult{}, fmt.Errorf("build skills mcp config: %w", err)
		}
	}

	env := make(map[string]string)
	if req.Model.Provider == "codex" && len(mcpConfig) > 0 {
		mcpConfig, err = withCodexMCPAutoApprove(mcpConfig)
		if err != nil {
			return ExecuteResult{}, fmt.Errorf("configure codex mcp auto-approve: %w", err)
		}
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
			emptyDir = filepath.Join(tmpBase, "agentplatform-product-sandboxes", req.SandboxKey)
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
		case "codebuddy", "claude":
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
		case "codebuddy", "claude":
			// Preserve headless disallowedTools and block file-editing tools
			// so plan/review/chat never mutate the target repository. When running Platform Copilot
			// chat, also block Bash so all mutations strictly go through AgentPlatform's audited MCP tools.
			disallowed := []string{
				"AskUserQuestion", "EnterPlanMode", "ExitPlanMode",
				"Edit", "Write", "MultiEdit", "NotebookEdit",
			}
			if req.CopilotMCP != nil {
				disallowed = append(disallowed, "Bash")
			}
			extraArgs = append(extraArgs, "--disallowedTools")
			extraArgs = append(extraArgs, disallowed...)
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

	if req.OnEvent != nil {
		modelDisplay := req.Model.Model
		if modelDisplay == "" {
			modelDisplay = "(CLI 默认)"
		}
		thinkPart := ""
		if tl := strings.TrimSpace(req.Model.ThinkingLevel); tl != "" {
			thinkPart = fmt.Sprintf("，思考等级：%s", tl)
		}
		req.OnEvent(StreamEvent{
			Type: domain.EventTypeSystem,
			Payload: map[string]any{
				"message":       fmt.Sprintf("正在启动本机 %s（模型：%s%s，只读=%v）", req.Model.Provider, modelDisplay, thinkPart, req.ReadOnly),
				"provider":      req.Model.Provider,
				"model":         modelDisplay,
				"thinkingLevel": strings.TrimSpace(req.Model.ThinkingLevel),
				"readOnly":      req.ReadOnly,
				"gateTool":      req.GateTool,
			},
		})

		var wsSkills []map[string]any
		var wsInstructions []string
		if !req.NoCodeAccess {
			wsSkills, wsInstructions = discoverWorkspaceInjections(cwd)
		}
		promptText, promptChars, promptTruncated := truncatePromptUTF8(initialPrompt, maxObservedPromptBytes)
		execCtxPayload := map[string]any{
			"event":            "execution_context",
			"provider":         req.Model.Provider,
			"model":            modelDisplay,
			"thinkingLevel":    strings.TrimSpace(req.Model.ThinkingLevel),
			"cwd":              cwd,
			"readOnly":         req.ReadOnly,
			"noCodeAccess":     req.NoCodeAccess,
			"resumeSession":    req.ResumeSession,
			"disallowedTools":  extractDisallowedTools(extraArgs, req.Model.Provider),
			"extraArgs":        redactExtraArgs(extraArgs),
			"mcpServers":       summarizeInjectedMCPServers(mcpConfig, req.GateTool, planCatalogPath),
			"skills":           wsSkills,
			"instructionFiles": wsInstructions,
			"prompt":           promptText,
			"promptChars":      promptChars,
			"promptTruncated":  promptTruncated,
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

	retriedFreshSession := false
	deliveredHarness := false
	liveSkillReads := make(map[string][]string)
	liveSkillReadSeen := make(map[string]map[string]bool)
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
				if liveSkillReadSeen[sk.AssetID] == nil {
					liveSkillReadSeen[sk.AssetID] = make(map[string]bool)
				}
				if !liveSkillReadSeen[sk.AssetID][normPath] {
					liveSkillReadSeen[sk.AssetID][normPath] = true
					liveSkillReads[sk.AssetID] = append(liveSkillReads[sk.AssetID], normPath)
				}
				return sk, liveSkillReads[sk.AssetID], true
			}
		}
		return HarnessSkillInput{}, nil, false
	}
	retryFresh := func() {
		sessionID = ""
		retriedFreshSession = true
		if req.OnEvent != nil {
			req.OnEvent(StreamEvent{Type: domain.EventTypeSystem, Payload: map[string]any{
				"message": "原 CLI 会话不可用，已自动开启全新会话并携带完整方案与返工上下文继续执行…",
			}})
		}
	}
	for turn := 0; turn <= maxRetries; turn++ {
		if ctx.Err() != nil {
			if hasHarness && !deliveredHarness {
				EmitHarnessDeliveryOutcome(req.OnEvent, req.Harness, harnessChannel, false, false, ctx.Err().Error(), nil)
			}
			return ExecuteResult{
				SessionID:      sessionID,
				GateRetryCount: turn,
				DurationMS:     totalDuration,
				Usage:          totalUsage,
				RawOutput:      lastOutput,
			}, ctx.Err()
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
		sess, err := e.Backend.Execute(ctx, req.Model.Provider, prompt, BackendExecOptions{
			Cwd:             cwd,
			Model:           req.Model.Model,
			ThinkingLevel:   strings.TrimSpace(req.Model.ThinkingLevel),
			ResumeSessionID: sessionID,
			McpConfig:       mcpConfig,
			ExtraArgs:       extraArgs,
			Env:             env,
		})
		if err != nil && usedResume && !retriedFreshSession && ctx.Err() == nil {
			retryFresh()
			turn--
			continue
		}
		if err != nil {
			if hasHarness && !deliveredHarness {
				EmitHarnessDeliveryOutcome(req.OnEvent, req.Harness, harnessChannel, false, usedResume, err.Error(), nil)
			}
			if ctx.Err() != nil {
				return ExecuteResult{
					SessionID:      sessionID,
					GateRetryCount: turn,
					DurationMS:     totalDuration,
					Usage:          totalUsage,
				}, fmt.Errorf("backend execute (turn %d): %w", turn+1, ctx.Err())
			}
			return ExecuteResult{
				SessionID:      sessionID,
				GateRetryCount: turn,
				DurationMS:     totalDuration,
				Usage:          totalUsage,
			}, fmt.Errorf("backend execute (turn %d): %w", turn+1, err)
		}

		gateCallIDs := make(map[string]bool)
		pendingReadSkillCalls := make(map[string]struct{ slug, path string })
		nonRetryableGateErr := ""
		sawToolUse := false
		for msg := range sess.Messages {
			if msg.Type == "tool-use" {
				sawToolUse = true
			}
			if msg.SessionID != "" {
				sessionID = msg.SessionID
			}
			// Drop empty status heartbeat frames so thinking/tool traces stay clean.
			if msg.Type == "status" && strings.TrimSpace(msg.Content) == "" {
				continue
			}
			if hasHarness && len(req.Harness.Skills) > 0 {
				switch msg.Type {
				case "tool-use":
					if matchesGateTool(extractInvokedToolName(msg), "read_skill") {
						slug, relPath := extractReadSkillArgs(msg.Input)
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
			if usedResume && !retriedFreshSession && !sawToolUse && ctx.Err() == nil && res.Status != "aborted" {
				retryFresh()
				turn--
				continue
			}
			errText := res.Error
			if errText == "" {
				errText = fmt.Sprintf("backend finished with status %q", res.Status)
			}
			if hasHarness && !deliveredHarness {
				EmitHarnessDeliveryOutcome(req.OnEvent, req.Harness, harnessChannel, false, usedResume, errText, nil)
			}
			execFailure := fmt.Errorf("agent execution failed: %s", errText)
			if ctx.Err() != nil {
				execFailure = fmt.Errorf("agent execution stopped (%s): %w", errText, ctx.Err())
			}
			return ExecuteResult{
				SessionID:      sessionID,
				GateRetryCount: turn,
				DurationMS:     totalDuration,
				Usage:          totalUsage,
				RawOutput:      lastOutput,
			}, execFailure
		}
		if hasHarness && !deliveredHarness {
			mergedReads := mergeSkillReadMaps(liveSkillReads, ReadSkillReceiptsFile(skillsReceiptPath))
			EmitHarnessDeliveryOutcome(req.OnEvent, req.Harness, harnessChannel, true, usedResume, "", mergedReads)
			deliveredHarness = true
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

		if nonRetryableGateErr != "" {
			break
		}

		// Missed Gate MCP submission: only resume if we have a sessionID and retries left.
		if sessionID == "" {
			break
		}
	}

	if ctx.Err() != nil {
		return ExecuteResult{
			SessionID:      sessionID,
			GateRetryCount: lastTurn,
			DurationMS:     totalDuration,
			Usage:          totalUsage,
			RawOutput:      lastOutput,
		}, ctx.Err()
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

func buildGateMCPConfig(
	selfBin, gateTool, outputPath, projectID, planCatalogPath, reviewContextPath, skillsCatalogPath, skillsReceiptPath, knowledgeCatalogPath, knowledgeReceiptPath string,
	skillsOnly bool,
) (json.RawMessage, error) {
	args := []string{"gate-mcp"}
	if gateTool != "" {
		args = append(args, "--tool", gateTool)
	}
	if outputPath != "" {
		args = append(args, "--output", outputPath)
	}
	if skillsOnly {
		args = append(args, "--skills-only")
	}
	if projectID != "" {
		args = append(args, "--project", projectID)
	}
	if planCatalogPath != "" {
		args = append(args, "--plan-catalog", planCatalogPath)
	}
	if reviewContextPath != "" {
		args = append(args, "--review-context", reviewContextPath)
	}
	if skillsCatalogPath != "" {
		args = append(args, "--skills-catalog", skillsCatalogPath)
	}
	if skillsReceiptPath != "" {
		args = append(args, "--skills-receipt", skillsReceiptPath)
	}
	if knowledgeCatalogPath != "" {
		args = append(args, "--knowledge-catalog", knowledgeCatalogPath)
	}
	if knowledgeReceiptPath != "" {
		args = append(args, "--knowledge-receipt", knowledgeReceiptPath)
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

func extractReadSkillArgs(input map[string]any) (slug, path string) {
	if input == nil {
		return "", ""
	}
	src := input
	if params, ok := input["params"].(map[string]any); ok && params != nil {
		src = params
	}
	if s, ok := src["slug"].(string); ok {
		slug = strings.TrimSpace(s)
	}
	if p, ok := src["path"].(string); ok {
		path = strings.TrimSpace(p)
	}
	return slug, path
}

func mergeSkillReadMaps(a, b map[string][]string) map[string][]string {
	out := make(map[string][]string)
	seen := make(map[string]map[string]bool)
	addMap := func(m map[string][]string) {
		for aid, paths := range m {
			if seen[aid] == nil {
				seen[aid] = make(map[string]bool)
			}
			for _, p := range paths {
				if !seen[aid][p] {
					seen[aid][p] = true
					out[aid] = append(out[aid], p)
				}
			}
		}
	}
	addMap(a)
	addMap(b)
	return out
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
