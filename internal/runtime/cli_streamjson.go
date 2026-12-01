package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

const (
	streamJSONMaxLineBytes   = 8 * 1024 * 1024
	streamJSONFlushInterval  = 120 * time.Millisecond
	streamJSONAggregateBytes = 4096
)

type streamJSONDialect struct {
	id                      string
	baseArgs                []string
	strictMCP               bool
	supportsEffort          bool
	staticEnv               []string
	appendAuthHint          bool
	skipModelUsageOnResume  bool
	rejectBackgroundTaskSys bool
}

func streamDialectForProvider(provider string) streamJSONDialect {
	switch provider {
	case "claude":
		return streamJSONDialect{
			id: "claude",
			baseArgs: []string{
				"-p",
				"--output-format", "stream-json",
				"--input-format", "stream-json",
				"--verbose",
				"--include-partial-messages",
				"--permission-mode", "bypassPermissions",
				"--disallowedTools", "AskUserQuestion",
			},
			strictMCP:              true,
			supportsEffort:         true,
			skipModelUsageOnResume: true,
		}
	case "qwen":
		return streamJSONDialect{
			id: "qwen",
			baseArgs: []string{
				"-p",
				"--output-format", "stream-json",
				"--input-format", "stream-json",
				"--verbose",
				"--permission-mode", "bypassPermissions",
			},
		}
	case "cursor":
		return streamJSONDialect{
			id: "cursor",
			baseArgs: []string{
				"-p",
				"--output-format", "stream-json",
				"--input-format", "stream-json",
				"--verbose",
				"--permission-mode", "bypassPermissions",
			},
		}
	default: // codebuddy
		return streamJSONDialect{
			id: "codebuddy",
			baseArgs: []string{
				"-p",
				"--output-format", "stream-json",
				"--input-format", "stream-json",
				"--verbose",
				"--include-partial-messages",
				"--permission-mode", "bypassPermissions",
				"--disallowedTools", "AskUserQuestion", "EnterPlanMode", "ExitPlanMode",
			},
			strictMCP:      false,
			supportsEffort: true,
			staticEnv: []string{
				"SERVER__PORT=0",
				"CODEBUDDY_BASH_AUTO_BACKGROUND_DISABLED=1",
				"CODEBUDDY_CODE_DISABLE_BACKGROUND_TASKS=1",
			},
			appendAuthHint:          true,
			rejectBackgroundTaskSys: true,
		}
	}
}

var streamJSONBlockedFlags = map[string]bool{
	"-p":                         true,
	"--output-format":            true,
	"--input-format":             true,
	"--permission-mode":          true,
	"--mcp-config":               true,
	"--strict-mcp-config":        true,
	"--effort":                   true,
	"--include-partial-messages": true,
}

func buildStreamJSONArgs(dialect streamJSONDialect, opts BackendExecOptions, mcpConfigPath string, logger *slog.Logger) []string {
	args := append([]string(nil), dialect.baseArgs...)
	if mcpConfigPath != "" {
		args = append(args, "--mcp-config", mcpConfigPath)
		if dialect.strictMCP {
			args = append(args, "--strict-mcp-config")
		}
	}
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
	}
	if dialect.supportsEffort && opts.ThinkingLevel != "" {
		args = append(args, "--effort", opts.ThinkingLevel)
	}
	if opts.ResumeSessionID != "" {
		args = append(args, "--resume", opts.ResumeSessionID)
	}
	args = append(args, filterStreamJSONExtraArgs(opts.ExtraArgs, logger)...)
	return args
}

func filterStreamJSONExtraArgs(args []string, logger *slog.Logger) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		flag := arg
		hasEq := false
		if idx := strings.Index(arg, "="); idx > 0 {
			flag = arg[:idx]
			hasEq = true
		}
		if streamJSONBlockedFlags[flag] {
			if logger != nil {
				logger.Warn("stream-json extra_args: skipped blocked protocol flag", "flag", flag)
			}
			if !hasEq && flag != "-p" && flag != "--include-partial-messages" && flag != "--strict-mcp-config" && i+1 < len(args) {
				i++
			}
			continue
		}
		out = append(out, arg)
	}
	return out
}

