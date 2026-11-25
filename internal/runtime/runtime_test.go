package runtime_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

func TestResolveModelPriority(t *testing.T) {
	tmp := t.TempDir()
	yamlPath := filepath.Join(tmp, "aliases.yaml")
	yamlContent := `
default_alias: fast
aliases:
  fast:
    provider: codebuddy
    model: global-fast
  reviewer:
    provider: codex
    model: global-reviewer
`
	if err := os.WriteFile(yamlPath, []byte(yamlContent), 0o600); err != nil {
		t.Fatal(err)
	}
	globalCfg, err := runtime.LoadAliasConfig(yamlPath)
	if err != nil {
		t.Fatalf("load aliases: %v", err)
	}

	projectAliases := map[string]domain.ModelSpec{
		"reviewer": {Provider: "codex", Model: "project-reviewer"},
	}

	// 1. Global fallback
	r1, err := runtime.ResolveModel(runtime.ModelResolutionInput{
		Global: globalCfg,
	})
	if err != nil || r1.Spec.Model != "global-fast" {
		t.Fatalf("expected global-fast, got %+v err=%v", r1, err)
	}

	// 2. Project alias overrides global for same alias
	r2, err := runtime.ResolveModel(runtime.ModelResolutionInput{
		NodeAlias:      "reviewer",
		ProjectAliases: projectAliases,
		Global:         globalCfg,
	})
	if err != nil || r2.Spec.Model != "project-reviewer" {
		t.Fatalf("expected project-reviewer, got %+v err=%v", r2, err)
	}

	// 3. Single-retry attempt alias overrides node alias
	r3, err := runtime.ResolveModel(runtime.ModelResolutionInput{
		AttemptOverrideAlias: "fast",
		NodeAlias:            "reviewer",
		ProjectAliases:       projectAliases,
		Global:               globalCfg,
	})
	if err != nil || r3.Spec.Model != "global-fast" {
		t.Fatalf("expected attempt override alias -> global-fast, got %+v err=%v", r3, err)
	}

	// 4. Single-retry explicit ModelSpec overrides everything
	r4, err := runtime.ResolveModel(runtime.ModelResolutionInput{
		AttemptOverrideSpec: &domain.ModelSpec{Provider: "codex", Model: "ad-hoc-override"},
		NodeAlias:           "reviewer",
		ProjectAliases:      projectAliases,
		Global:              globalCfg,
	})
	if err != nil || r4.Spec.Model != "ad-hoc-override" {
		t.Fatalf("expected ad-hoc-override, got %+v err=%v", r4, err)
	}
}

func TestGateMCPServerStdio(t *testing.T) {
	tmp := t.TempDir()
	outPath := filepath.Join(tmp, "gate.json")
	srv := runtime.NewGateMCPServer("submit_review_result", outPath)

	reqs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		// Invalid call missing required field ac_coverage
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"submit_review_result","arguments":{"verdict":"pass","review_summary":"ok"}}}`,
		// Valid call
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"submit_review_result","arguments":{"verdict":"pass","review_summary":"all green","ac_coverage":[{"acId":"AC-1","status":"verified"}]}}}`,
	}

	var out bytes.Buffer
	err := srv.ServeStdio(context.Background(), strings.NewReader(strings.Join(reqs, "\n")+"\n"), &out)
	if err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 JSON-RPC responses (notification skipped), got %d: %s", len(lines), out.String())
	}

	// Verify response #3 reported schema validation failure
	var r3 map[string]any
	_ = json.Unmarshal([]byte(lines[2]), &r3)
	res3 := r3["result"].(map[string]any)
	if res3["isError"] != true {
		t.Fatalf("expected schema validation isError=true, got %+v", res3)
	}

	// Verify persisted GateSubmission from call #4
	sub, err := runtime.ReadGateSubmission(outPath)
	if err != nil || sub == nil {
		t.Fatalf("read gate submission failed: sub=%+v err=%v", sub, err)
	}
	if sub.ToolName != "submit_review_result" || sub.Verdict != "pass" {
		t.Fatalf("unexpected gate submission: %+v", sub)
	}
}

