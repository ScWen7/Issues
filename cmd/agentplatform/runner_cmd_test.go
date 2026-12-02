package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestParseRunnerArgs(t *testing.T) {
	t.Setenv("AGENTPLATFORM_RUNNER_TOKEN", "rtok_env")
	repoA := t.TempDir()
	repoB := filepath.Join(t.TempDir(), "sub")
	c, err := parseRunnerArgs([]string{
		"--server", "https://ap.example.com",
		"--id", "r1",
		"--share-nocode",
		"--allow-proxy",
		"--repo", "projA=" + repoA,
		"--repo", "projA:backend=" + repoB,
	})
	if err != nil {
		t.Fatalf("parseRunnerArgs valid: %v", err)
	}
	if c.Server != "https://ap.example.com" || c.Token != "rtok_env" || c.Hello.RunnerID != "r1" || !c.Hello.ShareNoCode || !c.AllowProxy {
		t.Fatalf("unexpected client config: %+v", c)
	}
	absB, _ := filepath.Abs(repoB)
	if c.Hello.Repos["projA"] != repoA || c.Hello.Repos["projA:backend"] != absB {
		t.Fatalf("unexpected repos: %+v", c.Hello.Repos)
	}

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"bad server", []string{"--server", "ftp://bad"}, "--server"},
		{"duplicate repo", []string{"--server", "https://ap.example.com", "--repo", "p=" + repoA, "--repo", "p=" + repoB}, "duplicate"},
		{"bad repo", []string{"--server", "https://ap.example.com", "--repo", "p:a:b=/tmp"}, "project[:repoKey]=localPath"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseRunnerArgs(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestRunCheckRejectsProfileAndEmptyCmd(t *testing.T) {
	if err := runCheck([]string{"--profile", "go"}); err == nil || !strings.Contains(err.Error(), "checker.yaml") {
		t.Fatalf("expected removed --profile error, got %v", err)
	}
	if err := runCheck([]string{"--cmd", "   "}); err == nil || !strings.Contains(err.Error(), "检查命令为空") {
		t.Fatalf("expected empty --cmd error, got %v", err)
	}
}
