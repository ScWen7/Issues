package checker

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func TestCollectDiffFailsClosedOnInvalidBase(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping git/subprocess integration test in -short mode")
	}
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=test", "-c", "user.email=t@example.org", "commit", "-qm", "initial", "--allow-empty"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
	}
	report, raw, err := CollectDiff(t.Context(), repo, "missing-ref")
	if err != nil || report.Passed || report.DiffScanned || report.DiffError == "" || raw != "" {
		t.Fatalf("diff: %+v %v", report, err)
	}
	spec := Spec{Commands: []domain.CheckerCommand{{Command: "true", Required: true}}}
	report, _, err = Run(t.Context(), repo, spec, "missing-ref", 0)
	if err != nil || report.Passed || report.DiffError == "" {
		t.Fatalf("a successful command must not mask the missing diff: %+v %v", report, err)
	}
}

func TestBoundedCommandCaptureAndTimeout(t *testing.T) {
	var w boundedOutput
	payload := strings.Repeat("x", captureLimit+1024)
	n, err := w.Write([]byte(payload))
	if err != nil || n != len(payload) || w.buf.Len() != captureLimit || !w.truncated {
		t.Fatal("output capture exceeded its budget")
	}
	r := runCommandCheck(t.Context(), t.TempDir(), domain.CheckerCommand{Command: "head -c 1000000 /dev/zero"}, "")
	if !r.Passed || len(r.Stdout) > 70000 || !strings.Contains(r.Stdout, "已截断") {
		t.Fatalf("large output: passed=%t, %d bytes", r.Passed, len(r.Stdout))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	r = runCommandCheck(ctx, t.TempDir(), domain.CheckerCommand{Command: "sleep 20"}, "")
	if r.Passed || r.DurationMS > 4000 {
		t.Fatalf("timeout: %+v", r)
	}
}
