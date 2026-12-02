package runtime_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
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

func TestLocalCLIBackendSupportedProviders(t *testing.T) {
	b := runtime.NewLocalCLIBackend(nil)
	providers := b.SupportedProviders()
	want := []string{"codebuddy", "claude", "codex", "antigravity", "devin", "opencode", "qoder"}
	seen := make(map[string]bool, len(providers))
	for _, p := range providers {
		seen[p] = true
	}
	for _, id := range want {
		if !seen[id] {
			t.Fatalf("expected provider %q in SupportedProviders(), got %v", id, providers)
		}
	}
}

type fakeMissingSessionBackend struct {
	syncFail, toolUse bool
	prompts           []string
	calls             int
	seenCwds          []string
	seenResumeIDs     []string
}

func (f *fakeMissingSessionBackend) Execute(_ context.Context, _ string, prompt string, opts runtime.BackendExecOptions) (*runtime.BackendSession, error) {
	f.calls++
	f.prompts = append(f.prompts, prompt)
	f.seenCwds = append(f.seenCwds, opts.Cwd)
	f.seenResumeIDs = append(f.seenResumeIDs, opts.ResumeSessionID)

	if opts.ResumeSessionID != "" && f.syncFail {
		return nil, errors.New("missing session")
	}
	msgCh := make(chan runtime.BackendMessage, 2)
	resCh := make(chan runtime.BackendResult, 1)

	go func(call int, resumeID string) {
		defer close(msgCh)
		if resumeID != "" {
			if f.toolUse {
				msgCh <- runtime.BackendMessage{Type: "tool-use", Tool: "Edit"}
			}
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
	isolateRuntimeHome(t)
	for _, tc := range []struct {
		name              string
		syncFail, toolUse bool
	}{
		{"sync", true, false}, {"async", false, false}, {"after_tool", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeMissingSessionBackend{syncFail: tc.syncFail, toolUse: tc.toolUse}
			var fallback bool
			var seen []map[string]any
			exec := runtime.NewGateEnforcingExecutor(fake, "/usr/local/bin/agentplatform")

			res, err := exec.Execute(context.Background(), runtime.ExecuteRequest{
				AttemptID:     "att-2",
				WorkspacePath: "/Users/nonexistent/repo",
				Model:         domain.ModelSpec{Provider: "codebuddy", Model: "glm-5.3-flash"},
				Prompt:        "full context",
				ResumePrompt:  "continue clarify",
				InjectionMeta: &runtime.ExecutionInjectionMeta{ResumedFromAttemptID: "att-1", ResumedFromAttemptNum: 1, CarriedReworkCount: 2},
				OnEvent: func(ev runtime.StreamEvent) {
					if ev.Payload["event"] == "execution_context" {
						seen = append(seen, ev.Payload)
					}
					if ev.Payload["message"] == "原 CLI 会话不可用，已自动开启全新会话并携带完整方案与返工上下文继续执行…" {
						fallback = true
					}
				},
				GateTool:       "submit_clarify_result",
				ReadOnly:       true,
				NoCodeAccess:   true,
				SandboxKey:     "act-stable-key",
				ResumeSession:  "01a211d7-075c-7219-8eac-83ac554bebc0",
				MaxGateRetries: 1,
			})
			if len(seen) == 0 {
				t.Fatalf("expected execution_context event")
			}
			first := seen[0]
			if first["prompt"] != "continue clarify" || first["promptChars"] != len("continue clarify") || first["resumeSession"] != "01a211d7-075c-7219-8eac-83ac554bebc0" || first["resumedFromAttemptId"] != "att-1" || first["resumedFromAttemptNum"] != 1 || first["carriedReworkCount"] != 2 {
				t.Fatalf("unexpected initial execution context: %v", first)
			}
			if tc.toolUse {
				if len(seen) != 1 {
					t.Fatalf("expected 1 execution_context event when fallback is suppressed, got %d: %v", len(seen), seen)
				}
				if err == nil || fallback || !slices.Equal(fake.prompts, []string{"continue clarify"}) {
					t.Fatalf("replayed partially executed turn: %v, %v", fake.prompts, err)
				}
				return
			}
			if len(seen) != 2 {
				t.Fatalf("expected 2 execution_context events across fallback, got %d: %v", len(seen), seen)
			}
			second := seen[1]
			if second["prompt"] != "full context" || second["promptChars"] != len("full context") || second["resumeSession"] != "" {
				t.Fatalf("unexpected fallback execution context: %v", second)
			}
			if !fallback || !slices.Equal(fake.prompts, []string{"continue clarify", "full context"}) {
				t.Fatalf("fallback=%t prompts=%v", fallback, fake.prompts)
			}
			if err != nil {
				t.Fatalf("expected seamless fallback on missing session, got error: %v", err)
			}
			if fake.calls != 2 {
				t.Fatalf("expected 2 backend calls (1 failed resume + 1 fresh session), got %d", fake.calls)
			}
			if fake.seenResumeIDs[0] != "01a211d7-075c-7219-8eac-83ac554bebc0" || fake.seenResumeIDs[1] != "" {
				t.Fatalf("unexpected resume IDs sequence: %+v", fake.seenResumeIDs)
			}
			if fake.seenCwds[0] != fake.seenCwds[1] || filepath.Base(fake.seenCwds[0]) != "product-sandbox" {
				t.Fatalf("expected stable empty sandbox dir per activation, got %+v", fake.seenCwds)
			}
			if res.SessionID != "sess-fresh-new" || res.GateSubmission == nil {
				t.Fatalf("unexpected result after fallback: %+v", res)
			}
		})
	}
}

type fakeThinkingCaptureBackend struct {
	options      runtime.BackendExecOptions
	gotThinking  string
	gotExtraArgs []string
}

func (f *fakeThinkingCaptureBackend) Execute(_ context.Context, _ string, _ string, opts runtime.BackendExecOptions) (*runtime.BackendSession, error) {
	f.gotThinking = opts.ThinkingLevel
	f.options = opts
	f.gotExtraArgs = append([]string(nil), opts.ExtraArgs...)
	msgCh := make(chan runtime.BackendMessage, 1)
	resCh := make(chan runtime.BackendResult, 1)
	close(msgCh)
	resCh <- runtime.BackendResult{Status: "completed", Output: "ok"}
	close(resCh)
	return &runtime.BackendSession{Messages: msgCh, Result: resCh}, nil
}

func TestGateEnforcingExecutorNoCodeAccessDisallowsHostTools(t *testing.T) {
	for _, provider := range []string{"claude", "codebuddy"} {
		t.Run(provider, func(t *testing.T) {
			fake := &fakeThinkingCaptureBackend{}
			executor := runtime.NewGateEnforcingExecutor(fake, "/usr/local/bin/agentplatform")
			_, err := executor.Execute(context.Background(), runtime.ExecuteRequest{
				AttemptID: "att-no-code", WorkspacePath: t.TempDir(),
				Model:  domain.ModelSpec{Provider: provider, ExtraArgs: []string{"--verbose"}},
				Prompt: "clarify product requirements", NoCodeAccess: true, ReadOnly: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			flag := slices.Index(fake.gotExtraArgs, "--disallowedTools")
			if provider == "codebuddy" {
				if flag >= 0 || !fake.options.NoCodeAccess || !fake.options.ReadOnly {
					t.Fatalf("invalid ACP options: %+v", fake.options)
				}
				return
			}
			if flag < 0 {
				t.Fatalf("missing --disallowedTools: %v", fake.gotExtraArgs)
			}
			for _, tool := range []string{"AskUserQuestion", "EnterPlanMode", "ExitPlanMode", "Edit", "Write", "MultiEdit", "NotebookEdit", "Read", "Glob", "Grep", "Bash", "LS"} {
				if !slices.Contains(fake.gotExtraArgs[flag+1:], tool) {
					t.Errorf("missing disallowed tool %s: %v", tool, fake.gotExtraArgs)
				}
			}
			if !slices.Contains(fake.gotExtraArgs, "--verbose") {
				t.Errorf("lost configured extra args: %v", fake.gotExtraArgs)
			}
		})
	}
}

func TestGateEnforcingExecutorForwardsThinkingLevel(t *testing.T) {
	isolateRuntimeHome(t)
	fake := &fakeThinkingCaptureBackend{}
	exec := runtime.NewGateEnforcingExecutor(fake, "/usr/local/bin/agentplatform")

	_, err := exec.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:     "att-think",
		WorkspacePath: t.TempDir(),
		Model: domain.ModelSpec{
			Provider:      "codex",
			Model:         "gpt-6.2-sol",
			ThinkingLevel: "xhigh",
		},
		Prompt:   "analyze architecture",
		ReadOnly: true,
	})
	if err != nil {
		t.Fatalf("execute failed: %v", err)
	}
	if fake.gotThinking != "xhigh" {
		t.Fatalf("expected thinkingLevel=xhigh forwarded to backend, got %q", fake.gotThinking)
	}
}

func TestClarifyGateMCPMarkdownAndStringACs(t *testing.T) {
	tmp := t.TempDir()
	outPath := filepath.Join(tmp, "clarify-gate.json")
	srv := runtime.NewGateMCPServer("submit_clarify_result", outPath)

	reqs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		// Markdown-first payload with plain string array for acs and omitted restatement.
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"submit_clarify_result","arguments":{"verdict":"need_human","draft_markdown":"# 报表导出优化\n\n支持大数据量异步导出并展示进度。\n\n### 功能边界\n- 做：异步导出与进度条","acs":["导出任务创建后返回任务号","完成后可下载 CSV"]}}}`,
		// Legacy payload with restatement only (no draft_markdown) must still pass!
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"submit_clarify_result","arguments":{"verdict":"pass","restatement":"旧版字段兼容测试","acs":[]}}}`,
	}

	var out bytes.Buffer
	if err := srv.ServeStdio(context.Background(), strings.NewReader(strings.Join(reqs, "\n")+"\n"), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 responses, got %d: %s", len(lines), out.String())
	}
	for idx := 1; idx <= 2; idx++ {
		var resp map[string]any
		_ = json.Unmarshal([]byte(lines[idx]), &resp)
		res := resp["result"].(map[string]any)
		if res["isError"] != false {
			t.Fatalf("call #%d expected isError=false, got %+v", idx+1, res)
		}
	}

	// Also verify NormalizeClarifyArguments normalizes string ACs and derives restatement.
	raw, verdict, err := runtime.NormalizeClarifyArguments(map[string]any{
		"draft_markdown": "# 标题\n\n让用户能一键复制模板。\n",
		"acs":            []any{"点击复制后弹出提示"},
	})
	if err != nil || verdict != "need_human" {
		t.Fatalf("NormalizeClarifyArguments failed: verdict=%q err=%v", verdict, err)
	}
	var parsed struct {
		Restatement string                       `json:"restatement"`
		ACs         []domain.AcceptanceCriterion `json:"acs"`
	}
	_ = json.Unmarshal(raw, &parsed)
	if parsed.Restatement == "" || len(parsed.ACs) != 1 || parsed.ACs[0].ID != "AC-1" || parsed.ACs[0].Text != "点击复制后弹出提示" {
		t.Fatalf("unexpected normalized clarify payload: %+v", parsed)
	}
}

