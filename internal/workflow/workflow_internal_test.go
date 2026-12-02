package workflow

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func TestMergeRepoCheckerReportsPreservesFileAndFindingOrigins(t *testing.T) {
	warn := domain.DiffFinding{RuleID: "rule", File: "main.go", Line: 9, Severity: domain.DiffSeverityWarn}
	other := warn
	other.Line = 10
	first := domain.CheckerReport{Passed: false, ChangedFiles: []string{"main.go"}, DiffFindings: []domain.DiffFinding{warn}}
	second := domain.CheckerReport{Passed: true, ChangedFiles: []string{"main.go", "go.mod"}, DiffFindings: []domain.DiffFinding{warn, other}}
	api := mergeCheckerReports(&first, second)
	if api.Passed || !slices.Equal(api.ChangedFiles, second.ChangedFiles) || !slices.Equal(api.DiffFindings, second.DiffFindings) {
		t.Fatalf("lossy single-repository merge: %+v", api)
	}
	reports := map[string]*domain.CheckerReport{"api": api, "worker": &first}
	all := mergeRepoCheckerReports(reports)
	if !slices.Equal(all.ChangedFiles, []string{"api:main.go", "api:go.mod", "worker:main.go"}) ||
		!slices.Equal(all.RepoChangedFiles["api"], api.ChangedFiles) ||
		!slices.Equal(all.RepoChangedFiles["worker"], first.ChangedFiles) {
		t.Fatalf("incorrect file origins: %+v", all)
	}
	if len(all.DiffFindings) != 3 || all.DiffFindings[0].File != "api:main.go" || all.DiffFindings[2].File != "worker:main.go" {
		t.Fatalf("incorrect finding origins: %+v", all.DiffFindings)
	}
	single := mergeRepoCheckerReports(map[string]*domain.CheckerReport{"api": api})
	if !slices.Equal(single.ChangedFiles, second.ChangedFiles) || single.DiffFindings[0].File != "main.go" {
		t.Fatalf("single-repository paths must remain relative: %+v", single)
	}
}

func TestAggregateDAGACCoverage(t *testing.T) {
	for _, tc := range []struct {
		name     string
		packageB string
		second   domain.ACVerificationStatus
		want     domain.ACVerificationStatus
	}{
		{"failed package blocks verified", "b", domain.ACStatusFailed, domain.ACStatusFailed},
		{"partial verification needs confirmation", "b", domain.ACStatusPendingVerification, domain.ACStatusPendingVerification},
		{"stale package invalidates verified", "b", domain.ACStatusStale, domain.ACStatusStale},
		{"all packages verified", "b", domain.ACStatusVerified, domain.ACStatusVerified},
		{"review supersedes same package implementation", "a", domain.ACStatusVerified, domain.ACStatusVerified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := func(status domain.ACVerificationStatus, evidence string) string {
				raw, _ := json.Marshal(map[string]any{"ac_coverage": []domain.ACVerificationItem{{ACID: "AC1", Text: "works", Status: status, Evidence: evidence, VerifiedInVersion: 3}}})
				return string(raw)
			}
			first := domain.ACStatusVerified
			if tc.packageB == "a" {
				first = domain.ACStatusPendingVerification
			}
			now := time.Now()
			attempts := []domain.NodeAttempt{
				{PlanNodeID: tc.packageB, StepKey: "review", StartedAt: now.Add(time.Second), GatePayloadJSON: payload(tc.second, "review evidence")},
				{PlanNodeID: "a", StepKey: "implement", StartedAt: now, GatePayloadJSON: payload(first, "implementation evidence")},
				{PlanNodeID: "b", StepKey: "review", StartedAt: now.Add(2 * time.Second), Stale: true, GatePayloadJSON: payload(domain.ACStatusFailed, "superseded")},
			}
			nodes := map[string]domain.StagePlanNode{
				"a": {NodeKey: "package-a", Spec: domain.PlanNodeSpec{Title: "Package A", RepoKey: "repo-a"}},
				"b": {NodeKey: "package-b", Spec: domain.PlanNodeSpec{Title: "Package B", RepoKey: "repo-b"}},
			}
			result := aggregateDAGACCoverage(attempts, domain.Task{}, domain.Project{}, domain.NodeActivation{}, nodes, domain.StageSOP{})
			if len(result) != 1 || result[0].Status != tc.want {
				t.Fatalf("coverage = %+v, want %s", result, tc.want)
			}
			wantPackages := 2
			if tc.packageB == "a" {
				wantPackages = 1
			}
			if len(result[0].PackageResults) != wantPackages {
				t.Fatalf("package results = %+v", result[0].PackageResults)
			}
			if wantPackages == 2 {
				for _, detail := range result[0].PackageResults {
					if detail.Evidence == "" || !strings.Contains(result[0].Evidence, detail.Evidence) || !strings.Contains(result[0].Evidence, detail.RepoKey) {
						t.Fatalf("lost package evidence: %+v", result[0])
					}
				}
			}
			receipt := domain.DeliveryReceipt{CheckerPassed: true, ACCoverage: result}
			accept, _ := receipt.CanAccept(domain.Task{}, "")
			if accept != (tc.want == domain.ACStatusVerified) || (!accept && result[0].VerifiedInVersion != 0) {
				t.Fatalf("inconsistent verification and acceptance: %+v", result[0])
			}
			if tc.packageB == "a" && result[0].Evidence != "review evidence" {
				t.Fatalf("review evidence lost: %+v", result[0])
			}
		})
	}
}

func TestEventHubClosesOverflowingSubscriberWithoutAffectingFastReader(t *testing.T) {
	hub := NewEventHub()
	slowCh, slowUnsub := hub.Subscribe("run-1")
	defer slowUnsub()
	fastCh, fastUnsub := hub.Subscribe("run-1")
	defer fastUnsub()

	const total = 80
	for seq := int64(1); seq <= total; seq++ {
		hub.Publish(domain.AttemptEvent{RunID: "run-1", Seq: seq})
		select {
		case ev, ok := <-fastCh:
			if !ok || ev.Seq != seq {
				t.Fatalf("fast subscriber got (%+v, %v), want seq=%d", ev, ok, seq)
			}
		default:
			t.Fatalf("fast subscriber missed seq=%d", seq)
		}
	}

	var drained int
	closed := false
	for !closed {
		select {
		case _, ok := <-slowCh:
			if !ok {
				closed = true
			} else {
				drained++
			}
		default:
			t.Fatalf("slow subscriber stayed open after %d events (drained %d)", total, drained)
		}
	}
	if drained != 64 {
		t.Fatalf("drained %d buffered events before close, want 64", drained)
	}
	// Unsubscribing and further publishes must remain race-free and panic-free.
	slowUnsub()
	hub.Publish(domain.AttemptEvent{RunID: "run-1", Seq: total + 1})
	if ev, ok := <-fastCh; !ok || ev.Seq != total+1 {
		t.Fatalf("fast subscriber after slow close got (%+v, %v)", ev, ok)
	}
}

// WaitForRun waits for the current execution to finish its deferred cleanup.
func (e *Engine) WaitForRun(t *testing.T, runID string, timeout time.Duration) {
	t.Helper()
	e.mu.Lock()
	done := e.activeRunDone[runID]
	e.mu.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for run %s to finish", runID)
	}
}
