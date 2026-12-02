package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

const (
	codexManagedMCPBegin = "# BEGIN agentplatform-managed mcp_servers"
	codexManagedMCPEnd   = "# END agentplatform-managed mcp_servers"
)

var (
	codexManagedBlockRe = regexp.MustCompile(
		`(?ms)^# BEGIN (?:agentplatform|multica)-managed mcp_servers[^\n]*\n.*?^# END (?:agentplatform|multica)-managed mcp_servers[^\n]*\n*`,
	)
	codexMCPTableHeaderRe  = regexp.MustCompile(`^\s*\[\[?\s*mcp_servers(?:\s*\.|\s*\]|\s*")`)
	codexAnyTableHeaderRe  = regexp.MustCompile(`^\s*\[\[?[^\]]+\]\]?\s*(?:#.*)?$`)
	codexBareKeyRe         = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	codexMCPConfigKeyArgRe = regexp.MustCompile(`^\s*mcp_servers(?:\s*\.|\s*=|\s*$)`)
)

func hasJSONMCPServers(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null"
}

// ensureCodexManagedMCPConfig strips any inherited host `[mcp_servers.*]` tables from the
// isolated `$CODEX_HOME/config.toml` and writes the attempt's managed Gate/Copilot MCP block
// with `default_tools_approval_mode = "approve"`.
func ensureCodexManagedMCPConfig(configPath string, mcpConfig json.RawMessage) error {
	existingBytes, err := os.ReadFile(configPath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read codex config.toml: %w", err)
	}
	stripped := codexManagedBlockRe.ReplaceAllString(string(existingBytes), "")

	managed := hasJSONMCPServers(mcpConfig)
	if managed {
		stripped = stripCodexUserMCPTables(stripped)
	}
	stripped = strings.TrimRight(stripped, "\n")

	var updated string
	if managed {
		block, err := renderCodexManagedMCPBlock(mcpConfig)
		if err != nil {
			return err
		}
		if block == "" {
			block = codexManagedMCPBegin + "\n" + codexManagedMCPEnd + "\n"
		}
		if stripped == "" {
			updated = block
		} else {
			updated = stripped + "\n\n" + block
		}
	} else if stripped != "" {
		updated = stripped + "\n"
	}

	if err := os.WriteFile(configPath, []byte(updated), 0o600); err != nil {
		return fmt.Errorf("write codex config.toml: %w", err)
	}
	if err := os.Chmod(configPath, 0o600); err != nil {
		return fmt.Errorf("chmod codex config.toml: %w", err)
	}
	return nil
}