type fakePlainTextClarifyBackend struct {
	output string
}

func (f *fakePlainTextClarifyBackend) Execute(_ context.Context, _ string, _ string, _ runtime.BackendExecOptions) (*runtime.BackendSession, error) {
	msgCh := make(chan runtime.BackendMessage, 1)
	resCh := make(chan runtime.BackendResult, 1)
	close(msgCh)
	resCh <- runtime.BackendResult{
		Status:    "completed",
		Output:    f.output,
		SessionID: "", // no session id -> falls back directly without error
	}
	close(resCh)
	return &runtime.BackendSession{Messages: msgCh, Result: resCh}, nil
}

func TestGateEnforcingExecutorClarifyPlainTextFallback(t *testing.T) {
	isolateRuntimeHome(t)
	md := "# 订单列表空态优化\n\n当上游返回空数组时展示友好空态。\n\n## 验收场景\n- [ ] 当列表为空时展示「暂无数据」空态\n- [ ] 当上游异常时展示错误提示并允许重试\n"
	exec := runtime.NewGateEnforcingExecutor(&fakePlainTextClarifyBackend{output: md}, "/usr/local/bin/agentplatform")

	res, err := exec.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:      "att-fallback-md",
		WorkspacePath:  t.TempDir(),
		Model:          domain.ModelSpec{Provider: "codex", Model: "weak-model"},
		Prompt:         "clarify",
		GateTool:       "submit_clarify_result",
		MaxGateRetries: 1,
	})
	if err != nil {
		t.Fatalf("expected plain-text fallback to succeed, got err: %v", err)
	}
	if res.GateSubmission == nil || res.GateSubmission.ToolName != "submit_clarify_result" {
		t.Fatalf("expected fallback GateSubmission, got %+v", res.GateSubmission)
	}
	var payload struct {
		DraftMarkdown  string                       `json:"draft_markdown"`
		FallbackParsed bool                         `json:"fallback_parsed"`
		ACs            []domain.AcceptanceCriterion `json:"acs"`
	}
	if err := json.Unmarshal(res.GateSubmission.Payload, &payload); err != nil {
		t.Fatalf("unmarshal fallback payload: %v", err)
	}
	if !payload.FallbackParsed || !strings.Contains(payload.DraftMarkdown, "订单列表空态优化") || len(payload.ACs) != 2 {
		t.Fatalf("unexpected fallback payload: %+v", payload)
	}
}

func TestPlanGateMCPMarkdownAndFallback(t *testing.T) {
	isolateRuntimeHome(t)
	tmp := t.TempDir()
	outPath := filepath.Join(tmp, "plan-gate.json")
	srv := runtime.NewGateMCPServer("submit_plan_result", outPath)

	reqs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		// Markdown-first plan payload without summary or steps.
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"submit_plan_result","arguments":{"verdict":"need_human","plan_markdown":"### 方案概述\n改用流式解析避免内存溢出。\n\n### 冲突提示\n- 与原需求「一次性全量校验」存在冲突，建议拆分为分片流式校验\n"}}}`,
		// Legacy plan payload with summary + steps must still pass!
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"submit_plan_result","arguments":{"verdict":"pass","summary":"旧版字段兼容","steps":[{"title":"修改分页层","files":["repo.go"]}]}}}`,
	}

	var out bytes.Buffer
	if err := srv.ServeStdio(context.Background(), strings.NewReader(strings.Join(reqs, "\n")+"\n"), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 responses, got %d: %s", len(lines), out.String())
	}
	for idx := 1; idx <= 2; idx++ {
		var resp map[string]any
		_ = json.Unmarshal([]byte(lines[idx]), &resp)
		res := resp["result"].(map[string]any)
		if res["isError"] != false {
			t.Fatalf("call #%d expected isError=false, got %+v", idx+1, res)
		}
	}

	// Plain-text fallback for submit_plan_result when model doesn't invoke Gate MCP.
	planMD := "### 技术改造方案\n直接将冲突写入 Markdown 正文，不丢失架构表格。\n"
	exec := runtime.NewGateEnforcingExecutor(&fakePlainTextClarifyBackend{output: planMD}, "/usr/local/bin/agentplatform")
	res, err := exec.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:      "att-plan-fallback",
		WorkspacePath:  t.TempDir(),
		Model:          domain.ModelSpec{Provider: "codex", Model: "weak-model"},
		Prompt:         "plan",
		GateTool:       "submit_plan_result",
		MaxGateRetries: 1,
	})
	if err != nil {
		t.Fatalf("expected plan plain-text fallback to succeed, got err: %v", err)
	}
	if res.GateSubmission == nil || res.GateSubmission.ToolName != "submit_plan_result" {
		t.Fatalf("expected submit_plan_result fallback submission, got %+v", res.GateSubmission)
	}
	var payload struct {
		PlanMarkdown   string `json:"plan_markdown"`
		Summary        string `json:"summary"`
		FallbackParsed bool   `json:"fallback_parsed"`
	}
	_ = json.Unmarshal(res.GateSubmission.Payload, &payload)
	if !payload.FallbackParsed || !strings.Contains(payload.PlanMarkdown, "架构表格") || payload.Summary == "" {
		t.Fatalf("unexpected plan fallback payload: %+v", payload)
	}
}

