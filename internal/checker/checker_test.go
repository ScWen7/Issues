package checker_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/checker"
	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func TestReportHubIncrementalDiffRedlines(t *testing.T) {
	profile := checker.ReportHubDefaultProfile("proj-reporthub")

	// Simulate unified diff containing:
	// - untouched context line with RuntimeException (MUST NOT be flagged)
	// - added line violating R1 (Service throws RuntimeException) -> BLOCK
	// - added line violating R8 (Mapper XML uses ${}) -> BLOCK
	// - added line violating R9 (hardcoded app-secret) -> BLOCK
	// - added line matching R4 (.sql ALTER TABLE) -> MANUAL_CONFIRM
	// - added line matching R7 (Controller @PostMapping) -> MANUAL_CONFIRM
	sampleDiff := `diff --git a/src/main/java/com/rh/OrderServiceImpl.java b/src/main/java/com/rh/OrderServiceImpl.java
--- a/src/main/java/com/rh/OrderServiceImpl.java
+++ b/src/main/java/com/rh/OrderServiceImpl.java
@@ -10,3 +10,4 @@ public class OrderServiceImpl {
-    throw new RuntimeException("old removed line");
     throw new RuntimeException("untouched legacy context line");
+    throw new RuntimeException("newly added violation");
 }
diff --git a/src/main/resources/mapper/OrderMapper.xml b/src/main/resources/mapper/OrderMapper.xml
--- a/src/main/resources/mapper/OrderMapper.xml
+++ b/src/main/resources/mapper/OrderMapper.xml
@@ -20,1 +20,2 @@
+    ORDER BY ${sortColumn}
diff --git a/src/main/resources/application.yml b/src/main/resources/application.yml
--- a/src/main/resources/application.yml
+++ b/src/main/resources/application.yml
@@ -5,1 +5,2 @@
+app-secret: superSecretValue12345
diff --git a/db/migration/V2__add_col.sql b/db/migration/V2__add_col.sql
--- a/db/migration/V2__add_col.sql
+++ b/db/migration/V2__add_col.sql
@@ -1,0 +1,1 @@
+ALTER TABLE orders ADD COLUMN trace_id VARCHAR(64);
diff --git a/src/main/java/com/rh/OrderController.java b/src/main/java/com/rh/OrderController.java
--- a/src/main/java/com/rh/OrderController.java
+++ b/src/main/java/com/rh/OrderController.java
@@ -30,1 +30,2 @@
+    @PostMapping("/api/orders/export")
`

	findings, manualItems, err := checker.EvaluateUnifiedDiff(sampleDiff, profile.DiffRules)
	if err != nil {
		t.Fatalf("evaluate diff: %v", err)
	}

	gotRules := make(map[string]domain.DiffRuleSeverity)
	for _, f := range findings {
		gotRules[f.RuleID] = f.Severity
	}

	for _, wantBlock := range []string{"R1", "R8", "R9"} {
		if gotRules[wantBlock] != domain.DiffSeverityBlock {
			t.Fatalf("expected rule %s to trigger block, got findings=%+v", wantBlock, findings)
		}
	}
	// Ensure R1 only triggered ONCE (on added line, not on legacy context or removed line).
	r1Count := 0
	for _, f := range findings {
		if f.RuleID == "R1" {
			r1Count++
		}
	}
	if r1Count != 1 {
		t.Fatalf("expected R1 to trigger exactly once on added line, got %d", r1Count)
	}

	if len(manualItems) != 2 {
		t.Fatalf("expected 2 manual confirm items (R4 & R7), got %d: %+v", len(manualItems), manualItems)
	}
}

func TestRunProfileFailClosedOnDiffError(t *testing.T) {
	ctx := context.Background()
	profile := checker.ReportHubDefaultProfile("p1")
	profile.BaseRef = "nonexistent-ref-xyz"

	report, err := checker.RunProfile(ctx, t.TempDir(), profile)
	if err != nil {
		t.Fatalf("RunProfile returned unexpected error: %v", err)
	}
	if report.Passed || report.DiffScanned || report.DiffError == "" || len(report.SkippedChecks) == 0 {
		t.Fatalf("expected fail-closed report on diff error, got %+v", report)
	}
}

func TestRunProfileMultiCommitRangeCatchesEarlierCommitRedline(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "OrderServiceImpl.java"), []byte("class OrderServiceImpl {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")

	runGit("checkout", "-b", "feat/multi-commit")
	// Commit 1 introduces R1 violation.
	if err := os.WriteFile(filepath.Join(dir, "OrderServiceImpl.java"), []byte("class OrderServiceImpl {\n  void f(){ throw new RuntimeException(\"bad\"); }\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "commit 1 with R1 violation")

	// Commit 2 touches an unrelated file (HEAD~1 alone would MISS commit 1!).
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "commit 2 unrelated doc")

	profile := checker.ReportHubDefaultProfile("p1")
	report, err := checker.RunProfile(ctx, dir, profile)
	if err != nil {
		t.Fatalf("RunProfile failed: %v", err)
	}
	if !report.DiffScanned || report.Passed {
		t.Fatalf("expected multi-commit auto merge-base scan to block on commit 1 R1 violation, got %+v", report)
	}
	md := checker.FormatReceiptMarkdown(report)
	if !strings.Contains(md, "R1") || !strings.Contains(md, "未通过") {
		t.Fatalf("expected receipt markdown to include R1 blocker, got:\n%s", md)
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