func stripCodexUserMCPTables(tomlText string) string {
	lines := strings.Split(strings.ReplaceAll(tomlText, "\r\n", "\n"), "\n")
	kept := make([]string, 0, len(lines))
	skip := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && codexAnyTableHeaderRe.MatchString(trimmed) {
			if codexMCPTableHeaderRe.MatchString(trimmed) {
				skip = true
				continue
			}
			skip = false
		}
		if !skip {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func renderCodexManagedMCPBlock(raw json.RawMessage) (string, error) {
	var parsed struct {
		McpServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("parse codex mcp_config: %w", err)
	}
	if len(parsed.McpServers) == 0 {
		return "", nil
	}

	names := make([]string, 0, len(parsed.McpServers))
	for name := range parsed.McpServers {
		names = append(names, name)
	}
	sort.Strings(names)

	var sb strings.Builder
	sb.WriteString(codexManagedMCPBegin)
	sb.WriteByte('\n')
	for i, name := range names {
		var srv map[string]any
		if err := json.Unmarshal(parsed.McpServers[name], &srv); err != nil || srv == nil {
			return "", fmt.Errorf("mcp_servers.%s must be a JSON object", name)
		}
		if _, exists := srv["default_tools_approval_mode"]; !exists {
			srv["default_tools_approval_mode"] = "approve"
		}
		if i > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString("[mcp_servers.")
		sb.WriteString(formatCodexTOMLKey(name))
		sb.WriteString("]\n")

		keys := make([]string, 0, len(srv))
		for k := range srv {
			if k == "tools" || k == "prompts" || k == "resources" {
				continue
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			valTOML, err := tomlInlineValue(srv[k])
			if err != nil {
				return "", fmt.Errorf("mcp_servers.%s.%s: %w", name, k, err)
			}
			sb.WriteString(formatCodexTOMLKey(k))
			sb.WriteString(" = ")
			sb.WriteString(valTOML)
			sb.WriteByte('\n')
		}
	}
	sb.WriteString(codexManagedMCPEnd)
	sb.WriteByte('\n')
	return sb.String(), nil
}

func formatCodexTOMLKey(k string) string {
	if codexBareKeyRe.MatchString(k) {
		return k
	}
	b, _ := json.Marshal(k)
	return string(b)
}

func tomlInlineValue(v any) (string, error) {
	switch val := v.(type) {
	case string:
		b, err := json.Marshal(val)
		return string(b), err
	case bool:
		if val {
			return "true", nil
		}
		return "false", nil
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) {
			return "", fmt.Errorf("invalid non-finite float")
		}
		if val == math.Trunc(val) && val >= math.MinInt64 && val <= math.MaxInt64 {
			return strconv.FormatInt(int64(val), 10), nil
		}
		return strconv.FormatFloat(val, 'f', -1, 64), nil
	case []any:
		parts := make([]string, 0, len(val))
		for _, item := range val {
			s, err := tomlInlineValue(item)
			if err != nil {
				return "", err
			}
			parts = append(parts, s)
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			s, err := tomlInlineValue(val[k])
			if err != nil {
				return "", err
			}
			parts = append(parts, formatCodexTOMLKey(k)+" = "+s)
		}
		return "{ " + strings.Join(parts, ", ") + " }", nil
	default:
		return "", fmt.Errorf("unsupported TOML value type %T", v)
	}
}

func filterCodexExtraArgs(args []string, hasManagedMCP bool, logger *slog.Logger) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		flag := arg
		inlineVal := ""
		hasEq := false
		if idx := strings.Index(arg, "="); idx > 0 {
			flag = arg[:idx]
			inlineVal = arg[idx+1:]
			hasEq = true
		}
		if flag == "--listen" {
			if logger != nil {
				logger.Warn("codex extra_args: skipped blocked flag", "flag", flag)
			}
			if !hasEq && i+1 < len(args) {
				i++
			}
			continue
		}
		if hasManagedMCP && (flag == "-c" || flag == "--config") {
			val := inlineVal
			if !hasEq && i+1 < len(args) {
				val = args[i+1]
			}
			if codexMCPConfigKeyArgRe.MatchString(val) {
				if logger != nil {
					logger.Warn("codex extra_args: skipped managed mcp_servers override")
				}
				if !hasEq && i+1 < len(args) {
					i++
				}
				continue
			}
		}
		out = append(out, arg)
	}
	return out
}

type codexRawUsage struct {
	InputTokens           int64
	OutputTokens          int64
	CachedInputTokens     int64
	CacheWriteInputTokens int64
}

