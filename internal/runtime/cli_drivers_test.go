package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func TestJSONRPCConnRequestNotifyAndEOF(t *testing.T) {
	clientToSrvR, clientToSrvW := io.Pipe()
	srvToClientR, srvToClientW := io.Pipe()
	defer clientToSrvR.Close()
	defer srvToClientW.Close()

	notifCh := make(chan string, 4)
	var conn *jsonRPCConn
	conn = newJSONRPCConn(
		clientToSrvW,
		srvToClientR,
		func(method string, params json.RawMessage) {
			notifCh <- method + ":" + string(params)
		},
		func(id json.RawMessage, method string, _ json.RawMessage) {
			if method == "ping" {
				_ = conn.Respond(id, map[string]any{"pong": true})
			}
		},
	)
	conn.Start()

	// Fake server goroutine: echoes request #1, sends notification + server->client request, then closes on EOF.
	srvDone := make(chan string, 1)
	go func() {
		dec := json.NewDecoder(clientToSrvR)
		var first map[string]any
		if err := dec.Decode(&first); err != nil {
			srvDone <- "decode1:" + err.Error()
			return
		}
		idNum := int(first["id"].(float64))
		// Emit notification before responding.
		_, _ = io.WriteString(srvToClientW, `{"jsonrpc":"2.0","method":"tick","params":{"n":2}}`+"\n")
		// Emit server->client request.
		_, _ = io.WriteString(srvToClientW, `{"jsonrpc":"2.0","id":"srv-1","method":"ping"}`+"\n")
		var srvResp map[string]any
		if err := dec.Decode(&srvResp); err != nil {
			srvDone <- "decodeSrvResp:" + err.Error()
			return
		}
		// Reply to client's request #1.
		respLine, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      idNum,
			"result":  map[string]any{"ok": true, "srvPong": srvResp["result"]},
		})
		_, _ = srvToClientW.Write(append(respLine, '\n'))

		// Wait for second request, then close stdout to verify EOF unblocks pending caller.
		var second map[string]any
		_ = dec.Decode(&second)
		_ = srvToClientW.Close()
		srvDone <- "ok"
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	res, err := conn.Request(ctx, "initialize", map[string]any{"v": 1})
	if err != nil {
		t.Fatalf("first Request failed: %v", err)
	}
	var parsed struct {
		OK      bool           `json:"ok"`
		SrvPong map[string]any `json:"srvPong"`
	}
	if err := json.Unmarshal(res, &parsed); err != nil || !parsed.OK || parsed.SrvPong["pong"] != true {
		t.Fatalf("unexpected first response: %s (err=%v)", string(res), err)
	}

	if got := <-notifCh; got != `tick:{"n":2}` {
		t.Fatalf("notification = %q, want tick:{\"n\":2}", got)
	}

	if _, err := conn.Request(ctx, "hang_until_eof", nil); err == nil {
		t.Fatalf("expected EOF error on pending request when stdout closed")
	}
	if status := <-srvDone; status != "ok" {
		t.Fatalf("fake server failed: %s", status)
	}
}

func TestEnsureCodexManagedMCPConfig(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.toml")
	initial := `model = "gpt-6.2-sol"
approval_policy = "never"

[features]
hooks = true

[mcp_servers.user-tool]
command = "/usr/bin/user-tool"

[mcp_servers.user-tool.env]
TOKEN = "secret"

[mcp_servers."quoted-srv"]
url = "https://example.com"
`
	if err := os.WriteFile(cfgPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	mcpCfg := json.RawMessage(`{
		"mcpServers": {
			"agentplatform-gate": {
				"command": "/usr/local/bin/agentplatform",
				"args": ["gate-mcp", "--tool", "submit_clarify_result", "--output", "/tmp/gate.json"],
				"env": {"AP_TOKEN": "tok-1"}
			}
		}
	}`)
	if err := ensureCodexManagedMCPConfig(cfgPath, mcpCfg); err != nil {
		t.Fatalf("ensureCodexManagedMCPConfig failed: %v", err)
	}

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, "user-tool") || strings.Contains(text, "quoted-srv") {
		t.Fatalf("expected host [mcp_servers.*] tables stripped, got:\n%s", text)
	}
	if !strings.Contains(text, `model = "gpt-6.2-sol"`) || !strings.Contains(text, "[features]") {
		t.Fatalf("expected non-MCP sections preserved, got:\n%s", text)
	}
	if !strings.Contains(text, "[mcp_servers.agentplatform-gate]") ||
		!strings.Contains(text, `default_tools_approval_mode = "approve"`) ||
		!strings.Contains(text, `env = { AP_TOKEN = "tok-1" }`) {
		t.Fatalf("expected managed MCP block with auto-approve, got:\n%s", text)
	}
	info, _ := os.Stat(cfgPath)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 file mode, got %o", info.Mode().Perm())
	}
}

func TestCodexAppServerFakeProcess(t *testing.T) {
	tmp := t.TempDir()
	codexHome := filepath.Join(tmp, "codex-home")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}

	fakeBin := filepath.Join(tmp, "codex")
	script := `#!/bin/sh
python3 -u -c '
import json, sys

def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()

for raw in sys.stdin:
    line = raw.strip()
    if not line:
        continue
    msg = json.loads(line)
    m = msg.get("method")
    mid = msg.get("id")
    if m == "initialize":
        send({"jsonrpc": "2.0", "id": mid, "result": {"userAgent": "fake"}})
    elif m == "thread/start":
        send({"jsonrpc": "2.0", "id": mid, "result": {"thread": {"id": "thr-123", "model": "gpt-6.2-sol"}}})
    elif m == "turn/start":
        send({"jsonrpc": "2.0", "id": mid, "result": {"turn": {"id": "turn-1"}}})
        send({"jsonrpc": "2.0", "method": "turn/started", "params": {"threadId": "thr-123", "turn": {"id": "turn-1"}}})
        send({"jsonrpc": "2.0", "method": "item/reasoning/summaryTextDelta", "params": {"threadId": "thr-123", "delta": "thinking..."}})
        send({"jsonrpc": "2.0", "id": 99, "method": "item/commandExecution/requestApproval", "params": {"command": "echo hi"}})
        # Wait for approval response before continuing!
        app_line = sys.stdin.readline()
        app_msg = json.loads(app_line)
        if app_msg.get("result", {}).get("decision") != "accept":
            sys.exit(2)
        send({"jsonrpc": "2.0", "method": "item/started", "params": {"threadId": "thr-123", "item": {"type": "mcpToolCall", "id": "call-1", "server": "agentplatform-gate", "tool": "submit_clarify_result", "arguments": {"verdict": "pass"}}}})
        send({"jsonrpc": "2.0", "method": "item/completed", "params": {"threadId": "thr-123", "item": {"type": "mcpToolCall", "id": "call-1", "server": "agentplatform-gate", "tool": "submit_clarify_result", "status": "failed", "error": {"message": "blocked"}}}})
        send({"jsonrpc": "2.0", "method": "thread/tokenUsage/updated", "params": {"threadId": "thr-123", "turnId": "turn-1", "tokenUsage": {"total": {"inputTokens": 100, "cachedInputTokens": 20, "outputTokens": 10}, "last": {"inputTokens": 100, "cachedInputTokens": 20, "outputTokens": 10}}}})
        send({"jsonrpc": "2.0", "method": "thread/tokenUsage/updated", "params": {"threadId": "thr-123", "turnId": "turn-1", "tokenUsage": {"total": {"inputTokens": 150, "cachedInputTokens": 30, "outputTokens": 25}, "last": {"inputTokens": 50, "cachedInputTokens": 10, "outputTokens": 15}}}})
        send({"jsonrpc": "2.0", "method": "item/agentMessage/delta", "params": {"threadId": "thr-123", "itemId": "msg-1", "delta": "Final "}})
        send({"jsonrpc": "2.0", "method": "item/agentMessage/delta", "params": {"threadId": "thr-123", "itemId": "msg-1", "delta": "answer."}})
        send({"jsonrpc": "2.0", "method": "item/completed", "params": {"threadId": "thr-123", "item": {"type": "agentMessage", "id": "msg-1", "text": "Final answer."}}})
        send({"jsonrpc": "2.0", "method": "turn/completed", "params": {"threadId": "thr-123", "turn": {"id": "turn-1", "status": "completed"}}})
        break
'
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	mcpCfg := json.RawMessage(`{"mcpServers":{"agentplatform-gate":{"command":"/bin/echo","args":["hi"]}}}`)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sess, err := executeCodexAppServer(ctx, nil, fakeBin, tmp, "hello", BackendExecOptions{
		Cwd:           tmp,
		ThinkingLevel: "high",
		McpConfig:     mcpCfg,
		Env:           map[string]string{"CODEX_HOME": codexHome},
	})
	if err != nil {
		t.Fatalf("executeCodexAppServer failed: %v", err)
	}

	var msgs []BackendMessage
	for m := range sess.Messages {
		msgs = append(msgs, m)
	}
	res := <-sess.Result

	if res.Status != "completed" || res.SessionID != "thr-123" || res.Output != "Final answer." {
		t.Fatalf("unexpected codex result: %+v", res)
	}
	u := res.Usage["gpt-6.2-sol"]
	if u.InputTokens != 120 || u.CacheReadTokens != 30 || u.OutputTokens != 25 {
		t.Fatalf("unexpected incremental usage: %+v", u)
	}

	var gotThinking, gotFailedMCP bool
	var textCombined string
	for _, m := range msgs {
		switch m.Type {
		case "thinking":
			gotThinking = gotThinking || m.Content == "thinking..."
		case "text":
			textCombined += m.Content
		case "tool-result":
			if m.Tool == "submit_clarify_result" && m.Status == "failed" && strings.Contains(m.Output, "blocked") {
				gotFailedMCP = true
			}
		}
	}
	if !gotThinking || !gotFailedMCP || textCombined != "Final answer." {
		t.Fatalf("unexpected codex stream msgs: thinking=%v failedMCP=%v text=%q msgs=%+v", gotThinking, gotFailedMCP, textCombined, msgs)
	}
}

func TestACPFakeProcessAndHistoryFilter(t *testing.T) {
	tmp := t.TempDir()
	fakeBin := filepath.Join(tmp, "fake-acp")
	script := `#!/bin/sh
