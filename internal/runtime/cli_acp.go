package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func buildACPMcpServers(raw json.RawMessage) ([]map[string]any, error) {
	out := make([]map[string]any, 0)
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return out, nil
	}
	var parsed struct {
		McpServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("parse mcp_config: %w", err)
	}
	if len(parsed.McpServers) == 0 {
		return out, nil
	}
	names := make([]string, 0, len(parsed.McpServers))
	for name := range parsed.McpServers {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		var srv struct {
			Type    string            `json:"type"`
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
			URL     string            `json:"url"`
		}
		if err := json.Unmarshal(parsed.McpServers[name], &srv); err != nil {
			return nil, fmt.Errorf("mcpServers.%s: %w", name, err)
		}
		if srv.URL != "" && srv.Command == "" {
			entry := map[string]any{
				"type": "http",
				"name": name,
				"url":  srv.URL,
			}
			out = append(out, entry)
			continue
		}
		if srv.Command == "" {
			continue
		}
		args := srv.Args
		if args == nil {
			args = []string{}
		}
		envList := make([]map[string]string, 0, len(srv.Env))
		if len(srv.Env) > 0 {
			keys := make([]string, 0, len(srv.Env))
			for k := range srv.Env {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				envList = append(envList, map[string]string{"name": k, "value": srv.Env[k]})
			}
		}
		out = append(out, map[string]any{
			"name":    name,
			"command": srv.Command,
			"args":    args,
			"env":     envList,
		})
	}
	return out, nil
}

func selectACPPermissionOption(paramsRaw json.RawMessage, readOnly, noCodeAccess bool) (string, bool) {
	var payload struct {
		ToolCall map[string]any `json:"toolCall"`
		Options  []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
			Name     string `json:"name"`
		} `json:"options"`
	}
	if len(paramsRaw) == 0 || json.Unmarshal(paramsRaw, &payload) != nil {
		return "", false
	}
	// Prefer allow_once then allow_always, then any allow* option.
	allow := (!readOnly && !noCodeAccess) || permittedACPTool(payload.ToolCall, noCodeAccess)
	kinds := []string{"allow_once", "allow_always"}
	if !allow {
		kinds = []string{"reject_once", "reject_always"}
	}
	for _, wantKind := range kinds {
		for _, opt := range payload.Options {
			if opt.OptionID != "" && strings.EqualFold(opt.Kind, wantKind) {
				return opt.OptionID, true
			}
		}
	}
	if !allow {
		return "", false
	}
	for _, opt := range payload.Options {
		if opt.OptionID != "" && strings.Contains(strings.ToLower(opt.Kind), "allow") {
			return opt.OptionID, true
		}
	}
	return "", false
}

func permittedACPTool(call map[string]any, noCodeAccess bool) bool {
	input, _ := call["rawInput"].(map[string]any)
	name := strings.ToLower(strings.TrimSpace(resolveACPToolName(call, input)))
	server := extractStringField(call, "serverName", "server")
	if server == "agentplatform-gate" || server == "agentplatform-copilot" || strings.HasPrefix(name, "mcp__agentplatform-gate__") || strings.HasPrefix(name, "mcp__agentplatform-copilot__") {
		return true
	}
	switch name {
	case "submit_clarify_result", "submit_plan_result", "submit_implement_result", "submit_review_result", "submit_distill_result",
		"list_skills", "read_skill", "read_rule", "read_task_context", "search_knowledge", "read_knowledge", "flag_knowledge":
		return true
	}
	if noCodeAccess {
		return false
	}
	kind := strings.ToLower(extractStringField(call, "kind"))
	switch kind {
	case "edit", "delete", "move", "execute":
		return false
	}
	switch name {
	case "write", "write_file", "writefile", "edit", "edit_file", "multiedit", "notebookedit", "apply_patch", "delete", "delete_file", "move", "move_file", "bash", "shell", "execute", "execute_command", "run_command", "terminal":
		return false
	}
	switch kind {
	case "read", "search", "think", "fetch":
		return true
	}
	switch name {
	case "read", "glob", "grep", "ls", "search", "think", "fetch", "webfetch", "websearch", "read_file", "list_directory":
		return true
	}
	return false
}

