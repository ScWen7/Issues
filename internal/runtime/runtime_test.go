package runtime_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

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

func TestSplitHarnessRuleSections(t *testing.T) {
	fenced := "````md\r\n## 参考说明\r\n```\r\n## 强制条款\r\n````\r\n~~~md\r\n## 参考说明\r\n~~~"
	spacesIndentedHeader := "首条\n    ## 参考说明\n后续正式条款"
	tabIndentedHeader := "首条\n\t## 参考说明\n后续正式条款"
	indentedFenceClose := "首条\n```\n    ```\n## 参考说明\n示例\n```\n后续正式条款"
	for _, tc := range []struct {
		name, body, mandatory, reference string
		split                            bool
	}{
		{"fences and repeated sections", "  ##\t强制条款  \r\n" + fenced + "\r\n  ## 参考说明\t\r\n示例\r\n## 强制条款\r\n结论", fenced + "\r\n结论", "示例", true},
		{"preamble", "原有条款\n## 参考说明\n背景", "原有条款", "背景", true},
		{"legacy", "  # 规范\r\n\r\n保持  空格\n", "# 规范\r\n\r\n保持  空格", "", false},
		{"empty reference", "## 强制条款\na\n## 参考说明\n ", "## 强制条款\na\n## 参考说明", "", false},
		{"empty mandatory", "## 强制条款\n\n## 参考说明\n示例", "## 强制条款\n\n## 参考说明\n示例", "", false},
		{"fenced only", fenced, fenced, "", false},
		{"four-space indented heading", spacesIndentedHeader, spacesIndentedHeader, "", false},
		{"tab indented heading", tabIndentedHeader, tabIndentedHeader, "", false},
		{"indented fence opener", "首条\n    ~~~\n## 参考说明\n示例", "首条\n    ~~~", "示例", true},
		{"indented fence closer", indentedFenceClose, indentedFenceClose, "", false},
		{"near misses", "a\n### 参考说明\n## 参考说明样例\nb", "a\n### 参考说明\n## 参考说明样例\nb", "", false},
		{"empty", "\r\n ", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, r, split := runtime.SplitHarnessRuleSections(tc.body)
			if m != tc.mandatory || r != tc.reference || split != tc.split {
				t.Fatalf("got (%q, %q, %v)", m, r, split)
			}
		})
	}
	for spaces := range 4 {
		t.Run(fmt.Sprintf("heading indented %d spaces", spaces), func(t *testing.T) {
			indent := strings.Repeat(" ", spaces)
			body := indent + "## 强制条款\n首条\n" + indent + "## 参考说明\n示例"
			m, r, split := runtime.SplitHarnessRuleSections(body)
			if m != "首条" || r != "示例" || !split {
				t.Fatalf("got (%q, %q, %v)", m, r, split)
			}
		})
	}
}

func TestResolveModelUserPriority(t *testing.T) {
	in := runtime.ModelResolutionInput{
		NodeAlias:           "implementer",
		RunModelOverrides:   map[string]domain.ModelSpec{"fast": {Provider: "opencode", Model: "run-fast"}},
		UserAliases:         map[string]domain.ModelSpec{"implementer": {Provider: "claude", Model: "user-sonnet"}},
		ProjectDefaultAlias: "fast",
		ProjectAliases:      map[string]domain.ModelSpec{"implementer": {Provider: "codex", Model: "proj-codex"}, "reviewer": {Provider: "codex", Model: "proj-rev"}},
		Global:              runtime.AliasConfig{DefaultAlias: "implementer", Aliases: map[string]domain.ModelSpec{"implementer": {Provider: "codebuddy", Model: "glob"}}},
	}
	got, err := runtime.ResolveModel(in)
	if err != nil || got.Spec.Provider != "claude" || got.Spec.Model != "user-sonnet" {
		t.Fatalf("expected user alias override, got %+v (%v)", got, err)
	}
	in.NodeAlias = "reviewer"
	if got, err = runtime.ResolveModel(in); err != nil || got.Spec.Model != "proj-rev" {
		t.Fatalf("expected project fallback, got %+v (%v)", got, err)
	}
	in.NodeAlias = "fast"
	if got, err = runtime.ResolveModel(in); err != nil || got.Spec.Provider != "opencode" {
		t.Fatalf("expected run override highest priority, got %+v (%v)", got, err)
	}
}