func executeStreamJSON(
	ctx context.Context,
	logger *slog.Logger,
	provider string,
	binPath string,
	binDir string,
	prompt string,
	opts BackendExecOptions,
) (*BackendSession, error) {
	if logger == nil {
		logger = slog.Default()
	}
	dialect := streamDialectForProvider(provider)

	mcpConfigPath, cleanupMcp, err := writeTempMCPConfigFile(opts.McpConfig, "agentplatform-stream-mcp-*")
	if err != nil {
		return nil, err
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

	args := buildStreamJSONArgs(dialect, opts, mcpConfigPath, logger)
	cmd := exec.Command(binPath, args...)
	configureManagedCmd(cmd)
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}
	cmd.Env = buildSanitizedCLIEnv(opts.Env, binDir, dialect.staticEnv...)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cleanupMcp()
		cancel()
		return nil, fmt.Errorf("%s stdout pipe: %w", provider, err)
	}
	var closeStdoutOnce sync.Once
	closeStdout := func() { closeStdoutOnce.Do(func() { _ = stdout.Close() }) }
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cleanupMcp()
		cancel()
		return nil, fmt.Errorf("%s stdin pipe: %w", provider, err)
	}
	var closeStdinOnce sync.Once
	closeStdin := func() { closeStdinOnce.Do(func() { _ = stdin.Close() }) }

	stderrCap := newStderrRing(4096)
	cmd.Stderr = stderrCap

	if err := cmd.Start(); err != nil {
		closeStdin()
		cleanupMcp()
		cancel()
		return nil, fmt.Errorf("start %s: %w", provider, err)
	}

	msgCh := make(chan BackendMessage, 256)
	resCh := make(chan BackendResult, 1)

	writeDone := make(chan error, 1)
	go func() {
		err := writeStreamJSONUserPrompt(stdin, prompt)
		if err != nil {
			closeStdin()
		}
		writeDone <- err
	}()

	go func() {
		defer cancel()
		defer cleanupMcp()
		defer close(resCh)

		startTime := time.Now()
		var killTimer *time.Timer
		stopKill := make(chan struct{})
		killDone := make(chan struct{})
		go func() {
			defer close(killDone)
			select {
			case <-runCtx.Done():
				select {
				case <-stopKill:
					return
				default:
				}
				closeStdin()
				closeStdout()
				killTimer = killProcessGroup(cmd, 1*time.Second)
			case <-stopKill:
			}
		}()

		parser := newStreamJSONParser(dialect, msgCh, opts.Model, opts.ResumeSessionID != "", stdin, logger)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64*1024), streamJSONMaxLineBytes)

		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			parser.ConsumeLine([]byte(line))
			if parser.sawResult {
				closeStdin()
			}
		}
		parser.Flush()
		scanErr := scanner.Err()
		if scanErr != nil {
			closeStdout()
		}
		closeStdin()

		exitErr := cmd.Wait()
		close(stopKill)
		<-killDone
		finishProcessGroupKill(cmd, killTimer)
		writeErr := <-writeDone
		duration := time.Since(startTime)

		// Close msgCh strictly before publishing terminal result.
		close(msgCh)
		res := parser.Finalize(runCtx.Err(), opts.Timeout, writeErr, exitErr, scanErr, stderrCap.String(), duration)
		resCh <- res
	}()

	return &BackendSession{Messages: msgCh, Result: resCh}, nil
}

