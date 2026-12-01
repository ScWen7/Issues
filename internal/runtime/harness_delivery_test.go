package runtime_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

type fakeHarnessBackend struct {
	prompts      []string
	resumes      []string
	mcpConfigs   []json.RawMessage
	failErr      error
	gatePath     string
	streamEvents []runtime.BackendMessage
}

func (f *fakeHarnessBackend) Execute(ctx context.Context, _ string, prompt string, opts runtime.BackendExecOptions) (*runtime.BackendSession, error) {
	f.prompts = append(f.prompts, prompt)
	f.resumes = append(f.resumes, opts.ResumeSessionID)
	f.mcpConfigs = append(f.mcpConfigs, opts.McpConfig)
	msgCh := make(chan runtime.BackendMessage, len(f.streamEvents)+2)
	resCh := make(chan runtime.BackendResult, 1)
	if f.failErr != nil {
		close(msgCh)
		resCh <- runtime.BackendResult{Status: "failed", Error: f.failErr.Error()}
		close(resCh)
		return &runtime.BackendSession{Messages: msgCh, Result: resCh}, nil
	}
	for _, ev := range f.streamEvents {
		msgCh <- ev
	}
	close(msgCh)
	resCh <- runtime.BackendResult{Status: "completed", SessionID: "sess-harness-1", Output: "ok"}
	close(resCh)
	return &runtime.BackendSession{Messages: msgCh, Result: resCh}, nil
}

func TestGateEnforcingExecutorHarnessDeliveryAndBudget(t *testing.T) {
	ws := t.TempDir()
	cmd := exec.Command("git", "init")
	cmd.Dir = ws
	_ = cmd.Run()

	var events []runtime.StreamEvent
	backend := &fakeHarnessBackend{}
	exec := &runtime.GateEnforcingExecutor{Backend: backend}

	rule := runtime.HarnessRuleInput{
		AssetID:       "ha-1",
		VersionID:     "hv-1",
		VersionNo:     1,
		Slug:          "api-compat",
		Name:          "接口兼容规范",
		ContentSHA256: "abcdef0123456789",
		Body:          "RULE_MARKER_START\n禁止破坏既有响应结构。\nRULE_MARKER_END",
		SourceLabels:  []string{"团队默认"},
	}
	res, err := exec.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:     "att-1",
		ProjectID:     "proj-1",
		WorkspacePath: ws,
		Model:         domain.ModelSpec{Provider: "codex", Model: "gpt-6.2-sol"},
		Prompt:        "请开始编码实现",
		Harness:       &runtime.HarnessExecutionInput{SnapshotDigest: "d1", Rules: []runtime.HarnessRuleInput{rule}},
		OnEvent: func(se runtime.StreamEvent) {
			events = append(events, se)
		},
	})
	if err != nil {
		t.Fatalf("unexpected execute error: %v", err)
	}
	if res.SessionID != "sess-harness-1" || len(backend.prompts) != 1 {
		t.Fatalf("unexpected backend calls: res=%+v prompts=%d", res, len(backend.prompts))
	}
	if !strings.Contains(backend.prompts[0], "RULE_MARKER_START") || !strings.Contains(backend.prompts[0], "RULE_MARKER_END") {
		t.Fatalf("expected full rule body delivered to backend prompt, got:\n%s", backend.prompts[0])
	}

	layers := make(map[string]string)
	channels := make(map[string]string)
	for _, ev := range events {
		if ev.Type == domain.EventTypeSystem && ev.Payload["event"] == "harness_evidence" {
			l, _ := ev.Payload["layer"].(string)
			st, _ := ev.Payload["status"].(string)
			ch, _ := ev.Payload["channel"].(string)
			layers[l] = st
			channels[l] = ch
		}
	}
	if layers["selected"] != "ok" || layers["prepared"] != "ok" || layers["delivered"] != "ok" || layers["used"] != "unknown_rule_compliance" {
		t.Fatalf("expected 4-layer harness evidence, got layers=%v", layers)
	}
	if channels["delivered"] != "codex_turn_input" {
		t.Fatalf("expected codex_turn_input channel, got %q", channels["delivered"])
	}

	// Failed backend execution must record delivered=failed and NOT fake success.
	events = nil
	failBackend := &fakeHarnessBackend{failErr: errors.New("cli crashed")}
	failExec := &runtime.GateEnforcingExecutor{Backend: failBackend}
	if _, err := failExec.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:     "att-2",
		ProjectID:     "proj-1",
		WorkspacePath: filepath.Join(ws),
		Model:         domain.ModelSpec{Provider: "claude", Model: "claude-sonnet-4-6"},
		Prompt:        "实现功能",
		Harness:       &runtime.HarnessExecutionInput{Rules: []runtime.HarnessRuleInput{rule}},
		OnEvent: func(se runtime.StreamEvent) {
			events = append(events, se)
		},
	}); err == nil {
		t.Fatal("expected error when backend fails")
	}
	var failDelivered, failUsed bool
	for _, ev := range events {
		if ev.Payload["event"] == "harness_evidence" {
			if ev.Payload["layer"] == "delivered" && ev.Payload["status"] == "failed" && ev.Payload["channel"] == "stream_json_stdin" {
				failDelivered = true
			}
			if ev.Payload["layer"] == "used" {
				failUsed = true
			}
		}
	}
	if !failDelivered || failUsed {
		t.Fatalf("expected delivered=failed and zero used events on failure, got delivered=%v used=%v events=%+v", failDelivered, failUsed, events)
	}

	// Oversized Rule bundle fails closed instead of silently truncating.
	oversized := runtime.HarnessRuleInput{
		AssetID:   "ha-big",
		VersionID: "hv-big",
		VersionNo: 1,
		Slug:      "too-big",
		Name:      "超大规范",
		Body:      strings.Repeat("x", runtime.MaxHarnessRuleBudgetBytes+10),
	}
	_, _, err = runtime.FormatHarnessRuleBlock([]runtime.HarnessRuleInput{oversized})
	if err == nil || !strings.Contains(err.Error(), "too-big") {
		t.Fatalf("expected budget exceeded error naming rule slug, got %v", err)
	}
	_ = json.RawMessage{}
}

