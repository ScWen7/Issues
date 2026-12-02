package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func TestCodexAppServerFakeProcess(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping fake CLI process test in -short mode")
	}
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
	if testing.Short() {
		t.Skip("skipping fake CLI process test in -short mode")
	}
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

func TestDirectCodexBackendUsesIsolatedHome(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping fake CLI process test in -short mode")
	}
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

type wireMessage struct {
	Role       string               `json:"role"`
	Content    string               `json:"content"`
	ToolCallID string               `json:"tool_call_id"`
	ToolCalls  []completionToolCall `json:"tool_calls"`
	Metadata   string               `json:"reasoning_content"`
}

type wireRequest struct {
	Model    string        `json:"model"`
	Messages []wireMessage `json:"messages"`
	Tools    []struct {
		Type     string
		Function struct {
			Name, Description string
			Parameters        map[string]any
		}
	}
}

func fixtureHTTPBackend(t *testing.T, key string, handler http.HandlerFunc) *HTTPLLMBackend {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("AGENTPLATFORM_LLM_BASE_URL", server.URL+"/v1///")
	t.Setenv("AGENTPLATFORM_LLM_API_KEY", key)
	b := NewHTTPLLMBackendFromEnv()
	b.Client = server.Client()
	return b
}

func scriptedCompletions(t *testing.T, key string, round func(int, wireRequest) any) *HTTPLLMBackend {
	t.Helper()
	var count atomic.Int32
	return fixtureHTTPBackend(t, key, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		wantAuth := ""
		if key != "" {
			wantAuth = "Bearer " + key
		}
		if r.Header.Get("Authorization") != wantAuth {
			t.Error("incorrect Authorization header")
		}
		var req wireRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) == 0 || req.Model != "fixture" {
			t.Errorf("invalid completion request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := json.NewEncoder(w).Encode(round(int(count.Add(1)), req)); err != nil {
			t.Errorf("write completion: %v", err)
		}
	})
}

func toolCall(id, name, args string) map[string]any {
	return map[string]any{"type": "function", "id": id, "function": map[string]string{"name": name, "arguments": args}}
}

func completion(text string, calls ...map[string]any) map[string]any {
	msg := map[string]any{"role": "assistant", "content": text}
	if len(calls) > 0 {
		msg["content"], msg["tool_calls"], msg["reasoning_content"] = nil, calls, "preserve"
	}
	return map[string]any{"id": "completion-id", "choices": []any{map[string]any{"message": msg}}}
}

func collectHTTP(t *testing.T, b *HTTPLLMBackend, opts BackendExecOptions) ([]BackendMessage, BackendResult) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sess, err := b.Execute(ctx, "http-llm", "user prompt", opts)
	if err != nil {
		t.Fatal(err)
	}
	var messages []BackendMessage
	for msg := range sess.Messages {
		messages = append(messages, msg)
	}
	res, ok := <-sess.Result
	if !ok {
		t.Fatal("missing terminal result")
	}
	if _, ok := <-sess.Result; ok {
		t.Fatal("multiple terminal results")
	}
	return messages, res
}

const clarifyArgs = `{"verdict":"pass","draft_markdown":"产品草案","acs":["可确认"]}`