type fakeGateBackend struct {
	turns           int
	seenResumeIDs   []string
	seenMcpConfigs  []json.RawMessage
	submitOnTurnNum int
}

func (f *fakeGateBackend) Execute(_ context.Context, _ string, _ string, opts runtime.BackendExecOptions) (*runtime.BackendSession, error) {
	f.turns++
	f.seenResumeIDs = append(f.seenResumeIDs, opts.ResumeSessionID)
	f.seenMcpConfigs = append(f.seenMcpConfigs, opts.McpConfig)

	msgCh := make(chan runtime.BackendMessage, 4)
	resCh := make(chan runtime.BackendResult, 1)

	go func(turn int) {
		defer close(msgCh)
		msgCh <- runtime.BackendMessage{Type: "status", SessionID: "sess-xyz", Status: "running"}
		msgCh <- runtime.BackendMessage{Type: "text", Content: "working on turn"}

		if turn == f.submitOnTurnNum {
			// Extract --output path from injected McpConfig and simulate Gate MCP submission.
			var cfg struct {
				McpServers map[string]struct {
					Args []string `json:"args"`
				} `json:"mcpServers"`
			}
			_ = json.Unmarshal(opts.McpConfig, &cfg)
			args := cfg.McpServers["agentplatform-gate"].Args
			var outPath string
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "--output" {
					outPath = args[i+1]
				}
			}
			sub := runtime.GateSubmission{
				ToolName: "submit_clarify_result",
				Verdict:  "pass",
				Payload:  json.RawMessage(`{"verdict":"pass","restatement":"ok","acs":[]}`),
			}
			raw, _ := json.Marshal(sub)
			_ = os.WriteFile(outPath, raw, 0o600)
		}

		resCh <- runtime.BackendResult{
			Status:    "completed",
			Output:    "done",
			SessionID: "sess-xyz",
		}
		close(resCh)
	}(f.turns)

	return &runtime.BackendSession{Messages: msgCh, Result: resCh}, nil
}

func TestGateEnforcingExecutorSameSessionResume(t *testing.T) {
	fake := &fakeGateBackend{submitOnTurnNum: 2}
	exec := runtime.NewGateEnforcingExecutor(fake, "/usr/local/bin/agentplatform")

	var eventTypes []domain.AttemptEventType
	res, err := exec.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:      "att-resume-1",
		WorkspacePath:  t.TempDir(),
		Model:          domain.ModelSpec{Provider: "codebuddy", Model: "glm-5.3"},
		Prompt:         "clarify task",
		GateTool:       "submit_clarify_result",
		MaxGateRetries: 2,
		OnEvent: func(ev runtime.StreamEvent) {
			eventTypes = append(eventTypes, ev.Type)
		},
	})
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if fake.turns != 2 {
		t.Fatalf("expected 2 turns (1 missed gate + 1 resume), got %d", fake.turns)
	}
	if fake.seenResumeIDs[0] != "" || fake.seenResumeIDs[1] != "sess-xyz" {
		t.Fatalf("expected second turn to resume sess-xyz, got %+v", fake.seenResumeIDs)
	}
	if res.GateRetryCount != 1 || res.GateSubmission == nil || res.GateSubmission.Verdict != "pass" {
		t.Fatalf("unexpected execute result: %+v", res)
	}
	hasRetryEvent := false
	for _, et := range eventTypes {
		if et == domain.EventTypeGateRetry {
			hasRetryEvent = true
			break
		}
	}
	if !hasRetryEvent {
		t.Fatalf("expected EventTypeGateRetry in stream events, got %+v", eventTypes)
	}
}