python3 -u -c '
import json, sys

def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()

inited = False
for raw in sys.stdin:
    line = raw.strip()
    if not line:
        continue
    msg = json.loads(line)
    m = msg.get("method")
    mid = msg.get("id")
    if m == "initialize":
        inited = True
        send({"jsonrpc": "2.0", "id": mid, "result": {"protocolVersion": 1}})
    elif m == "session/load":
        if not inited:
            send({"jsonrpc": "2.0", "id": mid, "error": {"code": -32600, "message": "not initialized"}})
            sys.exit(1)
        mcps = msg.get("params", {}).get("mcpServers", [])
        if not isinstance(mcps, list) or len(mcps) != 1 or mcps[0].get("env") != [{"name": "K", "value": "V"}]:
            send({"jsonrpc": "2.0", "id": mid, "error": {"code": -32602, "message": "bad mcpServers"}})
            sys.exit(1)
        # Emit historical replay chunk BEFORE session/load returns — must be filtered!
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "STALE_REPLAY"}}}})
        send({"jsonrpc": "2.0", "id": mid, "result": {"sessionId": "ses-old", "configOptions": [{"id": "thought_level", "options": [{"value": "high", "name": "High"}]}]}})
    elif m == "session/set_config_option":
        send({"jsonrpc": "2.0", "id": mid, "result": {}})
    elif m == "session/prompt":
        send({"jsonrpc": "2.0", "id": 77, "method": "session/request_permission", "params": {"options": [{"optionId": "deny-1", "kind": "reject_once"}, {"optionId": "allow-1", "kind": "allow_once"}]}})
        perm = json.loads(sys.stdin.readline())
        if perm.get("result", {}).get("outcome", {}).get("optionId") != "allow-1":
            sys.exit(2)
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"update": {"sessionUpdate": "agent_thought_chunk", "content": {"type": "text", "text": "acp-think"}}}})
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"update": {"sessionUpdate": "tool_call", "toolCallId": "tc-1", "title": "submit_clarify_result", "rawInput": {"a": 1}}}})
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"update": {"sessionUpdate": "tool_call_update", "toolCallId": "tc-1", "status": "failed", "rawOutput": "tool denied"}}})
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "Fresh ACP reply"}}}})
        send({"jsonrpc": "2.0", "id": mid, "result": {"stopReason": "end_turn"}})
        break
'
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	spec := cliProviderSpec{
		id:              "devin",
		label:           "Devin CLI",
		binary:          "devin",
		family:          cliFamilyACP,
		acpArgs:         []string{"acp"},
		acpResumeMethod: "session/load",
	}
	mcpCfg := json.RawMessage(`{"mcpServers":{"gate":{"command":"/bin/echo","args":["x"],"env":{"K":"V"}}}}`)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sess, err := executeACP(ctx, nil, spec, fakeBin, tmp, "hello", BackendExecOptions{
		Cwd:             tmp,
		ResumeSessionID: "ses-old",
		ThinkingLevel:   "high",
		McpConfig:       mcpCfg,
	})
	if err != nil {
		t.Fatalf("executeACP failed: %v", err)
	}

	var msgs []BackendMessage
	for m := range sess.Messages {
		msgs = append(msgs, m)
	}
	res := <-sess.Result

	if res.Status != "completed" || res.SessionID != "ses-old" || res.Output != "Fresh ACP reply" {
		t.Fatalf("unexpected ACP result: %+v", res)
	}
	if strings.Contains(res.Output, "STALE_REPLAY") {
		t.Fatalf("stale replay leaked into output: %q", res.Output)
	}
	var gotThink, gotFailedTool bool
	for _, m := range msgs {
		if m.Type == "text" && strings.Contains(m.Content, "STALE_REPLAY") {
			t.Fatalf("stale replay leaked into stream: %+v", m)
		}
		if m.Type == "thinking" && m.Content == "acp-think" {
			gotThink = true
		}
		if m.Type == "tool-result" && m.Tool == "submit_clarify_result" && m.Status == "failed" && m.Output == "tool denied" {
			gotFailedTool = true
		}
	}
	if !gotThink || !gotFailedTool {
		t.Fatalf("missing expected ACP events: think=%v failedTool=%v msgs=%+v", gotThink, gotFailedTool, msgs)
	}
}