func TestIsPlatformRuntimeArtifact(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{".tmp/agentplatform-native.db", true},
		{".tmp/agentplatform-native.db-wal", true},
		{".tmp/agentplatform-8090.log", true},
		{"src/main.go", false},
		{".tmp/other-user-file.txt", false},
	}
	for _, tc := range cases {
		if got := runtime.IsPlatformRuntimeArtifact(tc.path); got != tc.want {
			t.Fatalf("runtime.IsPlatformRuntimeArtifact(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestGateEnforcingExecutorCodexMCPAutoApprove(t *testing.T) {
	isolateRuntimeHome(t)
	assertServerApproval := func(t *testing.T, raw json.RawMessage, serverName string, wantMode string) {
		t.Helper()
		var cfg struct {
			McpServers map[string]map[string]any `json:"mcpServers"`
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			t.Fatalf("unmarshal McpConfig: %v (raw=%s)", err, string(raw))
		}
		srv, ok := cfg.McpServers[serverName]
		if !ok {
			t.Fatalf("expected server %q in McpConfig, got %+v", serverName, cfg.McpServers)
		}
		gotMode, hasMode := srv["default_tools_approval_mode"].(string)
		if wantMode == "" {
			if hasMode {
				t.Fatalf("expected no default_tools_approval_mode for %s, got %q", serverName, gotMode)
			}
			return
		}
		if gotMode != wantMode {
			t.Fatalf("expected default_tools_approval_mode=%q for %s, got %q", wantMode, serverName, gotMode)
		}
	}

	codexGateFake := &fakeGateBackend{submitOnTurnNum: 1}
	codexGateExec := runtime.NewGateEnforcingExecutor(codexGateFake, "/usr/local/bin/agentplatform")
	if _, err := codexGateExec.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:     "att-codex-gate",
		WorkspacePath: t.TempDir(),
		Model:         domain.ModelSpec{Provider: "codex", Model: "gpt-6.2-sol"},
		Prompt:        "clarify",
		GateTool:      "submit_clarify_result",
	}); err != nil {
		t.Fatalf("codex gate execute failed: %v", err)
	}
	assertServerApproval(t, codexGateFake.seenMcpConfigs[0], "agentplatform-gate", "approve")

	codexCopilotFake := &fakeGateBackend{}
	codexCopilotExec := runtime.NewGateEnforcingExecutor(codexCopilotFake, "/usr/local/bin/agentplatform")
	if _, err := codexCopilotExec.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:     "att-codex-copilot",
		WorkspacePath: t.TempDir(),
		Model:         domain.ModelSpec{Provider: "codex", Model: "gpt-6.2-sol"},
		Prompt:        "help",
		CopilotMCP:    &runtime.CopilotMCPConfig{APIBaseURL: "http://127.0.0.1:8090", Token: "tok"},
	}); err != nil {
		t.Fatalf("codex copilot execute failed: %v", err)
	}
	assertServerApproval(t, codexCopilotFake.seenMcpConfigs[0], "agentplatform-copilot", "approve")

	cbFake := &fakeGateBackend{submitOnTurnNum: 1}
	cbExec := runtime.NewGateEnforcingExecutor(cbFake, "/usr/local/bin/agentplatform")
	if _, err := cbExec.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:     "att-cb-gate",
		WorkspacePath: t.TempDir(),
		Model:         domain.ModelSpec{Provider: "codebuddy", Model: "glm-5.3-flash"},
		Prompt:        "clarify",
		GateTool:      "submit_clarify_result",
	}); err != nil {
		t.Fatalf("codebuddy gate execute failed: %v", err)
	}
	assertServerApproval(t, cbFake.seenMcpConfigs[0], "agentplatform-gate", "")
}

type fakeScriptedTurn struct {
	messages []runtime.BackendMessage
	result   runtime.BackendResult
}

type fakeScriptedBackend struct {
	turns int
	fn    func(turn int) fakeScriptedTurn
}

func (f *fakeScriptedBackend) Execute(_ context.Context, _ string, _ string, _ runtime.BackendExecOptions) (*runtime.BackendSession, error) {
	f.turns++
	script := f.fn(f.turns)
	msgCh := make(chan runtime.BackendMessage, len(script.messages))
	resCh := make(chan runtime.BackendResult, 1)
	for _, m := range script.messages {
		msgCh <- m
	}
	close(msgCh)
	resCh <- script.result
	close(resCh)
	return &runtime.BackendSession{Messages: msgCh, Result: resCh}, nil
}

func TestGateEnforcingExecutorFailsFastOnBlockedGateTool(t *testing.T) {
	isolateRuntimeHome(t)
	apology := "已再次调用 `submit_clarify_result`，但工具要求审批且当前会话禁止发起审批，结果未写入 Gate。"
	backend := &fakeScriptedBackend{
		fn: func(_ int) fakeScriptedTurn {
			return fakeScriptedTurn{
				messages: []runtime.BackendMessage{
					{Type: "status", SessionID: "sess-blocked", Status: "running"},
					{Type: "tool-use", Tool: "submit_clarify_result", CallID: "call-gate-1"},
					{
						Type:   "tool-result",
						Tool:   "submit_clarify_result",
						CallID: "call-gate-1",
						Status: "failed",
						Output: "failed\nerror: MCP tool call requires approval, but approval policy is never",
					},
					{Type: "text", Content: apology},
				},
				result: runtime.BackendResult{
					Status:    "completed",
					Output:    apology,
					SessionID: "sess-blocked",
				},
			}
		},
	}

	exec := runtime.NewGateEnforcingExecutor(backend, "/usr/local/bin/agentplatform")
	res, err := exec.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:      "att-blocked-gate",
		WorkspacePath:  t.TempDir(),
		Model:          domain.ModelSpec{Provider: "codex", Model: "gpt-6.2-sol"},
		Prompt:         "clarify",
		GateTool:       "submit_clarify_result",
		MaxGateRetries: 2,
	})
	if err == nil {
		t.Fatalf("expected error when gate tool call failed, got nil (res=%+v)", res)
	}
	if !strings.Contains(err.Error(), "MCP tool call requires approval") {
		t.Fatalf("expected approval error in message, got: %v", err)
	}
	if res.GateSubmission != nil {
		t.Fatalf("expected GateSubmission to be nil (must not fallback on failed gate tool), got %+v", res.GateSubmission)
	}
	if backend.turns != 1 {
		t.Fatalf("expected fail-fast in 1 turn without retrying non-retryable approval failure, got %d turns", backend.turns)
	}
}

func TestGateEnforcingExecutorPreservesInitialFallbackMarkdown(t *testing.T) {
	isolateRuntimeHome(t)
	fullPRD := "# 订单分页空态需求\n\n当上游返回空数组时页面应展示友好空态而非异常报错。\n\n## 验收场景\n- [ ] 当当前页无数据时展示「暂无数据」\n- [ ] 当查询报错时保留原有错误提示\n"
	shortApology := "抱歉，当前无法调用工具。"
	backend := &fakeScriptedBackend{
		fn: func(turn int) fakeScriptedTurn {
			out := fullPRD
			if turn > 1 {
				out = shortApology
			}
			return fakeScriptedTurn{
				messages: []runtime.BackendMessage{
					{Type: "status", SessionID: "sess-fallback", Status: "running"},
					{Type: "text", Content: out},
				},
				result: runtime.BackendResult{
					Status:    "completed",
					Output:    out,
					SessionID: "sess-fallback",
				},
			}
		},
	}

	exec := runtime.NewGateEnforcingExecutor(backend, "/usr/local/bin/agentplatform")
	res, err := exec.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:      "att-preserve-md",
		WorkspacePath:  t.TempDir(),
		Model:          domain.ModelSpec{Provider: "codex", Model: "weak-model"},
		Prompt:         "clarify",
		GateTool:       "submit_clarify_result",
		MaxGateRetries: 1,
	})
	if err != nil {
		t.Fatalf("expected fallback to succeed, got err: %v", err)
	}
	if backend.turns != 2 {
		t.Fatalf("expected 2 turns (initial + 1 retry), got %d", backend.turns)
	}
	if res.GateSubmission == nil {
		t.Fatalf("expected non-nil fallback GateSubmission")
	}
	var payload struct {
		DraftMarkdown string `json:"draft_markdown"`
	}
	if err := json.Unmarshal(res.GateSubmission.Payload, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if !strings.Contains(payload.DraftMarkdown, "订单分页空态需求") || strings.Contains(payload.DraftMarkdown, shortApology) {
		t.Fatalf("expected Turn 0 full Markdown PRD preserved, got %q", payload.DraftMarkdown)
	}
}