func acpBypassMode(mode string) bool {
	return mode == "bypassPermissions" || mode == "yolo" || mode == "bypass"
}

func acpSessionMode(available []string, restricted bool) string {
	if !restricted {
		return selectACPAutoApproveMode(available)
	}
	for _, mode := range []string{"plan", "read-only", "readOnly"} {
		if slices.Contains(available, mode) {
			return mode
		}
	}
	return ""
}

func acpLaunchArgs(spec cliProviderSpec, opts BackendExecOptions) []string {
	args := append(append([]string(nil), spec.acpArgs...), filterACPExtraArgs(opts.ExtraArgs, spec.acpArgs)...)
	if !opts.ReadOnly && !opts.NoCodeAccess {
		return args
	}
	filtered := args[:0]
	for i := 0; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		switch flag {
		case "--yolo", "--always-approve", "--dangerously-skip-permissions", "--allow-all-tools", "--allow-all":
			continue
		case "--permission-mode", "--approval-mode":
			if !inline && i+1 < len(args) {
				value = args[i+1]
			}
			if acpBypassMode(value) {
				if !inline {
					i++
				}
				continue
			}
		}
		filtered = append(filtered, args[i])
	}
	return filtered
}

// selectACPAutoApproveMode picks a non-interactive auto-approve mode when advertised.
// Never pick "dontAsk", which rejects MCP/deferred tools on CodeBuddy ACP.
func selectACPAutoApproveMode(available []string) string {
	for _, want := range []string{"bypassPermissions", "yolo", "bypass"} {
		for _, candidate := range available {
			if strings.TrimSpace(candidate) == want {
				return want
			}
		}
	}
	return ""
}

func resolveACPToolName(upd map[string]any, input map[string]any) string {
	name := extractStringField(upd, "title", "name")
	if input != nil && (name == "" || strings.EqualFold(name, "DeferExecuteTool")) {
		if inner := extractStringField(input, "toolName"); inner != "" {
			return inner
		}
	}
	return name
}

func extractACPUsageFields(upd map[string]any) (in, out, cached int64, ok bool) {
	meta, _ := upd["_meta"].(map[string]any)
	if meta == nil {
		return 0, 0, 0, false
	}
	usage, _ := meta["usage"].(map[string]any)
	if usage == nil {
		return 0, 0, 0, false
	}
	in = extractInt64Field(usage, "inputTokens", "prompt_tokens")
	out = extractInt64Field(usage, "outputTokens", "completion_tokens")
	if det, _ := usage["inputTokensDetails"].(map[string]any); det != nil {
		cached = extractInt64Field(det, "cached_tokens", "cachedTokens")
	}
	if cached == 0 {
		if det, _ := usage["prompt_tokens_details"].(map[string]any); det != nil {
			cached = extractInt64Field(det, "cached_tokens", "cachedTokens")
		}
	}
	if cached == 0 {
		cached = extractInt64Field(usage, "cacheReadInputTokens", "cache_read_input_tokens")
	}
	return in, out, cached, in > 0 || out > 0
}

func filterACPExtraArgs(args []string, baseArgs []string) []string {
	if len(args) == 0 {
		return nil
	}
	baseSet := make(map[string]bool, len(baseArgs))
	for _, a := range baseArgs {
		baseSet[a] = true
	}
	out := make([]string, 0, len(args))
	for _, a := range args {
		if a == "acp" || a == "--acp" || baseSet[a] {
			continue
		}
		out = append(out, a)
	}
	return out
}

