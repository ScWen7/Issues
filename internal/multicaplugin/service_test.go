package multicaplugin

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	if testing.Short() {
		t.Skip("skipping verification lifecycle integration test in -short mode")
	}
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

func signTestHook(timestamp string, body []byte) (string, string) {
	key := []byte("0123456789abcdef0123456789abcdef")
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "%s.", timestamp)
	mac.Write(body)
	return "whsec_" + hex.EncodeToString(key), "v1=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifyHookSignature(t *testing.T) {
	now := time.Unix(1800000000, 0)
	body := []byte("{}")
	for _, tc := range []struct {
		name, stamp string
		ok          bool
	}{
		{"valid", "1800000000", true}, {"old limit", "1799999700", true},
		{"future limit", "1800000300", true}, {"expired", "1799999699", false},
		{"future", "1800000301", false}, {"far future", "9223372036854775807", false},
		{"invalid timestamp", "invalid", false}, {"missing timestamp", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key, sig := signTestHook(tc.stamp, body)
			err := VerifyHookSignature(key, tc.stamp, body, sig, now)
			if (err == nil) != tc.ok {
				t.Fatalf("unexpected result: %v", err)
			}
		})
	}
	stamp := strconv.FormatInt(now.Unix(), 10)
	key, sig := signTestHook(stamp, body)
	for _, tc := range []struct{ name, key, sig string }{
		{"empty key", "", sig}, {"blank key", " ", sig}, {"empty key bytes", "whsec_", sig},
		{"invalid key", "whsec_bad!", sig}, {"missing signature", key, ""},
		{"invalid signature", key, "v1=xyz"}, {"wrong signature", key, strings.Repeat("00", sha256.Size)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := VerifyHookSignature(tc.key, stamp, body, tc.sig, now); err == nil {
				t.Fatal("accepted invalid signature or key")
			}
		})
	}
}

func TestResolveAuth(t *testing.T) {
	const configured = "https://API.example.test/v1"
	c := NewMulticaClient("", Credentials{PluginAPIURL: configured, InstallToken: "installation"})
	for _, tc := range []struct{ base, token, want string }{
		{"", "", "installation"}, {"https://api.example.test:443/v2/", "", "installation"},
		{configured, "callback", "callback"}, {"http://other.example.test", "callback", "callback"},
		{"https://other.example.test", "", ""}, {"http://api.example.test", "", ""},
		{"https://api.example.test:444", "", ""}, {"relative/path", "callback", ""},
		{"file://example.test", "callback", ""}, {"http://:80", "callback", ""}, {"%%%", "callback", ""},
	} {
		base, token, err := c.resolveAuth(tc.base, tc.token)
		if (err == nil) != (tc.want != "") || token != tc.want || (err != nil && base != "") {
			t.Errorf("unexpected resolution for %q: err=%v", tc.base, err)
		}
	}
}

func TestClientSendsOnlyExplicitTokenToOtherOrigin(t *testing.T) {
	var calls atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer callback" {
			t.Error("unexpected credential at callback origin")
		}
		fmt.Fprint(w, "{}")
	}))
	defer other.Close()
	configured := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer configured.Close()
	c := NewMulticaClient("", Credentials{PluginAPIURL: configured.URL, InstallToken: "installation"})
	for _, base := range []string{other.URL, configured.URL} {
		if _, err := c.FetchIssue(t.Context(), base, "", "test"); err == nil {
			t.Fatal("expected origin refusal or redirect error")
		}
	}
	if calls.Load() != 0 {
		t.Fatal("unexpected request at callback origin")
	}
	if _, err := c.FetchIssue(t.Context(), other.URL, "callback", "test"); err != nil || calls.Load() != 1 {
		t.Fatalf("explicit callback failed: %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type observedBody struct {
	*strings.Reader
	closed bool
}

func (b *observedBody) Close() error { b.closed = true; return nil }

func TestClientBoundsResponsesAndSanitizesErrors(t *testing.T) {
	ctx := context.Background()
	c := NewMulticaClient("", Credentials{PluginAPIURL: "https://api.example.test", InstallToken: "private-install", SigningSecret: "private-signing"})
	const private = "private-install private-callback private-signing"
	var body *observedBody
	status, response := http.StatusInternalServerError, private
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body = &observedBody{Reader: strings.NewReader(response)}
		return &http.Response{StatusCode: status, Body: body}, nil
	})
	for _, call := range []func() error{
		func() error { _, err := c.FetchIssue(ctx, "", "", "i"); return err },
		func() error { _, err := c.ListComments(ctx, "", "private-callback", "i"); return err },
		func() error { _, err := c.TransitionIssue(ctx, "", "", "i", "coding", nil, ""); return err },
		func() error { return c.PostComment(ctx, "", "", "i", "note") },
		func() error { return c.PutWorkspaceStorage(ctx, "key", "value") },
	} {
		if err := call(); err == nil || strings.Contains(err.Error(), "private-") || !body.closed {
			t.Fatal("expected a sanitized error and closed body")
		}
	}
	status, response = http.StatusOK, "{}"+strings.Repeat(" ", (1<<20)+32)
	if _, err := c.FetchIssue(ctx, "", "", "i"); err == nil || !body.closed || body.Len() == 0 {
		t.Fatal("oversized response was accepted, read to EOF, or left open")
	}
}

func TestCredentialsReloadConcurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(path, []byte("{\"install_token\":\"test-install\",\"signing_secret\":\"test-signing\"}"), 0600); err != nil {
		t.Fatal(err)
	}
	c := NewMulticaClient(path, Credentials{PluginAPIURL: "https://configured.test"})
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			c.Reload()
			if creds := c.Credentials(); creds.InstallToken != "test-install" || creds.SigningSecret != "test-signing" {
				t.Error("credentials did not reload together")
			}
		})
	}
	wg.Wait()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if creds := c.Credentials(); creds.SigningSecret != "" || creds.InstallToken != "" {
		t.Fatal("deleted credential file still active")
	}
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if creds := c.Credentials(); creds.SigningSecret != "" || creds.InstallToken != "" {
		t.Fatal("removed credentials still active")
	}
}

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