func TestGateEnforcingExecutorEmitsExecutionContextAndRedactsSecrets(t *testing.T) {
	isolateRuntimeHome(t)
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "AGENTS.md"), []byte("# Repo rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".claude", "rules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".claude", "rules", "go-rules.md"), []byte("rule\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(ws, ".claude", "skills", "report-check")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	skillMD := "---\nname: report-check\ndescription: \"Verify ReportHub API\"\n---\n# Body\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillMD), 0o644); err != nil {
		t.Fatal(err)
	}

	// Case 1: Gate + knowledge catalog + ReadOnly + InjectionMeta emits full context, MCP tools, workspace rules & skills.
	fake1 := &fakeGateBackend{submitOnTurnNum: 1}
	exec1 := runtime.NewGateEnforcingExecutor(fake1, "/usr/local/bin/agentplatform")

	var events1 []runtime.StreamEvent
	rawPrompt := "## 执行 Agent 角色设定\n你是资深后端专家。\n\n请完成任务。"
	_, err := exec1.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:     "att-ctx-1",
		Knowledge:     &runtime.KnowledgeExecutionInput{ProjectID: "proj-1"},
		ProjectID:     "proj-1",
		WorkspacePath: ws,
		Model:         domain.ModelSpec{Provider: "claude"},
		Prompt:        rawPrompt,
		GateTool:      "submit_implement_result",
		ReadOnly:      true,
		InjectionMeta: &runtime.ExecutionInjectionMeta{
			StageKey:          "implement",
			StepKey:           "implement",
			StepName:          "后端编码",
			SOPKey:            "backend-dev",
			SOPName:           "后端开发",
			PlanNodeKey:       "pkg-a",
			PlanNodeTitle:     "包A",
			AgentID:           "ag-1",
			AgentName:         "后端工程师",
			AgentRole:         "Java/Go",
			AgentSystemPrompt: "你是资深后端专家。",
			PromptTemplate:    "按模块修改",
		},
		OnEvent: func(ev runtime.StreamEvent) {
			events1 = append(events1, ev)
		},
	})
	if err != nil {
		t.Fatalf("case 1 execute failed: %v", err)
	}

	var ctxPayload map[string]any
	for _, ev := range events1 {
		if ev.Type == domain.EventTypeSystem && ev.Payload["event"] == "execution_context" {
			ctxPayload = ev.Payload
			break
		}
	}
	if ctxPayload == nil {
		t.Fatalf("expected execution_context system event, got %+v", events1)
	}
	if ctxPayload["prompt"] != rawPrompt {
		t.Fatalf("expected raw prompt captured cleanly, got %v", ctxPayload["prompt"])
	}
	if truncated, _ := ctxPayload["promptTruncated"].(bool); truncated {
		t.Fatalf("expected short prompt not truncated")
	}
	ctxBytes, _ := json.Marshal(ctxPayload)
	ctxStr := string(ctxBytes)
	for _, want := range []string{
		"submit_implement_result",
		"search_knowledge",
		"read_knowledge",
		"AGENTS.md",
		".claude/rules/go-rules.md",
		"report-check",
		"Verify ReportHub API",
		".claude/skills/report-check/SKILL.md",
		"\"disallowedTools\":[",
		"Edit",
		"后端工程师",
	} {
		if !strings.Contains(ctxStr, want) {
			t.Fatalf("expected execution_context to contain %q, got:\n%s", want, ctxStr)
		}
	}

	// Case 2: CopilotMCP secret token MUST be redacted in execution_context.
	fake2 := &fakeScriptedBackend{
		fn: func(_ int) fakeScriptedTurn {
			return fakeScriptedTurn{
				messages: []runtime.BackendMessage{{Type: "text", Content: "ok"}},
				result:   runtime.BackendResult{Status: "completed", Output: "ok"},
			}
		},
	}
	exec2 := runtime.NewGateEnforcingExecutor(fake2, "/usr/local/bin/agentplatform")
	var events2 []runtime.StreamEvent
	secretTok := "super-secret-copilot-token-98765"
	_, err = exec2.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:     "att-ctx-copilot",
		ProjectID:     "proj-1",
		WorkspacePath: ws,
		Model:         domain.ModelSpec{Provider: "codex", Model: "gpt-6.2-astra"},
		Prompt:        "chat prompt",
		ReadOnly:      true,
		CopilotMCP: &runtime.CopilotMCPConfig{
			APIBaseURL: "http://127.0.0.1:8090",
			Token:      secretTok,
		},
		OnEvent: func(ev runtime.StreamEvent) {
			events2 = append(events2, ev)
		},
	})
	if err != nil {
		t.Fatalf("case 2 copilot execute failed: %v", err)
	}
	rawEvents2, _ := json.Marshal(events2)
	if strings.Contains(string(rawEvents2), secretTok) {
		t.Fatalf("copilot token leaked in execution events: %s", string(rawEvents2))
	}
	if !strings.Contains(string(rawEvents2), "\"agentplatform-copilot\"") || !strings.Contains(string(rawEvents2), "\"***\"") {
		t.Fatalf("expected redacted copilot MCP entry in events: %s", string(rawEvents2))
	}

	// Case 3: NoCodeAccess must NOT scan repo skills or instruction files.
	fake3 := &fakeGateBackend{submitOnTurnNum: 1}
	exec3 := runtime.NewGateEnforcingExecutor(fake3, "/usr/local/bin/agentplatform")
	var events3 []runtime.StreamEvent
	_, err = exec3.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:     "att-ctx-nocode",
		ProjectID:     "proj-1",
		WorkspacePath: ws,
		Model:         domain.ModelSpec{Provider: "codebuddy", Model: "glm-5.3"},
		Prompt:        "clarify prompt",
		GateTool:      "submit_clarify_result",
		ReadOnly:      true,
		NoCodeAccess:  true,
		OnEvent: func(ev runtime.StreamEvent) {
			events3 = append(events3, ev)
		},
	})
	if err != nil {
		t.Fatalf("case 3 nocode execute failed: %v", err)
	}
	rawEvents3, _ := json.Marshal(events3)
	if strings.Contains(string(rawEvents3), "report-check") || strings.Contains(string(rawEvents3), "AGENTS.md") {
		t.Fatalf("expected NoCodeAccess not to scan repo skills/instructions, got: %s", string(rawEvents3))
	}
}

