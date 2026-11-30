package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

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