func TestHarnessPinnedSkillBudget(t *testing.T) {
	const limit = 24 * 1024
	if runtime.MaxHarnessPinnedSkillBudgetBytes != limit {
		t.Fatalf("unexpected pinned limit: %d", runtime.MaxHarnessPinnedSkillBudgetBytes)
	}
	skills := []runtime.HarnessSkillInput{
		{Slug: "order-review", Mode: domain.HarnessModePinned, EntryBody: strings.Repeat("账", 6*1024)},
		{Slug: "order-export", Mode: domain.HarnessModePinned, EntryBody: strings.Repeat("a", 6*1024)},
	}
	for i := range 32 {
		skills = append(skills, runtime.HarnessSkillInput{
			Slug: fmt.Sprintf("reference-%d", i), Mode: domain.HarnessModeDefault,
			EntryBody: strings.Repeat("DEFAULT_BODY", 4000),
		})
	}
	input := &runtime.HarnessExecutionInput{Skills: skills}
	block, _, err := runtime.FormatHarnessPromptBlock(input)
	if err != nil || !strings.Contains(block, "reference-31") || strings.Contains(block, "DEFAULT_BODY") {
		t.Fatalf("expected full pinned budget plus default catalog to fit: %v", err)
	}
	skills[1].EntryBody += "a"
	block, _, err = runtime.FormatHarnessPromptBlock(input)
	if block != "" || err == nil {
		t.Fatal("expected fail-closed with both pinned bodies individually below the limit")
	}
	for _, want := range []string{"order-review", "18432B", "24577", "24576", "default", "read_skill"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("budget error %q missing %q", err, want)
		}
	}
}

