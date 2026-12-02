package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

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

func TestResolveLocalBinaryFindsNVMFallback(t *testing.T) {
	t.Setenv("PATH", "")

	tmpHome := t.TempDir()
	aliasDir := filepath.Join(tmpHome, ".nvm", "alias")
	if err := os.MkdirAll(aliasDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aliasDir, "default"), []byte("24\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	makeExec := func(nodeVer string) string {
		binDir := filepath.Join(tmpHome, ".nvm", "versions", "node", nodeVer, "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(binDir, "codebuddy")
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho 2.187.0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}

	makeExec("v22.0.0")
	want := makeExec("v24.15.0")

	got, ok := resolveLocalBinaryWithHome("codebuddy", tmpHome)
	if !ok {
		t.Fatalf("expected resolveLocalBinaryWithHome to find codebuddy in nvm fallback")
	}
	if got != want {
		t.Fatalf("resolved %q, want %q", got, want)
	}
}

func TestParseCodebuddyACPSessionNew(t *testing.T) {
	raw := json.RawMessage(`{
		"sessionId": "ses-1",
		"models": {
			"currentModelId": "hy4flash-free",
			"availableModels": [
				{
					"modelId": "hy4std",
					"name": "Hy4",
					"_meta": {
						"effortOptions": [
							{"value": "high", "name": "High"}
						]
					}
				},
				{
					"modelId": "hy4flash-free",
					"name": "Hy4 flash",
					"_meta": {
						"effortOptions": [
							{"value": "high", "name": "High"}
						]
					}
				},
				{
					"modelId": "glm-5.3",
					"name": "GLM-5.3",
					"_meta": {
						"effortOptions": [
							{"value": "low", "name": "Low"},
							{"value": "high", "name": "High"},
							{"value": "max", "name": "Max"}
						]
					}
				},
				{
					"modelId": "space-bunny",
					"name": "Space-Bunny",
					"_meta": {
						"effortOptions": [
							{"value": "low", "name": "Low"},
							{"value": "medium", "name": "Medium"},
							{"value": "high", "name": "High"},
							{"value": "xhigh", "name": "X-High"},
							{"value": "max", "name": "Max"}
						]
					}
				}
			]
		},
		"configOptions": [
			{
				"id": "thought_level",
				"options": [
					{"value": "enabled", "name": "Enabled"},
					{"value": "high", "name": "High"}
				]
			}
		]
	}`)

	defModel, models, cliLevels := parseCodebuddyACPSessionNew(raw)
	if defModel != "hy4flash-free" {
		t.Fatalf("defaultModel = %q, want hy4flash-free", defModel)
	}
	if len(models) != 4 {
		t.Fatalf("got %d models, want 4", len(models))
	}
	if !models[1].IsDefault || models[0].IsDefault {
		t.Fatalf("unexpected default flags: %+v", models)
	}

	levelValues := func(m ProviderModelOption) []string {
		if m.Thinking == nil {
			return nil
		}
		out := make([]string, len(m.Thinking.SupportedLevels))
		for i, lv := range m.Thinking.SupportedLevels {
			out[i] = lv.Value
		}
		return out
	}

	if got := levelValues(models[0]); !reflect.DeepEqual(got, []string{"high"}) {
		t.Fatalf("hy4std levels = %v, want [high]", got)
	}
	if got := levelValues(models[2]); !reflect.DeepEqual(got, []string{"low", "high", "max"}) {
		t.Fatalf("glm-5.3 levels = %v, want [low high max]", got)
	}
	if got := levelValues(models[3]); !reflect.DeepEqual(got, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("space-bunny levels = %v, want [low medium high xhigh max]", got)
	}
	if len(cliLevels) != 1 || cliLevels[0].Value != "high" {
		t.Fatalf("cliLevels = %+v, want [high] without 'enabled'", cliLevels)
	}
}

func TestBinaryFingerprintDetectsInstallAndUpgrade(t *testing.T) {
	if got := binaryFingerprint(""); got != "" {
		t.Fatalf("empty path fingerprint = %q, want empty", got)
	}

	tmp := t.TempDir()
	target1 := filepath.Join(tmp, "codebuddy-2.186.0")
	target2 := filepath.Join(tmp, "codebuddy-2.187.0")
	linkPath := filepath.Join(tmp, "codebuddy")

	if err := os.WriteFile(target1, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target1, linkPath); err != nil {
		t.Fatal(err)
	}

	fp1 := binaryFingerprint(linkPath)
	if fp1 == "" {
		t.Fatalf("expected non-empty fingerprint for installed binary")
	}

	// Simulate overwriting target file in-place with new size and timestamp.
	if err := os.WriteFile(target1, []byte("v1-updated-larger"), 0o755); err != nil {
		t.Fatal(err)
	}
	newTime := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(target1, newTime, newTime)
	fp2 := binaryFingerprint(linkPath)
	if fp2 == fp1 {
		t.Fatalf("expected fingerprint to change after in-place update (%q == %q)", fp1, fp2)
	}

	// Simulate symlink re-point during npm upgrade.
	if err := os.WriteFile(target2, []byte("v2"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(linkPath)
	if err := os.Symlink(target2, linkPath); err != nil {
		t.Fatal(err)
	}
	fp3 := binaryFingerprint(linkPath)
	if fp3 == fp2 || fp3 == fp1 {
		t.Fatalf("expected fingerprint to change after symlink target swap (%q vs %q)", fp2, fp3)
	}
}

func TestPrependDirToPATH(t *testing.T) {
	nvmBin := filepath.Clean("/Users/test/.nvm/versions/node/v24.15.0/bin")

	// Prepends missing dir.
	got1 := prependDirToPATH([]string{"FOO=bar", "PATH=/usr/bin:/bin"}, nvmBin)
	want1 := []string{"FOO=bar", "PATH=" + nvmBin + string(os.PathListSeparator) + "/usr/bin:/bin"}
	if !reflect.DeepEqual(got1, want1) {
		t.Fatalf("prepend missing: got %v, want %v", got1, want1)
	}

	// Does not duplicate existing dir.
	got2 := prependDirToPATH([]string{"PATH=/usr/local/bin:" + nvmBin + ":/usr/bin"}, nvmBin)
	want2 := []string{"PATH=/usr/local/bin:" + nvmBin + ":/usr/bin"}
	if !reflect.DeepEqual(got2, want2) {
		t.Fatalf("no duplicate: got %v, want %v", got2, want2)
	}

	// Appends PATH when absent.
	got3 := prependDirToPATH([]string{"FOO=bar"}, nvmBin)
	want3 := []string{"FOO=bar", "PATH=" + nvmBin}
	if !reflect.DeepEqual(got3, want3) {
		t.Fatalf("append absent PATH: got %v, want %v", got3, want3)
	}
}

func TestProbeCoalescesRefreshAndFiltersHostEnv(t *testing.T) {
	dir := t.TempDir()
	orig := cliRegistry
	cliRegistry = []cliProviderSpec{{id: "fake", binary: "probe-fixture", family: cliFamilyProbeOnly}}
	t.Cleanup(func() { cliRegistry = orig; resetProviderProbeCache() })
	resetProviderProbeCache()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CLAUDECODE", "test")
	t.Setenv("MULTICA_TEST_SENTINEL", "test")
	count := filepath.Join(dir, "count")
	t.Setenv("PROBE_COUNT", count)
	script := `#!/bin/sh
test -z "$CLAUDECODE$MULTICA_TEST_SENTINEL" || exit 1
echo scan >> "$PROBE_COUNT"
sleep 0.25
echo 1.2.3
`
	if err := os.WriteFile(filepath.Join(dir, "probe-fixture"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Go(func() {
			providers := getCachedOrScanProviders(t.Context(), true)
			if len(providers) != 1 || providers[0].Version != "1.2.3" || providers[0].Executable || !providers[0].Available {
				t.Errorf("unexpected health: %+v", providers)
			}
		})
	}
	wg.Wait()
	raw, err := os.ReadFile(count)
	if err != nil || string(raw) != "scan\n" {
		t.Fatalf("probe count: %q %v", raw, err)
	}
}

func TestProviderDiscoveryUsesACPStaticEnvAndTopLevelModel(t *testing.T) {
	bin := fakeDriver(t, rpcPrelude+`
assert os.environ.get("SERVER__PORT")=="0"
result(read(),{})
result(read(),{"sessionId":"test","models":{"currentModelId":"m","availableModels":[{"modelId":"m"}]}})
time.sleep(30)
`)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if m, _, _, fallback := discoverProviderModels(ctx, "codebuddy", bin, ""); m != "m" || fallback {
		t.Fatalf("static env probe: model=%q fallback=%v", m, fallback)
	}
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "config.toml"), []byte("model = 'top'\n[profiles.work]\nmodel = 'nested'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if m, _, _, _ := discoverProviderModels(ctx, "codex", "/usr/bin/false", home); m != "top" {
		t.Fatalf("default model %q", m)
	}
}

func TestGateMCPServerPlanCatalogValidationAndFallback(t *testing.T) {
	srv := NewGateMCPServer("submit_plan_result", "")
	srv.PlanCatalog = &domain.PlanCatalog{
		ProjectID: "proj-test",
		SubSOPs: []domain.PlanCatalogSOPItem{
			{SOPKey: "default", Name: "默认"},
			{SOPKey: "backend", Name: "后端", TargetRepo: "backend"},
		},
		Repos: []domain.PlanCatalogRepoItem{
			{Name: "backend", Primary: true},
			{Name: "frontend"},
		},
	}

	// 1. Invalid execution_plan (unknown sopKey) -> isError=true with actionable message.
	badCall := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"submit_plan_result","arguments":{"verdict":"pass","plan_markdown":"# 方案\n\n详情","execution_plan":{"version":1,"nodes":[{"id":"n1","title":"步骤1","sopKey":"nonexistent"}]}}}}` + "\n"
	var outBuf bytes.Buffer
	if err := srv.ServeStdio(context.Background(), strings.NewReader(badCall), &outBuf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outBuf.String(), `"isError":true`) || !strings.Contains(outBuf.String(), "nonexistent") {
		t.Fatalf("expected GateMCPServer to reject invalid sopKey with isError=true, got: %s", outBuf.String())
	}

	// 2. Omitted execution_plan when PlanCatalog is configured -> synthesizes normalized default 1-node plan with primary repo!
	var submitted GateSubmission
	srv.OnSubmit = func(sub GateSubmission) error {
		submitted = sub
		return nil
	}
	okCall := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"submit_plan_result","arguments":{"verdict":"pass","plan_markdown":"# 方案概述\n完成重构"}}}` + "\n"
	outBuf.Reset()
	if err := srv.ServeStdio(context.Background(), strings.NewReader(okCall), &outBuf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outBuf.String(), `"isError":false`) {
		t.Fatalf("expected GateMCPServer accept + synthesize plan, got: %s", outBuf.String())
	}
	var payload struct {
		ExecutionPlan domain.ExecutionPlan `json:"execution_plan"`
	}
	if err := json.Unmarshal(submitted.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.ExecutionPlan.Nodes) != 1 || payload.ExecutionPlan.Nodes[0].SOPKey != "default" || payload.ExecutionPlan.Nodes[0].RepoKey != "backend" {
		t.Fatalf("unexpected synthesized execution_plan: %+v", payload.ExecutionPlan)
	}

	// 3. BuildPlanFallbackSubmission also synthesizes explicit 1-node default execution_plan.
	fb := BuildPlanFallbackSubmission("# 回退技术方案\n说明")
	var fbPayload struct {
		ExecutionPlan domain.ExecutionPlan `json:"execution_plan"`
	}
	if err := json.Unmarshal(fb.Payload, &fbPayload); err != nil {
		t.Fatal(err)
	}
	if len(fbPayload.ExecutionPlan.Nodes) != 1 || fbPayload.ExecutionPlan.Nodes[0].SOPKey != "default" {
		t.Fatalf("expected explicit 1-node fallback execution_plan, got %+v", fbPayload.ExecutionPlan)
	}
}

func TestPlanGateSchemaVersion(t *testing.T) {
	srv := NewGateMCPServer("submit_plan_result", "")
	srv.PlanCatalog = &domain.PlanCatalog{
		SubSOPs: []domain.PlanCatalogSOPItem{{SOPKey: "default"}},
	}
	var submitted GateSubmission
	srv.OnSubmit = func(sub GateSubmission) error {
		submitted = sub
		return nil
	}
	call := func(request string) string {
		t.Helper()
		var result bytes.Buffer
		if err := srv.ServeStdio(context.Background(), strings.NewReader(request+"\n"), &result); err != nil {
			t.Fatal(err)
		}
		return result.String()
	}
	tools := call(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if !strings.Contains(tools, `"enum":[1],"type":"integer"`) {
		t.Fatalf("plan gate must advertise schema version 1, got %s", tools)
	}
	const valid = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"submit_plan_result","arguments":{"verdict":"pass","plan_markdown":"# 方案\n\n完成重构","execution_plan":{"nodes":[{"id":"n1","title":"步骤一"}]}}}}`
	invalid := strings.Replace(valid, `"execution_plan":{`, `"execution_plan":{"version":2,`, 1)
	if result := call(invalid); !strings.Contains(result, `"isError":true`) || submitted.ToolName != "" {
		t.Fatalf("explicit unsupported version must be rejected, got %s", result)
	}
	if result := call(valid); !strings.Contains(result, `"isError":false`) {
		t.Fatalf("omitting the schema version must succeed, got %s", result)
	}
	var payload struct {
		ExecutionPlan domain.ExecutionPlan `json:"execution_plan"`
	}
	if err := json.Unmarshal(submitted.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.ExecutionPlan.Version != 1 || len(payload.ExecutionPlan.Nodes) != 1 || payload.ExecutionPlan.Nodes[0].ID != "n1" {
		t.Fatalf("expected version 1 with the submitted work package, got %+v", payload.ExecutionPlan)
	}
}

func TestCodeBuddyPlanGateLoadsDirectly(t *testing.T) {
	config, err := buildGateMCPConfig("codebuddy", "agentplatform", gateMCPConfigOptions{Tool: "submit_plan_result"})
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		MCPServers map[string]struct {
			AlwaysLoad bool `json:"alwaysLoad"`
			Tools      map[string]struct {
				DeferLoading *bool `json:"defer_loading"`
			} `json:"tools"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(config, &cfg); err != nil {
		t.Fatal(err)
	}
	gate := cfg.MCPServers["agentplatform-gate"]
	plan := gate.Tools["submit_plan_result"]
	if !gate.AlwaysLoad || len(gate.Tools) != 1 || plan.DeferLoading == nil || *plan.DeferLoading {
		t.Fatalf("expected only the plan submission tool to be marked for direct loading, got %s", config)
	}
}
