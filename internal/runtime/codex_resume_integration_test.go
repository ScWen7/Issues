package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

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
