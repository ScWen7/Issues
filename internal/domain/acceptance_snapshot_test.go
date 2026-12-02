package domain

import (
	"strings"
	"testing"
)

func TestRepoSnapshotsFailClosed(t *testing.T) {
	receipt := DeliveryReceipt{RepoSnapshots: map[string]string{"primary": "p", "secondary": "s"}}
	for _, current := range []map[string]string{
		{"primary": "p"},
		{"primary": "p", "secondary": ""},
		{"primary": "p", "secondary": "changed"},
	} {
		stale, reason := receipt.EvaluateRepoSnapshotsStale(current)
		if !stale || !strings.Contains(reason, "secondary") {
			t.Fatalf("snapshot %v: stale=%v reason=%s", current, stale, reason)
		}
	}
	if stale, reason := receipt.EvaluateRepoSnapshotsStale(map[string]string{"primary": "p", "secondary": "s"}); stale {
		t.Fatalf("fresh snapshot: %s", reason)
	}
	if stale, reason := (DeliveryReceipt{RepoSnapshots: map[string]string{"legacy": ""}}).EvaluateRepoSnapshotsStale(nil); stale {
		t.Fatalf("legacy empty snapshot: %s", reason)
	}
}

func TestReceiptBindsOnlyConfiguredRepositoryToCommit(t *testing.T) {
	receipt := DeliveryReceipt{
		RepoSnapshots:      map[string]string{"web": "old:ui", "api": "old:backend"},
		CheckerResultsJSON: `{"commitChecks":[{"step":"version build","repoKey":"api","commit":"old"}]}`,
	}
	live := map[string]string{"web": "new:ui", "api": "old:backend"}
	if stale, reason := receipt.EvaluateRepoSnapshotsStale(live); stale {
		t.Fatal(reason)
	}
	live["api"] = "new:backend"
	if stale, reason := receipt.EvaluateRepoSnapshotsStale(live); !stale || !strings.Contains(reason, "version build") {
		t.Fatal(reason)
	}
}
