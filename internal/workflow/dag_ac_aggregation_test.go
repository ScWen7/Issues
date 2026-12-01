package workflow

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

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