func executeACP(
	ctx context.Context,
	logger *slog.Logger,
	spec cliProviderSpec,
	binPath string,
	binDir string,
	prompt string,
	opts BackendExecOptions,
) (*BackendSession, error) {
	if logger == nil {
		logger = slog.Default()
	}

	cwd := opts.Cwd
	if cwd == "" {
		cwd = "."
	}
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		return nil, fmt.Errorf("%s resolve cwd: %w", spec.id, err)
	}

	mcpServers, err := buildACPMcpServers(opts.McpConfig)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", spec.id, err)
	}

	args := acpLaunchArgs(spec, opts)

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
	cmd.Dir = absCwd
	cmd.Env = buildSanitizedCLIEnv(opts.Env, binDir, spec.staticEnv...)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("%s stdout pipe: %w", spec.id, err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("%s stdin pipe: %w", spec.id, err)
	}
	stderrCap := newStderrRing(4096)
	cmd.Stderr = stderrCap

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		cancel()
		return nil, fmt.Errorf("start %s acp: %w", spec.id, err)
	}

	msgCh := make(chan BackendMessage, 256)
	resCh := make(chan BackendResult, 1)

	var acceptUpdates atomic.Bool
	var textMu sync.Mutex
	var outputBuf strings.Builder
	var toolNamesMu sync.Mutex
	toolNames := make(map[string]string)
	emittedToolCalls := make(map[string]bool)
	var usageMu sync.Mutex
	usageMap := make(map[string]domain.TokenUsage)
	var lastUsageIn, lastUsageOut, lastUsageCached int64
	var sentACPInit atomic.Bool
	activeModel := strings.TrimSpace(opts.Model)
	if activeModel == "" {
		activeModel = spec.id
	}

	emitMsg := func(m BackendMessage) {
		select {
		case msgCh <- m:
		case <-runCtx.Done():
		}
	}

	var conn *jsonRPCConn
	onRequest := func(id json.RawMessage, method string, params json.RawMessage) {
		if method == "session/request_permission" {
			if optID, ok := selectACPPermissionOption(params, opts.ReadOnly, opts.NoCodeAccess); ok {
				_ = conn.Respond(id, map[string]any{
					"outcome": map[string]any{
						"outcome":  "selected",
						"optionId": optID,
					},
				})
				return
			}
			_ = conn.Respond(id, map[string]any{
				"outcome": map[string]any{
					"outcome": "cancelled",
				},
			})
			return
		}
		_ = conn.RespondError(id, -32601, "method not found: "+method)
	}

	onNotification := func(method string, paramsRaw json.RawMessage) {
		if method != "session/update" && method != "session/notification" {
			return
		}
		if !acceptUpdates.Load() {
			return
		}
		var env struct {
			Update map[string]any `json:"update"`
		}
		if json.Unmarshal(paramsRaw, &env) != nil || env.Update == nil {
			return
		}
		upd := env.Update
		kind := extractStringField(upd, "sessionUpdate", "type")
		switch kind {
		case "agent_message_chunk":
			text := extractACPContentText(upd["content"])
			if text != "" {
				textMu.Lock()
				outputBuf.WriteString(text)
				textMu.Unlock()
				emitMsg(BackendMessage{Type: "text", Content: text})
			}
		case "agent_thought_chunk":
			text := extractACPContentText(upd["content"])
			if text != "" {
				emitMsg(BackendMessage{Type: "thinking", Content: text})
			}
		case "tool_call":
			callID := extractStringField(upd, "toolCallId", "id")
			status := strings.ToLower(strings.TrimSpace(extractStringField(upd, "status")))
			var input map[string]any
			if ri, ok := upd["rawInput"].(map[string]any); ok && len(ri) > 0 {
				input = ri
			}
			name := resolveACPToolName(upd, input)
			if callID != "" && name != "" {
				toolNamesMu.Lock()
				prev := toolNames[callID]
				if prev == "" || strings.EqualFold(prev, "DeferExecuteTool") || !strings.EqualFold(name, "DeferExecuteTool") {
					toolNames[callID] = name
				}
				toolNamesMu.Unlock()
			}
			if callID != "" && status == "in_progress" && len(input) == 0 {
				emitMsg(BackendMessage{Type: "status", Status: "tool_in_progress", CallID: callID, Tool: name})
				return
			}
			if callID != "" {
				toolNamesMu.Lock()
				if emittedToolCalls[callID] {
					toolNamesMu.Unlock()
					return
				}
				emittedToolCalls[callID] = true
				if stored := toolNames[callID]; stored != "" && (name == "" || strings.EqualFold(name, "DeferExecuteTool")) {
					name = stored
				}
				toolNamesMu.Unlock()
			}
			emitMsg(BackendMessage{
				Type:   "tool-use",
				Tool:   name,
				CallID: callID,
				Input:  input,
			})
		case "tool_call_update":
			callID := extractStringField(upd, "toolCallId", "id")
			var input map[string]any
			if ri, ok := upd["rawInput"].(map[string]any); ok {
				input = ri
			}
			name := resolveACPToolName(upd, input)
			if callID != "" && name != "" && !strings.EqualFold(name, "DeferExecuteTool") {
				toolNamesMu.Lock()
				toolNames[callID] = name
				toolNamesMu.Unlock()
			}
			status := strings.ToLower(strings.TrimSpace(extractStringField(upd, "status")))
			if status != "completed" && status != "failed" && status != "error" {
				if callID != "" && (status == "in_progress" || status == "running" || status == "pending") {
					emitMsg(BackendMessage{Type: "status", Status: "tool_in_progress", CallID: callID, Tool: name})
				}
				return
			}
			normStatus := status
			if status == "error" {
				normStatus = "failed"
			}
			if callID != "" {
				toolNamesMu.Lock()
				stored := toolNames[callID]
				toolNamesMu.Unlock()
				if stored != "" && (name == "" || strings.EqualFold(name, "DeferExecuteTool")) {
					name = stored
				}
			}
			outText := extractACPToolUpdateOutput(upd)
			if outText == "" {
				outText = normStatus
			}
			emitMsg(BackendMessage{
				Type:   "tool-result",
				Tool:   name,
				CallID: callID,
				Status: normStatus,
				Output: outText,
			})
		case "usage_update":
			in, out, cached, ok := extractACPUsageFields(upd)
			if !ok {
				return
			}
			usageMu.Lock()
			modelKey := activeModel
			if in == lastUsageIn && out == lastUsageOut {
				if lastUsageCached == 0 && cached > 0 {
					cur := usageMap[modelKey]
					cur.CacheReadTokens += cached
					usageMap[modelKey] = cur
					lastUsageCached = cached
				}
				usageMu.Unlock()
				return
			}
			lastUsageIn = in
			lastUsageOut = out
			lastUsageCached = cached
			cur := usageMap[modelKey]
			cur.InputTokens += in
			cur.OutputTokens += out
			cur.CacheReadTokens += cached
			usageMap[modelKey] = cur
			usageMu.Unlock()
		case "available_commands_update":
			if cmds := extractACPAvailableCommands(upd["availableCommands"], 60); len(cmds) > 0 && sentACPInit.CompareAndSwap(false, true) {
				emitMsg(BackendMessage{
					Type: "runtime-init",
					Input: map[string]any{
						"slashCommands": cmds,
					},
				})
			}
		}
	}

	conn = newJSONRPCConn(stdin, stdout, onNotification, onRequest)
	conn.Start()

	go func() {
		defer cancel()
		defer close(resCh)

		startTime := time.Now()
		var sessionID string

		cleanupProcess := func(grace time.Duration) {
			conn.Close()
			killTimer := killProcessGroup(cmd, grace)
			waitTimeout := grace + 3*time.Second
			if grace <= 0 {
				waitTimeout = 2 * time.Second
			}
			select {
			case <-conn.Done():
			case <-time.After(waitTimeout):
				_ = killProcessGroup(cmd, 0)
				_ = stdout.Close()
				select {
				case <-conn.Done():
				case <-time.After(1 * time.Second):
				}
			}
			_ = cmd.Wait()
			finishProcessGroupKill(cmd, killTimer)
		}

		failResult := func(status, errMsg string) {
			cleanupProcess(0)
			close(msgCh)
			if tail := strings.TrimSpace(stderrCap.String()); errMsg != "" && tail != "" {
				errMsg = errMsg + "\n" + tail
			}
			resCh <- BackendResult{
				Status:     status,
				Error:      errMsg,
				DurationMs: time.Since(startTime).Milliseconds(),
				SessionID:  sessionID,
			}
		}

		initCtx, initCancel := context.WithTimeout(runCtx, 30*time.Second)
		_, err := conn.Request(initCtx, "initialize", map[string]any{
			"protocolVersion": 1,
			"clientCapabilities": map[string]any{
				"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
				"terminal": false,
			},
			"clientInfo": map[string]any{"name": "agentplatform", "version": "0.1"},
		})
		initCancel()
		if err != nil {
			failResult(statusFromRunCtx(runCtx, "failed"), fmt.Sprintf("%s acp initialize failed: %v", spec.id, err))
			return
		}

		setupCtx, setupCancel := context.WithTimeout(runCtx, 45*time.Second)
		var sessRaw json.RawMessage
		if opts.ResumeSessionID != "" {
			method := spec.acpResumeMethod
			if method == "" {
				method = "session/load"
			}
			sessRaw, err = conn.Request(setupCtx, method, map[string]any{
				"sessionId":  opts.ResumeSessionID,
				"cwd":        absCwd,
				"mcpServers": mcpServers,
			})
		} else {
			sessRaw, err = conn.Request(setupCtx, "session/new", map[string]any{
				"cwd":        absCwd,
				"mcpServers": mcpServers,
			})
		}
		setupCancel()
		if err != nil {
			failResult(statusFromRunCtx(runCtx, "failed"), err.Error())
			return
		}

		var sessMeta struct {
			SessionID string `json:"sessionId"`
			Models    struct {
				CurrentModelID string `json:"currentModelId"`
			} `json:"models"`
			Modes struct {
				CurrentModeID  string `json:"currentModeId"`
				AvailableModes []struct {
					ID string `json:"id"`
				} `json:"availableModes"`
			} `json:"modes"`
			ConfigOptions []struct {
				ID           string          `json:"id"`
				Category     string          `json:"category"`
				CurrentValue json.RawMessage `json:"currentValue"`
				Options      json.RawMessage `json:"options"`
			} `json:"configOptions"`
		}
		_ = json.Unmarshal(sessRaw, &sessMeta)
		sessionID = strings.TrimSpace(sessMeta.SessionID)
		if sessionID == "" && opts.ResumeSessionID != "" {
			sessionID = opts.ResumeSessionID
		}
		if sessionID == "" {
			failResult("failed", spec.id+" acp returned empty sessionId")
			return
		}
		emitMsg(BackendMessage{Type: "status", Status: "running", SessionID: sessionID})

		var modelConfigID, effortConfigID, modeConfigID, curModelCfgVal, curModeCfgVal string
		var availModes []string
		for _, m := range sessMeta.Modes.AvailableModes {
			if id := strings.TrimSpace(m.ID); id != "" {
				availModes = append(availModes, id)
			}
		}
		for _, opt := range sessMeta.ConfigOptions {
			if opt.ID == "model" || opt.Category == "model" {
				modelConfigID = opt.ID
				curModelCfgVal = jsonRawString(opt.CurrentValue)
			}
			if opt.ID == "thought_level" || opt.ID == "effort" || opt.ID == "reasoning_effort" ||
				opt.Category == "thought_level" || opt.Category == "effort" {
				if effortConfigID == "" {
					effortConfigID = opt.ID
				}
			}
			if opt.ID == "mode" || opt.Category == "mode" {
				modeConfigID = opt.ID
				curModeCfgVal = jsonRawString(opt.CurrentValue)
				var choices []struct {
					Value string `json:"value"`
				}
				if len(opt.Options) > 0 && json.Unmarshal(opt.Options, &choices) == nil {
					for _, c := range choices {
						if v := strings.TrimSpace(c.Value); v != "" {
							availModes = append(availModes, v)
						}
					}
				}
			}
		}

		curModel := strings.TrimSpace(sessMeta.Models.CurrentModelID)
		if curModel == "" {
			curModel = curModelCfgVal
		}
		if strings.TrimSpace(opts.Model) == "" && curModel != "" {
			usageMu.Lock()
			activeModel = curModel
			usageMu.Unlock()
		}

		curMode := strings.TrimSpace(sessMeta.Modes.CurrentModeID)
		if curMode == "" {
			curMode = curModeCfgVal
		}
		restricted := opts.ReadOnly || opts.NoCodeAccess
		targetMode := acpSessionMode(availModes, restricted)
		if restricted && acpBypassMode(curMode) && targetMode == "" {
			if !slices.Contains(availModes, "default") {
				failResult("failed", "ACP session has no interactive or read-only permission mode")
				return
			}
			targetMode = "default"
		}
		if targetMode != "" && targetMode != curMode {
			cfgCtx, cfgCancel := context.WithTimeout(runCtx, 15*time.Second)
			if modeConfigID != "" {
				_, err = conn.Request(cfgCtx, "session/set_config_option", map[string]any{
					"sessionId": sessionID,
					"configId":  modeConfigID,
					"value":     targetMode,
				})
			} else {
				_, err = conn.Request(cfgCtx, "session/set_mode", map[string]any{
					"sessionId": sessionID,
					"modeId":    targetMode,
				})
			}
			cfgCancel()
			if restricted && acpBypassMode(curMode) && err != nil {
				failResult("failed", fmt.Sprintf("leave ACP bypass mode: %v", err))
				return
			}
		}

		if model := strings.TrimSpace(opts.Model); model != "" {
			if model != curModel {
				cfgCtx, cfgCancel := context.WithTimeout(runCtx, 15*time.Second)
				if modelConfigID != "" {
					_, _ = conn.Request(cfgCtx, "session/set_config_option", map[string]any{
						"sessionId": sessionID,
						"configId":  modelConfigID,
						"value":     model,
					})
				} else {
					_, _ = conn.Request(cfgCtx, "session/set_model", map[string]any{
						"sessionId": sessionID,
						"modelId":   model,
					})
				}
				cfgCancel()
			}
		}

		if effort := strings.TrimSpace(opts.ThinkingLevel); effort != "" && effortConfigID != "" {
			cfgCtx, cfgCancel := context.WithTimeout(runCtx, 15*time.Second)
			_, _ = conn.Request(cfgCtx, "session/set_config_option", map[string]any{
				"sessionId": sessionID,
				"configId":  effortConfigID,
				"value":     effort,
			})
			cfgCancel()
		}

		acceptUpdates.Store(true)
		_, promptErr := conn.Request(runCtx, "session/prompt", map[string]any{
			"sessionId": sessionID,
			"prompt":    []map[string]any{{"type": "text", "text": prompt}},
		})

		if runCtx.Err() != nil {
			cleanupProcess(1 * time.Second)
		} else {
			cleanupProcess(time.Second)
		}

		close(msgCh)

		textMu.Lock()
		finalOut := outputBuf.String()
		textMu.Unlock()

		status := "completed"
		errMsg := ""
		switch {
		case errors.Is(runCtx.Err(), context.DeadlineExceeded):
			status = "timeout"
			errMsg = formatCLITimeoutMessage(spec.id, opts.Timeout)
		case errors.Is(runCtx.Err(), context.Canceled):
			status = "aborted"
			errMsg = "execution cancelled"
		case promptErr != nil:
			status = "failed"
			errMsg = promptErr.Error()
		}
		if errMsg != "" {
			if tail := strings.TrimSpace(stderrCap.String()); tail != "" {
				errMsg = errMsg + "\n" + tail
			}
			if spec.id == "codebuddy" {
				lower := strings.ToLower(errMsg)
				if strings.Contains(lower, "401") ||
					strings.Contains(lower, "unauthorized") ||
					strings.Contains(lower, "unauthenticated") ||
					strings.Contains(lower, "not logged in") {
					errMsg += "（本机 CodeBuddy 登录态已失效，请在终端运行 codebuddy 执行 /login 重新登录后重试）"
				}
			}
			finalOut = ""
		}

		var outUsage map[string]domain.TokenUsage
		usageMu.Lock()
		if len(usageMap) > 0 {
			outUsage = make(map[string]domain.TokenUsage, len(usageMap))
			for k, v := range usageMap {
				outUsage[k] = v
			}
		}
		usageMu.Unlock()

		resCh <- BackendResult{
			Status:     status,
			Output:     finalOut,
			Error:      errMsg,
			Usage:      outUsage,
			DurationMs: time.Since(startTime).Milliseconds(),
			SessionID:  sessionID,
		}
	}()

	return &BackendSession{Messages: msgCh, Result: resCh}, nil
}

