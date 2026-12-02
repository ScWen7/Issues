package checker_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/checker"
	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=test", "-c", "user.email=test@example.com"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s %v", args, out, err)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRunUsesResolvedBaseAndCollectDiffCapturesSameSnapshot(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping git/subprocess integration test in -short mode")
	}
	dir := t.TempDir()
	git(t, dir, "init", "-b", "main")
	git(t, dir, "commit", "--allow-empty", "-m", "base")
	base := git(t, dir, "rev-parse", "HEAD")
	git(t, dir, "checkout", "-b", "feature")
	for _, name := range []string{"first", "second"} {
		writeFile(t, dir, name, name)
		git(t, dir, "add", name)
		git(t, dir, "commit", "-m", name)
	}
	writeFile(t, dir, "变更 文件", "untracked")
	t.Setenv("AGENTPLATFORM_BASE_COMMIT", "inherited-wrong-base")
	spec := checker.Spec{ID: "step:build", Name: "构建", Commands: []domain.CheckerCommand{
		{Name: "base", Command: "echo \"$AGENTPLATFORM_BASE_COMMIT\"", Required: true},
		{Name: "optional", Command: "exit 7"},
	}}
	report, diff, err := checker.Run(t.Context(), dir, spec, "", 2)
	if err != nil || !report.Passed || report.ProfileID != spec.ID || report.Name != spec.Name || report.FixRound != 2 ||
		report.BaseCommit != base || len(report.CommandResults) != 2 || strings.TrimSpace(report.CommandResults[0].Stdout) != base ||
		report.CommandResults[1].ExitCode != 7 {
		t.Fatalf("commands: %+v %v", report, err)
	}
	snapshot, patch, err := checker.CollectDiff(t.Context(), dir, "main")
	if err != nil || !snapshot.Passed || !snapshot.DiffScanned || snapshot.HeadCommit != report.HeadCommit ||
		snapshot.BaseCommit != base || len(snapshot.CommandResults)+len(snapshot.SkippedChecks) != 0 ||
		!slices.Equal(snapshot.ChangedFiles, []string{"first", "second", "变更 文件"}) || patch != diff || !strings.Contains(patch, "+untracked") {
		t.Fatalf("snapshot: %+v %v", snapshot, err)
	}

	writeFile(t, dir, "变更 文件", "updated")
	spec.Commands = []domain.CheckerCommand{{Command: "git show \"$AGENTPLATFORM_BASE_COMMIT:变更 文件\"", Required: true}}
	report, diff, err = checker.Run(t.Context(), dir, spec, snapshot.HeadCommit, 0)
	if err != nil || !report.Passed || report.BaseCommit != snapshot.HeadCommit || len(report.CommandResults) != 1 ||
		report.CommandResults[0].Stdout != "untracked" || !strings.Contains(diff, "+updated") {
		t.Fatalf("dirty baseline: %+v %v", report, err)
	}
}

func TestRunOutsideGitAndRequiredExit(t *testing.T) {
	dir := t.TempDir()
	spec := checker.Spec{Commands: []domain.CheckerCommand{{Command: "exit 3", Required: true}}}
	report, _, err := checker.Run(t.Context(), dir, spec, "", 0)
	if err != nil || report.Passed || report.DiffError != "" || report.DiffScanned || len(report.CommandResults) != 1 || report.CommandResults[0].ExitCode != 3 {
		t.Fatalf("required command: %+v, %v", report, err)
	}
	spec.Commands[0].Command = "true"
	report, _, err = checker.Run(t.Context(), dir, spec, "HEAD", 0)
	if err != nil || report.Passed || report.DiffScanned || report.DiffError == "" {
		t.Fatalf("explicit base needs a Git diff: %+v, %v", report, err)
	}
}

func TestCollectDiffBoundsPatchAndKeepsFileList(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping git/subprocess integration test in -short mode")
	}
	dir := t.TempDir()
	git(t, dir, "init")
	git(t, dir, "commit", "--allow-empty", "-m", "base")
	writeFile(t, dir, "large", strings.Repeat("a", 1<<20))
	writeFile(t, dir, "small", "small")
	report, diff, err := checker.CollectDiff(t.Context(), dir, "")
	if err != nil || !report.Passed || !slices.Equal(report.ChangedFiles, []string{"large", "small"}) ||
		len(diff) > (512<<10)+100 || !strings.Contains(diff, "已截断") {
		t.Fatalf("bounded diff: %+v %d bytes, %v", report, len(diff), err)
	}
}

