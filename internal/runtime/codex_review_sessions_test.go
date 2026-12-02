package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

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