func TestHTTPLLMToolCallsAndReceipts(t *testing.T) {
	const gate = "submit_clarify_result"
	dir := t.TempDir()
	mcp := NewGateMCPServer(gate, filepath.Join(dir, "gate.json"))
	mcp.Knowledge = &KnowledgeCatalogFile{ProjectID: "proj", Items: []KnowledgeCatalogItem{{
		ID: "k1", ProjectID: "proj", Version: 3, Title: "发布约定", Content: "仅展开后可见", Status: domain.KnowledgeStatusActive,
	}}}
	mcp.KnowledgeReceiptPath = filepath.Join(dir, "knowledge.jsonl")
	mcp.Skills = []HarnessSkillInput{{AssetID: "s1", Slug: "guide", Files: []domain.HarnessFile{{Path: "SKILL.md", Content: "技能正文"}}}}
	mcp.SkillsReceiptPath = filepath.Join(dir, "skills.jsonl")
	b := scriptedCompletions(t, "fixture-token", func(round int, req wireRequest) any {
		last := req.Messages[len(req.Messages)-1]
		checkTool := func(m wireMessage, id, text string) {
			if m.Role != "tool" || m.ToolCallID != id || !strings.Contains(m.Content, text) {
				t.Errorf("round %d: expected tool %q containing %q, got %+v", round, id, text, m)
			}
		}
		switch round {
		case 1:
			var names []string
			for _, tool := range req.Tools {
				names = append(names, tool.Function.Name)
				if tool.Type != "function" || tool.Function.Parameters["type"] != "object" || tool.Function.Description == "" {
					t.Error("tool schema or description missing")
				}
			}
			if want := []string{gate, "search_knowledge", "read_knowledge", "flag_knowledge", "list_skills", "read_skill"}; !slices.Equal(names, want) {
				t.Errorf("tools: %v", names)
			}
			return completion("", toolCall("search", "search_knowledge", `{"query":"发布"}`))
		case 2:
			checkTool(last, "search", "k1")
			if strings.Contains(last.Content, "仅展开后可见") {
				t.Error("search returned the full knowledge body")
			}
			return completion("", toolCall("read", "read_knowledge", `{"id":"k1"}`), toolCall("skill", "read_skill", `{"slug":"guide"}`))
		case 3:
			if n := len(req.Messages); n == 6 {
				assistant := req.Messages[3]
				if assistant.Role != "assistant" || len(assistant.ToolCalls) != 2 || assistant.Metadata != "preserve" {
					t.Error("assistant tool-call message was not replayed intact")
				}
				checkTool(req.Messages[4], "read", "仅展开后可见")
			} else {
				t.Errorf("message count after parallel calls: %d", n)
			}
			checkTool(last, "skill", "技能正文")
			return completion("", toolCall("bad", gate, "{}"))
		case 4:
			checkTool(last, "bad", "Gate schema validation failed:")
			reply := completion("", toolCall("good", gate, clarifyArgs))
			reply["usage"] = map[string]any{"prompt_tokens": 20, "completion_tokens": 6, "prompt_tokens_details": map[string]int{"cached_tokens": 8}}
			return reply
		case 5:
			checkTool(last, "good", "Gate submission accepted")
			reply := completion("草案已提交")
			reply["usage"] = map[string]int{"prompt_tokens": 4, "completion_tokens": 2}
			return reply
		default:
			t.Errorf("unexpected round %d", round)
			return completion("")
		}
	})
	events, res := collectHTTP(t, b, BackendExecOptions{Model: "fixture", InProcessTools: mcp})
	if res.Status != "completed" || res.Output != "草案已提交" || !strings.HasPrefix(res.SessionID, "http-llm-") ||
		res.Usage["fixture"] != (domain.TokenUsage{InputTokens: 16, CacheReadTokens: 8, OutputTokens: 8}) {
		t.Fatalf("terminal result: %+v", res)
	}
	if len(events) != 11 || events[10].Type != "text" || events[10].Content != res.Output {
		t.Fatalf("unexpected events: %+v", events)
	}
	for i, id := range []string{"search", "read", "skill", "bad", "good"} {
		call, result := events[i*2], events[i*2+1]
		if call.Type != "tool-use" || call.Input == nil || result.Type != "tool-result" || call.Tool != result.Tool ||
			call.CallID != id || result.CallID != id || call.SessionID != res.SessionID || result.SessionID != res.SessionID ||
			(result.Status == "failed") != (id == "bad") {
			t.Fatalf("tool events %q: %+v %+v", id, call, result)
		}
	}
	sub, err := ReadGateSubmission(mcp.OutputPath)
	if err != nil || sub == nil || sub.Verdict != "pass" || sub.ToolName != gate {
		t.Fatalf("gate receipt: %+v %v", sub, err)
	}
	k, err := ReadKnowledgeReceiptsFile(mcp.KnowledgeReceiptPath)
	if err != nil || len(k) != 2 || k[0].Action != "search" || k[0].HitCount != 1 || k[1].Action != "read" || k[1].Version != 3 || k[1].KnowledgeItemID != "k1" {
		t.Fatalf("knowledge receipts: %+v %v", k, err)
	}
	if got := ReadSkillReceiptsFile(mcp.SkillsReceiptPath); !slices.Equal(got["s1"], []string{"SKILL.md"}) {
		t.Fatalf("skill receipts: %v", got)
	}
}

