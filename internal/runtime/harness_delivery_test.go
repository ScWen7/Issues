package runtime_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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