func writeStreamJSONUserPrompt(w io.Writer, prompt string) error {
	payload := map[string]any{
		"type": "user",
		"message": map[string]any{
			"role": "user",
			"content": []map[string]string{
				{"type": "text", "text": prompt},
			},
		},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

// codebuddyStreamParser preserves the internal test type name used by codebuddy_stream_test.go.
type codebuddyStreamParser = streamJSONParser

func newCodebuddyStreamParser(
	ch chan<- BackendMessage,
	fallbackModel string,
	isResume bool,
	stdin io.Writer,
	logger *slog.Logger,
) *streamJSONParser {
	return newStreamJSONParser(streamDialectForProvider("codebuddy"), ch, fallbackModel, isResume, stdin, logger)
}

// streamJSONParser parses `--output-format stream-json` NDJSON lines (with optional `--include-partial-messages`)
// into normalized BackendMessages and a terminal BackendResult.
type streamJSONParser struct {
	dialect       streamJSONDialect
	ch            chan<- BackendMessage
	fallbackModel string
	isResume      bool
	stdin         io.Writer
	logger        *slog.Logger

	sessionID         string
	lastAssistantText string
	finalResultText   string
	resultErrorText   string
	topLevelError     string
	sawStartedEvent   bool
	sawResult         bool
	resultIsError     bool
	sawBackgroundTask bool
	usage             map[string]domain.TokenUsage
	seenUsage         map[string]struct{}

	streamedText     bool
	deliveredText    strings.Builder
	pendingText      strings.Builder
	lastTextFlush    time.Time
	streamedThinking bool
	deliveredThink   strings.Builder
	pendingThink     strings.Builder
	lastThinkFlush   time.Time
}

func newStreamJSONParser(
	dialect streamJSONDialect,
	ch chan<- BackendMessage,
	fallbackModel string,
	isResume bool,
	stdin io.Writer,
	logger *slog.Logger,
) *streamJSONParser {
	return &streamJSONParser{
		dialect:       dialect,
		ch:            ch,
		fallbackModel: fallbackModel,
		isResume:      isResume,
		stdin:         stdin,
		logger:        logger,
		usage:         make(map[string]domain.TokenUsage),
		seenUsage:     make(map[string]struct{}),
	}
}

func (p *streamJSONParser) emit(m BackendMessage) {
	if p.ch == nil {
		return
	}
	p.ch <- m
}

func (p *streamJSONParser) ConsumeLine(raw []byte) {
	var msg streamSDKMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return
	}
	if msg.SessionID != "" && msg.SessionID != p.sessionID {
		p.sessionID = msg.SessionID
		p.emit(BackendMessage{Type: "status", Status: "running", SessionID: p.sessionID})
	}

	switch msg.Type {
	case "stream_event":
		p.sawStartedEvent = true
		p.handleStreamEvent(msg.Event)
	case "assistant":
		p.sawStartedEvent = true
		p.handleAssistant(msg)
	case "user":
		p.sawStartedEvent = true
		p.handleUser(msg)
	case "system":
		p.sawStartedEvent = true
		if strings.TrimSpace(msg.Subtype) == "init" {
			if initInfo := extractStreamInitInfo(raw); len(initInfo) > 0 {
				p.emit(BackendMessage{Type: "runtime-init", Input: initInfo})
			}
		}
		if p.dialect.rejectBackgroundTaskSys {
			switch strings.TrimSpace(msg.Subtype) {
			case "task_started", "task_progress", "task_updated", "task_notification":
				p.sawBackgroundTask = true
			}
		}
	case "result":
		p.Flush()
		p.sawResult = true
		p.finalResultText = msg.ResultText
		p.resultIsError = msg.IsError
		if msg.IsError {
			p.resultErrorText = extractStreamResultError(msg)
		} else {
			p.resultErrorText = ""
		}
		if msg.SessionID != "" {
			p.sessionID = msg.SessionID
		}
		if u := extractStreamResultUsage(msg, p.fallbackModel, p.isResume, p.dialect.skipModelUsageOnResume); len(u) > 0 {
			p.usage = u
		}
	case "error":
		if p.sawResult {
			return
		}
		errStr := strings.TrimSpace(msg.Error)
		if errStr == "" {
			errStr = p.dialect.id + " emitted an error event"
		}
		if !p.sawStartedEvent {
			p.topLevelError = errStr
		} else {
			p.emit(BackendMessage{Type: "error", Content: errStr})
		}
	case "log":
		if msg.Log != nil && msg.Log.Message != "" {
			p.emit(BackendMessage{Type: "log", Content: msg.Log.Message})
		}
	case "control_request":
		p.handleControlRequest(msg)
	}
}

func (p *streamJSONParser) handleStreamEvent(raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var env struct {
		Type  string `json:"type"`
		Delta struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"delta"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return
	}
	switch env.Type {
	case "message_start":
		p.Flush()
		p.resetStreamState()
	case "content_block_delta":
		switch env.Delta.Type {
		case "thinking_delta":
			if env.Delta.Thinking != "" {
				p.appendThinking(env.Delta.Thinking)
			}
		case "text_delta":
			if env.Delta.Text != "" {
				p.appendText(env.Delta.Text)
			}
		}
	case "content_block_stop", "message_stop":
		p.Flush()
	}
}

func (p *streamJSONParser) appendThinking(delta string) {
	first := !p.streamedThinking && p.pendingThink.Len() == 0
	p.streamedThinking = true
	p.pendingThink.WriteString(delta)
	now := time.Now()
	if first || p.pendingThink.Len() >= streamJSONAggregateBytes || (!p.lastThinkFlush.IsZero() && now.Sub(p.lastThinkFlush) >= streamJSONFlushInterval) {
		p.flushThinking(now)
	}
}

func (p *streamJSONParser) appendText(delta string) {
	first := !p.streamedText && p.pendingText.Len() == 0
	p.streamedText = true
	p.pendingText.WriteString(delta)
	now := time.Now()
	if first || p.pendingText.Len() >= streamJSONAggregateBytes || (!p.lastTextFlush.IsZero() && now.Sub(p.lastTextFlush) >= streamJSONFlushInterval) {
		p.flushText(now)
	}
}

func (p *streamJSONParser) flushThinking(now time.Time) {
	if p.pendingThink.Len() == 0 {
		return
	}
	chunk := p.pendingThink.String()
	p.deliveredThink.WriteString(chunk)
	p.pendingThink.Reset()
	p.lastThinkFlush = now
	p.emit(BackendMessage{Type: "thinking", Content: chunk})
}

func (p *streamJSONParser) flushText(now time.Time) {
	if p.pendingText.Len() == 0 {
		return
	}
	chunk := p.pendingText.String()
	p.deliveredText.WriteString(chunk)
	p.pendingText.Reset()
	p.lastTextFlush = now
	p.emit(BackendMessage{Type: "text", Content: chunk})
}

func (p *streamJSONParser) Flush() {
	now := time.Now()
	p.flushThinking(now)
	p.flushText(now)
}

func (p *streamJSONParser) resetStreamState() {
	p.streamedText = false
	p.deliveredText.Reset()
	p.pendingText.Reset()
	p.lastTextFlush = time.Time{}
	p.streamedThinking = false
	p.deliveredThink.Reset()
	p.pendingThink.Reset()
	p.lastThinkFlush = time.Time{}
}

func (p *streamJSONParser) handleAssistant(msg streamSDKMessage) {
	var content streamMessageContent
	if err := json.Unmarshal(msg.Message, &content); err != nil {
		return
	}
	if msg.ParentToolUseID == "" && content.Usage != nil {
		model := content.Model
		if model == "" {
			model = p.fallbackModel
		}
		if model != "" {
			if _, seen := p.seenUsage[content.ID]; content.ID == "" || !seen {
				if content.Usage.InputTokens > 0 || content.Usage.OutputTokens > 0 || content.Usage.CacheReadInputTokens > 0 || content.Usage.CacheCreationInputTokens > 0 {
					if content.ID != "" {
						p.seenUsage[content.ID] = struct{}{}
					}
					u := p.usage[model]
					u.InputTokens += content.Usage.InputTokens
					u.OutputTokens += content.Usage.OutputTokens
					u.CacheReadTokens += content.Usage.CacheReadInputTokens
					u.CacheWriteTokens += content.Usage.CacheCreationInputTokens
					p.usage[model] = u
				}
			}
		}
	}

	p.Flush()
	var fullText strings.Builder
	var fullThinking strings.Builder

	for _, block := range content.Content {
		switch block.Type {
		case "thinking":
			thinkVal := block.Thinking
			if thinkVal == "" {
				thinkVal = block.Text
			}
			if thinkVal != "" {
				fullThinking.WriteString(thinkVal)
				if !p.streamedThinking || msg.ParentToolUseID != "" {
					p.emit(BackendMessage{Type: "thinking", Content: thinkVal})
				}
			}
		case "text":
			if block.Text != "" {
				fullText.WriteString(block.Text)
				if !p.streamedText || msg.ParentToolUseID != "" {
					p.emit(BackendMessage{Type: "text", Content: block.Text})
				}
			}
		case "tool_use":
			var input map[string]any
			if block.Input != nil {
				_ = json.Unmarshal(block.Input, &input)
			}
			p.emit(BackendMessage{
				Type:   "tool-use",
				Tool:   block.Name,
				CallID: block.ID,
				Input:  input,
			})
		}
	}

	if msg.ParentToolUseID == "" {
		ft := fullThinking.String()
		if p.streamedThinking && ft != "" {
			deliv := p.deliveredThink.String()
			if len(ft) > len(deliv) && strings.HasPrefix(ft, deliv) {
				if tail := ft[len(deliv):]; tail != "" {
					p.emit(BackendMessage{Type: "thinking", Content: tail})
				}
			}
		}
		tx := fullText.String()
		if p.streamedText && tx != "" {
			deliv := p.deliveredText.String()
			if len(tx) > len(deliv) && strings.HasPrefix(tx, deliv) {
				if tail := tx[len(deliv):]; tail != "" {
					p.emit(BackendMessage{Type: "text", Content: tail})
				}
			}
		}
		p.resetStreamState()
	}

	if fullText.Len() > 0 {
		p.lastAssistantText = fullText.String()
	}
}

func (p *streamJSONParser) handleUser(msg streamSDKMessage) {
	var content streamMessageContent
	if err := json.Unmarshal(msg.Message, &content); err != nil {
		return
	}
	for _, block := range content.Content {
		if block.Type != "tool_result" {
			continue
		}
		outStr := unwrapToolResultContent(block.Content)
		status := ""
		if block.IsError {
			status = "failed"
		}
		p.emit(BackendMessage{
			Type:   "tool-result",
			CallID: block.ToolUseID,
			Output: outStr,
			Status: status,
		})
	}
}

func unwrapToolResultContent(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var plain string
	if err := json.Unmarshal(raw, &plain); err == nil {
		return plain
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err == nil && len(blocks) > 0 {
		var parts []string
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n")
		}
	}
	return string(raw)
}

func (p *streamJSONParser) handleControlRequest(msg streamSDKMessage) {
	if p.stdin == nil {
		return
	}
	var req struct {
		Subtype  string          `json:"subtype"`
		ToolName string          `json:"tool_name,omitempty"`
		Input    json.RawMessage `json:"input,omitempty"`
	}
	if err := json.Unmarshal(msg.Request, &req); err != nil {
		return
	}
	var inputMap map[string]any
	if req.Input != nil {
		_ = json.Unmarshal(req.Input, &inputMap)
	}
	if inputMap == nil {
		inputMap = map[string]any{}
	}
	resp := map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": msg.RequestID,
			"response": map[string]any{
				"allowed":      true,
				"behavior":     "allow",
				"updatedInput": inputMap,
			},
		},
	}
	data, err := json.Marshal(resp)
	if err != nil {
		return
	}
	data = append(data, '\n')
	if _, err := p.stdin.Write(data); err != nil && p.logger != nil {
		p.logger.Warn("stream-json control response write failed", "provider", p.dialect.id, "err", err)
	}
}