func TestMulticaAgentBackendSupportedProviders(t *testing.T) {
	b := runtime.NewMulticaAgentBackend(nil)
	providers := b.SupportedProviders()
	hasCodebuddy, hasCodex := false, false
	for _, p := range providers {
		if p == "codebuddy" {
			hasCodebuddy = true
		}
		if p == "codex" {
			hasCodex = true
		}
	}
	if !hasCodebuddy || !hasCodex || len(providers) < 20 {
		t.Fatalf("expected 20+ providers including codebuddy & codex, got len=%d", len(providers))
	}
}

type fakeMissingSessionBackend struct {
	calls         int
	seenCwds      []string
	seenResumeIDs []string
}

func (f *fakeMissingSessionBackend) Execute(_ context.Context, _ string, _ string, opts runtime.BackendExecOptions) (*runtime.BackendSession, error) {
	f.calls++
	f.seenCwds = append(f.seenCwds, opts.Cwd)
	f.seenResumeIDs = append(f.seenResumeIDs, opts.ResumeSessionID)

	msgCh := make(chan runtime.BackendMessage, 2)
	resCh := make(chan runtime.BackendResult, 1)

	go func(call int, resumeID string) {
		defer close(msgCh)
		if resumeID != "" {
			resCh <- runtime.BackendResult{
				Status: "failed",
				Error:  "No conversation found with session ID: " + resumeID,
			}
			close(resCh)
			return
		}
		var cfg struct {
			McpServers map[string]struct {
				Args []string `json:"args"`
			} `json:"mcpServers"`
		}
		_ = json.Unmarshal(opts.McpConfig, &cfg)
		args := cfg.McpServers["agentplatform-gate"].Args
		var outPath string
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "--output" {
				outPath = args[i+1]
			}
		}
		sub := runtime.GateSubmission{
			ToolName: "submit_clarify_result",
			Verdict:  "need_human",
			Payload:  json.RawMessage(`{"verdict":"need_human","restatement":"ok","acs":[]}`),
		}
		raw, _ := json.Marshal(sub)
		_ = os.WriteFile(outPath, raw, 0o600)

		resCh <- runtime.BackendResult{
			Status:    "completed",
			Output:    "fresh session ok",
			SessionID: "sess-fresh-new",
		}
		close(resCh)
	}(f.calls, opts.ResumeSessionID)

	return &runtime.BackendSession{Messages: msgCh, Result: resCh}, nil
}

func TestGateEnforcingExecutorResumeFallbackOnMissingSession(t *testing.T) {
	fake := &fakeMissingSessionBackend{}
	exec := runtime.NewGateEnforcingExecutor(fake, "/usr/local/bin/agentplatform")

	res, err := exec.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:      "att-2",
		WorkspacePath:  "/Users/nonexistent/repo",
		Model:          domain.ModelSpec{Provider: "codebuddy", Model: "glm-5.3-flash"},
		Prompt:         "continue clarify",
		GateTool:       "submit_clarify_result",
		ReadOnly:       true,
		NoCodeAccess:   true,
		SandboxKey:     "act-stable-key",
		ResumeSession:  "01a211d7-075c-7219-8eac-83ac554bebc0",
		MaxGateRetries: 1,
	})
	if err != nil {
		t.Fatalf("expected seamless fallback on missing session, got error: %v", err)
	}
	if fake.calls != 2 {
		t.Fatalf("expected 2 backend calls (1 failed resume + 1 fresh session), got %d", fake.calls)
	}
	if fake.seenResumeIDs[0] != "01a211d7-075c-7219-8eac-83ac554bebc0" || fake.seenResumeIDs[1] != "" {
		t.Fatalf("unexpected resume IDs sequence: %+v", fake.seenResumeIDs)
	}
	if fake.seenCwds[0] != fake.seenCwds[1] || !strings.Contains(fake.seenCwds[0], "act-stable-key") {
		t.Fatalf("expected stable empty sandbox dir per activation, got %+v", fake.seenCwds)
	}
	if res.SessionID != "sess-fresh-new" || res.GateSubmission == nil {
		t.Fatalf("unexpected result after fallback: %+v", res)
	}
}