func extractACPContentText(raw any) string {
	switch v := raw.(type) {
	case map[string]any:
		if txt, ok := v["text"].(string); ok {
			return txt
		}
		if inner, ok := v["content"]; ok {
			return extractACPContentText(inner)
		}
	case []any:
		var parts []string
		for _, item := range v {
			if s := extractACPContentText(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func extractACPToolUpdateOutput(upd map[string]any) string {
	if rawOut := upd["rawOutput"]; rawOut != nil {
		switch v := rawOut.(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				return v
			}
		case map[string]any:
			if s := extractStringField(v, "output", "text", "message", "error"); s != "" {
				return s
			}
			if b, err := json.Marshal(v); err == nil {
				return string(b)
			}
		}
	}
	return extractACPContentText(upd["content"])
}

func discoverACPModelsLive(ctx context.Context, binPath string, acpArgs []string) (string, []ProviderModelOption, []ThinkingLevelOption, error) {
	if len(acpArgs) == 0 {
		acpArgs = []string{"--acp"}
	}
	workDir := safeTempDir()
	cmd := exec.Command(binPath, acpArgs...)
	configureManagedCmd(cmd)
	cmd.Dir = workDir
	cmd.Env = buildSanitizedCLIEnv(nil, filepath.Dir(binPath))
	cmd.Stderr = nil

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", nil, nil, fmt.Errorf("acp stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return "", nil, nil, fmt.Errorf("acp stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return "", nil, nil, fmt.Errorf("start acp probe: %w", err)
	}

	conn := newJSONRPCConn(stdin, stdout, nil, nil)
	conn.Start()
	defer func() {
		conn.Close()
		killTimer := killProcessGroup(cmd, 0)
		<-conn.Done()
		_ = cmd.Wait()
		if killTimer != nil {
			killTimer.Stop()
		}
	}()

	// Wait for initialize before session/new (required by Devin ACP).
	if _, err := conn.Request(ctx, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
		"clientInfo": map[string]any{"name": "agentplatform-probe", "version": "0.1"},
	}); err != nil {
		return "", nil, nil, fmt.Errorf("acp initialize: %w", err)
	}

	sessRes, err := conn.Request(ctx, "session/new", map[string]any{
		"cwd":        workDir,
		"mcpServers": []any{},
	})
	if err != nil {
		return "", nil, nil, fmt.Errorf("acp session/new: %w", err)
	}

	defModel, models, cliLevels := parseACPSessionNewModels(sessRes)
	if len(models) == 0 {
		return "", nil, nil, fmt.Errorf("acp returned empty model catalog")
	}
	return defModel, models, cliLevels, nil
}

func jsonRawString(raw json.RawMessage) string {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

func parseACPSessionNewModels(rawResult json.RawMessage) (string, []ProviderModelOption, []ThinkingLevelOption) {
	type acpConfigChoice struct {
		Value       string `json:"value"`
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	var parsed struct {
		Models struct {
			CurrentModelID  string `json:"currentModelId"`
			AvailableModels []struct {
				ModelID     string `json:"modelId"`
				Name        string `json:"name"`
				Description string `json:"description"`
				Meta        struct {
					EffortOptions []struct {
						Value       string `json:"value"`
						Name        string `json:"name"`
						Description string `json:"description"`
					} `json:"effortOptions"`
				} `json:"_meta"`
			} `json:"availableModels"`
		} `json:"models"`
		ConfigOptions []struct {
			ID           string          `json:"id"`
			Category     string          `json:"category"`
			CurrentValue json.RawMessage `json:"currentValue"`
			Options      json.RawMessage `json:"options"`
		} `json:"configOptions"`
	}
	if len(rawResult) == 0 || json.Unmarshal(rawResult, &parsed) != nil {
		return "", nil, nil
	}

	var fallbackLevels []ThinkingLevelOption
	var configModelID string
	var configModels []ProviderModelOption

	for _, opt := range parsed.ConfigOptions {
		switch {
		case opt.ID == "thought_level" || opt.ID == "effort" || opt.ID == "reasoning_effort" ||
			opt.Category == "thought_level" || opt.Category == "effort":
			if len(fallbackLevels) == 0 {
				var choices []acpConfigChoice
				if len(opt.Options) > 0 && json.Unmarshal(opt.Options, &choices) == nil {
					for _, choice := range choices {
						val := strings.TrimSpace(choice.Value)
						if val == "" || strings.EqualFold(val, "enabled") {
							continue
						}
						lbl := strings.TrimSpace(choice.Name)
						if lbl == "" {
							lbl = formatThinkingLabel(val)
						}
						fallbackLevels = append(fallbackLevels, ThinkingLevelOption{
							Value:       val,
							Label:       lbl,
							Description: strings.TrimSpace(choice.Description),
						})
					}
				}
			}
		case opt.ID == "model" || opt.Category == "model":
			configModelID = jsonRawString(opt.CurrentValue)
			var choices []acpConfigChoice
			if len(opt.Options) > 0 && json.Unmarshal(opt.Options, &choices) == nil {
				for _, choice := range choices {
					val := strings.TrimSpace(choice.Value)
					if val == "" {
						continue
					}
					lbl := strings.TrimSpace(choice.Name)
					if lbl == "" {
						lbl = val
					}
					configModels = append(configModels, ProviderModelOption{
						ID:        val,
						Label:     lbl,
						IsDefault: configModelID != "" && val == configModelID,
					})
				}
			}
		}
	}

	defaultModel := strings.TrimSpace(parsed.Models.CurrentModelID)
	if defaultModel == "" {
		defaultModel = configModelID
	}

	var models []ProviderModelOption
	if len(parsed.Models.AvailableModels) > 0 {
		models = make([]ProviderModelOption, 0, len(parsed.Models.AvailableModels))
		for _, m := range parsed.Models.AvailableModels {
			id := strings.TrimSpace(m.ModelID)
			if id == "" {
				continue
			}
			label := strings.TrimSpace(m.Name)
			if label == "" {
				label = id
			}
			var levels []ThinkingLevelOption
			for _, eo := range m.Meta.EffortOptions {
				val := strings.TrimSpace(eo.Value)
				if val == "" || strings.EqualFold(val, "enabled") {
					continue
				}
				lbl := strings.TrimSpace(eo.Name)
				if lbl == "" {
					lbl = formatThinkingLabel(val)
				}
				levels = append(levels, ThinkingLevelOption{
					Value:       val,
					Label:       lbl,
					Description: strings.TrimSpace(eo.Description),
				})
			}
			if len(levels) == 0 && len(fallbackLevels) > 0 {
				levels = append([]ThinkingLevelOption(nil), fallbackLevels...)
			}
			var thinking *ModelThinkingCatalog
			if len(levels) > 0 {
				thinking = &ModelThinkingCatalog{SupportedLevels: levels}
			}
			models = append(models, ProviderModelOption{
				ID:        id,
				Label:     label,
				IsDefault: defaultModel != "" && id == defaultModel,
				Thinking:  thinking,
			})
		}
	} else if len(configModels) > 0 {
		for i := range configModels {
			if len(fallbackLevels) > 0 {
				configModels[i].Thinking = &ModelThinkingCatalog{
					SupportedLevels: append([]ThinkingLevelOption(nil), fallbackLevels...),
				}
			}
		}
		models = configModels
	}

	return defaultModel, models, fallbackLevels
}

func extractACPAvailableCommands(raw any, limit int) []string {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if limit > 0 && len(out) >= limit {
			break
		}
		var name string
		switch v := item.(type) {
		case string:
			name = strings.TrimSpace(v)
		case map[string]any:
			name = strings.TrimSpace(extractStringField(v, "name", "command", "id"))
		}
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}