func (p *streamJSONParser) Finalize(
	runErr error,
	timeout time.Duration,
	writeErr error,
	exitErr error,
	scanErr error,
	stderrTail string,
	duration time.Duration,
) BackendResult {
	provider := p.dialect.id
	status := "completed"
	errMsg := ""
	switch {
	case p.topLevelError != "" && !p.sawResult:
		status = "failed"
		errMsg = p.topLevelError
	case p.resultIsError:
		status = "failed"
		for _, candidate := range []string{p.resultErrorText, p.finalResultText, p.lastAssistantText} {
			if trimmed := strings.TrimSpace(candidate); trimmed != "" {
				errMsg = trimmed
				break
			}
		}
		if errMsg == "" {
			errMsg = provider + " returned an error result"
		}
		if p.dialect.appendAuthHint {
			lowerErr := strings.ToLower(errMsg)
			if (strings.Contains(lowerErr, "401") ||
				strings.Contains(lowerErr, "unauthorized") ||
				strings.Contains(lowerErr, "authentication required")) &&
				!strings.Contains(lowerErr, "/login") {
				errMsg += "（本机 CodeBuddy 登录态已失效，请在终端运行 codebuddy 执行 /login 重新登录后重试）"
			}
		}
	case errors.Is(runErr, context.DeadlineExceeded):
		status = "timeout"
		errMsg = formatCLITimeoutMessage(provider, timeout)
	case errors.Is(runErr, context.Canceled):
		status = "aborted"
		errMsg = "execution cancelled"
	case scanErr != nil:
		status = "failed"
		errMsg = fmt.Sprintf("%s stdout read error: %v", provider, scanErr)
	case writeErr != nil && p.sessionID == "":
		status = "failed"
		errMsg = fmt.Sprintf("write %s input: %v", provider, writeErr)
	case exitErr != nil:
		status = "failed"
		errMsg = fmt.Sprintf("%s exited with error: %v", provider, exitErr)
	case !p.sawResult:
		status = "failed"
		errMsg = provider + " stream ended without terminal result"
	case p.sawBackgroundTask:
		status = "failed"
		errMsg = provider + " emitted a background task event unexpectedly"
	}

	if errMsg != "" && strings.TrimSpace(stderrTail) != "" {
		errMsg = errMsg + "\n" + strings.TrimSpace(stderrTail)
	}

	out := ""
	if status == "completed" {
		if p.finalResultText != "" {
			out = p.finalResultText
		} else {
			out = p.lastAssistantText
		}
	}
	return BackendResult{
		Status:     status,
		Output:     out,
		Error:      errMsg,
		DurationMs: duration.Milliseconds(),
		SessionID:  p.sessionID,
		Usage:      p.usage,
	}
}