func TestHTTPLLMCancel(t *testing.T) {
	started := make(chan struct{})
	b := fixtureHTTPBackend(t, "", func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(started)
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sess, err := b.Execute(ctx, "http-llm", "hello", BackendExecOptions{Model: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("HTTP request did not start")
	}
	cancel()
	select {
	case res := <-sess.Result:
		if res.Status != "aborted" || res.Error != context.Canceled.Error() {
			t.Fatalf("cancel: %+v", res)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not stop the HTTP request")
	}
	if _, ok := <-sess.Messages; ok {
		t.Fatal("unexpected cancellation message")
	}
	if _, ok := <-sess.Result; ok {
		t.Fatal("duplicate terminal result")
	}
}

func TestCredentialArgumentsRedacted(t *testing.T) {
	args := []string{"--api-key=", "--callback-token", "secret1", "--callback-token=secret2", "--api_key", "secret3", "Authorization: Bearer secret4",
		"--bearer", "secret5", "env_api_key=secret6", "--authorization", "Bearer", "secret7", "--header=Authorization: Bearer secret8",
		"http://example.test/?bearer=secret9", "--gateway=http://example.test/?api_key=secret10", "--model", "fixture"}
	want := []string{"--api-key=***", "--callback-token", "***", "--callback-token=***", "--api_key", "***", "Authorization:***",
		"--bearer", "***", "env_api_key=***", "--authorization", "***", "***", "--header=Authorization:***",
		"http://example.test/?bearer=%2A%2A%2A", "--gateway=http://example.test/?api_key=%2A%2A%2A", "--model", "fixture"}
	if got := redactExtraArgs(args); !slices.Equal(got, want) {
		t.Error("credential arguments were not redacted as expected")
	}
}

func TestHTTPLLMRejectsRedirect(t *testing.T) {
	var forwarded atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { forwarded.Add(1) }))
	defer target.Close()
	b := fixtureHTTPBackend(t, "", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	})
	_, result := collectHTTP(t, b, BackendExecOptions{Model: "fixture"})
	if result.Status != "failed" || !strings.Contains(result.Error, "307") || forwarded.Load() != 0 {
		t.Fatal("redirected completion was not rejected")
	}
}

func TestProbeHTTPLLMProvider(t *testing.T) {
	original := cliRegistry
	cliRegistry = nil // The HTTP provider has no binary to probe.
	t.Cleanup(func() { cliRegistry = original })
	t.Setenv("AGENTPLATFORM_LLM_API_KEY", "fixture-secret")
	for _, base := range []string{"  ", "http://example.invalid/v1/"} {
		t.Setenv("AGENTPLATFORM_LLM_BASE_URL", base)
		want := strings.TrimSpace(base) != ""
		result := ProbeLocalProvidersWithOptions(t.Context(), AliasConfig{}, map[string]domain.ModelSpec{
			"review": {Provider: "http-llm", Model: "offline-model"},
		}, false)
		if len(result.Providers) != 1 || len(result.Aliases) != 1 || result.Aliases[0].Available != want {
			t.Fatal("HTTP provider or alias availability is incorrect")
		}
		p := result.Providers[0]
		if p.Provider != "http-llm" || p.Label != "HTTP LLM API" || !p.ReadOnlySupported || !p.Executable || p.Available != want ||
			(!want && !strings.Contains(p.Hint, "AGENTPLATFORM_LLM_BASE_URL")) {
			t.Fatal("HTTP provider is missing its configuration state")
		}
		raw, err := json.Marshal(result)
		if err != nil || strings.Contains(string(raw), "fixture-secret") || strings.Contains(string(raw), "example.invalid") {
			t.Fatal("provider probe exposed endpoint configuration")
		}
	}
}