func executeCodexAppServer(
	ctx context.Context,
	logger *slog.Logger,
	binPath string,
	binDir string,
	prompt string,
	opts BackendExecOptions,
) (_ *BackendSession, startErr error) {
	if logger == nil {
		logger = slog.Default()
	}

	managedMCP := hasJSONMCPServers(opts.McpConfig)
	codexHome := strings.TrimSpace(opts.Env["CODEX_HOME"])
	cleanupHome := func() {}
	// Direct LocalCLIBackend callers also get an isolated home. The gate executor
	// supplies its own attempt home so gate retries share the same configuration.
	if codexHome == "" {
		scratch, err := os.MkdirTemp(safeTempDir(), "agentplatform-codex-*")
		if err != nil {
			return nil, err
		}
		cleanupHome = func() { _ = os.RemoveAll(scratch) }
		defer func() {
			if startErr != nil {
				cleanupHome()
			}
		}()
		state, err := runtimeStateDir(ExecuteRequest{WorkspacePath: opts.Cwd, NoCodeAccess: opts.NoCodeAccess})
		if err != nil {
			return nil, err
		}
		codexHome, err = prepareIsolatedCodexHome(scratch, state)
		if err != nil {
			return nil, err
		}
		env := map[string]string{}
		maps.Copy(env, opts.Env)
		env["CODEX_HOME"] = codexHome
		opts.Env = env
	}
	if managedMCP {
		if err := ensureCodexManagedMCPConfig(filepath.Join(codexHome, "config.toml"), opts.McpConfig); err != nil {
			return nil, fmt.Errorf("apply codex mcp_config: %w", err)
		}
	}

	args := append([]string{"app-server", "--listen", "stdio://"}, filterCodexExtraArgs(opts.ExtraArgs, managedMCP || opts.restricted(), logger)...)

	if opts.restricted() {
		args = restrictedCLIArgs(args)
		if opts.NoCodeAccess {
			args = append(args, "-c", "features.shell_tool=false", "-c", "features.unified_exec=false")
		}
	}

	restricted := opts.ReadOnly || opts.NoCodeAccess
	if restricted && (len(args) < 2 || args[len(args)-2] != "-c" || args[len(args)-1] != `sandbox_mode="read-only"`) {
		args = append(args, "-c", `sandbox_mode="read-only"`)
	}

	var (
		runCtx context.Context
		cancel context.CancelFunc
	)
	if opts.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
	} else {
		runCtx, cancel = context.WithCancel(ctx)
	}

	cmd := exec.Command(binPath, args...)
	configureManagedCmd(cmd)
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}
	cmd.Env = buildSanitizedCLIEnv(opts.Env, binDir)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("codex stdout pipe: %w", err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("codex stdin pipe: %w", err)
	}
	stderrCap := newStderrRing(4096)
	cmd.Stderr = stderrCap

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		cancel()
		return nil, fmt.Errorf("start codex app-server: %w", err)
	}

	stopWriteDeadline := context.AfterFunc(runCtx, func() { _ = stdin.(*os.File).SetWriteDeadline(time.Now()) })
	msgCh := make(chan BackendMessage, 256)
	resCh := make(chan BackendResult, 1)

	var stateMu sync.Mutex
	var (
		activeThreadID string
		activeTurnID   string
		resolvedModel  = strings.TrimSpace(opts.Model)
		lastAgentText  string
		turnError      string
		streamedItems  = make(map[string]bool)
		usageTotal     codexRawUsage
		usageTotalSet  bool
		turnUsage      = make(map[string]domain.TokenUsage)
	)
	turnDone := make(chan bool, 1)
	var turnDoneOnce sync.Once
	signalTurnDone := func(aborted bool) {
		turnDoneOnce.Do(func() {
			turnDone <- aborted
		})
	}

	emitMsg := func(m BackendMessage) {
		select {
		case msgCh <- m:
		case <-runCtx.Done():
		}
	}

	var conn *jsonRPCConn
	onRequest := func(id json.RawMessage, method string, params json.RawMessage) {
		switch method {
		case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
			decision := "accept"
			if opts.restricted() {
				decision = "decline"
			}
			_ = conn.Respond(id, map[string]any{"decision": decision})
		case "execCommandApproval", "applyPatchApproval":
			decision := "approved"
			if opts.restricted() {
				decision = "abort"
			}
			_ = conn.Respond(id, map[string]any{"decision": decision})
		case "item/permissions/requestApproval":
			_ = conn.Respond(id, codexPermissionsGrant(params, opts))
		case "mcpServer/elicitation/request":
			action := "accept"
			if opts.restricted() {
				var req struct {
					ServerName string `json:"serverName"`
				}
				_ = json.Unmarshal(params, &req)
				if req.ServerName != "agentplatform-gate" && req.ServerName != "agentplatform-copilot" {
					action = "decline"
				}
			}
			_ = conn.Respond(id, map[string]any{"action": action, "content": nil, "_meta": nil})
		default:
			_ = conn.RespondError(id, -32601, "unsupported codex app-server request: "+method)
		}
	}

	onNotification := func(method string, paramsRaw json.RawMessage) {
		var params map[string]any
		if len(paramsRaw) > 0 {
			_ = json.Unmarshal(paramsRaw, &params)
		}
		if params == nil {
			return
		}

		// Filter notifications belonging to other multiplexed subagent threads.
		if tid := extractStringField(params, "threadId"); tid != "" {
			stateMu.Lock()
			curTID := activeThreadID
			stateMu.Unlock()
			if curTID != "" && tid != curTID {
				return
			}
		}

		switch method {
		case "turn/started":
			turnID := extractNestedStr(params, "turn", "id")
			stateMu.Lock()
			activeTurnID = turnID
			tid := activeThreadID
			stateMu.Unlock()
			emitMsg(BackendMessage{Type: "status", Status: "running", SessionID: tid})

		case "item/agentMessage/delta":
			itemID := extractStringField(params, "itemId", "item_id")
			delta := extractStringField(params, "delta")
			if delta != "" {
				if itemID != "" {
					stateMu.Lock()
					streamedItems[itemID] = true
					stateMu.Unlock()
				}
				emitMsg(BackendMessage{Type: "text", Content: delta})
			}

		case "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
			delta := extractStringField(params, "delta")
			if delta != "" {
				emitMsg(BackendMessage{Type: "thinking", Content: delta})
			}

		case "item/started":
			item, _ := params["item"].(map[string]any)
			if item == nil {
				return
			}
			itemType, _ := item["type"].(string)
			itemID, _ := item["id"].(string)
			switch itemType {
			case "mcpToolCall":
				toolName := extractStringField(item, "tool", "name")
				emitMsg(BackendMessage{
					Type:   "tool-use",
					Tool:   toolName,
					CallID: itemID,
					Input: map[string]any{
						"server":    item["server"],
						"arguments": item["arguments"],
					},
				})
			case "commandExecution":
				emitMsg(BackendMessage{
					Type:   "tool-use",
					Tool:   "shell",
					CallID: itemID,
					Input: map[string]any{
						"command": item["command"],
					},
				})
			case "fileChange":
				emitMsg(BackendMessage{
					Type:   "tool-use",
					Tool:   "patch_apply",
					CallID: itemID,
				})
			}

		case "item/completed":
			item, _ := params["item"].(map[string]any)
			if item == nil {
				return
			}
			itemType, _ := item["type"].(string)
			itemID, _ := item["id"].(string)
			switch itemType {
			case "mcpToolCall":
				toolName := extractStringField(item, "tool", "name")
				status := normalizeCodexItemStatus(extractStringField(item, "status"))
				if status == "" {
					status = "completed"
				}
				var segs []string
				segs = append(segs, status)
				if errText := extractNestedStr(item, "error", "message"); errText != "" {
					segs = append(segs, "error: "+errText)
				}
				emitMsg(BackendMessage{
					Type:   "tool-result",
					Tool:   toolName,
					CallID: itemID,
					Status: status,
					Output: strings.Join(segs, "\n"),
				})
			case "commandExecution":
				status := normalizeCodexItemStatus(extractStringField(item, "status"))
				out := extractStringField(item, "aggregatedOutput", "stdout")
				if out == "" {
					out = status
				}
				emitMsg(BackendMessage{
					Type:   "tool-result",
					Tool:   "shell",
					CallID: itemID,
					Status: status,
					Output: out,
				})
			case "fileChange":
				status := normalizeCodexItemStatus(extractStringField(item, "status"))
				emitMsg(BackendMessage{
					Type:   "tool-result",
					Tool:   "patch_apply",
					CallID: itemID,
					Status: status,
					Output: status,
				})
			case "agentMessage":
				txt := extractStringField(item, "text")
				if txt != "" {
					stateMu.Lock()
					lastAgentText = txt
					alreadyStreamed := itemID != "" && streamedItems[itemID]
					stateMu.Unlock()
					if !alreadyStreamed {
						emitMsg(BackendMessage{Type: "text", Content: txt})
					}
				}
			}

		case "thread/tokenUsage/updated":
			turnID := extractStringField(params, "turnId")
			tokenUsage, _ := params["tokenUsage"].(map[string]any)
			if tokenUsage == nil {
				return
			}
			totalMap, _ := tokenUsage["total"].(map[string]any)
			lastMap, _ := tokenUsage["last"].(map[string]any)
			if totalMap == nil || lastMap == nil {
				return
			}
			total := parseCodexRawUsage(totalMap)
			delta := parseCodexRawUsage(lastMap)

			stateMu.Lock()
			if activeTurnID != "" && turnID != "" && turnID != activeTurnID {
				stateMu.Unlock()
				return
			}
			if usageTotalSet {
				delta = subtractCodexUsage(total, usageTotal)
			}
			usageTotal = total
			usageTotalSet = true
			modelKey := resolvedModel
			if modelKey == "" {
				modelKey = "codex"
			}
			u := turnUsage[modelKey]
			u.InputTokens += maxInt64(0, delta.InputTokens-delta.CachedInputTokens)
			u.OutputTokens += delta.OutputTokens
			u.CacheReadTokens += delta.CachedInputTokens
			u.CacheWriteTokens += delta.CacheWriteInputTokens
			turnUsage[modelKey] = u
			stateMu.Unlock()

		case "error":
			if willRetry, _ := params["willRetry"].(bool); willRetry {
				return
			}
			errMsg := extractNestedStr(params, "error", "message")
			if errMsg == "" {
				errMsg = extractStringField(params, "message")
			}
			if errMsg != "" {
				stateMu.Lock()
				turnError = errMsg
				stateMu.Unlock()
			}

		case "turn/completed":
			status := extractNestedStr(params, "turn", "status")
			if status == "failed" {
				errMsg := extractNestedStr(params, "turn", "error", "message")
				if errMsg == "" {
					errMsg = "codex turn failed"
				}
				stateMu.Lock()
				if turnError == "" {
					turnError = errMsg
				}
				stateMu.Unlock()
			}
			aborted := status == "cancelled" || status == "canceled" ||
				status == "aborted" || status == "interrupted"
			signalTurnDone(aborted)
		}
	}

	conn = newJSONRPCConn(stdin, stdout, onNotification, onRequest)
	conn.Start()

	go func() {
		defer cleanupHome()
		defer stopWriteDeadline()
		defer cancel()
		defer close(resCh)

		startTime := time.Now()
		failResult := func(status, errMsg string) {
			cancel()
			finishRPCProcess(cmd, conn, stdout, 0)
			close(msgCh)
			stateMu.Lock()
			tid := activeThreadID
			usageCopy := cloneUsageMap(turnUsage)
			stateMu.Unlock()
			if tail := strings.TrimSpace(stderrCap.String()); errMsg != "" && tail != "" {
				errMsg = errMsg + "\n" + tail
			}
			resCh <- BackendResult{
				Status:     status,
				Error:      errMsg,
				DurationMs: time.Since(startTime).Milliseconds(),
				SessionID:  tid,
				Usage:      usageCopy,
			}
		}

		initCtx, initCancel := context.WithTimeout(runCtx, 30*time.Second)
		_, err := conn.Request(initCtx, "initialize", map[string]any{
			"clientInfo":   map[string]any{"name": "agentplatform", "version": "0.1"},
			"capabilities": map[string]any{},
		})
		initCancel()
		if err != nil {
			failResult(statusFromRunCtx(runCtx, "failed"), fmt.Sprintf("codex initialize failed: %v", err))
			return
		}
		if err := conn.Notify("notifications/initialized", nil); err != nil {
			failResult("failed", fmt.Sprintf("codex initialized notification failed: %v", err))
			return
		}

		setupCtx, setupCancel := context.WithTimeout(runCtx, 60*time.Second)
		var threadResRaw json.RawMessage
		if opts.ResumeSessionID != "" {
			resumeParams := map[string]any{
				"threadId":       opts.ResumeSessionID,
				"approvalPolicy": "never",
				"cwd":            opts.Cwd,
				"model":          nilIfEmptyString(opts.Model),
				"excludeTurns":   true,
			}
			if opts.restricted() {
				resumeParams["sandbox"] = "read-only"
			}
			if opts.ThinkingLevel != "" {
				resumeParams["config"] = map[string]any{"model_reasoning_effort": opts.ThinkingLevel}
			}
			threadResRaw, err = conn.Request(setupCtx, "thread/resume", resumeParams)
		} else {
			startParams := map[string]any{
				"model":                  nilIfEmptyString(opts.Model),
				"cwd":                    opts.Cwd,
				"approvalPolicy":         "never",
				"experimentalRawEvents":  false,
				"persistExtendedHistory": true,
			}
			if opts.restricted() {
				startParams["sandbox"] = "read-only"
			}
			if opts.ThinkingLevel != "" {
				startParams["config"] = map[string]any{"model_reasoning_effort": opts.ThinkingLevel}
			}
			threadResRaw, err = conn.Request(setupCtx, "thread/start", startParams)
		}
		setupCancel()
		if err != nil {
			failResult(statusFromRunCtx(runCtx, "failed"), err.Error())
			return
		}

		threadID, threadModel := parseCodexThreadResponse(threadResRaw)
		if threadID == "" {
			failResult("failed", "codex thread setup returned empty thread id")
			return
		}
		stateMu.Lock()
		activeThreadID = threadID
		if resolvedModel == "" && threadModel != "" {
			resolvedModel = threadModel
		}
		stateMu.Unlock()
		emitMsg(BackendMessage{Type: "status", Status: "running", SessionID: threadID})

		turnParams := map[string]any{
			"threadId": threadID,
			"input":    []map[string]any{{"type": "text", "text": prompt}},
		}
		if opts.ThinkingLevel != "" {
			turnParams["effort"] = opts.ThinkingLevel
		}
		if _, err := conn.Request(runCtx, "turn/start", turnParams); err != nil {
			failResult(statusFromRunCtx(runCtx, "failed"), fmt.Sprintf("codex turn/start failed: %v", err))
			return
		}

		var aborted bool
		var waitErr error
		select {
		case aborted = <-turnDone:
		case <-conn.Done():
			// EOF can arrive in the same scheduler tick as the terminal notification.
			select {
			case aborted = <-turnDone:
			default:
				waitErr = fmt.Errorf("codex app-server closed before turn/completed: %w", conn.Err())
			}
		case <-runCtx.Done():
			aborted = errors.Is(runCtx.Err(), context.Canceled)
			waitErr = runCtx.Err()
		}

		runErr := runCtx.Err()
		cancel()
		grace := time.Second
		if runErr != nil {
			grace = 0
		}
		finishRPCProcess(cmd, conn, stdout, grace)
		close(msgCh)

		stateMu.Lock()
		outText := lastAgentText
		errMsg := turnError
		usageCopy := cloneUsageMap(turnUsage)
		stateMu.Unlock()

		status := "completed"
		switch {
		case errors.Is(runErr, context.DeadlineExceeded):
			status = "timeout"
			errMsg = formatCLITimeoutMessage("codex", opts.Timeout)
		case errors.Is(runErr, context.Canceled) || aborted:
			status = "aborted"
			if errMsg == "" {
				errMsg = "execution cancelled"
			}
		case errMsg != "":
			status = "failed"
		case waitErr != nil:
			status = "failed"
			errMsg = waitErr.Error()
		}
		if errMsg != "" {
			if tail := strings.TrimSpace(stderrCap.String()); tail != "" {
				errMsg = errMsg + "\n" + tail
			}
			outText = ""
		}

		resCh <- BackendResult{
			Status:     status,
			Output:     outText,
			Error:      errMsg,
			DurationMs: time.Since(startTime).Milliseconds(),
			SessionID:  threadID,
			Usage:      usageCopy,
		}
	}()

	return &BackendSession{Messages: msgCh, Result: resCh}, nil
}