func TestStreamJSONAttemptTimeoutAfterStdoutCloses(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess test in -short mode")
	}
	tmp := t.TempDir()
	script := `#!/bin/sh
read -r prompt || exit 1
exec 1>&-
trap 'exit 0' TERM
echo "$$" > leader.pid
sh -c '
  trap "" TERM
  exec 1>&- 2>&-
  echo "$$" > descendant.pid
  exec sleep 30
' &
wait
`
	if err := os.WriteFile(filepath.Join(tmp, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", tmp+string(os.PathListSeparator)+os.Getenv("PATH"))

	readPID := func(name string) int {
		data, _ := os.ReadFile(filepath.Join(tmp, name+".pid"))
		pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		return pid
	}
	names := []string{"leader", "descendant"}
	t.Cleanup(func() {
		for _, name := range names {
			if pid := readPID(name); pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		_, err := NewGateEnforcingExecutor(NewLocalCLIBackend(nil), "").Execute(t.Context(), ExecuteRequest{
			WorkspacePath:  tmp,
			Model:          domain.ModelSpec{Provider: "claude"},
			Prompt:         "Run the fixture",
			AttemptTimeout: 1200 * time.Millisecond,
		})
		done <- err
	}()
	for _, name := range names {
		for readPID(name) <= 0 {
			select {
			case err := <-done:
				t.Fatalf("attempt returned before %s PID was ready: %v", name, err)
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	err := <-done
	if !errors.Is(err, ErrAttemptWallTimeout) {
		t.Fatalf("expected attempt timeout, got %v", err)
	}
	if elapsed := time.Since(start); elapsed >= 5*time.Second {
		t.Fatalf("attempt waited %s after the child closed stdout", elapsed)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for _, name := range names {
		pid := readPID(name)
		for {
			err := syscall.Kill(pid, 0)
			if err == syscall.ESRCH {
				break
			}
			if err != nil || time.Now().After(deadline) {
				t.Fatalf("%s PID %d after timeout: kill(pid, 0) = %v, want ESRCH", name, pid, err)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
}

func TestACPInFlightToolStatusExtendsAttemptIdleTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess test in -short mode")
	}
	tmp := t.TempDir()
	script := `#!/bin/sh
exec python3 -u -c '
import json, sys, time

def send(**message):
    print(json.dumps({"jsonrpc": "2.0", **message}), flush=True)

def update(**fields):
    send(method="session/update", params={"update": {"toolCallId": "tool-1", "title": "LongTool", **fields}})

for raw in sys.stdin:
    msg = json.loads(raw)
    method = msg.get("method")
    if method == "initialize":
        send(id=msg["id"], result={"protocolVersion": 1})
    elif method == "session/new":
        send(id=msg["id"], result={"sessionId": "tool-idle-session"})
    elif method == "session/prompt":
        kind = msg["params"]["prompt"][0]["text"]
        status = "in_progress" if kind == "tool_call" else "running"
        update(sessionUpdate=kind, status=status, rawInput={})
        time.sleep(2.0)
        update(sessionUpdate="tool_call_update", status="completed")
        send(method="session/update", params={"update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "Done"}}})
        send(id=msg["id"], result={"stopReason": "end_turn"})
        break
'
`
	if err := os.WriteFile(filepath.Join(tmp, "devin"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", tmp+string(os.PathListSeparator)+os.Getenv("PATH"))

	for _, kind := range []string{"tool_call", "tool_call_update"} {
		t.Run(kind, func(t *testing.T) {
			var toolResults int
			res, err := NewGateEnforcingExecutor(NewLocalCLIBackend(nil), "").Execute(t.Context(), ExecuteRequest{
				WorkspacePath:   tmp,
				Model:           domain.ModelSpec{Provider: "devin"},
				Prompt:          kind,
				AttemptTimeout:  8 * time.Second,
				IdleTimeout:     1500 * time.Millisecond,
				ToolIdleTimeout: 5 * time.Second,
				OnEvent: func(ev StreamEvent) {
					if ev.Type == domain.EventTypeToolCall || ev.Payload["status"] == "tool_in_progress" {
						t.Errorf("internal progress emitted as a user event: %+v", ev)
					}
					if ev.Type == domain.EventTypeToolResult && ev.Payload["callId"] == "tool-1" {
						toolResults++
					}
				},
			})
			if err != nil || res.RawOutput != "Done" || toolResults != 1 {
				t.Fatalf("outcome = %+v, error = %v, tool results = %d", res, err, toolResults)
			}
		})
	}
}

func TestClaudeStreamJSONArgsAndDiscovery(t *testing.T) {
	args := buildStreamJSONArgs(streamDialectForProvider("claude"), BackendExecOptions{
		Model:           "claude-sonnet-5-5",
		ThinkingLevel:   "high",
		ResumeSessionID: "sess-1",
	}, "/tmp/mcp.json", nil)
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--strict-mcp-config",
		"--mcp-config /tmp/mcp.json",
		"--effort high",
		"--resume sess-1",
		"--disallowedTools AskUserQuestion",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("claude args %q missing %q", joined, want)
		}
	}

	claudeOut := `{"type":"system","subtype":"init"}` + "\n" +
		`{"type":"control_response","response":{"subtype":"success","request_id":"ap-list-models","response":{"models":[{"value":"default","resolvedModel":"claude-sonnet-5-5","displayName":"Default"},{"value":"opus","resolvedModel":"claude-opus-5-5","displayName":"Claude Opus 5.5","supportedEffortLevels":["low","high","max"]},{"value":"disabled-m","resolvedModel":"disabled-m","displayName":"Disabled","disabled":true}]}}}`
	defModel, cModels, err := parseClaudeListModelsOutput([]byte(claudeOut))
	if err != nil {
		t.Fatalf("parseClaudeListModelsOutput failed: %v", err)
	}
	if defModel != "claude-sonnet-5-5" || len(cModels) != 1 || cModels[0].ID != "claude-opus-5-5" {
		t.Fatalf("unexpected claude models: def=%q models=%+v", defModel, cModels)
	}
	if len(cModels[0].Thinking.SupportedLevels) != 3 {
		t.Fatalf("expected 3 effort levels on opus, got %+v", cModels[0].Thinking)
	}

	codexRaw := `{"models":[
		{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","visibility":"list","default_reasoning_level":"low","supported_reasoning_levels":[{"effort":"low","description":"Fast"},{"effort":"high","description":"Deep"}]},
		{"slug":"hidden-m","display_name":"Hidden","visibility":"hide"}
	]}`
	codexModels, err := parseCodexDebugModelsOutput([]byte(codexRaw))
	if err != nil || len(codexModels) != 1 || codexModels[0].ID != "gpt-6.2-sol" || codexModels[0].Thinking.DefaultLevel != "low" {
		t.Fatalf("unexpected codex models: %+v err=%v", codexModels, err)
	}

	opencodeACP := json.RawMessage(`{
		"sessionId": "s1",
		"configOptions": [
			{"id": "model", "currentValue": "openai/gpt-5", "options": [{"value": "openai/gpt-5", "name": "GPT-5"}]},
			{"id": "effort", "options": [{"value": "medium", "name": "Medium"}, {"value": "high", "name": "High"}]}
		]
	}`)
	ocDef, ocModels, ocLevels := parseACPSessionNewModels(opencodeACP)
	if ocDef != "openai/gpt-5" || len(ocModels) != 1 || ocModels[0].ID != "openai/gpt-5" || !ocModels[0].IsDefault {
		t.Fatalf("unexpected opencode ACP models: def=%q models=%+v", ocDef, ocModels)
	}
	if len(ocLevels) != 2 || !reflect.DeepEqual([]string{ocLevels[0].Value, ocLevels[1].Value}, []string{"medium", "high"}) {
		t.Fatalf("unexpected opencode levels: %+v", ocLevels)
	}
}

func TestParseACPSessionNewModelsWithBooleanConfigOption(t *testing.T) {
	raw := json.RawMessage(`{
		"sessionId": "cb-1",
		"models": {
			"currentModelId": "hy4flash-free",
			"availableModels": [
				{"modelId": "hy4flash-free", "name": "Hy4 flash"},
				{"modelId": "glm-5.3", "name": "GLM-5.3"}
			]
		},
		"configOptions": [
			{"id": "multitask", "type": "boolean", "currentValue": false, "options": null},
			{"id": "thought_level", "category": "thought_level", "currentValue": "high", "options": [{"value": "high", "name": "High"}]}
		]
	}`)
	defModel, models, levels := parseACPSessionNewModels(raw)
	if defModel != "hy4flash-free" {
		t.Fatalf("defaultModel = %q, want hy4flash-free", defModel)
	}
	if len(models) != 2 || models[0].ID != "hy4flash-free" || !models[0].IsDefault || models[1].ID != "glm-5.3" {
		t.Fatalf("unexpected models: %+v", models)
	}
	if len(levels) != 1 || levels[0].Value != "high" {
		t.Fatalf("unexpected levels: %+v", levels)
	}
}

func TestACPCodebuddyHardeningAndUsageDeduplication(t *testing.T) {
	if got := selectACPAutoApproveMode([]string{"default", "dontAsk", "bypassPermissions"}); got != "bypassPermissions" {
		t.Fatalf("selectACPAutoApproveMode = %q, want bypassPermissions", got)
	}
	if got := selectACPAutoApproveMode([]string{"default", "yolo"}); got != "yolo" {
		t.Fatalf("selectACPAutoApproveMode = %q, want yolo", got)
	}
	if got := selectACPAutoApproveMode([]string{"default", "dontAsk"}); got != "" {
		t.Fatalf("selectACPAutoApproveMode = %q, want empty", got)
	}

	tmp := t.TempDir()
	fakeBin := filepath.Join(tmp, "fake-codebuddy-acp")
	script := `#!/bin/sh
python3 -u -c '
import json, os, sys

def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()

set_modes = []
for raw in sys.stdin:
    line = raw.strip()
    if not line:
        continue
    msg = json.loads(line)
    m = msg.get("method")
    mid = msg.get("id")
    if m == "initialize":
        if os.environ.get("SERVER__PORT") != "0":
            send({"jsonrpc": "2.0", "id": mid, "error": {"code": -32000, "message": "missing staticEnv"}})
            sys.exit(1)
        send({"jsonrpc": "2.0", "id": mid, "result": {"protocolVersion": 1}})
    elif m == "session/new":
        send({"jsonrpc": "2.0", "id": mid, "result": {
            "sessionId": "cb-acp-1",
            "models": {"currentModelId": "hy4flash-free"},
            "modes": {
                "currentModeId": "default",
                "availableModes": [{"id": "default"}, {"id": "dontAsk"}, {"id": "bypassPermissions"}]
            },
            "configOptions": [
                {"id": "mode", "category": "mode", "currentValue": "default", "options": [{"value": "default"}, {"value": "dontAsk"}, {"value": "bypassPermissions"}]}
            ]
        }})
    elif m == "session/set_config_option":
        params = msg.get("params") or {}
        if params.get("configId") == "mode":
            set_modes.append(params.get("value"))
        send({"jsonrpc": "2.0", "id": mid, "result": {}})
    elif m == "session/prompt":
        if set_modes != ["bypassPermissions"]:
            send({"jsonrpc": "2.0", "id": mid, "error": {"code": -32001, "message": "unexpected mode selection: " + repr(set_modes)}})
            sys.exit(2)
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"update": {
            "sessionUpdate": "tool_call", "toolCallId": "tc-defer-1", "title": "DeferExecuteTool", "status": "in_progress", "rawInput": {}
        }}})
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"update": {
            "sessionUpdate": "tool_call", "toolCallId": "tc-defer-1", "title": "DeferExecuteTool", "status": "pending",
            "rawInput": {"toolName": "mcp__agentplatform-gate__submit_clarify_result", "params": {"verdict": "pass"}}
        }}})
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"update": {
            "sessionUpdate": "tool_call_update", "toolCallId": "tc-defer-1", "status": "completed",
            "content": [{"type": "content", "content": {"type": "text", "text": "Gate submission accepted"}}]
        }}})
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"update": {
            "sessionUpdate": "usage_update",
            "_meta": {"usage": {"inputTokens": 1000, "outputTokens": 50, "inputTokensDetails": {"cached_tokens": 200}}}
        }}})
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"update": {
            "sessionUpdate": "usage_update",
            "_meta": {"usage": {"prompt_tokens": 1000, "completion_tokens": 50}}
        }}})
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"update": {
            "sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "Done"}
        }}})
        send({"jsonrpc": "2.0", "id": mid, "result": {"stopReason": "end_turn"}})
        break
'
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	spec, ok := lookupProviderSpec("codebuddy")
	if !ok || spec.family != cliFamilyACP {
		t.Fatalf("expected codebuddy spec to use ACP, got %+v ok=%v", spec, ok)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sess, err := executeACP(ctx, nil, spec, fakeBin, tmp, "submit", BackendExecOptions{
		Cwd:   tmp,
		Model: "hy4flash-free",
	})
	if err != nil {
		t.Fatalf("executeACP failed: %v", err)
	}

	var toolUses, toolResults []BackendMessage
	for m := range sess.Messages {
		switch m.Type {
		case "tool-use":
			toolUses = append(toolUses, m)
		case "tool-result":
			toolResults = append(toolResults, m)
		}
	}
	res := <-sess.Result

	if res.Status != "completed" || res.SessionID != "cb-acp-1" || res.Output != "Done" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(toolUses) != 1 || toolUses[0].Tool != "mcp__agentplatform-gate__submit_clarify_result" {
		t.Fatalf("expected 1 unwrapped tool-use, got %+v", toolUses)
	}
	if len(toolResults) != 1 || toolResults[0].Tool != "mcp__agentplatform-gate__submit_clarify_result" || !strings.Contains(toolResults[0].Output, "Gate submission accepted") {
		t.Fatalf("expected 1 unwrapped tool-result with nested content, got %+v", toolResults)
	}
	u := res.Usage["hy4flash-free"]
	if u.InputTokens != 800 || u.OutputTokens != 50 || u.CacheReadTokens != 200 {
		t.Fatalf("unexpected deduplicated ACP usage: %+v", u)
	}
}

func TestACPRestrictedSession(t *testing.T) {
	for _, opts := range []BackendExecOptions{{ReadOnly: true}, {NoCodeAccess: true}} {
		for _, provider := range []string{"qoder", "grok"} {
			spec, _ := lookupProviderSpec(provider)
			for _, arg := range acpLaunchArgs(spec, opts) {
				if arg == "--yolo" || arg == "--always-approve" {
					t.Fatalf("unsafe %s args: %s", provider, arg)
				}
			}
		}
		if mode := acpSessionMode([]string{"bypassPermissions", "yolo", "bypass"}, true); mode != "" {
			t.Fatal(mode)
		}
		if mode := acpSessionMode([]string{"bypassPermissions", "readOnly"}, true); mode != "readOnly" {
			t.Fatal(mode)
		}
		for _, tc := range []struct {
			name, kind string
			allow      bool
		}{
			{"mcp__agentplatform-copilot__list_tasks", "other", true}, {"submit_plan_result", "other", true},
			{"read_skill", "read", true}, {"Read", "read", !opts.NoCodeAccess}, {"Glob", "other", !opts.NoCodeAccess},
			{"Write", "edit", false}, {"Edit", "read", false}, {"Bash", "execute", false}, {"unknown", "other", false},
		} {
			raw, _ := json.Marshal(map[string]any{"toolCall": map[string]any{"title": tc.name, "kind": tc.kind}, "options": []map[string]string{
				{"kind": "allow_always", "optionId": "permit"}, {"kind": "reject_once", "optionId": "deny"},
			}})
			id, ok := selectACPPermissionOption(raw, opts.ReadOnly, opts.NoCodeAccess)
			if !ok || (id == "permit") != tc.allow {
				t.Errorf("opts=%+v tool=%s selected=%s", opts, tc.name, id)
			}
		}
		if _, ok := selectACPPermissionOption([]byte(`{"toolCall":{"title":"Shell"},"options":[{"kind":"allow_once","optionId":"yes"}]}`), opts.ReadOnly, opts.NoCodeAccess); ok {
			t.Fatal("expected cancellation without a reject option")
		}
	}
}

func TestRestrictedACPDriverPermissions(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "test-acp")
	script := `#!/usr/bin/env python3
import json, sys

def send(message):
    print(json.dumps(dict(jsonrpc="2.0", **message)), flush=True)

assert not {"--yolo","--always-approve"}.intersection(sys.argv)
for raw in sys.stdin:
    req = json.loads(raw)
    method = req.get("method")
    if "id" not in req: continue
    result = {}
    if method == "initialize":
        result = {"protocolVersion":1}
    elif method == "session/new":
        result = {"sessionId":"restricted", "modes":{"currentModeId":"default","availableModes":[{"id":"default"},{"id":"yolo"},{"id":"plan"}]}}
    elif method == "session/set_mode":
        assert req["params"]["modeId"] == "plan"
    elif method == "session/prompt":
        prompt = req["params"]["prompt"][0]["text"]
        for idx, (name,kind,want) in enumerate([("Bash","execute","deny"),("read_skill","other","allow"),("Read","read","allow" if prompt=="review" else "deny")]):
            send({"id":100+idx,"method":"session/request_permission","params":{"toolCall":{"kind":kind,"title":name},"options":[{"kind":"allow_once","optionId":"allow"},{"kind":"reject_once","optionId":"deny"}]}})
            assert json.loads(sys.stdin.readline())["result"]["outcome"]["optionId"] == want
        send({"id":req["id"],"result":{"stopReason":"end_turn"}})
        break
    send({"id":req["id"],"result":result})
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		provider, prompt string
		opts             BackendExecOptions
	}{
		{"qoder", "review", BackendExecOptions{ReadOnly: true}}, {"grok", "clarify", BackendExecOptions{NoCodeAccess: true}},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			spec, _ := lookupProviderSpec(tc.provider)
			tc.opts.Cwd, tc.opts.Timeout = dir, 10*time.Second
			session, err := executeACP(t.Context(), nil, spec, bin, dir, tc.prompt, tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			for range session.Messages {
			}
			if res := <-session.Result; res.Status != "completed" {
				t.Fatalf("restricted ACP: %+v", res)
			}
		})
	}
}

func TestCodebuddyStreamParserThinkingAndReconcile(t *testing.T) {
	ch := make(chan BackendMessage, 32)
	var stdinBuf bytes.Buffer
	p := newStreamJSONParser(streamDialectForProvider("claude"), ch, "glm-5.3-flash", false, &stdinBuf, nil)

	lines := []string{
		`{"type":"system","subtype":"init","session_id":"cb-sess-1"}`,
		// Duplicate status with same session_id must not re-emit status spam
		`{"type":"system","subtype":"status","session_id":"cb-sess-1"}`,
		// Streaming thinking deltas + text deltas
		`{"type":"stream_event","event":{"type":"message_start"}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"First "}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"thought."}}}`,
		`{"type":"stream_event","event":{"type":"content_block_stop"}}`,
		// Final assistant block carrying full thinking string (must NOT duplicate already delivered prefix, only tail if any!)
		`{"type":"assistant","message":{"id":"m1","model":"glm-5.3-flash","content":[{"type":"thinking","thinking":"First thought.","signature":""}]}}`,
		// Second turn with tool_use & fallback non-partial thinking block
		`{"type":"assistant","message":{"id":"m2","model":"glm-5.3-flash","content":[{"type":"thinking","thinking":"Second block without stream_event."},{"type":"tool_use","id":"call-1","name":"DeferExecuteTool","input":{"toolName":"mcp__agentplatform-gate__read_knowledge","params":{"id":"k1"}}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call-1","content":[{"type":"text","text":"Knowledge detail text"}]}]}}`,
		`{"type":"assistant","message":{"id":"m3","model":"glm-5.3-flash","content":[{"type":"text","text":"Final answer."}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"Final answer.","session_id":"cb-sess-1","modelUsage":{"glm-5.3-flash":{"inputTokens":120,"outputTokens":45}}}`,
	}

	for _, ln := range lines {
		p.ConsumeLine([]byte(ln))
	}
	p.Flush()
	close(ch)

	var msgs []BackendMessage
	for m := range ch {
		msgs = append(msgs, m)
	}

	var statusCount int
	var combinedThinking string
	var toolUseSeen, toolResultSeen bool
	for _, m := range msgs {
		switch m.Type {
		case "status":
			statusCount++
		case "thinking":
			combinedThinking += m.Content
		case "tool-use":
			toolUseSeen = m.CallID == "call-1"
		case "tool-result":
			toolResultSeen = m.CallID == "call-1" && m.Output == "Knowledge detail text"
		}
	}
	if statusCount != 1 {
		t.Fatalf("expected exactly 1 initial status event, got %d", statusCount)
	}
	if combinedThinking != "First thought.Second block without stream_event." {
		t.Fatalf("unexpected combined thinking: %q", combinedThinking)
	}
	if !toolUseSeen || !toolResultSeen {
		t.Fatalf("expected tool-use and unwrapped tool-result, got msgs=%+v", msgs)
	}

	res := p.Finalize(nil, 0, nil, nil, nil, "", 1500*time.Millisecond)
	if res.Status != "completed" || res.Output != "Final answer." || res.SessionID != "cb-sess-1" {
		t.Fatalf("unexpected finalize result: %+v", res)
	}
	if u, ok := res.Usage["glm-5.3-flash"]; !ok || u.InputTokens != 120 || u.OutputTokens != 45 {
		t.Fatalf("unexpected usage: %+v", res.Usage)
	}
}

func TestCodebuddyStreamParserControlRequestAndError(t *testing.T) {
	ch := make(chan BackendMessage, 8)
	var stdinBuf bytes.Buffer
	p := newStreamJSONParser(streamDialectForProvider("claude"), ch, "glm-5.3-flash", false, &stdinBuf, nil)

	p.ConsumeLine([]byte(`{"type":"control_request","request_id":"req-99","request":{"subtype":"can_use_tool","tool_name":"Read","input":{"file_path":"a.go"}}}`))
	close(ch)

	var ctrl map[string]any
	if err := json.Unmarshal(stdinBuf.Bytes(), &ctrl); err != nil {
		t.Fatalf("expected valid control_response JSON on stdin, got %q err=%v", stdinBuf.String(), err)
	}
	resp := ctrl["response"].(map[string]any)
	if resp["request_id"] != "req-99" {
		t.Fatalf("expected request_id=req-99, got %+v", resp)
	}
}

func TestCodebuddyStreamParserErrorDetailsAndAuthHint(t *testing.T) {
	t.Run("assistant 401 fallback with empty result text preserves the provider error", func(t *testing.T) {
		ch := make(chan BackendMessage, 8)
		p := newStreamJSONParser(streamDialectForProvider("claude"), ch, "glm-5.3-flash", false, nil, nil)
		p.ConsumeLine([]byte(`{"type":"system","subtype":"init","session_id":"cb-401"}`))
		p.ConsumeLine([]byte(`{"type":"assistant","message":{"id":"m1","model":"glm-5.3-flash","content":[{"type":"text","text":"401 Unauthorized"}]}}`))
		p.ConsumeLine([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"","session_id":"cb-401"}`))
		p.Flush()
		close(ch)

		res := p.Finalize(nil, 0, nil, nil, nil, "", 500*time.Millisecond)
		if res.Status != "failed" {
			t.Fatalf("expected failed status, got %q", res.Status)
		}
		if !strings.Contains(res.Error, "401 Unauthorized") {
			t.Fatalf("expected error to include 401 Unauthorized, got %q", res.Error)
		}
		if strings.Contains(strings.ToLower(res.Error), "codebuddy") {
			t.Fatalf("unexpected CodeBuddy hint, got %q", res.Error)
		}
	})

	t.Run("errors and errors_info extracted when result text is empty", func(t *testing.T) {
		ch := make(chan BackendMessage, 8)
		p := newStreamJSONParser(streamDialectForProvider("claude"), ch, "glm-5.3-flash", false, nil, nil)
		p.ConsumeLine([]byte(`{"type":"system","subtype":"init","session_id":"cb-429"}`))
		p.ConsumeLine([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"","errors":["rate limit exceeded"],"errors_info":[{"status":429,"details":"too many requests"}],"session_id":"cb-429"}`))
		p.Flush()
		close(ch)

		res := p.Finalize(nil, 0, nil, nil, nil, "", 300*time.Millisecond)
		if res.Status != "failed" {
			t.Fatalf("expected failed status, got %q", res.Status)
		}
		for _, want := range []string{"rate limit exceeded", "HTTP 429", "too many requests"} {
			if !strings.Contains(res.Error, want) {
				t.Fatalf("expected error to contain %q, got %q", want, res.Error)
			}
		}
	})

	t.Run("user tool_result with is_error emits failed status", func(t *testing.T) {
		ch := make(chan BackendMessage, 8)
		p := newStreamJSONParser(streamDialectForProvider("claude"), ch, "glm-5.3-flash", false, nil, nil)
		p.ConsumeLine([]byte(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call-err","is_error":true,"content":[{"type":"text","text":"permission denied"}]}]}}`))
		p.Flush()
		close(ch)

		var got *BackendMessage
		for m := range ch {
			if m.Type == "tool-result" && m.CallID == "call-err" {
				mc := m
				got = &mc
			}
		}
		if got == nil {
			t.Fatalf("expected tool-result message for call-err")
		}
		if got.Status != "failed" || got.Output != "permission denied" {
			t.Fatalf("expected failed tool-result with output, got %+v", *got)
		}
	})
}

func TestCodebuddyStreamParserEmitsRuntimeInit(t *testing.T) {
	t.Run("bare init emits no runtime-init", func(t *testing.T) {
		ch := make(chan BackendMessage, 8)
		p := newStreamJSONParser(streamDialectForProvider("claude"), ch, "glm-5.3-flash", false, nil, nil)
		p.ConsumeLine([]byte(`{"type":"system","subtype":"init","session_id":"cb-bare"}`))
		close(ch)
		for m := range ch {
			if m.Type == "runtime-init" {
				t.Fatalf("unexpected runtime-init for bare init payload: %+v", m)
			}
		}
	})

	t.Run("enriched init extracts mcp skills tools and slash commands", func(t *testing.T) {
		ch := make(chan BackendMessage, 8)
		p := newStreamJSONParser(streamDialectForProvider("claude"), ch, "glm-5.3-flash", false, nil, nil)
		p.ConsumeLine([]byte(`{"type":"system","subtype":"init","session_id":"cb-rich","model":"glm-5.3","permissionMode":"bypassPermissions","tools":["Read","Edit"],"mcp_servers":[{"name":"agentplatform-gate","status":"connected"}],"skills":[{"name":"custom-skill","description":"helper"}],"slash_commands":["/compact"],"plugins":["p1"]}`))
		close(ch)

		var got *BackendMessage
		for m := range ch {
			if m.Type == "runtime-init" {
				mc := m
				got = &mc
			}
		}
		if got == nil {
			t.Fatalf("expected runtime-init BackendMessage, got nil")
		}
		raw, _ := json.Marshal(got.Input)
		s := string(raw)
		for _, want := range []string{"bypassPermissions", "agentplatform-gate", "connected", "custom-skill", "/compact", "Read", "p1"} {
			if !strings.Contains(s, want) {
				t.Fatalf("expected runtime-init to include %q, got %s", want, s)
			}
		}
	})
}

type inspectBackend func(BackendExecOptions)

func (inspect inspectBackend) Execute(_ context.Context, _ string, _ string, opts BackendExecOptions) (*BackendSession, error) {
	inspect(opts)
	messages := make(chan BackendMessage)
	close(messages)
	result := make(chan BackendResult, 1)
	result <- BackendResult{Status: "completed", SessionID: "session-a"}
	close(result)
	return &BackendSession{Messages: messages, Result: result}, nil
}

func TestExecutorPropagatesSandboxMode(t *testing.T) {
	for _, provider := range []string{"codebuddy", "claude", "qwen", "cursor", "codex"} {
		t.Run(provider, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			executor := NewGateEnforcingExecutor(inspectBackend(func(o BackendExecOptions) {
				if !o.ReadOnly || o.NoCodeAccess {
					t.Fatalf("unexpected sandbox flags: %t %t", o.ReadOnly, o.NoCodeAccess)
				}
				if provider == "codebuddy" {
					spec, _ := lookupProviderSpec(provider)
					args := acpLaunchArgs(spec, o)
					i := slices.Index(args, "--tools")
					if i < 0 || i+1 >= len(args) || args[i+1] != "Read,Glob,Grep,ToolSearch" {
						t.Fatalf("unexpected ACP tool set: %q", args)
					}
				}
				if provider == "claude" && !slices.Contains(o.ExtraArgs, "Bash") {
					t.Fatalf("shell enabled: %q", o.ExtraArgs)
				}
			}), "")
			_, err := executor.Execute(t.Context(), ExecuteRequest{WorkspacePath: t.TempDir(), Model: domain.ModelSpec{Provider: provider, SandboxMode: " READ-ONLY "}})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestIsolatedCodexResumeAcrossAttempts(t *testing.T) {
	for _, key := range []string{"", "../a/b"} {
		t.Run(key, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			host := filepath.Join(home, ".codex")
			if err := os.Mkdir(host, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(host, "config.toml"), []byte("host-only"), 0600); err != nil {
				t.Fatal(err)
			}
			req := ExecuteRequest{ProjectID: "project", WorkspacePath: t.TempDir(), SandboxKey: key, Model: domain.ModelSpec{Provider: "codex"}, NoCodeAccess: key != ""}
			var prevHome, prevSandbox string
			executor := NewGateEnforcingExecutor(inspectBackend(func(o BackendExecOptions) {
				dir := o.Env["CODEX_HOME"]
				if dir == "" || dir == host || dir == prevHome {
					t.Fatalf("CODEX_HOME not attempt-local: %q", dir)
				}
				if _, err := os.Stat(filepath.Join(dir, "config.toml")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("host config in attempt: %v", err)
				}
				sessionFile := filepath.Join(dir, "sessions", "session-a.jsonl")
				if o.ResumeSessionID == "" {
					if err := os.WriteFile(sessionFile, []byte("turn 1"), 0600); err != nil {
						t.Fatal(err)
					}
					prevHome, prevSandbox = dir, o.Cwd
				} else {
					if data, err := os.ReadFile(sessionFile); err != nil || string(data) != "turn 1" {
						t.Fatalf("missing session after cleanup: %v", err)
					}
					if o.Cwd != prevSandbox {
						t.Fatalf("sandbox moved between turns")
					}
				}
				if req.NoCodeAccess {
					cache, _ := os.UserCacheDir()
					if !strings.HasPrefix(o.Cwd, filepath.Join(cache, "agentplatform", "runtime-sessions")+string(os.PathSeparator)) || strings.Contains(o.Cwd, "/a/b/") {
						t.Fatalf("unexpected sandbox path %s", o.Cwd)
					}
				}
			}), "")
			first, err := executor.Execute(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(prevHome); !os.IsNotExist(err) {
				t.Fatalf("previous attempt retained: %v", err)
			}
			req.ResumeSession = first.SessionID
			if _, err = executor.Execute(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(filepath.Join(host, "config.toml")); err != nil || string(b) != "host-only" {
				t.Fatalf("host config changed: %v", err)
			}
		})
	}
}

func TestDirectCodexBackendUsesIsolatedHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	secretKeys := []string{"AGENTPLATFORM_RUNNER_TOKEN", "AGENTPLATFORM_DATABASE_URL", "AGENTPLATFORM_LLM_API_KEY",
		"AGENTPLATFORM_COPILOT_TOKEN", "AGENTPLATFORM_CONTEXT_TOKEN", "MULTICA_INSTALL_TOKEN", "MULTICA_SIGNING_SECRET"}
	for _, key := range secretKeys {
		t.Setenv(key, "fixture")
	}
	t.Setenv("AGENTPLATFORM_BASE_COMMIT", "fixture-base")
	keys, _ := json.Marshal(secretKeys)
	bin := fakeDriver(t, rpcPrelude+`
assert all(key not in os.environ for key in `+string(keys)+`)
assert os.environ["AGENTPLATFORM_BASE_COMMIT"]=="fixture-base"
assert os.environ["CODEX_HOME"]!=os.path.join(os.environ["HOME"],".codex")
assert os.path.isdir(os.path.join(os.environ["CODEX_HOME"],"sessions"))
result(read(),{})
read()
result(read(),{"thread":{"id":"direct"}})
result(read(),{})
send({"method":"turn/completed","params":{"turn":{"status":"completed"}}})
`)
	s, err := executeCodexAppServer(t.Context(), nil, bin, filepath.Dir(bin), "test", BackendExecOptions{Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if r := waitDriver(t, s); r.Status != "completed" {
		t.Fatalf("%+v", r)
	}
}

func TestStripCodexMCPWithArrayTables(t *testing.T) {
	config := "[mcp_servers.old]\na=1\n[[mcp_servers.old.entries]]\nb=1\n[[plugins.items]] # independent\nname='keep'\n"
	got := stripCodexUserMCPTables(config)
	if got != "[[plugins.items]] # independent\nname='keep'\n" {
		t.Fatalf("remaining TOML: %q", got)
	}
}

func fakeDriver(t *testing.T, code string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-cli")
	if err := os.WriteFile(bin, []byte("#!/usr/bin/env python3\n"+code), 0700); err != nil {
		t.Fatal(err)
	}
	return bin
}

const rpcPrelude = `import json, os, sys, time
def send(data):
    print(json.dumps(data), flush=True)
def read():
    return json.loads(sys.stdin.readline())
def result(msg, data):
    send({"id":msg["id"],"result":data})
`

func waitDriver(t *testing.T, sess *BackendSession) BackendResult {
	t.Helper()
	select {
	case result := <-sess.Result:
		return result
	case <-time.After(5 * time.Second):
		t.Fatal("driver did not terminate")
		return BackendResult{}
	}
}

func TestRestrictedRPCDrivers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess driver stress test in -short mode")
	}
	for _, noCode := range []bool{false, true} {
		opts := BackendExecOptions{ReadOnly: !noCode, NoCodeAccess: noCode, Cwd: t.TempDir(), Timeout: 4 * time.Second, ResumeSessionID: "s", Env: map[string]string{"NOCODE": "no", "CODEX_HOME": t.TempDir()}}
		if noCode {
			opts.Env["NOCODE"] = "yes"
		}
		t.Run("acp-"+opts.Env["NOCODE"], func(t *testing.T) {
			bin := fakeDriver(t, rpcPrelude+`
assert "--yolo" not in sys.argv and "--always-approve" not in sys.argv
result(read(), {})
result(read(), {"sessionId":"s","modes":{"currentModeId":"default","availableModes":[{"id":"yolo"}]}})
prompt=read()
assert prompt["method"]=="session/prompt"
for kind,title,allow in [("edit","Write",False),("execute","Bash",False),("other","Custom",False),("read","Read",os.environ["NOCODE"]=="no"),("other","mcp__agentplatform-gate__read_skill",True)]:
    send({"id":201,"method":"session/request_permission","params":{"toolCall":{"kind":kind,"title":title},"options":[{"optionId":"ok","kind":"allow_once"}]}})
    reply=read()["result"]["outcome"]
    assert (reply.get("optionId")=="ok")==allow, (kind,title,reply)
result(prompt,{"stopReason":"end_turn"})
`)
			spec, _ := lookupProviderSpec("qoder")
			opts.ExtraArgs = []string{"--always-approve"}
			sess, err := executeACP(t.Context(), nil, spec, bin, filepath.Dir(bin), "hello", opts)
			if err != nil {
				t.Fatal(err)
			}
			if r := waitDriver(t, sess); r.Status != "completed" {
				t.Fatalf("%+v", r)
			}
		})
		t.Run("codex-"+opts.Env["NOCODE"], func(t *testing.T) {
			bin := fakeDriver(t, rpcPrelude+`
result(read(), {})
read()
msg=read()
assert msg["method"]=="thread/resume"
assert msg["params"]["sandbox"]=="read-only" and msg["params"]["approvalPolicy"]=="never"
result(msg, {"thread":{"id":"s"}})
result(read(), {})
for method,decision in [("item/commandExecution/requestApproval","decline"),("item/fileChange/requestApproval","decline"),("applyPatchApproval","abort"),("execCommandApproval","abort")]:
    send({"id":100,"method":method,"params":{}})
    assert read()["result"]["decision"]==decision
send({"id":101,"method":"item/permissions/requestApproval","params":{"permissions":{"network":{"enabled":True},"fileSystem":{"write":["/workspace"]}}}})
assert read()["result"]["permissions"]=={}
send({"method":"turn/completed","params":{"turn":{"status":"completed"}}})
`)
			sess, err := executeCodexAppServer(t.Context(), nil, bin, filepath.Dir(bin), "hello", opts)
			if err != nil {
				t.Fatal(err)
			}
			if r := waitDriver(t, sess); r.Status != "completed" {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestStreamJSONControlRequests(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess driver stress test in -short mode")
	}
	bin := fakeDriver(t, rpcPrelude+`
assert "bypassPermissions" not in sys.argv and "--yolo" not in sys.argv
read()
for name,allow in [("Edit",False),("Shell",False),("Unknown",False),("Read",os.environ["NOCODE"]=="no"),("mcp__agentplatform-gate__list_skills",True)]:
    send({"type":"control_request","request_id":"1","request":{"subtype":"can_use_tool","tool_name":name}})
    decision=read()["response"]["response"]
    assert decision["allowed"]==allow and decision["behavior"]==("allow" if allow else "deny")
send({"type":"result","result":"ok"})
`)
	for _, provider := range []string{"claude", "qwen", "cursor"} {
		for _, mode := range []string{"yes", "no"} {
			opts := BackendExecOptions{ReadOnly: mode == "no", NoCodeAccess: mode == "yes", Env: map[string]string{"NOCODE": mode}, ExtraArgs: []string{"--yolo"}, Timeout: 3 * time.Second}
			sess, err := executeStreamJSON(t.Context(), nil, provider, bin, filepath.Dir(bin), "hello", opts)
			if err != nil {
				t.Fatal(err)
			}
			if r := waitDriver(t, sess); r.Status != "completed" || r.Output != "ok" {
				t.Fatalf("%s %s: %+v", provider, mode, r)
			}
		}
	}
	if _, err := executeStreamJSON(t.Context(), nil, "codebuddy", bin, "", "", BackendExecOptions{}); err == nil {
		t.Fatal("accepted stale stream-json dialect")
	}
}

func TestStreamJSONCancelAfterEOFOrBackpressure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess driver stress test in -short mode")
	}
	for _, tc := range []struct {
		name, script string
		deadline     bool
	}{
		{"timeout after stdout EOF", "import os,time\nos.close(1)\ntime.sleep(30)", true},
		{"cancel while stream is full", rpcPrelude + `
for i in range(1024):
    send({"type":"system","session_id":str(i)})
time.sleep(30)
`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := fakeDriver(t, tc.script)
			var ctx context.Context
			var cancel context.CancelFunc
			if tc.deadline {
				ctx, cancel = context.WithTimeout(t.Context(), 400*time.Millisecond)
			} else {
				ctx, cancel = context.WithCancel(t.Context())
			}
			defer cancel()
			sess, err := executeStreamJSON(ctx, nil, "claude", bin, filepath.Dir(bin), "hi", BackendExecOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !tc.deadline {
				select {
				case <-sess.Messages:
				case <-time.After(3 * time.Second):
					t.Fatal("no first event")
				}
				cancel()
			}
			r := waitDriver(t, sess)
			if tc.deadline && (r.Status != "timeout" || !strings.Contains(r.Error, "deadline")) || !tc.deadline && r.Status != "aborted" {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestRPCDriverJoinsReaderUnderBackpressure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess driver stress test in -short mode")
	}
	for _, driver := range []string{"acp", "codex"} {
		t.Run(driver, func(t *testing.T) {
			// Post-terminal notifications may still be buffered when the turn owner returns.
			bin := fakeDriver(t, rpcPrelude+`
mode=os.environ["DRIVER"]
result(read(),{})
if mode=="codex":
    read()
    result(read(),{"thread":{"id":"s"}})
    result(read(),{})
    send({"method":"turn/completed","params":{"turn":{"status":"completed"}}})
    event={"method":"item/agentMessage/delta","params":{"delta":"x"}}
else:
    result(read(),{"sessionId":"s"})
    result(read(),{})
    event={"method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"text":"x"}}}}
for i in range(10000):
    send(event)
time.sleep(30)
`)
			opts := BackendExecOptions{Env: map[string]string{"DRIVER": driver, "CODEX_HOME": t.TempDir()}, Timeout: 3 * time.Second}
			var sess *BackendSession
			var err error
			if driver == "acp" {
				spec, _ := lookupProviderSpec("devin")
				sess, err = executeACP(t.Context(), nil, spec, bin, filepath.Dir(bin), "hi", opts)
			} else {
				sess, err = executeCodexAppServer(t.Context(), nil, bin, filepath.Dir(bin), "hi", opts)
			}
			if err != nil {
				t.Fatal(err)
			}
			if r := waitDriver(t, sess); r.Status != "completed" {
				t.Fatalf("%+v", r)
			}
			for range sess.Messages {
			}
		})
	}
}

func TestACPModelErrorAndCancel(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess driver stress test in -short mode")
	}
	spec, _ := lookupProviderSpec("devin")
	bin := fakeDriver(t, rpcPrelude+`
result(read(),{})
result(read(),{"sessionId":"s","models":{"currentModelId":"actual"}})
msg=read()
if msg["method"]=="session/set_model":
    send({"id":msg["id"],"error":{"code":-1,"message":"model unavailable"}})
else:
    msg=read()
    assert msg["method"]=="session/cancel"
    with open(os.environ["MARKER"],"w") as f: f.write("cancelled")
`)
	for _, model := range []string{"requested", ""} {
		marker := filepath.Join(t.TempDir(), "cancel")
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		sess, err := executeACP(ctx, nil, spec, bin, filepath.Dir(bin), "hi", BackendExecOptions{Model: model, Env: map[string]string{"MARKER": marker}})
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		r := waitDriver(t, sess)
		cancel()
		if model != "" {
			if r.Status != "failed" || !strings.Contains(r.Error, "model unavailable") || len(r.Usage) != 0 {
				t.Fatalf("%+v", r)
			}
		} else {
			b, err := os.ReadFile(marker)
			if err != nil || string(b) != "cancelled" || r.Status != "timeout" || !strings.Contains(r.Error, "deadline") {
				t.Fatalf("%+v marker=%v", r, err)
			}
		}
	}
}

func TestMCPNotificationsAndSchema(t *testing.T) {
	input := "{\"jsonrpc\":\"2.0\",\"method\":\"ping\"}\n{\"jsonrpc\":\"2.0\",\"method\":\"other\"}\n{\"jsonrpc\":\"2.0\",\"id\":7,\"method\":\"ping\"}\n"
	for _, serve := range []func(context.Context, io.Reader, io.Writer) error{
		NewContextMCPServer("", "").ServeStdio, NewCopilotMCPServer("", "", "", "").ServeStdio, NewGateMCPServer("", "").ServeStdio,
	} {
		var out bytes.Buffer
		if err := serve(t.Context(), strings.NewReader(input), &out); err != nil {
			t.Fatal(err)
		}
		var resp struct {
			ID     int
			Result map[string]any
		}
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil || resp.ID != 7 || resp.Result == nil || len(resp.Result) != 0 {
			t.Fatalf("unexpected RPC response %q (%v)", out.String(), err)
		}
	}
	for _, def := range contextMCPToolDefinitions() {
		if def["name"] == "search_knowledge" {
			schema := def["inputSchema"].(map[string]any)
			kind := schema["properties"].(map[string]any)["kind"].(map[string]any)
			if !slices.Equal(kind["enum"].([]domain.KnowledgeKind), domain.KnowledgeKinds()) {
				t.Fatal("knowledge kinds diverged")
			}
		}
	}
	def := GateToolDefinition{InputSchema: map[string]any{"required": []string{"items"}, "properties": map[string]any{"items": map[string]any{"type": "array"}}}}
	for _, v := range []any{"oops", float64(1), nil} {
		if validateRequiredFields(def, map[string]any{"items": v}) == nil {
			t.Fatalf("accepted %T", v)
		}
	}
	if err := validateRequiredFields(def, map[string]any{"items": []any{}}); err != nil {
		t.Fatal(err)
	}
}

func TestIsolatedCodexHomeUsesConfiguredCredentials(t *testing.T) {
	home, custom := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", custom)
	fallback := filepath.Join(home, ".codex")
	if err := os.Mkdir(fallback, 0700); err != nil {
		t.Fatal(err)
	}
	for dir, marker := range map[string]string{fallback: "fallback", custom: "custom"} {
		if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(marker), 0600); err != nil {
			t.Fatal(err)
		}
	}
	isolated, err := prepareIsolatedCodexHome(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(isolated, "auth.json")
	if data, err := os.ReadFile(copied); err != nil || string(data) != "custom" {
		t.Fatal("configured credentials were not copied")
	}
	if err := os.WriteFile(copied, []byte("updated"), 0600); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(custom, "auth.json")); err != nil || string(data) != "custom" {
		t.Fatal("isolated write changed configured credentials")
	}
	t.Setenv("CODEX_HOME", filepath.Join(home, "missing"))
	isolated, err = prepareIsolatedCodexHome(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(isolated, "auth.json")); err != nil || string(data) != "fallback" {
		t.Fatal("missing configured home did not fall back to the default credentials")
	}
}

type timeoutBackend func(context.Context, string, BackendExecOptions, chan<- BackendMessage) BackendResult

func (b timeoutBackend) Execute(ctx context.Context, _ string, prompt string, opts BackendExecOptions) (*BackendSession, error) {
	messages := make(chan BackendMessage)
	result := make(chan BackendResult, 1)
	go func() {
		res := b(ctx, prompt, opts, messages)
		close(messages)
		result <- res
		close(result)
	}()
	return &BackendSession{Messages: messages, Result: result}, nil
}

func TestAttemptIdleTimeoutIgnoresHeartbeats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		backend := timeoutBackend(func(ctx context.Context, _ string, _ BackendExecOptions, messages chan<- BackendMessage) BackendResult {
			for _, frame := range []BackendMessage{{Type: "status"}, {Type: "text", Content: " "}, {Type: "thinking", Content: "\n"}} {
				time.Sleep(time.Minute)
				messages <- frame
			}
			<-ctx.Done()
			messages <- BackendMessage{Type: "text", Content: "late output"}
			return BackendResult{Status: "completed"}
		})
		_, err := NewGateEnforcingExecutor(backend, "").Execute(t.Context(), ExecuteRequest{})
		if !errors.Is(err, ErrAttemptIdleTimeout) || errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "after 0s") || !strings.Contains(err.Error(), "6m0s") {
			t.Fatalf("unexpected idle timeout: %v", err)
		}
		if elapsed := time.Since(start); elapsed != 6*time.Minute {
			t.Fatalf("idle fired after %s", elapsed)
		}
	})
}

func TestAttemptProgressResetsIdleTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend := timeoutBackend(func(ctx context.Context, _ string, _ BackendExecOptions, messages chan<- BackendMessage) BackendResult {
			for _, frame := range []BackendMessage{{Type: "text", Content: "进展"}, {Type: "thinking", Content: "思考"}, {Type: "tool-use", CallID: "a"}, {Type: "tool-result", CallID: "a"}} {
				time.Sleep(4 * time.Second)
				messages <- frame
			}
			time.Sleep(4 * time.Second)
			return BackendResult{Status: "completed"}
		})
		_, err := NewGateEnforcingExecutor(backend, "").Execute(t.Context(), ExecuteRequest{IdleTimeout: 5 * time.Second, ToolIdleTimeout: 2 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestAttemptToolIdleTimeout(t *testing.T) {
	for _, finish := range []bool{true, false} {
		name := "restores ordinary limit"
		if finish {
			name = "completes during grace"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				backend := timeoutBackend(func(ctx context.Context, _ string, _ BackendExecOptions, messages chan<- BackendMessage) BackendResult {
					messages <- BackendMessage{Type: "tool-use", CallID: "a"}
					messages <- BackendMessage{Type: "tool-use"}
					messages <- BackendMessage{Type: "tool-result", CallID: "a"}
					time.Sleep(8 * time.Minute)
					messages <- BackendMessage{Type: "tool-result"}
					if !finish {
						<-ctx.Done()
					}
					return BackendResult{Status: "completed"}
				})
				_, err := NewGateEnforcingExecutor(backend, "").Execute(t.Context(), ExecuteRequest{})
				if finish {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				if !errors.Is(err, ErrAttemptIdleTimeout) || time.Since(start) != 14*time.Minute {
					t.Fatalf("after tool-result elapsed=%s err=%v", time.Since(start), err)
				}
			})
		})
	}
}

func TestAttemptWallTimeoutSpansGateRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var limits []time.Duration
		backend := timeoutBackend(func(ctx context.Context, _ string, opts BackendExecOptions, _ chan<- BackendMessage) BackendResult {
			limits = append(limits, opts.Timeout)
			if opts.ResumeSessionID == "" {
				time.Sleep(4 * time.Minute)
				return BackendResult{Status: "completed", SessionID: "same-session"}
			}
			<-ctx.Done()
			return BackendResult{Status: "failed", Error: "aborted"}
		})
		_, err := NewGateEnforcingExecutor(backend, "").Execute(t.Context(), ExecuteRequest{AttemptTimeout: 7 * time.Minute, GateTool: "submit_implement_result", MaxGateRetries: 2})
		if !errors.Is(err, ErrAttemptWallTimeout) || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "7m0s") {
			t.Fatalf("wall timeout: %v", err)
		}
		if len(limits) != 2 || limits[0] != 7*time.Minute || limits[1] != 3*time.Minute {
			t.Fatalf("CLI turn limits: %v", limits)
		}
	})
}

func TestAttemptTimeoutPreservesParentCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent, cancel := context.WithCancel(t.Context())
		defer cancel()
		time.AfterFunc(time.Second, cancel)
		backend := timeoutBackend(func(ctx context.Context, _ string, _ BackendExecOptions, _ chan<- BackendMessage) BackendResult {
			<-ctx.Done()
			return BackendResult{Status: "failed", Error: "child canceled"}
		})
		_, err := NewGateEnforcingExecutor(backend, "").Execute(parent, ExecuteRequest{AttemptTimeout: time.Minute})
		if err != context.Canceled {
			t.Fatalf("parent cancellation: %v", err)
		}
	})
}

func TestCLITimeoutFormat(t *testing.T) {
	for _, provider := range []string{"claude", "codex", "qoder"} {
		for _, tc := range []struct {
			d    time.Duration
			want string
		}{{0, " (context deadline exceeded)"}, {5 * time.Minute, " after 5m0s"}, {10 * time.Millisecond, " after 10ms"}} {
			if got := formatCLITimeoutMessage(provider, tc.d); got != provider+" timed out"+tc.want {
				t.Errorf("%s %s: %q", provider, tc.d, got)
			}
		}
	}
}

func TestHarnessPromptBreakdownAndCatalogBytes(t *testing.T) {
	sk := HarnessSkillInput{AssetID: "index", Slug: "tools", VersionNo: 3, Name: "工具", Description: "按需", EntryBody: strings.Repeat("正文", 100)}
	const line = "- `tools`（团队 · v3）：工具 — 按需\n"
	req := ExecuteRequest{
		Prompt: "任务", PromptBreakdown: &PromptBreakdown{TaskContextChars: 2},
		Harness: &HarnessExecutionInput{Rules: []HarnessRuleInput{{Body: "规则"}}, Skills: []HarnessSkillInput{{Mode: domain.HarnessModePinned, EntryBody: "固定"}, sk}},
	}
	var prompt string
	backend := timeoutBackend(func(_ context.Context, p string, _ BackendExecOptions, _ chan<- BackendMessage) BackendResult {
		prompt = p
		return BackendResult{Status: "completed"}
	})
	var breakdown PromptBreakdown
	seen := map[string]int{}
	req.OnEvent = func(ev StreamEvent) {
		p := ev.Payload
		if p["event"] == "execution_context" {
			breakdown = p["promptBreakdown"].(PromptBreakdown)
		}
		if p["event"] == "harness_evidence" && p["assetId"] == sk.AssetID {
			seen[p["layer"].(string)] = p["bytes"].(int)
		}
	}
	_, err := NewGateEnforcingExecutor(backend, "").Execute(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	for layer, want := range map[string]int{"selected": len(sk.EntryBody), "prepared": len(line), "delivered": len(line), "used": len(line)} {
		if seen[layer] != want {
			t.Errorf("%s bytes %d, want %d", layer, seen[layer], want)
		}
	}
	p := strings.Index(prompt, "## 平台固定技能")
	c := strings.Index(prompt, "## 平台可用技能目录")
	if p < 0 || c < p || !strings.Contains(prompt, line) || !strings.HasSuffix(prompt, req.Prompt) {
		t.Fatalf("unexpected prompt %q", prompt)
	}
	want := PromptBreakdown{RulesChars: utf8.RuneCountInString(prompt[:p]), PinnedSkillsChars: utf8.RuneCountInString(prompt[p:c]), SkillCatalogChars: utf8.RuneCountInString(strings.TrimSuffix(prompt[c:], req.Prompt)), TaskContextChars: 2, TotalChars: utf8.RuneCountInString(prompt), TotalBytes: len(prompt)}
	if breakdown != want || *req.PromptBreakdown != (PromptBreakdown{TaskContextChars: 2}) {
		t.Fatalf("got %+v, want %+v, caller %+v", breakdown, want, req.PromptBreakdown)
	}
}

func TestCodexReviewHistorySurvivesIsolatedHomes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())
	req := ExecuteRequest{
		ProjectID: "project", SandboxKey: "activation:package:review", WorkspacePath: "/workspace",
		Model: domain.ModelSpec{Provider: "codex", Model: "review-model"}, GateTool: "submit_review_result",
		InjectionMeta: &ExecutionInjectionMeta{StageKey: "implement", AgentID: "reviewer"},
	}
	prepare := func(req ExecuteRequest, gate string) (string, string) {
		t.Helper()
		home, err := prepareIsolatedCodexHome(t.TempDir(), "")
		if err != nil {
			t.Fatal(err)
		}
		if err := attachCodexReviewSessions(home, req); err != nil {
			t.Fatal(err)
		}
		config := []byte(`{"mcpServers":{"agentplatform-gate":{"command":"agentplatform","args":["gate-mcp","--output","` + gate + `"]}}}`)
		if err := ensureCodexManagedMCPConfig(filepath.Join(home, "config.toml"), config); err != nil {
			t.Fatal(err)
		}
		target, err := os.Readlink(filepath.Join(home, "sessions"))
		if err != nil {
			t.Fatal(err)
		}
		return home, target
	}
	first, firstSessions := prepare(req, "first-gate.json")
	if err := os.WriteFile(filepath.Join(first, "sessions", "rollout-review.jsonl"), []byte("review history"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Dir(first)); err != nil {
		t.Fatal(err)
	}
	second, secondSessions := prepare(req, "second-gate.json")
	if first == second || firstSessions != secondSessions {
		t.Fatal("expected independent homes sharing only the scoped rollout history")
	}
	history, err := os.ReadFile(filepath.Join(second, "sessions", "rollout-review.jsonl"))
	if err != nil || string(history) != "review history" {
		t.Fatalf("review history did not survive attempt cleanup: %v", err)
	}
	config, err := os.ReadFile(filepath.Join(second, "config.toml"))
	if err != nil || !strings.Contains(string(config), "second-gate.json") || strings.Contains(string(config), "first-gate.json") {
		t.Fatalf("next process must get its current gate configuration: %v", err)
	}
	if _, err := os.Stat(filepath.Join(second, "state_5.sqlite")); !os.IsNotExist(err) {
		t.Fatal("per-attempt runtime database was unexpectedly shared")
	}
	for _, variant := range []string{"package", "workspace", "agent", "model"} {
		t.Run(variant, func(t *testing.T) {
			other := req
			meta := *req.InjectionMeta
			other.InjectionMeta = &meta
			switch variant {
			case "package":
				other.SandboxKey = "activation:other:review"
			case "workspace":
				other.WorkspacePath = "/other-workspace"
			case "agent":
				other.InjectionMeta.AgentID = "other-reviewer"
			case "model":
				other.Model.Model = "other-model"
			}
			_, sessions := prepare(other, "other-gate.json")
			if sessions == firstSessions {
				t.Fatal("different review identity shares session history")
			}
		})
	}
	for _, variant := range []string{"plan-review", "missing-key", "coding", "other-cli"} {
		t.Run(variant, func(t *testing.T) {
			other := req
			meta := *req.InjectionMeta
			other.InjectionMeta = &meta
			switch variant {
			case "plan-review":
				other.InjectionMeta.StageKey = "plan"
			case "missing-key":
				other.SandboxKey = ""
			case "coding":
				other.GateTool = "submit_implement_result"
			case "other-cli":
				other.Model.Provider = "codebuddy"
			}
			home := t.TempDir()
			if err := attachCodexReviewSessions(home, other); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(filepath.Join(home, "sessions")); !os.IsNotExist(err) {
				t.Fatal("session history persistence applied outside implementation review")
			}
		})
	}
}

type codexReviewHistoryProbeBackend struct {
	prompts []string
}

func (b *codexReviewHistoryProbeBackend) Execute(_ context.Context, _ string, prompt string, opts BackendExecOptions) (*BackendSession, error) {
	b.prompts = append(b.prompts, prompt)
	if opts.ResumeSessionID != "" {
		return nil, fmt.Errorf("session unavailable")
	}
	var cfg struct {
		Servers map[string]struct {
			Args []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(opts.McpConfig, &cfg); err != nil {
		return nil, err
	}
	args := cfg.Servers["agentplatform-gate"].Args
	var outputPath string
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--output" {
			outputPath = args[i+1]
		}
	}
	payload, _ := json.Marshal(GateSubmission{ToolName: "submit_review_result", Verdict: "pass", Payload: json.RawMessage(`{"verdict":"pass","review_summary":"verified","ac_coverage":[]}`)})
	if err := os.WriteFile(outputPath, payload, 0o600); err != nil {
		return nil, err
	}
	messages := make(chan BackendMessage)
	close(messages)
	result := make(chan BackendResult, 1)
	result <- BackendResult{Status: "completed", SessionID: "new-review"}
	close(result)
	return &BackendSession{Messages: messages, Result: result}, nil
}

func TestCodexReviewContinuesWhenHistoryCacheUnavailable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	blocked := filepath.Join(home, "cache-blocker")
	if err := os.WriteFile(blocked, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CACHE_HOME", blocked)
	t.Setenv("LOCALAPPDATA", blocked)
	if err := os.MkdirAll(filepath.Join(home, "Library"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "Library", "Caches"), []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, resume := range []string{"", "old-review"} {
		t.Run(resume, func(t *testing.T) {
			backend := &codexReviewHistoryProbeBackend{}
			executor := NewGateEnforcingExecutor(backend, "agentplatform")
			diagnostic := false
			req := ExecuteRequest{
				AttemptID: "review", ProjectID: "project", SandboxKey: "activation:package:review",
				WorkspacePath: t.TempDir(), Prompt: "full review context", ResumePrompt: "incremental",
				ResumeSession: resume, Model: domain.ModelSpec{Provider: "codex", Model: "review-model"},
				GateTool: "submit_review_result", InjectionMeta: &ExecutionInjectionMeta{StageKey: "implement"},
				OnEvent: func(event StreamEvent) {
					if event.Payload["event"] == "codex_review_history_unavailable" {
						diagnostic = true
					}
				},
			}
			result, err := executor.Execute(t.Context(), req)
			if err != nil || !diagnostic || result.SessionID != "new-review" {
				t.Fatalf("review blocked on unavailable cache: result=%+v err=%v", result, err)
			}
			if len(backend.prompts) == 0 || backend.prompts[len(backend.prompts)-1] != "full review context" {
				t.Fatalf("fresh fallback did not receive full context: %v", backend.prompts)
			}
			if resume != "" && (len(backend.prompts) != 2 || backend.prompts[0] != "incremental") {
				t.Fatalf("expected incremental resume followed by full fallback: %v", backend.prompts)
			}
		})
	}
}

// Runs the installed app-server against a local Responses fixture. No account is required.
func TestCodexNativeResume(t *testing.T) {
	if os.Getenv("AGENTPLATFORM_TEST_NATIVE_CODEX") != "1" {
		t.Skip("set AGENTPLATFORM_TEST_NATIVE_CODEX=1 to run the installed CLI")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	for _, k := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "OPENAI_BASE_URL", "CODEX_HOME", "CODEX_SQLITE_HOME"} {
		t.Setenv(k, "")
	}
	t.Setenv("NO_PROXY", "127.0.0.1,localhost")
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/responses") {
			http.NotFound(w, r)
			return
		}
		var request struct{ Tools []struct{ Name string } }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		for _, tool := range request.Tools {
			switch tool.Name {
			case "shell", "shell_command", "exec_command", "write_stdin":
				t.Errorf("NoCodeAccess exposed shell tool %q", tool.Name)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"type":"response.created","response":{"id":"r","status":"in_progress","output":[]}}

data: {"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"ok"}],"status":"completed"}}

data: {"type":"response.completed","response":{"id":"r","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}

`)
	}))
	defer stub.Close()
	req := ExecuteRequest{
		WorkspacePath: t.TempDir(), SandboxKey: "native-session", ReadOnly: true, NoCodeAccess: true, Prompt: "first",
		Model: domain.ModelSpec{Provider: "codex", Model: "gpt-fixture", ExtraArgs: []string{
			"-c", `model_provider="fixture"`,
			"-c", fmt.Sprintf(`model_providers.fixture={name="fixture",base_url="%s/v1",wire_api="responses",requires_openai_auth=false,supports_websockets=false}`, stub.URL),
		}},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	executor := NewGateEnforcingExecutor(NewLocalCLIBackend(nil), "")
	first, err := executor.Execute(ctx, req)
	if err != nil || first.SessionID == "" {
		t.Fatalf("first turn: %v", err)
	}
	req.ResumeSession = first.SessionID
	req.Prompt = "second"
	second, err := executor.Execute(ctx, req)
	if err != nil || second.SessionID != first.SessionID || second.RawOutput != "ok" {
		t.Fatalf("resume: err=%v session retained=%t output=%q", err, second.SessionID == first.SessionID, second.RawOutput)
	}
}