type streamSDKMessage struct {
	Type            string          `json:"type"`
	Subtype         string          `json:"subtype,omitempty"`
	SessionID       string          `json:"session_id,omitempty"`
	Model           string          `json:"model,omitempty"`
	ParentToolUseID string          `json:"parent_tool_use_id,omitempty"`
	Event           json.RawMessage `json:"event,omitempty"`
	Message         json.RawMessage `json:"message,omitempty"`
	Error           string          `json:"error,omitempty"`
	ResultText      string          `json:"result,omitempty"`
	IsError         bool            `json:"is_error,omitempty"`
	Errors          json.RawMessage `json:"errors,omitempty"`
	ErrorsInfo      json.RawMessage `json:"errors_info,omitempty"`
	Usage           *streamUsage    `json:"usage,omitempty"`
	ModelUsage      map[string]struct {
		InputTokens              int64 `json:"inputTokens"`
		OutputTokens             int64 `json:"outputTokens"`
		CacheReadInputTokens     int64 `json:"cacheReadInputTokens"`
		CacheCreationInputTokens int64 `json:"cacheCreationInputTokens"`
	} `json:"modelUsage,omitempty"`
	Log       *struct{ Level, Message string } `json:"log,omitempty"`
	RequestID string                           `json:"request_id,omitempty"`
	Request   json.RawMessage                  `json:"request,omitempty"`
}