func codexPermissionsGrant(params json.RawMessage, opts BackendExecOptions) map[string]any {
	var payload struct {
		Permissions map[string]any `json:"permissions"`
	}
	_ = json.Unmarshal(params, &payload)
	granted := map[string]any{}
	for _, key := range []string{"network", "fileSystem"} {
		if val, ok := payload.Permissions[key]; ok && val != nil && !opts.restricted() {
			granted[key] = val
		}
	}
	return map[string]any{
		"permissions": granted,
		"scope":       "turn",
	}
}

func parseCodexThreadResponse(raw json.RawMessage) (string, string) {
	var resp struct {
		Thread struct {
			ID    string `json:"id"`
			Model string `json:"model"`
		} `json:"thread"`
		Model string `json:"model"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return "", ""
	}
	model := resp.Thread.Model
	if model == "" {
		model = resp.Model
	}
	return strings.TrimSpace(resp.Thread.ID), strings.TrimSpace(model)
}

func parseCodexRawUsage(m map[string]any) codexRawUsage {
	return codexRawUsage{
		InputTokens:           extractInt64Field(m, "inputTokens", "input_tokens"),
		OutputTokens:          extractInt64Field(m, "outputTokens", "output_tokens"),
		CachedInputTokens:     extractInt64Field(m, "cachedInputTokens", "cached_input_tokens"),
		CacheWriteInputTokens: extractInt64Field(m, "cacheWriteInputTokens", "cache_write_input_tokens"),
	}
}

func subtractCodexUsage(total, prev codexRawUsage) codexRawUsage {
	return codexRawUsage{
		InputTokens:           maxInt64(0, total.InputTokens-prev.InputTokens),
		OutputTokens:          maxInt64(0, total.OutputTokens-prev.OutputTokens),
		CachedInputTokens:     maxInt64(0, total.CachedInputTokens-prev.CachedInputTokens),
		CacheWriteInputTokens: maxInt64(0, total.CacheWriteInputTokens-prev.CacheWriteInputTokens),
	}
}

func normalizeCodexItemStatus(status string) string {
	switch status {
	case "inProgress", "in_progress":
		return "in_progress"
	default:
		return status
	}
}

func nilIfEmptyString(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

func extractStringField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func extractNestedStr(m map[string]any, path ...string) string {
	var cur any = m
	for i, key := range path {
		mp, ok := cur.(map[string]any)
		if !ok || mp == nil {
			return ""
		}
		val, exists := mp[key]
		if !exists {
			return ""
		}
		if i == len(path)-1 {
			s, _ := val.(string)
			return s
		}
		cur = val
	}
	return ""
}

func extractInt64Field(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		switch v := m[k].(type) {
		case float64:
			return int64(v)
		case int64:
			return v
		case json.Number:
			if n, err := v.Int64(); err == nil {
				return n
			}
		}
	}
	return 0
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func cloneUsageMap(src map[string]domain.TokenUsage) map[string]domain.TokenUsage {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]domain.TokenUsage, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func statusFromRunCtx(runCtx context.Context, fallback string) string {
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(runCtx.Err(), context.Canceled) {
		return "aborted"
	}
	return fallback
}
