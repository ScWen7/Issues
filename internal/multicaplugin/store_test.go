package multicaplugin

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

func openTestLedger(t *testing.T, path string) *LedgerStore {
	t.Helper()
	store, err := OpenLedgerStore(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func TestLedgerMigrationAndEmptyQueries(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "ledger.db")
	first := openTestLedger(t, path)
	if err := first.UpsertIssue(ctx, GovernedIssue{IssueID: "old", Title: "preserved"}); err != nil {
		t.Fatal(err)
	}
	if _, err := first.db.ExecContext(ctx, "ALTER TABLE plugin_issues DROP COLUMN last_checked_revision"); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		store := openTestLedger(t, path)
		old, err := store.GetIssue(ctx, "old")
		if err != nil || old.Title != "preserved" || old.LastCheckedRevision != 0 {
			t.Fatalf("old issue: %+v, %v", old, err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
	empty := openTestLedger(t, ":memory:")
	if _, err := empty.GetIssue(ctx, "absent"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if draft, err := empty.GetDraft(ctx, "absent", ArtifactTypePRD); err != nil || draft != nil {
		t.Fatalf("draft: %v, %v", draft, err)
	}
	if issues, err := empty.ListIssues(ctx); err != nil || len(issues) != 0 {
		t.Fatalf("issues: %v, %v", issues, err)
	}
	if items, err := empty.ListSOPEvidence(ctx, "absent"); err != nil || len(items) != 0 {
		t.Fatalf("SOP evidence: %v, %v", items, err)
	}
	if versions, err := empty.ListArtifactVersions(ctx, "absent", ArtifactTypePRD); err != nil || len(versions) != 0 {
		t.Fatalf("versions: %v, %v", versions, err)
	}
	if runs, err := empty.ListVerificationRuns(ctx, "absent"); err != nil || len(runs) != 0 {
		t.Fatalf("runs: %v, %v", runs, err)
	}
	if receipts, err := empty.ListDeliveryReceipts(ctx, "absent"); err != nil || len(receipts) != 0 {
		t.Fatalf("receipts: %v, %v", receipts, err)
	}
}

func TestLedgerConcurrentReadsAndWrites(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "ledger.db")
	stores := []*LedgerStore{openTestLedger(t, path), openTestLedger(t, path)}
	const n = 24
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			writer, reader := stores[i%2], stores[1-i%2]
			id := fmt.Sprintf("issue-%d", i)
			if err := writer.UpsertIssue(ctx, GovernedIssue{IssueID: id}); err != nil {
				t.Error(err)
				return
			}
			if err := writer.UpsertVerificationRun(ctx, VerificationRun{ID: id, IssueID: id, Status: "running"}); err != nil {
				t.Error(err)
				return
			}
			issue, err := reader.GetIssue(ctx, id)
			if err != nil || issue.ActiveRunID != id {
				t.Errorf("active run = %q, %v", issue.ActiveRunID, err)
				return
			}
			if _, err := reader.ListIssues(ctx); err != nil {
				t.Error(err)
				return
			}
			runs, err := reader.ListVerificationRuns(ctx, id)
			if err != nil || len(runs) != 1 || runs[0].ID != id {
				t.Errorf("issue %s runs = %v, %v", id, runs, err)
			}
		})
	}
	close(start)
	wg.Wait()
	issues, err := stores[0].ListIssues(ctx)
	if err != nil || len(issues) != n {
		t.Fatalf("got %d issues, %v", len(issues), err)
	}
}