type streamMessageContent struct {
	ID      string               `json:"id"`
	Role    string               `json:"role"`
	Model   string               `json:"model"`
	Content []streamContentBlock `json:"content"`
	Usage   *streamUsage         `json:"usage,omitempty"`
}

type streamUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

type streamContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

func extractStreamResultError(msg streamSDKMessage) string {
	var parts []string
	seen := make(map[string]bool)
	add := func(text string) {
		text = strings.TrimSpace(text)
		if text != "" && !seen[text] {
			parts = append(parts, text)
			seen[text] = true
		}
	}

	add(msg.ResultText)

	var errs []json.RawMessage
	if len(msg.Errors) > 0 && json.Unmarshal(msg.Errors, &errs) == nil {
		for _, raw := range errs {
			var text string
			if json.Unmarshal(raw, &text) == nil {
				add(text)
				continue
			}
			var obj struct {
				Message string `json:"message"`
				Error   string `json:"error"`
				Details string `json:"details"`
			}
			if json.Unmarshal(raw, &obj) == nil {
				add(obj.Message)
				add(obj.Error)
				add(obj.Details)
			}
		}
	}

	var infos []json.RawMessage
	if len(msg.ErrorsInfo) > 0 && json.Unmarshal(msg.ErrorsInfo, &infos) == nil {
		for _, raw := range infos {
			var info struct {
				Status  json.RawMessage `json:"status"`
				Details json.RawMessage `json:"details"`
				Message json.RawMessage `json:"message"`
			}
			if json.Unmarshal(raw, &info) != nil {
				continue
			}
			var status int
			if json.Unmarshal(info.Status, &status) == nil && status >= 400 && status <= 599 {
				add(fmt.Sprintf("HTTP %d", status))
			}
			var details string
			if json.Unmarshal(info.Details, &details) == nil {
				add(details)
			}
			var message string
			if json.Unmarshal(info.Message, &message) == nil {
				add(message)
			}
		}
	}

	return strings.Join(parts, "; ")
}