func TestGateMCPReviewConsistencyValidation(t *testing.T) {
	tmp := t.TempDir()
	outPath := filepath.Join(tmp, "gate-review.json")
	srv := runtime.NewGateMCPServer("submit_review_result", outPath)

	callGate := func(id int, argsJSON string) (bool, string) {
		t.Helper()
		reqs := []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"submit_review_result","arguments":%s}}`, id, argsJSON),
		}
		var out bytes.Buffer
		if err := srv.ServeStdio(context.Background(), strings.NewReader(strings.Join(reqs, "\n")+"\n"), &out); err != nil {
			t.Fatalf("ServeStdio failed: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) != 2 {
			t.Fatalf("expected 2 responses, got %d: %s", len(lines), out.String())
		}
		var resp struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(lines[1]), &resp); err != nil {
			t.Fatalf("unmarshal resp: %v", err)
		}
		var txt string
		if len(resp.Result.Content) > 0 {
			txt = resp.Result.Content[0].Text
		}
		return resp.Result.IsError, txt
	}

	cases := []struct {
		name       string
		argsJSON   string
		wantErr    bool
		wantSubstr string
	}{
		{
			name:       "rework missing blocking_issues",
			argsJSON:   `{"verdict":"rework","review_summary":"needs fix","ac_coverage":[]}`,
			wantErr:    true,
			wantSubstr: "requires at least one non-empty entry in blocking_issues",
		},
		{
			name:       "rework empty blocking_issues",
			argsJSON:   `{"verdict":"rework","review_summary":"needs fix","ac_coverage":[],"blocking_issues":[]}`,
			wantErr:    true,
			wantSubstr: "requires at least one non-empty entry in blocking_issues",
		},
		{
			name:       "rework whitespace-only blocking_issues",
			argsJSON:   `{"verdict":"rework","review_summary":"needs fix","ac_coverage":[],"blocking_issues":["   ","\t"]}`,
			wantErr:    true,
			wantSubstr: "requires at least one non-empty entry in blocking_issues",
		},
		{
			name:     "rework with valid blocking_issues",
			argsJSON: `{"verdict":"rework","review_summary":"needs fix","ac_coverage":[],"blocking_issues":["main.go:10 空指针未判空"]}`,
			wantErr:  false,
		},
		{
			name:       "pass with non-empty blocking_issues",
			argsJSON:   `{"verdict":"pass","review_summary":"ok","ac_coverage":[],"blocking_issues":["遗留小建议"]}`,
			wantErr:    true,
			wantSubstr: "must not include non-empty blocking_issues",
		},
		{
			name:     "pass omitting blocking_issues",
			argsJSON: `{"verdict":"pass","review_summary":"ok","ac_coverage":[]}`,
			wantErr:  false,
		},
		{
			name:     "pass with empty blocking_issues",
			argsJSON: `{"verdict":"pass","review_summary":"ok","ac_coverage":[],"blocking_issues":[]}`,
			wantErr:  false,
		},
		{
			name:     "fail with empty blocking_issues",
			argsJSON: `{"verdict":"fail","review_summary":"runner crashed","ac_coverage":[],"blocking_issues":[]}`,
			wantErr:  false,
		},
		{
			name:       "blocking_issues not an array",
			argsJSON:   `{"verdict":"rework","review_summary":"needs fix","ac_coverage":[],"blocking_issues":"bad"}`,
			wantErr:    true,
			wantSubstr: "blocking_issues must be an array of strings",
		},
		{
			name:       "blocking_issues contains non-string",
			argsJSON:   `{"verdict":"rework","review_summary":"needs fix","ac_coverage":[],"blocking_issues":[123]}`,
			wantErr:    true,
			wantSubstr: "blocking_issues entries must be strings",
		},
		{
			name:       "pass with unresolved prior_issues_check",
			argsJSON:   `{"verdict":"pass","review_summary":"ok","ac_coverage":[],"prior_issues_check":[{"issue":"item1","status":"unresolved","evidence":"still missing"}]}`,
			wantErr:    true,
			wantSubstr: "inconsistent with unresolved/regressed entries in prior_issues_check",
		},
		{
			name:       "pass with regressed prior_issues_check",
			argsJSON:   `{"verdict":"pass","review_summary":"ok","ac_coverage":[],"prior_issues_check":[{"issue":"item1","status":"regressed","evidence":"broke again"}]}`,
			wantErr:    true,
			wantSubstr: "inconsistent with unresolved/regressed entries in prior_issues_check",
		},
		{
			name:     "pass with all resolved prior_issues_check",
			argsJSON: `{"verdict":"pass","review_summary":"ok","ac_coverage":[],"prior_issues_check":[{"issue":"item1","status":"resolved","evidence":"fixed in main.go:12"}]}`,
			wantErr:  false,
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(outPath)
			isErr, msg := callGate(i+2, tc.argsJSON)
			if isErr != tc.wantErr {
				t.Fatalf("isError=%v want=%v msg=%q", isErr, tc.wantErr, msg)
			}
			if tc.wantSubstr != "" && !strings.Contains(msg, tc.wantSubstr) {
				t.Fatalf("expected %q in %q", tc.wantSubstr, msg)
			}
			sub, readErr := runtime.ReadGateSubmission(outPath)
			if tc.wantErr {
				if readErr != nil || sub != nil {
					t.Fatalf("rejected call must not persist submission: sub=%+v err=%v", sub, readErr)
				}
			} else if readErr != nil || sub == nil {
				t.Fatalf("accepted call must persist submission: sub=%+v err=%v", sub, readErr)
			}
		})
	}
}

func TestResolveExactTreeOID(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping git integration test in -short mode")
	}
	ctx := context.Background()
	dir := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("config", "user.name", "Tester")
	runGit("config", "user.email", "tester@example.com")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")

	cleanSnap, err := runtime.SnapshotWorkspace(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if cleanSnap.Dirty || cleanSnap.Token != cleanSnap.HeadCommit+":"+cleanSnap.TreeOID {
		t.Fatalf("expected clean snapshot token, got %+v", cleanSnap)
	}
	gotCleanTree, err := runtime.ResolveExactTreeOID(ctx, dir, cleanSnap.Token)
	if err != nil || gotCleanTree != cleanSnap.HeadTree {
		t.Fatalf("clean ResolveExactTreeOID=%q err=%v want=%q", gotCleanTree, err, cleanSnap.HeadTree)
	}

	// Dirty workspace snapshot produces "<head>:<tree>".
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirtySnap, err := runtime.SnapshotWorkspace(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !dirtySnap.Dirty || dirtySnap.TreeOID == "" || dirtySnap.TreeOID == cleanSnap.HeadTree {
		t.Fatalf("expected dirty snapshot with distinct tree OID, got %+v", dirtySnap)
	}
	gotDirtyTree, err := runtime.ResolveExactTreeOID(ctx, dir, dirtySnap.Token)
	if err != nil || gotDirtyTree != dirtySnap.TreeOID {
		t.Fatalf("dirty ResolveExactTreeOID=%q err=%v want=%q", gotDirtyTree, err, dirtySnap.TreeOID)
	}

	// Missing tree OID in "<head>:<tree>" MUST return error instead of falling back to head^{tree}.
	missingToken := dirtySnap.HeadCommit + ":deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	if gotFallback, err := runtime.ResolveTreeOID(ctx, dir, missingToken); err != nil || gotFallback != dirtySnap.HeadTree {
		t.Fatalf("expected legacy ResolveTreeOID fallback to headTree=%q, got %q err=%v", dirtySnap.HeadTree, gotFallback, err)
	}
	if gotExact, err := runtime.ResolveExactTreeOID(ctx, dir, missingToken); err == nil {
		t.Fatalf("expected ResolveExactTreeOID to fail on missing tree, got %q", gotExact)
	}
}

func callGateToolForTest(t *testing.T, srv *runtime.GateMCPServer, tool string, args map[string]any) (bool, string) {
	t.Helper()
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      tool,
			"arguments": args,
		},
	}
	line, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal rpc request: %v", err)
	}
	var out bytes.Buffer
	if err := srv.ServeStdio(t.Context(), bytes.NewReader(append(line, '\n')), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	var resp struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response %q: %v", out.String(), err)
	}
	if resp.Error != nil {
		return true, resp.Error.Message
	}
	txt := ""
	if len(resp.Result.Content) > 0 {
		txt = resp.Result.Content[0].Text
	}
	return resp.Result.IsError, txt
}

func runGitForTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestGateMCPReviewBlockingItemsAndEscalation(t *testing.T) {
	t.Run("diverts P2 from blocking_items to non_blocking_notes while keeping P1 rework", func(t *testing.T) {
		outPath := filepath.Join(t.TempDir(), "gate.json")
		srv := runtime.NewGateMCPServer("submit_review_result", outPath)
		srv.ReviewContext = &runtime.ReviewGateContext{ReviewRound: 1, DiffMode: "cumulative"}

		isErr, msg := callGateToolForTest(t, srv, "submit_review_result", map[string]any{
			"verdict":        "rework",
			"review_summary": "1 个 P1 + 1 个 P2",
			"ac_coverage":    []any{map[string]any{"acId": "AC-1", "status": "failed", "evidence": "nil deref"}},
			"blocking_items": []any{
				map[string]any{"severity": "P1", "origin": "plan_ac", "file_line": "handler.go:42", "summary": "空指针异常"},
				map[string]any{"severity": "P2", "origin": "plan_ac", "file_line": "handler.go:88", "summary": "变量命名可更直观"},
			},
		})
		if isErr {
			t.Fatalf("unexpected error: %s", msg)
		}
		raw, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatal(err)
		}
		var sub runtime.GateSubmission
		if err := json.Unmarshal(raw, &sub); err != nil {
			t.Fatal(err)
		}
		if sub.Verdict != "rework" {
			t.Fatalf("expected verdict=rework, got %q", sub.Verdict)
		}
		var payload map[string]any
		if err := json.Unmarshal(sub.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		blocking, _ := payload["blocking_issues"].([]any)
		notes, _ := payload["non_blocking_notes"].([]any)
		if len(blocking) != 1 || !strings.Contains(fmt.Sprint(blocking[0]), "[P1]") {
			t.Fatalf("expected only P1 surviving in blocking_issues, got %#v", blocking)
		}
		if len(notes) != 1 || !strings.Contains(fmt.Sprint(notes[0]), "[P2]") {
			t.Fatalf("expected P2 diverted to non_blocking_notes, got %#v", notes)
		}
	})

	t.Run("auto-escalates pure P2 rework to need_human while preserving disputed item", func(t *testing.T) {
		outPath := filepath.Join(t.TempDir(), "gate.json")
		srv := runtime.NewGateMCPServer("submit_review_result", outPath)
		srv.ReviewContext = &runtime.ReviewGateContext{ReviewRound: 1, DiffMode: "cumulative"}

		isErr, msg := callGateToolForTest(t, srv, "submit_review_result", map[string]any{
			"verdict":        "rework",
			"review_summary": "仅测试风格建议",
			"ac_coverage":    []any{map[string]any{"acId": "AC-1", "status": "verified", "evidence": "ok"}},
			"blocking_items": []any{
				map[string]any{"severity": "P2", "origin": "plan_ac", "file_line": "view.spec.tsx:10", "summary": "建议补强断言形式"},
			},
		})
		if isErr {
			t.Fatalf("unexpected error: %s", msg)
		}
		raw, _ := os.ReadFile(outPath)
		var sub runtime.GateSubmission
		_ = json.Unmarshal(raw, &sub)
		if sub.Verdict != "need_human" {
			t.Fatalf("expected auto-escalated verdict=need_human, got %q", sub.Verdict)
		}
		var payload map[string]any
		_ = json.Unmarshal(sub.Payload, &payload)
		if payload["verdict"] != "need_human" || payload["auto_escalated_from"] != "rework" {
			t.Fatalf("expected auto_escalated_from=rework & verdict=need_human, got %+v", payload)
		}
		if reason, _ := payload["escalation_reason"].(string); strings.TrimSpace(reason) == "" {
			t.Fatalf("expected non-empty escalation_reason, got %+v", payload)
		}
		blocking, _ := payload["blocking_issues"].([]any)
		if len(blocking) != 1 || !strings.Contains(fmt.Sprint(blocking[0]), "建议补强断言形式") {
			t.Fatalf("expected original disputed item retained in blocking_issues, got %#v", blocking)
		}
	})

	t.Run("rejects re-review missing prior_issues_check", func(t *testing.T) {
		outPath := filepath.Join(t.TempDir(), "gate.json")
		srv := runtime.NewGateMCPServer("submit_review_result", outPath)
		srv.ReviewContext = &runtime.ReviewGateContext{
			ReviewRound: 2,
			DiffMode:    "inter_round",
			PriorIssues: []string{"[P1] old bug"},
		}

		isErr, msg := callGateToolForTest(t, srv, "submit_review_result", map[string]any{
			"verdict":        "pass",
			"review_summary": "ok",
			"ac_coverage":    []any{map[string]any{"acId": "AC-1", "status": "verified", "evidence": "ok"}},
		})
		if !isErr || !strings.Contains(msg, "prior_issues_check") {
			t.Fatalf("expected prior_issues_check validation error, got isErr=%v msg=%q", isErr, msg)
		}
	})

	t.Run("auto-escalates same_tree re-review claiming inter_round_regression", func(t *testing.T) {
		outPath := filepath.Join(t.TempDir(), "gate.json")
		srv := runtime.NewGateMCPServer("submit_review_result", outPath)
		srv.ReviewContext = &runtime.ReviewGateContext{
			ReviewRound: 2,
			DiffMode:    "same_tree",
			PriorIssues: []string{"[P1] old bug"},
		}

		isErr, msg := callGateToolForTest(t, srv, "submit_review_result", map[string]any{
			"verdict":        "rework",
			"review_summary": "still has regression",
			"ac_coverage":    []any{map[string]any{"acId": "AC-1", "status": "verified", "evidence": "ok"}},
			"prior_issues_check": []any{
				map[string]any{"issue": "[P1] old bug", "status": "resolved", "evidence": "fixed"},
			},
			"blocking_items": []any{
				map[string]any{"severity": "P1", "origin": "inter_round_regression", "file_line": "a.go:5", "summary": "幻觉回归"},
			},
		})
		if isErr {
			t.Fatalf("unexpected error: %s", msg)
		}
		raw, _ := os.ReadFile(outPath)
		var sub runtime.GateSubmission
		_ = json.Unmarshal(raw, &sub)
		if sub.Verdict != "need_human" {
			t.Fatalf("expected same_tree inter_round_regression to auto-escalate to need_human, got %q", sub.Verdict)
		}
	})

	t.Run("submit_implement_result enforces escalation_reason for need_human", func(t *testing.T) {
		outPath := filepath.Join(t.TempDir(), "impl.json")
		srv := runtime.NewGateMCPServer("submit_implement_result", outPath)

		isErr, msg := callGateToolForTest(t, srv, "submit_implement_result", map[string]any{
			"verdict":       "need_human",
			"summary":       "need help",
			"changed_files": []string{},
		})
		if !isErr || !strings.Contains(msg, "escalation_reason") {
			t.Fatalf("expected escalation_reason rejection, got isErr=%v msg=%q", isErr, msg)
		}

		isErr2, msg2 := callGateToolForTest(t, srv, "submit_implement_result", map[string]any{
			"verdict":           "need_human",
			"summary":           "test runner conflict",
			"changed_files":     []string{},
			"escalation_reason": "测试基建缺少 mock server 依赖",
		})
		if isErr2 {
			t.Fatalf("unexpected error on valid need_human: %s", msg2)
		}
		raw, _ := os.ReadFile(outPath)
		var sub runtime.GateSubmission
		_ = json.Unmarshal(raw, &sub)
		if sub.Verdict != "need_human" {
			t.Fatalf("expected verdict=need_human, got %q", sub.Verdict)
		}
	})
}

func TestSnapshotWorkspaceExcludesAgentPlatformRuntimeArtifacts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping git integration test in -short mode")
	}
	ctx := t.Context()
	repo := t.TempDir()
	runGitForTest(t, repo, "init")
	runGitForTest(t, repo, "config", "user.email", "test@example.com")
	runGitForTest(t, repo, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitForTest(t, repo, "add", "-A")
	runGitForTest(t, repo, "commit", "-m", "init")
	baseTree := runGitForTest(t, repo, "rev-parse", "HEAD^{tree}")

	for _, rel := range []string{
		".tmp/agentplatform-native.db",
		".tmp/agentplatform-native.db-wal",
		".tmp/agentplatform-native.db-shm",
		".tmp/agentplatform-run/note.txt",
		".tmp/other.txt",
		"sub/main.go",
	} {
		full := filepath.Join(repo, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("data\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	snapRoot, err := runtime.SnapshotWorkspace(ctx, repo)
	if err != nil {
		t.Fatalf("SnapshotWorkspace root failed: %v", err)
	}
	if !snapRoot.IsGitRepo || snapRoot.TreeOID == "" {
		t.Fatalf("expected git snapshot, got %+v", snapRoot)
	}
	_, changed, err := runtime.DiffTrees(ctx, repo, baseTree, snapRoot.TreeOID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range changed {
		if strings.HasPrefix(p, ".tmp/agentplatform") {
			t.Fatalf("expected .tmp/agentplatform* to be excluded, got %v", changed)
		}
	}
	if !slices.Contains(changed, ".tmp/other.txt") || !slices.Contains(changed, "sub/main.go") {
		t.Fatalf("expected .tmp/other.txt and sub/main.go to be included, got %v", changed)
	}

	// Verify pathspec exclusion also works when SnapshotWorkspace is invoked inside a subdirectory.
	if err := os.WriteFile(filepath.Join(repo, "sub/extra.go"), []byte("extra\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".tmp/agentplatform-native.db-wal"), []byte("more-wal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	snapSub, err := runtime.SnapshotWorkspace(ctx, filepath.Join(repo, "sub"))
	if err != nil {
		t.Fatalf("SnapshotWorkspace subdir failed: %v", err)
	}
	_, changedSub, err := runtime.DiffTrees(ctx, repo, baseTree, snapSub.TreeOID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range changedSub {
		if strings.HasPrefix(p, ".tmp/agentplatform") {
			t.Fatalf("expected .tmp/agentplatform* excluded from subdir snapshot too, got %v", changedSub)
		}
	}
	if !slices.Contains(changedSub, "sub/extra.go") {
		t.Fatalf("expected sub/extra.go in subdir snapshot, got %v", changedSub)
	}

	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".tmp/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "sub/[literal].go"), []byte("literal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitForTest(t, repo, "add", "--", ".gitignore")
	snapIgnored, err := runtime.SnapshotWorkspace(ctx, filepath.Join(repo, "sub"))
	if err != nil {
		t.Fatalf("snapshot with ignored .tmp failed: %v", err)
	}
	_, changedIgnored, err := runtime.DiffTrees(ctx, repo, baseTree, snapIgnored.TreeOID)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".gitignore", "sub/[literal].go", "sub/extra.go", "sub/main.go"}
	slices.Sort(changedIgnored)
	if !slices.Equal(changedIgnored, want) {
		t.Fatalf("snapshot with ignored .tmp: changed %v, want %v", changedIgnored, want)
	}
	if staged := runGitForTest(t, repo, "diff", "--cached", "--name-only"); staged != ".gitignore" {
		t.Fatalf("unexpected changes to the real index: %q", staged)
	}
}

func TestFoldLockfileDiffCollapsesNestedAndDeleteWhileRawDiffPreserved(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping git integration test in -short mode")
	}
	for _, lockPath := range []string{
		"reporthub-table/pnpm-lock.yaml",
		"package-lock.json",
		"packages/app/yarn.lock",
		"go.sum",
		"Cargo.lock",
	} {
		if !runtime.IsLockfilePath(lockPath) {
			t.Fatalf("expected IsLockfilePath(%q) = true", lockPath)
		}
	}
	if runtime.IsLockfilePath("src/App.tsx") {
		t.Fatalf("expected IsLockfilePath(src/App.tsx) = false")
	}

	ctx := t.Context()
	repo := t.TempDir()
	runGitForTest(t, repo, "init")
	runGitForTest(t, repo, "config", "user.email", "test@example.com")
	runGitForTest(t, repo, "config", "user.name", "Test")
	if err := os.MkdirAll(filepath.Join(repo, "reporthub-table"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(repo, "pnpm-lock.yaml"), []byte("lockfileVersion: '9.0'\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "reporthub-table/pnpm-lock.yaml"), []byte("lockfileVersion: '9.0'\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "src/App.tsx"), []byte("export const ok = false\n"), 0o644)
	runGitForTest(t, repo, "add", "-A")
	runGitForTest(t, repo, "commit", "-m", "init")
	baseTree := runGitForTest(t, repo, "rev-parse", "HEAD^{tree}")

	var lockBuf strings.Builder
	lockBuf.WriteString("lockfileVersion: '9.0'\n")
	for i := 0; i < 230; i++ {
		fmt.Fprintf(&lockBuf, "  pkg-%d: 1.0.%d\n", i, i)
	}
	_ = os.WriteFile(filepath.Join(repo, "reporthub-table/pnpm-lock.yaml"), []byte(lockBuf.String()), 0o644)
	_ = os.Remove(filepath.Join(repo, "pnpm-lock.yaml"))
	_ = os.WriteFile(filepath.Join(repo, "src/App.tsx"), []byte("export const ok = true\n"), 0o644)

	snap, err := runtime.SnapshotWorkspace(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	rawDiff, _, err := runtime.DiffTrees(ctx, repo, baseTree, snap.TreeOID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rawDiff, "+  pkg-229: 1.0.229") {
		t.Fatalf("expected raw DiffTrees output to stay unfolded for checker, got len=%d", len(rawDiff))
	}

	folded := runtime.FoldLockfileDiff(rawDiff)
	if strings.Contains(folded, "pkg-229") {
		t.Fatalf("expected folded lockfile diff to omit noisy lines, got:\n%s", folded)
	}
	if !strings.Contains(folded, "diff --git a/reporthub-table/pnpm-lock.yaml") {
		t.Fatalf("expected folded lockfile header retained, got:\n%s", folded)
	}
	if !strings.Contains(folded, "+export const ok = true") {
		t.Fatalf("expected non-lockfile source diff intact after lockfile folding, got:\n%s", folded)
	}

	lockOnlyRaw, _, err := runtime.DiffTrees(ctx, repo, baseTree, snap.TreeOID)
	if err != nil {
		t.Fatal(err)
	}
	// Construct pure lockfile diff by dropping non-lockfile hunk.
	if idx := strings.Index(lockOnlyRaw, "diff --git a/src/App.tsx"); idx > 0 {
		lockOnlyRaw = lockOnlyRaw[:idx]
	}
	foldedOnly := runtime.FoldLockfileDiff(lockOnlyRaw)
	if strings.TrimSpace(foldedOnly) == "" || !strings.Contains(foldedOnly, "pnpm-lock.yaml") {
		t.Fatalf("expected lockfile-only folded summary to remain non-empty, got %q", foldedOnly)
	}
}

func TestExecutionStatusNoteDetection(t *testing.T) {
	note := "已再次调用 `submit_clarify_result`，传入完整草案、4 条验收场景、空的待确认问题列表和 `pass` 判定。工具要求审批，但当前会话禁止发起审批，结果未写入 Gate。"
	if !runtime.IsExecutionStatusNote(note) {
		t.Fatalf("expected execution note to be detected")
	}
	if runtime.IsExecutionStatusNote("# 订单空态\n\n## 验收场景\n- 接入飞书审批流时展示提示") {
		t.Fatalf("real markdown PRD must not be flagged")
	}
	if runtime.IsExecutionStatusNote("需求：导出报表需要走飞书审批流程后才能下载") {
		t.Fatalf("business PRD mentioning approval must not be flagged")
	}

	bad := `{"fallback_parsed":true,"draft_markdown":"` + note + `","acs":null}`
	if !runtime.IsInvalidFallbackClarifyPayload(bad, false) {
		t.Fatalf("expected invalid fallback clarify payload")
	}
	if runtime.IsInvalidFallbackClarifyPayload(bad, true) {
		t.Fatalf("imported provider drafts are always valid")
	}
	imported := `{"imported":true,"fallback_parsed":true,"draft_markdown":"` + note + `"}`
	if runtime.IsInvalidFallbackClarifyPayload(imported, false) {
		t.Fatalf("imported payload must stay finalizable")
	}
	good := `{"fallback_parsed":true,"draft_markdown":"# 目标\n订单空态","acs":[{"id":"AC-1","text":"展示暂无数据"}]}`
	if runtime.IsInvalidFallbackClarifyPayload(good, false) {
		t.Fatalf("valid fallback draft flagged")
	}
	if !runtime.IsInvalidFallbackPlanPayload(`{"fallback_parsed":true,"plan_markdown":"` + note + `"}`) {
		t.Fatalf("expected invalid fallback plan payload")
	}
}

func TestGateExecutorRejectsExecutionNoteAsDraft(t *testing.T) {
	isolateRuntimeHome(t)
	note := "已再次调用 submit_clarify_result，工具要求审批，但当前会话禁止发起审批，结果未写入 Gate。"
	exec := runtime.NewGateEnforcingExecutor(&fakePlainTextClarifyBackend{output: note}, "/usr/local/bin/agentplatform")
	_, err := exec.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:      "att-note",
		WorkspacePath:  t.TempDir(),
		Model:          domain.ModelSpec{Provider: "codex", Model: "weak-model"},
		Prompt:         "clarify",
		GateTool:       "submit_clarify_result",
		MaxGateRetries: 1,
	})
	if err == nil {
		t.Fatalf("expected execution note to fail instead of becoming a draft")
	}
}

func TestDistillGateRejectsInvalidCandidates(t *testing.T) {
	for _, arguments := range []string{
		`{"verdict":"fail","candidates":[]}`,
		`{"verdict":"pass","candidates":null}`,
		`{"verdict":"pass","candidates":[{},{},{}]}`,
		`{"verdict":"pass","candidates":[{"kind":"invalid","title":"a","content":"b","evidence_anchor":"c"}]}`,
		`{"verdict":"pass","candidates":[{"kind":"pitfall","title":" ","content":"b","evidence_anchor":"c"}]}`,
		`{"verdict":"pass","candidates":[{"kind":"pitfall","title":"a","content":"b","evidence_anchor":"c","ttl_days":-1}]}`,
	} {
		srv := runtime.NewGateMCPServer("submit_distill_result", filepath.Join(t.TempDir(), "gate.json"))
		request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"submit_distill_result","arguments":` + arguments + `}}`
		var out bytes.Buffer
		if err := srv.ServeStdio(context.Background(), strings.NewReader(request+"\n"), &out); err != nil {
			t.Fatal(err)
		}
		var response struct {
			Result struct {
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		if err := json.Unmarshal(out.Bytes(), &response); err != nil || !response.Result.IsError {
			t.Fatalf("accepted %s: %s (%v)", arguments, out.String(), err)
		}
	}
}

func isolateRuntimeHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	t.Setenv("XDG_CACHE_HOME", home)
}

func listGateToolsForTest(t *testing.T, server *runtime.GateMCPServer) []runtime.GateToolDefinition {
	t.Helper()
	var out bytes.Buffer
	if err := server.ServeStdio(t.Context(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Result struct{ Tools []runtime.GateToolDefinition }
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp.Result.Tools
}

func TestGateMCPReadTaskContext(t *testing.T) {
	server := runtime.NewGateMCPServer("", "")
	server.DisableGateTools = true
	if tools := listGateToolsForTest(t, server); len(tools) != 0 {
		t.Fatalf("unexpected tools without snapshot: %+v", tools)
	}
	if failed, msg := callGateToolForTest(t, server, "read_task_context", map[string]any{"section": "all"}); !failed || !strings.Contains(msg, "未配置") {
		t.Fatalf("expected missing snapshot error, got %v %q", failed, msg)
	}
	server.TaskContext = &runtime.TaskContextSnapshot{
		Title: "对账", AgreementVersion: 7, Summary: "业务摘要", BusinessSymptom: "业务现象",
		SpecMarkdown: "规格原文", PlanMarkdown: "跨仓方案",
		ACs:       []domain.AcceptanceCriterion{{ID: "AC1", Text: "账单可见"}, {ID: "AC10", Text: "金额一致"}},
		Decisions: []domain.DecisionRecord{{Prompt: "金额单位", Answer: "元"}},
	}
	if tools := listGateToolsForTest(t, server); len(tools) != 1 || tools[0].Name != "read_task_context" || tools[0].Annotations["readOnlyHint"] != true {
		t.Fatalf("unexpected snapshot tools: %+v", tools)
	}
	for _, tc := range []struct {
		section      string
		filter       []string
		want, absent []string
	}{
		{"spec", []string{"AC10"}, []string{"规格原文", "业务摘要", "业务现象"}, []string{"跨仓方案", "金额一致", "金额单位"}},
		{"plan", nil, []string{"跨仓方案"}, []string{"规格原文", "账单可见", "金额单位"}},
		{"acs", nil, []string{"[AC1] 账单可见", "[AC10] 金额一致"}, []string{"规格原文", "跨仓方案", "金额单位"}},
		{"acs", []string{"AC1"}, []string{"[AC1] 账单可见"}, []string{"AC10", "金额一致"}},
		{"decisions", nil, []string{"金额单位 → **元**"}, []string{"规格原文", "跨仓方案", "金额一致"}},
		{"all", nil, []string{"规格原文", "跨仓方案", "账单可见", "金额一致", "金额单位"}, nil},
		{"all", []string{"AC10"}, []string{"规格原文", "跨仓方案", "金额一致", "金额单位"}, []string{"[AC1]", "账单可见"}},
	} {
		t.Run(tc.section+strings.Join(tc.filter, ""), func(t *testing.T) {
			args := map[string]any{"section": tc.section}
			if tc.filter != nil {
				args["acIds"] = tc.filter
			}
			failed, msg := callGateToolForTest(t, server, "read_task_context", args)
			if failed || !strings.HasPrefix(msg, "# 任务上下文快照：对账（口径 v7）\n") {
				t.Fatalf("unexpected result: %s", msg)
			}
			for _, want := range tc.want {
				if !strings.Contains(msg, want) {
					t.Errorf("missing %q in %s", want, msg)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(msg, absent) {
					t.Errorf("unexpected %q in %s", absent, msg)
				}
			}
		})
	}
	for _, section := range []string{"unknown", ""} {
		if failed, msg := callGateToolForTest(t, server, "read_task_context", map[string]any{"section": section}); !failed || !strings.Contains(msg, "section") {
			t.Errorf("expected invalid section error, got %v %q", failed, msg)
		}
	}
}

func TestGateMCPReadTaskContextStructuredRequirements(t *testing.T) {
	server := runtime.NewGateMCPServer("", "")
	server.TaskContext = &runtime.TaskContextSnapshot{
		Title: "对账", AgreementVersion: 7,
		UserStories: []string{"财务按账期下载明细", "店长核对本门店金额"},
		Scope:       []string{"账期筛选", "对账单导出"},
		OutOfScope:  []string{"历史账单重算"},
	}
	for _, section := range []string{"spec", "all"} {
		t.Run(section, func(t *testing.T) {
			failed, msg := callGateToolForTest(t, server, "read_task_context", map[string]any{"section": section})
			if failed {
				t.Fatalf("unexpected error: %s", msg)
			}
			for _, want := range []string{
				"### 用户故事", "- 财务按账期下载明细", "- 店长核对本门店金额",
				"### 功能边界", "- 做：账期筛选", "- 做：对账单导出", "- 不做：历史账单重算",
			} {
				if !strings.Contains(msg, want) {
					t.Errorf("missing %q in %s", want, msg)
				}
			}
		})
	}
}

func TestGateExecutorIsolatesTaskContextPerAttempt(t *testing.T) {
	workspace := t.TempDir()
	var paths []string
	for i, gate := range []string{"", "submit_clarify_result"} {
		snapshot := runtime.TaskContextSnapshot{
			TaskID: "task", AgreementVersion: i + 1, Title: "对账",
			SpecMarkdown: fmt.Sprintf("需求版本 %d", i+1), PlanNodeKey: "api", AssignedACIDs: []string{"AC1"},
			UserStories: []string{"财务查看对账单"}, Scope: []string{"导出"}, OutOfScope: []string{"重算"},
		}
		var path string
		executor := runtime.NewGateEnforcingExecutor(&fakeGateBackend{submitOnTurnNum: 1}, "agentplatform")
		_, err := executor.Execute(t.Context(), runtime.ExecuteRequest{
			TaskContext: &snapshot, GateTool: gate, WorkspacePath: workspace,
			OnEvent: func(ev runtime.StreamEvent) {
				if ev.Payload["event"] != "execution_context" {
					return
				}
				servers := ev.Payload["mcpServers"].([]map[string]any)
				if len(servers) != 1 || servers[0]["name"] != "agentplatform-gate" || !slices.Contains(servers[0]["tools"].([]string), "read_task_context") {
					t.Fatalf("unexpected injection summary: %+v", servers)
				}
				args := servers[0]["args"].([]string)
				index := slices.Index(args, "--task-context")
				if index < 0 || index+1 >= len(args) || slices.Contains(args, "--skills-only") != (gate == "") {
					t.Fatalf("unexpected gate arguments: %q", args)
				}
				path = args[index+1]
				dir := filepath.Dir(path)
				if filepath.Base(path) != "task-context.json" || !strings.HasPrefix(filepath.Base(dir), "agentplatform-attempt-") || strings.HasPrefix(path, workspace+string(os.PathSeparator)) {
					t.Fatalf("unexpected snapshot location: %s", path)
				}
				info, err := os.Stat(path)
				if err != nil || info.Mode().Perm() != 0o600 {
					t.Fatalf("snapshot permissions: %v %v", info, err)
				}
				want := snapshot
				snapshot.SpecMarkdown = "更新后的规格"
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var frozen runtime.TaskContextSnapshot
				if err := json.Unmarshal(data, &frozen); err != nil || !reflect.DeepEqual(frozen, want) {
					t.Fatalf("wrong frozen snapshot: %+v, %v", frozen, err)
				}
			},
		})
		if err != nil || path == "" || slices.Contains(paths, path) {
			t.Fatalf("attempt snapshot path %q, previous %q, err %v", path, paths, err)
		}
		paths = append(paths, path)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected attempt snapshot cleanup, got %v", err)
		}
	}
}

// Exercise the private config builder and injection summary through Execute,
// while the per-attempt directory and frozen catalog are still available.
func TestGateMCPFrozenRuleRead(t *testing.T) {
	rule := runtime.HarnessRuleInput{
		AssetID: "a1", VersionID: "v3", VersionNo: 3, Slug: "api", Name: "接口规范",
		ContentSHA256: "abcdef", Body: "  ## 强制条款\n保留接口\n## 参考说明\n冻结背景。\n",
	}
	server := runtime.NewGateMCPServer("", "")
	server.DisableGateTools = true
	if tools := listGateToolsForTest(t, server); len(tools) != 0 {
		t.Fatalf("unexpected tools before attaching rules: %+v", tools)
	}
	workspace := t.TempDir()
	var dirs []string
	for _, gate := range []string{"", "submit_clarify_result"} {
		var used bool
		runner := runtime.NewGateEnforcingExecutor(&fakeGateBackend{submitOnTurnNum: 1}, "agentplatform")
		_, err := runner.Execute(t.Context(), runtime.ExecuteRequest{
			GateTool: gate, WorkspacePath: workspace, Harness: &runtime.HarnessExecutionInput{Rules: []runtime.HarnessRuleInput{rule}},
			OnEvent: func(ev runtime.StreamEvent) {
				if ev.Payload["event"] == "harness_evidence" && ev.Payload["layer"] == "used" {
					used = ev.Payload["status"] == "ok" && ev.Payload["granularity"] == "on_demand_rule_read" && ev.Payload["bytes"] == len(rule.Body)
				}
				if ev.Payload["event"] != "execution_context" {
					return
				}
				srv := ev.Payload["mcpServers"].([]map[string]any)[0]
				args := srv["args"].([]string)
				if !slices.Contains(srv["tools"].([]string), "read_rule") || slices.Contains(args, "--skills-only") != (gate == "") {
					t.Fatalf("incorrect rule mount: %+v", srv)
				}
				argPath := func(flag string) string {
					t.Helper()
					i := slices.Index(args, flag)
					if i < 0 || i+1 >= len(args) {
						t.Fatalf("missing %s in %v", flag, args)
					}
					return args[i+1]
				}
				catalog := argPath("--rules-catalog")
				dir := filepath.Dir(catalog)
				if filepath.Base(catalog) != "harness-rules.json" || !strings.HasPrefix(filepath.Base(dir), "agentplatform-attempt-") ||
					strings.HasPrefix(dir, workspace+string(os.PathSeparator)) || slices.Contains(dirs, dir) {
					t.Fatalf("unexpected catalog location: %s", catalog)
				}
				dirs = append(dirs, dir)
				raw, err := os.ReadFile(catalog)
				if err != nil {
					t.Fatal(err)
				}
				var frozen runtime.HarnessRuleCatalogFile
				if err = json.Unmarshal(raw, &frozen); err != nil || !reflect.DeepEqual(frozen.Rules, []runtime.HarnessRuleInput{rule}) {
					t.Fatalf("wrong frozen catalog: %+v, %v", frozen, err)
				}
				server.Rules = frozen.Rules
				server.RulesReceiptPath = argPath("--rules-receipt")
				if server.RulesReceiptPath != filepath.Join(dir, "harness-rules-receipt.jsonl") {
					t.Fatal(server.RulesReceiptPath)
				}
				tools := listGateToolsForTest(t, server)
				if len(tools) != 1 || tools[0].Name != "read_rule" || tools[0].Annotations["readOnlyHint"] != true ||
					!reflect.DeepEqual(tools[0].InputSchema["required"], []any{"slug"}) {
					t.Fatalf("wrong tool definition: %+v", tools)
				}
				if failed, msg := callGateToolForTest(t, server, "read_rule", map[string]any{"slug": "unknown"}); !failed || !strings.Contains(msg, rule.Slug) {
					t.Fatalf("unknown slug: %t %q", failed, msg)
				}
				if failed, msg := callGateToolForTest(t, server, "read_rule", map[string]any{"slug": " API "}); failed || !strings.HasSuffix(msg, rule.Body) || !strings.Contains(msg, rule.Name) || !strings.Contains(msg, "v3") {
					t.Fatalf("frozen rule read: %t %q", failed, msg)
				}
				raw, err = os.ReadFile(server.RulesReceiptPath)
				if err != nil {
					t.Fatal(err)
				}
				var receipt runtime.HarnessRuleReadReceipt
				if err = json.Unmarshal(raw, &receipt); err != nil || receipt.AssetID != rule.AssetID || receipt.VersionID != rule.VersionID || receipt.VersionNo != 3 || receipt.Slug != rule.Slug || receipt.Bytes != len(rule.Body) || receipt.ReadAt.IsZero() {
					t.Fatalf("wrong successful read receipt: %+v, %v", receipt, err)
				}
				for _, path := range []string{catalog, server.RulesReceiptPath} {
					info, err := os.Stat(path)
					if err != nil || info.Mode().Perm() != 0o600 {
						t.Fatalf("file permissions %s: %v %v", path, info, err)
					}
				}
			},
		})
		if err != nil || !used {
			t.Fatalf("receipt-only outcome: used=%v, err=%v", used, err)
		}
	}
}