func TestHarnessSkillMCPAndPinnedProgressiveDelivery(t *testing.T) {
	pinnedSkill := runtime.HarnessSkillInput{
		AssetID:       "sk-pin",
		VersionID:     "sv-pin-1",
		VersionNo:     1,
		Slug:          "go-arch-review",
		Name:          "Go 架构审查",
		Description:   "检查并发与仓储契约",
		ContentSHA256: "1122334455667788",
		Mode:          domain.HarnessModePinned,
		EntryBody:     "PINNED_SKILL_BODY\n严格审查接口契约。",
		Files: []domain.HarnessFile{
			{Path: "SKILL.md", Content: "PINNED_SKILL_BODY\n严格审查接口契约。"},
			{Path: "references/checklist.md", Content: "PINNED_CHECKLIST_TEXT"},
		},
	}
	defaultSkill := runtime.HarnessSkillInput{
		AssetID:       "sk-def",
		VersionID:     "sv-def-2",
		VersionNo:     2,
		Slug:          "db-migration-guide",
		Name:          "数据库迁移手册",
		Description:   "SQLite 与 PostgreSQL 兼容规范",
		ContentSHA256: "99aabbccddeeff00",
		Mode:          domain.HarnessModeDefault,
		EntryBody:     "SECRET_DEFAULT_BODY_SHOULD_NOT_BE_PREINJECTED",
		Files: []domain.HarnessFile{
			{Path: "SKILL.md", Content: "SECRET_DEFAULT_BODY_SHOULD_NOT_BE_PREINJECTED"},
			{Path: "scripts/verify.sh", Content: "#!/bin/sh\necho ok", Executable: true},
		},
	}

	// 1. Prompt block: Pinned body injected, Default skill index only.
	block, _, err := runtime.FormatHarnessPromptBlock(&runtime.HarnessExecutionInput{
		Skills: []runtime.HarnessSkillInput{pinnedSkill, defaultSkill},
	})
	if err != nil {
		t.Fatalf("FormatHarnessPromptBlock error: %v", err)
	}
	if !strings.Contains(block, "PINNED_SKILL_BODY") {
		t.Fatalf("expected pinned skill full body in prompt, got:\n%s", block)
	}
	if !strings.Contains(block, "db-migration-guide") || strings.Contains(block, "SECRET_DEFAULT_BODY_SHOULD_NOT_BE_PREINJECTED") {
		t.Fatalf("expected default skill index without full body, got:\n%s", block)
	}

	// 2. Oversized pinned skill triggers fail-closed budget error.
	oversizedPinned := pinnedSkill
	oversizedPinned.EntryBody = strings.Repeat("Z", runtime.MaxHarnessRuleBudgetBytes+10)
	if _, _, bErr := runtime.FormatHarnessPromptBlock(&runtime.HarnessExecutionInput{Skills: []runtime.HarnessSkillInput{oversizedPinned}}); bErr == nil {
		t.Fatal("expected budget exceeded error for oversized pinned skill")
	}

	// 3. GateMCPServer serves list_skills & read_skill (--skills-only) and persists receipt JSONL.
	receiptPath := filepath.Join(t.TempDir(), "receipts.jsonl")
	srv := runtime.NewGateMCPServer("", "")
	srv.DisableGateTools = true
	srv.Skills = []runtime.HarnessSkillInput{pinnedSkill, defaultSkill}
	srv.SkillsReceiptPath = receiptPath

	rpcInput := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_skills","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read_skill","arguments":{"slug":"db-migration-guide","path":"../evil"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read_skill","arguments":{"slug":"db-migration-guide","path":"SKILL.md"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"read_skill","arguments":{"slug":"go-arch-review","path":"references/checklist.md"}}}`,
	}, "\n") + "\n"
	var rpcOut bytes.Buffer
	if err := srv.ServeStdio(context.Background(), strings.NewReader(rpcInput), &rpcOut); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(rpcOut.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 JSON-RPC responses, got %d:\n%s", len(lines), rpcOut.String())
	}
	if !strings.Contains(lines[0], `"read_skill"`) || strings.Contains(lines[0], `"submit_implement_result"`) {
		t.Fatalf("expected only skill tools in tools/list when DisableGateTools=true, got: %s", lines[0])
	}
	if !strings.Contains(lines[1], "db-migration-guide") || strings.Contains(lines[1], "SECRET_DEFAULT_BODY_SHOULD_NOT_BE_PREINJECTED") {
		t.Fatalf("list_skills must return metadata only without full body, got: %s", lines[1])
	}
	if !strings.Contains(lines[2], `"isError":true`) {
		t.Fatalf("expected path traversal rejection on read_skill, got: %s", lines[2])
	}
	if !strings.Contains(lines[3], "SECRET_DEFAULT_BODY_SHOULD_NOT_BE_PREINJECTED") || !strings.Contains(lines[4], "PINNED_CHECKLIST_TEXT") {
		t.Fatalf("expected read_skill to return full file content, got line3=%s line4=%s", lines[3], lines[4])
	}
	receipts := runtime.ReadSkillReceiptsFile(receiptPath)
	if len(receipts[defaultSkill.AssetID]) != 1 || receipts[defaultSkill.AssetID][0] != "SKILL.md" {
		t.Fatalf("expected SKILL.md receipt for defaultSkill, got %+v", receipts)
	}
	if len(receipts[pinnedSkill.AssetID]) != 1 || receipts[pinnedSkill.AssetID][0] != "references/checklist.md" {
		t.Fatalf("expected checklist receipt for pinnedSkill, got %+v", receipts)
	}

	// 4. GateEnforcingExecutor tracks live DeferExecuteTool read_skill calls into used=ok while unread default stays not_read.
	ws := t.TempDir()
	cmd := exec.Command("git", "init")
	cmd.Dir = ws
	_ = cmd.Run()

	unreadDefault := defaultSkill
	unreadDefault.AssetID = "sk-unread"
	unreadDefault.Slug = "unread-helper"
	backend := &fakeHarnessBackend{
		streamEvents: []runtime.BackendMessage{
			{
				Type:   "tool-use",
				CallID: "c-skill-1",
				Tool:   "DeferExecuteTool",
				Input: map[string]any{
					"toolName": "mcp__agentplatform-gate__read_skill",
					"params":   map[string]any{"slug": defaultSkill.Slug, "path": "SKILL.md"},
				},
			},
			{
				Type:   "tool-result",
				CallID: "c-skill-1",
				Tool:   "DeferExecuteTool",
				Status: "completed",
				Output: "ok",
			},
		},
	}
	execRunner := &runtime.GateEnforcingExecutor{Backend: backend}
	var events []runtime.StreamEvent
	if _, err := execRunner.Execute(context.Background(), runtime.ExecuteRequest{
		AttemptID:     "att-skill-1",
		ProjectID:     "proj-1",
		WorkspacePath: ws,
		Model:         domain.ModelSpec{Provider: "codebuddy", Model: "glm-5.3"},
		Prompt:        "实施改造",
		Harness:       &runtime.HarnessExecutionInput{Skills: []runtime.HarnessSkillInput{pinnedSkill, defaultSkill, unreadDefault}},
		OnEvent: func(se runtime.StreamEvent) {
			events = append(events, se)
		},
	}); err != nil {
		t.Fatalf("GateEnforcingExecutor error: %v", err)
	}
	if len(backend.mcpConfigs) != 1 || !strings.Contains(string(backend.mcpConfigs[0]), "--skills-only") || !strings.Contains(string(backend.mcpConfigs[0]), "--skills-catalog") {
		t.Fatalf("expected skills MCP config even without GateTool, got: %s", string(backend.mcpConfigs[0]))
	}

	usedByAsset := make(map[string]string)
	for _, ev := range events {
		if ev.Payload["event"] == "harness_evidence" && ev.Payload["layer"] == "used" {
			aid, _ := ev.Payload["assetId"].(string)
			st, _ := ev.Payload["status"].(string)
			usedByAsset[aid] = st
		}
	}
	if usedByAsset[defaultSkill.AssetID] != "ok" {
		t.Fatalf("expected read default skill used=ok, got %q (all=%+v)", usedByAsset[defaultSkill.AssetID], usedByAsset)
	}
	if usedByAsset[unreadDefault.AssetID] != "not_read" {
		t.Fatalf("expected unread default skill used=not_read, got %q", usedByAsset[unreadDefault.AssetID])
	}
	if usedByAsset[pinnedSkill.AssetID] != "unknown_rule_compliance" {
		t.Fatalf("expected pinned skill without extra read_skill to stay unknown_rule_compliance, got %q", usedByAsset[pinnedSkill.AssetID])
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

func TestHarnessRuleSectionIndentation(t *testing.T) {
	const mandatory = `    fmt.Println("ok")`
	const reference = "    note()"
	const body = "## 强制条款\n\n" + mandatory + "\n\n## 参考说明\n\n" + reference
	m, r, split := runtime.SplitHarnessRuleSections(body)
	if !split || m != mandatory || r != reference {
		t.Fatalf("split sections = (%q, %q, %v)", m, r, split)
	}
	prompt, _, err := runtime.FormatHarnessPromptBlock(&runtime.HarnessExecutionInput{
		Rules: []runtime.HarnessRuleInput{{Slug: "example", Body: body}},
	})
	if err != nil || !strings.HasSuffix(prompt, "\n"+mandatory) || strings.Contains(prompt, "note()") {
		t.Fatalf("rendered prompt = %q, error = %v", prompt, err)
	}
}

func TestHarnessRuleBudgetUsesRenderedBody(t *testing.T) {
	mandatory := strings.Repeat("规", 100)
	reference := strings.Repeat("x", 300*1024)
	legacy := "第一条\r\n\r\n  第二条"
	h := &runtime.HarnessExecutionInput{Rules: []runtime.HarnessRuleInput{
		{Slug: "example", Body: "## 强制条款\n" + mandatory + "\n## 参考说明\n" + reference},
		{Slug: "legacy", Body: " \n" + legacy + " \n"},
	}}
	prompt, size, err := runtime.FormatHarnessPromptBlock(h)
	if err != nil || size != len(prompt) || !strings.Contains(prompt, mandatory) || !strings.Contains(prompt, legacy) ||
		strings.Contains(prompt, "xxx") || strings.Count(prompt, "read_rule(") != 1 || !strings.Contains(prompt, `read_rule("example")`) {
		t.Fatalf("unexpected rendered prompt (%d bytes, err %v)", size, err)
	}
	// Exercise the exact inclusive limit and the combined budget across rules and skills.
	h.Rules = h.Rules[:1]
	h.Rules[0].Body = strings.Repeat("a", runtime.MaxHarnessRuleBudgetBytes) + "\n## 参考说明\n示例"
	if _, _, err := runtime.FormatHarnessPromptBlock(h); err != nil {
		t.Fatal(err)
	}
	h.Skills = []runtime.HarnessSkillInput{{Mode: domain.HarnessModePinned, EntryBody: "b"}}
	if prompt, size, err = runtime.FormatHarnessPromptBlock(h); err == nil || prompt != "" || size != runtime.MaxHarnessRuleBudgetBytes+1 || !strings.Contains(err.Error(), "rule:example") {
		t.Fatalf("combined budget: size %d, err %v", size, err)
	}
	h.Skills = nil
	h.Rules[0].Body = "b" + h.Rules[0].Body
	if prompt, size, err = runtime.FormatHarnessPromptBlock(h); err == nil || prompt != "" || size != runtime.MaxHarnessRuleBudgetBytes+1 || !strings.Contains(err.Error(), "rule:example") {
		t.Fatalf("mandatory budget: size %d, err %v", size, err)
	}
}

func TestHarnessRuleReadEvidenceDuringTurn(t *testing.T) {
	const mandatory = "保持兼容"
	const body = " ## 强制条款\n" + mandatory + "\n## 参考说明\n冻结示例\n"
	rules := []runtime.HarnessRuleInput{{AssetID: "a", Slug: "compat", Body: body}, {AssetID: "b", Slug: "unread", Body: body}}
	backend := &fakeHarnessBackend{streamEvents: []runtime.BackendMessage{
		{Type: "tool-use", Tool: "read_rule", CallID: "failed", Input: map[string]any{"slug": "unread"}},
		{Type: "tool-result", CallID: "failed", Status: "failed"},
		{Type: "tool-use", Tool: "DeferExecuteTool", CallID: "defer", Input: map[string]any{"toolName": "mcp__agentplatform-gate__read_rule", "params": map[string]any{"slug": "COMPAT"}}},
		{Type: "tool-result", CallID: "defer", Status: "completed"},
		{Type: "tool-use", Tool: "read_rule", CallID: "again", Input: map[string]any{"slug": "compat"}},
		{Type: "tool-result", CallID: "again", Status: "completed"},
	}}
	var evidence = map[string][]string{}
	_, err := (&runtime.GateEnforcingExecutor{Backend: backend}).Execute(t.Context(), runtime.ExecuteRequest{
		WorkspacePath: t.TempDir(), Harness: &runtime.HarnessExecutionInput{Rules: rules},
		OnEvent: func(ev runtime.StreamEvent) {
			p := ev.Payload
			if p["event"] == "harness_evidence" {
				id := p["assetId"].(string)
				evidence[id] = append(evidence[id], fmt.Sprintf("%s/%s/%s/%d", p["layer"], p["status"], p["granularity"], p["bytes"]))
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	selected := fmt.Sprintf("selected/ok/snapshot/%d", len(strings.TrimSpace(body)))
	prepared := fmt.Sprintf("prepared/ok/mandatory_body/%d", len(mandatory))
	delivered := fmt.Sprintf("delivered/ok/mandatory_body/%d", len(mandatory))
	read := fmt.Sprintf("used/ok/on_demand_rule_read/%d", len(body))
	unknown := fmt.Sprintf("used/unknown_rule_compliance/mandatory_body/%d", len(mandatory))
	if !slices.Equal(evidence["a"], []string{selected, prepared, read, delivered, read}) ||
		!slices.Equal(evidence["b"], []string{selected, prepared, delivered, unknown}) {
		t.Fatalf("unexpected evidence order or bytes: %v", evidence)
	}
}

func TestHarnessCodexReadArgumentsEmitLiveEvidence(t *testing.T) {
	harness := &runtime.HarnessExecutionInput{
		Rules:  []runtime.HarnessRuleInput{{AssetID: "r", Slug: "api", Body: "保留接口"}},
		Skills: []runtime.HarnessSkillInput{{AssetID: "s", Slug: "review", EntryBody: "检查接口"}},
	}
	const path = "references/check.md"
	backend := &fakeHarnessBackend{streamEvents: []runtime.BackendMessage{
		{Type: "tool-use", Tool: "read_rule", CallID: "1", Input: map[string]any{"server": "agentplatform-gate", "arguments": map[string]any{"slug": "api"}}},
		{Type: "tool-result", CallID: "1", Status: "completed"},
		{Type: "tool-use", Tool: "read_skill", CallID: "2", Input: map[string]any{"server": "agentplatform-gate", "arguments": map[string]any{"slug": "review", "path": path}}},
		{Type: "tool-result", CallID: "2", Status: "completed"},
	}}
	delivered := false
	var live []string
	_, err := runtime.NewGateEnforcingExecutor(backend, "").Execute(t.Context(), runtime.ExecuteRequest{
		WorkspacePath: t.TempDir(), Model: domain.ModelSpec{Provider: "codex"}, Harness: harness,
		OnEvent: func(ev runtime.StreamEvent) {
			p := ev.Payload
			if p["layer"] == "delivered" {
				delivered = true
			}
			if !delivered && p["layer"] == "used" && p["status"] == "ok" {
				live = append(live, p["granularity"].(string))
				if p["assetId"] == "s" && !strings.Contains(p["detail"].(string), path) {
					t.Errorf("missing skill read path in %v", p)
				}
			}
		},
	})
	if err != nil || !slices.Equal(live, []string{"on_demand_rule_read", "on_demand_read"}) {
		t.Fatalf("live evidence %v, err %v", live, err)
	}
}

func TestHarnessGateRetryMergesReceiptOnlyReads(t *testing.T) {
	backend := &fakeGateBackend{submitOnTurnNum: 3}
	server := runtime.NewGateMCPServer("", "")
	server.Rules = []runtime.HarnessRuleInput{{AssetID: "r", Slug: "api", Body: "保留接口"}}
	server.Skills = []runtime.HarnessSkillInput{{
		AssetID: "s", Slug: "review", EntryBody: "检查接口",
		Files: []domain.HarnessFile{{Path: "SKILL.md", Content: "检查接口"}},
	}}
	var reads []string
	deliveries := 0
	res, err := runtime.NewGateEnforcingExecutor(backend, "").Execute(t.Context(), runtime.ExecuteRequest{
		WorkspacePath: t.TempDir(), GateTool: "submit_clarify_result", MaxGateRetries: 2,
		Harness: &runtime.HarnessExecutionInput{Rules: server.Rules, Skills: server.Skills},
		OnEvent: func(ev runtime.StreamEvent) {
			p := ev.Payload
			if p["event"] == "execution_context" {
				args := p["mcpServers"].([]map[string]any)[0]["args"].([]string)
				for i := 0; i < len(args)-1; i++ {
					switch args[i] {
					case "--rules-receipt":
						server.RulesReceiptPath = args[i+1]
					case "--skills-receipt":
						server.SkillsReceiptPath = args[i+1]
					}
				}
			}
			if ev.Type == domain.EventTypeGateRetry && p["retry"] == 1 {
				for tool, slug := range map[string]string{"read_rule": "api", "read_skill": "review"} {
					if failed, msg := callGateToolForTest(t, server, tool, map[string]any{"slug": slug}); failed {
						t.Fatal(msg)
					}
				}
			}
			if p["layer"] == "delivered" {
				deliveries++
			}
			if p["layer"] == "used" && p["status"] == "ok" {
				if backend.turns != 2 {
					t.Errorf("unexpected read evidence on turn %d", backend.turns)
				}
				reads = append(reads, p["granularity"].(string))
			}
		},
	})
	slices.Sort(reads)
	if err != nil || res.GateRetryCount != 2 || deliveries != 2 || !slices.Equal(reads, []string{"on_demand_read", "on_demand_rule_read"}) {
		t.Fatalf("turns %d, deliveries %d, reads %v, err %v", backend.turns, deliveries, reads, err)
	}
}

func TestHarnessRetryFreshUpdatesExecutionContext(t *testing.T) {
	backend := &fakeMissingSessionBackend{}
	var contexts []map[string]any
	_, err := runtime.NewGateEnforcingExecutor(backend, "").Execute(t.Context(), runtime.ExecuteRequest{
		WorkspacePath: t.TempDir(), GateTool: "submit_clarify_result", Prompt: "完整任务",
		ResumeSession: "missing-session", ResumePrompt: "继续执行",
		PromptBreakdown: &runtime.PromptBreakdown{TaskContextChars: 4},
		ResumeBreakdown: &runtime.PromptBreakdown{StageDisciplineChars: 4},
		Harness:         &runtime.HarnessExecutionInput{Rules: []runtime.HarnessRuleInput{{Slug: "api", Body: "保留既有接口"}}},
		OnEvent: func(ev runtime.StreamEvent) {
			if ev.Payload["event"] == "execution_context" {
				contexts = append(contexts, ev.Payload)
			}
		},
	})
	if err != nil || len(contexts) != 2 || len(backend.prompts) != 2 {
		t.Fatalf("contexts %d, prompts %v, err %v", len(contexts), backend.prompts, err)
	}
	for i, p := range contexts {
		breakdown := p["promptBreakdown"].(runtime.PromptBreakdown)
		prompt := backend.prompts[i]
		if p["prompt"] != prompt || p["resumeSession"] != backend.seenResumeIDs[i] ||
			breakdown.TotalBytes != len(prompt) || breakdown.TotalChars != utf8.RuneCountInString(prompt) {
			t.Errorf("turn %d context differs from backend input: %v", i+1, p)
		}
	}
	compact := contexts[0]["promptBreakdown"].(runtime.PromptBreakdown)
	if compact.RulesChars != 0 || compact.StageDisciplineChars != 4 || compact.TaskContextChars != 0 {
		t.Errorf("unexpected compact prompt sections: %+v", compact)
	}
	fresh := contexts[1]["promptBreakdown"].(runtime.PromptBreakdown)
	if fresh.RulesChars <= 0 || fresh.TaskContextChars != 4 || fresh.StageDisciplineChars != 0 ||
		contexts[1]["resumeSession"] != "" || !strings.Contains(backend.prompts[1], "保留既有接口") {
		t.Errorf("unexpected fresh execution context: %v", contexts[1])
	}
}