func TestHistoricalReportMarkdown(t *testing.T) {
	var report domain.CheckerReport
	err := json.Unmarshal([]byte(`{"profileId":"legacy","passed":false,"diffFindings":[{"ruleId":"old-rule","file":"a.go","line":42}],"manualConfirmItems":["核对迁移"]}`), &report)
	if err != nil {
		t.Fatal(err)
	}
	md := checker.FormatReceiptMarkdown(report)
	for _, want := range []string{"legacy", "old-rule", "a.go:42", "核对迁移"} {
		if !strings.Contains(md, want) {
			t.Fatalf("missing %q in receipt: %s", want, md)
		}
	}
}

func TestExtractFailureExcerptPrioritizesMavenErrorOverSpringNoise(t *testing.T) {
	stdout := strings.Join([]string{
		"[INFO] Scanning for projects...",
		"[INFO] Downloading from central: https://repo.maven.apache.org/foo.jar",
		"[INFO] Progress (1): 12/40 kB",
		"[INFO] -------------------------------------------------------",
		"[INFO]  T E S T S",
		"[INFO] -------------------------------------------------------",
		"[ERROR] Tests run: 106, Failures: 0, Errors: 1, Skipped: 0, Time elapsed: 3.2 s <<< FAILURE! -- in com.reporthub.ResponseRowExtractorTest",
		"[ERROR] com.reporthub.ResponseRowExtractorTest.extractEmptyRows -- Time elapsed: 0.1 s <<< ERROR!",
		"java.lang.NullPointerException: row cannot be null",
		"\tat com.reporthub.ResponseRowExtractor.extract(ResponseRowExtractor.java:42)",
		"[INFO] ------------------------------------------------------------------------",
		"[INFO] BUILD FAILURE",
		"[ERROR] Failed to execute goal org.apache.maven.plugins:maven-surefire-plugin:3.5.4:test (default-test) on project reportHub-api",
		"[ERROR] -> [Help 1]",
		"[ERROR] To see the full stack trace of the errors, re-run Maven with the -e switch.",
	}, "\n")

	stderr := strings.Join([]string{
		"WARNING: A Java agent has been loaded dynamically (/path/mockito-core.jar)",
		"Mockito is currently self-attaching to enable the inline-mock-agent.",
		"OpenJDK 64-Bit Server VM warning: Sharing is only supported for boot loader classes",
		"============================",
		"CONDITIONS EVALUATION REPORT",
		"============================",
		"Positive matches:",
		"   AopAutoConfiguration matched:",
		strings.Repeat("      - @ConditionalOnProperty matched\n", 100),
	}, "\n")

	excerpt := checker.ExtractFailureExcerpt(stdout, stderr, 40)
	if !strings.Contains(excerpt, "ResponseRowExtractorTest") {
		t.Fatalf("expected failing test name in excerpt, got:\n%s", excerpt)
	}
	if !strings.Contains(excerpt, "BUILD FAILURE") {
		t.Fatalf("expected BUILD FAILURE in excerpt, got:\n%s", excerpt)
	}
	if strings.Contains(excerpt, "CONDITIONS EVALUATION REPORT") || strings.Contains(excerpt, "AopAutoConfiguration") {
		t.Fatalf("expected Spring CONDITIONS EVALUATION REPORT stripped, got:\n%s", excerpt)
	}
	if strings.Contains(excerpt, "Mockito is currently self-attaching") || strings.Contains(excerpt, "re-run Maven with the -e switch") {
		t.Fatalf("expected JVM/Maven footer noise stripped, got:\n%s", excerpt)
	}
}

func TestCheckerChildEnvironment(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping git/subprocess integration test in -short mode")
	}
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	git(t, dir, "commit", "--allow-empty", "-qm", "base")
	base := git(t, dir, "rev-parse", "HEAD")
	command := `test "$AGENTPLATFORM_BASE_COMMIT" = "` + base + `" && test "$BUILD_MARKER" = preserved`
	t.Setenv("BUILD_MARKER", "preserved")
	for _, key := range []string{"AGENTPLATFORM_RUNNER_TOKEN", "AGENTPLATFORM_DATABASE_URL", "AGENTPLATFORM_LLM_API_KEY",
		"AGENTPLATFORM_COPILOT_TOKEN", "AGENTPLATFORM_CONTEXT_TOKEN", "MULTICA_INSTALL_TOKEN", "MULTICA_SIGNING_SECRET"} {
		t.Setenv(key, "fixture")
		command += ` && test -z "${` + key + `+x}"`
	}
	spec := checker.Spec{Commands: []domain.CheckerCommand{{Required: true, Command: command}}}
	report, _, err := checker.Run(t.Context(), dir, spec, base, 0)
	if err != nil || !report.Passed {
		t.Fatalf("child environment check failed: %v", err)
	}
}
