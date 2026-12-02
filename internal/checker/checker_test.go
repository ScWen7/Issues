package checker

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func initGitRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	testGit(t, dir, "init", "-q")
	testGit(t, dir, "config", "user.email", "test@example.com")
	testGit(t, dir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testGit(t, dir, "add", "main.go")
	testGit(t, dir, "commit", "-qm", "init")
	return dir, testGit(t, dir, "rev-parse", "HEAD")
}

func TestCheckerRunCollectDiffAndFailClosed(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping git integration test in -short mode")
	}
	dir, base := initGitRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() { println(1) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "extra.txt"), []byte("untracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	snap, diff, err := CollectDiff(t.Context(), dir, base)
	if err != nil || !snap.Passed || !snap.DiffScanned || len(snap.ChangedFiles) != 2 || !strings.Contains(diff, "extra.txt") {
		t.Fatalf("CollectDiff unexpected: snap=%+v diff=%q err=%v", snap, diff, err)
	}

	report, _, err := Run(t.Context(), dir, Spec{
		ID:       "chk",
		Name:     "Unit Check",
		Commands: []domain.CheckerCommand{{Name: "ok", Required: true, Command: "true"}},
	}, base, 1)
	if err != nil || !report.Passed || report.FixRound != 1 {
		t.Fatalf("Run passing command failed: %+v err=%v", report, err)
	}

	failed, _, err := Run(t.Context(), dir, Spec{
		Commands: []domain.CheckerCommand{{Name: "fail", Required: true, Command: "exit 2"}},
	}, base, 0)
	if err != nil || failed.Passed {
		t.Fatalf("expected required command failure, got passed=%t err=%v", failed.Passed, err)
	}

	badBase, _, err := CollectDiff(t.Context(), dir, "nonexistent-ref-xyz")
	if err != nil || badBase.Passed || badBase.DiffError == "" {
		t.Fatalf("expected fail-closed on invalid base ref, got %+v err=%v", badBase, err)
	}
}

func TestCheckerChildEnvironmentAndTimeout(t *testing.T) {
	var w boundedOutput
	n, err := w.Write([]byte(strings.Repeat("x", captureLimit+1024)))
	if err != nil || n != captureLimit+1024 || !w.truncated {
		t.Fatalf("boundedOutput failed: n=%d truncated=%t err=%v", n, w.truncated, err)
	}
	if !strings.Contains(w.String(), "已截断") {
		t.Fatalf("expected truncation marker in boundedOutput")
	}

	if testing.Short() {
		t.Skip("skipping git/subprocess check test in -short mode")
	}
	dir, base := initGitRepo(t)
	command := `test "$AGENTPLATFORM_BASE_COMMIT" = "` + base + `" && test "$BUILD_MARKER" = preserved`
	t.Setenv("BUILD_MARKER", "preserved")
	for _, key := range []string{
		"AGENTPLATFORM_RUNNER_TOKEN", "AGENTPLATFORM_DATABASE_URL", "AGENTPLATFORM_LLM_API_KEY",
		"AGENTPLATFORM_COPILOT_TOKEN", "AGENTPLATFORM_CONTEXT_TOKEN", "MULTICA_INSTALL_TOKEN", "MULTICA_SIGNING_SECRET",
	} {
		t.Setenv(key, "fixture")
		command += ` && test -z "${` + key + `+x}"`
	}
	report, _, err := Run(t.Context(), dir, Spec{Commands: []domain.CheckerCommand{{Required: true, Command: command}}}, base, 0)
	if err != nil || !report.Passed {
		t.Fatalf("child environment check failed: %v", err)
	}

	capped := runCommandCheck(t.Context(), dir, domain.CheckerCommand{Command: "head -c 1000000 /dev/zero"}, "")
	if !capped.Passed {
		t.Fatalf("capped output command failed: %+v", capped)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	timedOut := runCommandCheck(ctx, dir, domain.CheckerCommand{Command: "sleep 20"}, "")
	if timedOut.Passed || timedOut.DurationMS > 4000 {
		t.Fatalf("timeout check unexpected: %+v", timedOut)
	}
}

func TestFormatReceiptAndFailureExcerpt(t *testing.T) {
	var report domain.CheckerReport
	if err := json.Unmarshal([]byte(`{"profileId":"legacy","passed":false,"diffFindings":[{"ruleId":"old-rule","file":"a.go","line":42}],"manualConfirmItems":["核对迁移"]}`), &report); err != nil {
		t.Fatal(err)
	}
	md := FormatReceiptMarkdown(report)
	for _, want := range []string{"legacy", "old-rule", "a.go:42", "核对迁移"} {
		if !strings.Contains(md, want) {
			t.Fatalf("missing %q in receipt: %s", want, md)
		}
	}

	stdout := strings.Join([]string{
		"[ERROR] Tests run: 106, Failures: 0, Errors: 1 -- in com.reporthub.ResponseRowExtractorTest",
		"[INFO] BUILD FAILURE",
		"[ERROR] To see the full stack trace of the errors, re-run Maven with the -e switch.",
	}, "\n")
	stderr := strings.Join([]string{
		"Mockito is currently self-attaching to enable the inline-mock-agent.",
		"CONDITIONS EVALUATION REPORT",
		strings.Repeat("      - @ConditionalOnProperty matched\n", 50),
	}, "\n")
	excerpt := ExtractFailureExcerpt(stdout, stderr, 40)
	if !strings.Contains(excerpt, "ResponseRowExtractorTest") || !strings.Contains(excerpt, "BUILD FAILURE") {
		t.Fatalf("missing failure details in excerpt: %s", excerpt)
	}
	if strings.Contains(excerpt, "CONDITIONS EVALUATION REPORT") || strings.Contains(excerpt, "re-run Maven with the -e switch") {
		t.Fatalf("noise not stripped from excerpt: %s", excerpt)
	}
}
