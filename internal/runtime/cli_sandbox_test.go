package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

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
