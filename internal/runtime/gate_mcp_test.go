package runtime_test

import (
	"bytes"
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
