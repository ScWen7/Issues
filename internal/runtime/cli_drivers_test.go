package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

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
	if u.InputTokens != 1000 || u.OutputTokens != 50 || u.CacheReadTokens != 200 {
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
