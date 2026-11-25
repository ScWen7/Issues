package checker_test

import (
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