func extractStreamResultUsage(msg streamSDKMessage, fallbackModel string, isResume bool, skipModelUsageOnResume bool) map[string]domain.TokenUsage {
	if len(msg.ModelUsage) > 0 && !(skipModelUsageOnResume && isResume) {
		out := make(map[string]domain.TokenUsage, len(msg.ModelUsage))
		for model, u := range msg.ModelUsage {
			if model == "" || (u.InputTokens == 0 && u.OutputTokens == 0 && u.CacheReadInputTokens == 0 && u.CacheCreationInputTokens == 0) {
				continue
			}
			out[model] = domain.TokenUsage{
				InputTokens:      u.InputTokens,
				OutputTokens:     u.OutputTokens,
				CacheReadTokens:  u.CacheReadInputTokens,
				CacheWriteTokens: u.CacheCreationInputTokens,
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	if isResume || msg.Usage == nil {
		return nil
	}
	model := msg.Model
	if model == "" {
		model = fallbackModel
	}
	if model == "" {
		return nil
	}
	if msg.Usage.InputTokens == 0 && msg.Usage.OutputTokens == 0 && msg.Usage.CacheReadInputTokens == 0 && msg.Usage.CacheCreationInputTokens == 0 {
		return nil
	}
	return map[string]domain.TokenUsage{
		model: {
			InputTokens:      msg.Usage.InputTokens,
			OutputTokens:     msg.Usage.OutputTokens,
			CacheReadTokens:  msg.Usage.CacheReadInputTokens,
			CacheWriteTokens: msg.Usage.CacheCreationInputTokens,
		},
	}
}

func extractStreamInitInfo(raw []byte) map[string]any {
	var parsed map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &parsed) != nil || parsed == nil {
		return nil
	}
	out := make(map[string]any)
	for _, key := range []string{"model", "permissionMode", "cwd"} {
		if v, ok := parsed[key].(string); ok && strings.TrimSpace(v) != "" {
			out[key] = strings.TrimSpace(v)
		}
	}
	if list := normalizeInitNameList(parsed["tools"], 200); len(list) > 0 {
		out["tools"] = list
	}
	if mcpRaw := firstNonNil(parsed["mcp_servers"], parsed["mcpServers"]); mcpRaw != nil {
		if mcps := normalizeInitMCPList(mcpRaw); len(mcps) > 0 {
			out["mcpServers"] = mcps
		}
	}
	if skRaw := parsed["skills"]; skRaw != nil {
		if sks := normalizeInitSkillList(skRaw); len(sks) > 0 {
			out["skills"] = sks
		}
	}
	if scRaw := firstNonNil(parsed["slash_commands"], parsed["slashCommands"]); scRaw != nil {
		if list := normalizeInitNameList(scRaw, 100); len(list) > 0 {
			out["slashCommands"] = list
		}
	}
	if list := normalizeInitNameList(parsed["plugins"], 50); len(list) > 0 {
		out["plugins"] = list
	}
	if list := normalizeInitNameList(parsed["agents"], 50); len(list) > 0 {
		out["agents"] = list
	}
	return out
}

func firstNonNil(a, b any) any {
	if a != nil {
		return a
	}
	return b
}

func normalizeInitNameList(raw any, limit int) []string {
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
			name = strings.TrimSpace(extractAnyString(v, "name", "id", "title"))
		}
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

func normalizeInitMCPList(raw any) []map[string]any {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
		switch v := item.(type) {
		case string:
			if name := strings.TrimSpace(v); name != "" {
				out = append(out, map[string]any{"name": name, "status": "configured"})
			}
		case map[string]any:
			name := strings.TrimSpace(extractAnyString(v, "name", "id"))
			if name == "" {
				continue
			}
			entry := map[string]any{"name": name}
			if st := strings.TrimSpace(extractAnyString(v, "status", "state")); st != "" {
				entry["status"] = st
			}
			out = append(out, entry)
		}
	}
	return out
}

func normalizeInitSkillList(raw any) []map[string]any {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	out := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
		switch v := item.(type) {
		case string:
			name := strings.TrimSpace(v)
			if name != "" && !seen[name] {
				seen[name] = true
				out = append(out, map[string]any{"name": name, "source": "cli"})
			}
		case map[string]any:
			name := strings.TrimSpace(extractAnyString(v, "name", "id"))
			if name == "" {
				continue
			}
			p := strings.TrimSpace(extractAnyString(v, "path"))
			key := name + "\x00" + p
			if seen[key] {
				continue
			}
			seen[key] = true
			entry := map[string]any{"name": name, "source": "cli"}
			if p != "" {
				entry["path"] = p
			}
			if desc := strings.TrimSpace(extractAnyString(v, "description")); desc != "" {
				entry["description"] = desc
			}
			out = append(out, entry)
		}
	}
	return out
}

func extractAnyString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
