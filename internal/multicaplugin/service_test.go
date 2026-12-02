package multicaplugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/bootstrap"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
)

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init")
	run("config", "user.email", "test@local")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "init")
	return dir
}

func TestGovernance6StageFlow_ZeroInputFreezeAutoCheckAndWorktreeIsolation(t *testing.T) {
	ctx := context.Background()
	baseRepo := initTempGitRepo(t)
	wtRoot := filepath.Join(t.TempDir(), "worktrees")
	dbPath := filepath.Join(t.TempDir(), "gov.db")

	store := pgtest.Open(t)

	kSvc := knowledge.NewService(store)
	if err := bootstrap.EnsureDefaults(ctx, store, kSvc); err != nil {
		t.Fatalf("bootstrap defaults: %v", err)
	}
	ledger, err := OpenLedgerStore(ctx, dbPath)
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	defer ledger.Close()

	var mu sync.Mutex
	issueStatuses := map[string]string{
		"issue-1": "clarify",
		"issue-2": "clarify",
	}
	issueRevs := map[string]int64{
		"issue-1": 1,
		"issue-2": 1,
	}
	transitions := []string{}
	gateStorage := map[string]string{}

	mockMultica := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/issues/") && !strings.HasSuffix(r.URL.Path, "/comments"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/issues/")
			_ = json.NewEncoder(w).Encode(MulticaIssueDTO{
				ID:         id,
				Identifier: "DEV-" + id[len(id)-1:],
				Title:      "Test Issue " + id,
				Status:     issueStatuses[id],
				Revision:   issueRevs[id],
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode(map[string]any{"comments": []any{}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "c-1"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/transition"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/issues/"), "/transition")
			var body struct {
				Status string `json:"status"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			issueStatuses[id] = body.Status
			issueRevs[id]++
			transitions = append(transitions, id+"->"+body.Status)
			_ = json.NewEncoder(w).Encode(MulticaIssueDTO{
				ID:       id,
				Status:   body.Status,
				Revision: issueRevs[id],
			})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/storage/workspace/"):
			key := strings.TrimPrefix(r.URL.Path, "/v1/storage/workspace/")
			var body struct {
				Value string `json:"value"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gateStorage[key] = body.Value
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer mockMultica.Close()

	mc := NewMulticaClient("", Credentials{
		PluginAPIURL:   mockMultica.URL + "/v1",
		InstallToken:   "mpi_test",
		SigningSecret:  "whsec_0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20",
		InstallationID: "inst-1",
	})

	svc := NewService(ledger, kSvc, store, mc, Config{
		BaseRepoPath:     baseRepo,
		WorktreeRoot:     wtRoot,
		DefaultProjectID: bootstrap.DefaultReportHubProjectID,
	})

	// 1. Per-issue isolated worktrees for issue-1 and issue-2 must be distinct directories!
	iss1, err := svc.EnsureIssue(ctx, "issue-1", "ws-1", "", "")
	if err != nil {
		t.Fatalf("ensure issue-1: %v", err)
	}
	iss2, err := svc.EnsureIssue(ctx, "issue-2", "ws-1", "", "")
	if err != nil {
		t.Fatalf("ensure issue-2: %v", err)
	}
	if iss1.RepoPath == iss2.RepoPath || !strings.HasPrefix(iss1.RepoPath, wtRoot) || !strings.HasPrefix(iss2.RepoPath, wtRoot) {
		t.Fatalf("expected distinct isolated worktrees under %s, got %q and %q", wtRoot, iss1.RepoPath, iss2.RepoPath)
	}

	// 2. Agent submits PRD draft + SOP checklist evidence -> User freezes with ZERO text input & auto-advances to tech_plan!
	draft, err := svc.SubmitDraft(ctx, SubmitDraftInput{
		IssueID:      "issue-1",
		ArtifactType: ArtifactTypePRD,
		Summary:      "AC1: 空数组安全兜底",
		Content:      "## PRD 正文\n- AC1: 返回空列表\n- AC2: 禁抛裸 RuntimeException",
		ChecklistEvidence: []ChecklistEvidenceItem{
			{Item: "已调用 search_knowledge 检查同类历史避坑经验", Evidenced: true, Evidence: "search_knowledge 返回 2 条 ReportHub 避坑"},
		},
	}, "ws-1", "", "")
	if err != nil {
		t.Fatalf("submit PRD draft: %v", err)
	}
	freezePRD, err := svc.FreezeArtifact(ctx, FreezeArtifactInput{
		IssueID:           "issue-1",
		ArtifactType:      ArtifactTypePRD,
		ExpectedDraftHash: draft.ContentHash,
		Advance:           true,
		FrozenBy:          "member:u1",
	}, "ws-1", "", "")
	if err != nil {
		t.Fatalf("zero-input freeze PRD failed: %v", err)
	}
	if freezePRD.Artifact.Version != 1 || freezePRD.TransitionedTo != "tech_plan" || !strings.Contains(freezePRD.Artifact.Content, "AC1") {
		t.Fatalf("unexpected freezePRD result: %+v", freezePRD)
	}

	// 3. Submit TechPlan draft -> zero-input freeze auto-advances to coding!
	_, err = svc.SubmitDraft(ctx, SubmitDraftInput{
		IssueID:      "issue-1",
		ArtifactType: ArtifactTypeTechPlan,
		Summary:      "修改 DemoService.java",
		Content:      "## 技术方案\n- 修改 DemoService.java 兜底逻辑",
	}, "ws-1", "", "")
	if err != nil {
		t.Fatalf("submit tech plan draft: %v", err)
	}
	freezePlan, err := svc.FreezeArtifact(ctx, FreezeArtifactInput{
		IssueID:      "issue-1",
		ArtifactType: ArtifactTypeTechPlan,
		Advance:      true,
	}, "ws-1", "", "")
	if err != nil {
		t.Fatalf("zero-input freeze tech plan failed: %v", err)
	}
	if freezePlan.Artifact.Version != 1 || freezePlan.TransitionedTo != "coding" {
		t.Fatalf("expected auto-advance to coding, got %+v", freezePlan)
	}

	// A non-Maven worktree has no check command and must stay in auto_check.
	javaFile := filepath.Join(iss1.RepoPath, "DemoServiceTest.java")
	if err := os.WriteFile(javaFile, []byte("class DemoServiceTest {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	issueStatuses["issue-1"] = "auto_check"
	issueRevs["issue-1"] = 10
	mu.Unlock()
	evOut, err := svc.HandleStatusChangedEvent(ctx, "issue-1", "ws-1", "auto_check", 10)
	if err != nil || evOut["auto_triggered"] != true {
		t.Fatalf("expected auto_check trigger, got %v err=%v", evOut, err)
	}
	// Duplicate delivery for same revision MUST be deduped!
	dupOut, err := svc.HandleStatusChangedEvent(ctx, "issue-1", "ws-1", "auto_check", 10)
	if err != nil || dupOut["deduped"] != true {
		t.Fatalf("expected duplicate revision dedupe, got %v err=%v", dupOut, err)
	}
	waitForRunDone(t, svc, "issue-1")
	mu.Lock()
	stAfterFail := issueStatuses["issue-1"]
	mu.Unlock()
	if stAfterFail != "auto_check" {
		t.Fatalf("failed auto_check MUST stay in auto_check (no auto-bounce!), got %q", stAfterFail)
	}

	snapshot, err := svc.GetSnapshot(ctx, "issue-1", "ws-1", "", "")
	if err != nil || len(snapshot.Runs) == 0 || len(snapshot.Receipts) == 0 {
		t.Fatalf("missing verification evidence: %+v, %v", snapshot, err)
	}
	run := snapshot.Runs[0]
	if run.CheckerPassed || run.CheckerReport == nil || run.CheckerReport.Passed || !run.CheckerReport.DiffScanned ||
		!strings.Contains(run.Summary, "未配置检查命令") || snapshot.Receipts[0].Verdict != "fail" {
		t.Fatalf("empty check passed or missing reason: %+v", run)
	}

	// 5. Human explicitly clicks "Return to coding" -> transitions to coding!
	_, movedTo, err := svc.ReturnToCoding(ctx, "issue-1", "coding", "补充构建检查", "member:u1", "", "")
	if err != nil || movedTo != "coding" {
		t.Fatalf("return to coding failed: movedTo=%q err=%v", movedTo, err)
	}

	// The plugin selects the changed test class and uses the Maven process exit status.
	if err := os.WriteFile(filepath.Join(iss1.RepoPath, "pom.xml"), []byte("<project/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "mvn"), []byte("#!/bin/sh\n[ \"$*\" = '-q test -Dtest=DemoServiceTest' ]\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	mu.Lock()
	issueStatuses["issue-1"] = "auto_check"
	issueRevs["issue-1"] = 12
	mu.Unlock()
	if _, err := svc.HandleStatusChangedEvent(ctx, "issue-1", "ws-1", "auto_check", 12); err != nil {
		t.Fatalf("re-enter auto_check: %v", err)
	}
	waitForRunDone(t, svc, "issue-1")
	mu.Lock()
	stAfterPass := issueStatuses["issue-1"]
	gateAfterPass := gateStorage["ap.gate.receipt.issue-1"]
	mu.Unlock()
	if stAfterPass != "review_accept" {
		t.Fatalf("passed auto_check should auto-advance to review_accept, got %q", stAfterPass)
	}
	var storedGate struct {
		Verdict   string `json:"verdict"`
		ReceiptID string `json:"receipt_id"`
	}
	if err := json.Unmarshal([]byte(gateAfterPass), &storedGate); err != nil || storedGate.Verdict != "awaiting_acceptance" || storedGate.ReceiptID == "" {
		t.Fatalf("Multica gate did not publish the finished check: %s", gateAfterPass)
	}

	// 7. Human accepts -> unlocks gate AND auto-advances to done!
	gate, _, closedTo, err := svc.DecideAcceptance(ctx, DecideAcceptanceInput{
		IssueID: "issue-1",
		Outcome: "accepted",
		Advance: true,
	}, "", "")
	if err != nil || !gate.CanClose || closedTo != "done" {
		t.Fatalf("expected acceptance to unlock gate and advance to done, got gate=%+v closedTo=%q err=%v", gate, closedTo, err)
	}

	// 8. Verify review_accept has no fake SOP!
	if _, hasSOP := LookupStageSOP("review_accept", ""); hasSOP {
		t.Fatalf("review_accept is human-only and must not fabricate an SOP")
	}
}

func waitForRunDone(t *testing.T, svc *Service, issueID string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		svc.ledger.workers.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for deterministic check on %s", issueID)
	}
}

func TestConcurrentVerificationLifecycle(t *testing.T) {
	for _, mode := range []string{"finish", "shutdown"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			repoPath := initTempGitRepo(t)
			for name, content := range map[string]string{"pom.xml": "<project/>", "ExampleTest.java": "class ExampleTest {}"} {
				if err := os.WriteFile(filepath.Join(repoPath, name), []byte(content), 0644); err != nil {
					t.Fatal(err)
				}
			}
			bin := t.TempDir()
			started, release := filepath.Join(bin, "started"), filepath.Join(bin, "release")
			t.Setenv("TEST_CHECK_STARTED", started)
			t.Setenv("TEST_CHECK_RELEASE", release)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			script := "#!/bin/sh\n: > \"$TEST_CHECK_STARTED\"\nwhile [ ! -f \"$TEST_CHECK_RELEASE\" ]; do sleep 0.05; done\n"
			if err := os.WriteFile(filepath.Join(bin, "mvn"), []byte(script), 0755); err != nil {
				t.Fatal(err)
			}
			dbPath := filepath.Join(t.TempDir(), "ledger.db")
			ledger := openTestLedger(t, dbPath)
			svc := NewService(ledger, nil, nil, nil, Config{BaseRepoPath: repoPath})
			input := TriggerVerificationInput{IssueID: "issue"}
			type result struct {
				id      string
				already bool
				err     error
			}
			const n = 16
			results := make(chan result, n)
			start := make(chan struct{})
			for range n {
				go func() {
					<-start
					request, cancel := context.WithCancel(ctx)
					id, already, err := svc.StartVerificationAsync(request, input, "")
					cancel() // Returning from the hook must not cancel an accepted check.
					results <- result{id, already, err}
				}()
			}
			close(start)
			var runID string
			var launched int
			for range n {
				r := <-results
				if r.err != nil || r.id == "" {
					t.Fatalf("schedule failed: %v", r.err)
				}
				if runID != "" && runID != r.id {
					t.Fatal("issued multiple run IDs")
				}
				runID = r.id
				if !r.already {
					launched++
				}
			}
			if launched != 1 {
				t.Fatalf("launched %d checks", launched)
			}
			snap, err := svc.GetSnapshot(ctx, "issue", "", "", "")
			if err != nil || len(snap.Runs) != 1 || snap.Runs[0].Status != "running" || snap.Issue.ActiveRunID != runID || snap.Gate.ActiveRunID != runID {
				t.Fatalf("unexpected in-flight status: %+v, %v", snap.Gate, err)
			}
			deadline := time.Now().Add(15 * time.Second)
			for {
				if _, err := os.Stat(started); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("checker did not start")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if mode == "finish" {
				if err := os.WriteFile(release, nil, 0644); err != nil {
					t.Fatal(err)
				}
				waitForRunDone(t, svc, "issue")
				snap, err := svc.GetSnapshot(ctx, "issue", "", "", "")
				if err != nil || len(snap.Receipts) != 1 || snap.Receipts[0].RunID != runID || snap.Runs[0].Status != "passed" || snap.Gate.Status != GateStatusAwaitingAcceptance || snap.Issue.ActiveRunID != "" {
					t.Fatalf("finished gate: %+v, %v", snap.Gate, err)
				}
				return
			}
			closed := make(chan error, 1)
			go func() { closed <- ledger.Close() }()
			select {
			case err := <-closed:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("ledger did not cancel and drain the checker")
			}
			reopened := openTestLedger(t, dbPath)
			issue, err := reopened.GetIssue(ctx, "issue")
			if err != nil || issue.ActiveRunID != "" {
				t.Fatalf("active run after shutdown: %q, %v", issue.ActiveRunID, err)
			}
			runs, err := reopened.ListVerificationRuns(ctx, "issue")
			if err != nil || len(runs) != 1 || runs[0].Status != "failed" || runs[0].FinishedAt == nil || runs[0].ErrorMessage != context.Canceled.Error() {
				t.Fatalf("canceled result: %+v, %v", runs, err)
			}
			receipts, err := reopened.ListDeliveryReceipts(ctx, "issue")
			if err != nil || len(receipts) != 0 {
				t.Fatalf("unexpected cancellation receipts: %+v, %v", receipts, err)
			}
		})
	}
}

func TestVerificationWorkerRecoversCallbackPanic(t *testing.T) {
	ledger := openTestLedger(t, ":memory:")
	client := NewMulticaClient("", Credentials{PluginAPIURL: "http://localhost", InstallToken: "test"})
	client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPut {
			panic("test callback panic")
		}
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
	})
	svc := NewService(ledger, nil, nil, client, Config{BaseRepoPath: t.TempDir()})
	var previous string
	for range 2 {
		id, already, err := svc.StartVerificationAsync(t.Context(), TriggerVerificationInput{IssueID: "issue"}, "")
		if err != nil || already || id == previous {
			t.Fatalf("failed to start independent run: %v", err)
		}
		previous = id
		waitForRunDone(t, svc, "issue")
	}
	issue, err := ledger.GetIssue(t.Context(), "issue")
	if err != nil || issue.ActiveRunID != "" {
		t.Fatalf("worker left an active run: %q, %v", issue.ActiveRunID, err)
	}
	runs, err := ledger.ListVerificationRuns(t.Context(), "issue")
	if err != nil || len(runs) != 2 || runs[0].FinishedAt == nil || runs[1].FinishedAt == nil {
		t.Fatalf("incomplete runs: %+v, %v", runs, err)
	}
}
