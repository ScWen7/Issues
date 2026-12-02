package multicaplugin

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func signTestHook(secret, timestamp string, body []byte) string {
	key, _ := hex.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return "v1=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifyHookSignature(t *testing.T) {
	secret := "whsec_" + strings.Repeat("ab", 32)
	now := time.Unix(1_700_000_000, 0).UTC()
	ts := strconv.FormatInt(now.Unix(), 10)
	body := []byte(`{"hook_key":"issue_updated"}`)
	sig := signTestHook(secret, ts, body)

	if err := VerifyHookSignature(secret, ts, body, sig, now); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if err := VerifyHookSignature(secret, ts, []byte(`{"tampered":true}`), sig, now); err == nil {
		t.Fatal("tampered body accepted")
	}
	staleTS := strconv.FormatInt(now.Add(-10*time.Minute).Unix(), 10)
	if err := VerifyHookSignature(secret, staleTS, body, signTestHook(secret, staleTS, body), now); err == nil {
		t.Fatal("expired timestamp accepted")
	}
	if err := VerifyHookSignature("", ts, body, sig, now); err == nil {
		t.Fatal("missing secret accepted")
	}
}

func TestResolveAuthAndCrossOriginSafety(t *testing.T) {
	var evilAuth atomic.Bool
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			evilAuth.Store(true)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer evil.Close()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/issues/iss-1" {
			http.Redirect(w, r, evil.URL, http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	client := NewMulticaClient("", Credentials{
		PluginAPIURL: upstream.URL,
		InstallToken: "mpi_install_secret",
	})
	if _, _, err := client.resolveAuth("http://other.example.test", ""); err == nil {
		t.Fatal("expected cross-origin install token fallback to fail")
	}
	u, tok, err := client.resolveAuth("", "")
	if err != nil || u != upstream.URL || tok != "mpi_install_secret" {
		t.Fatalf("same-origin resolveAuth unexpected: u=%q tok=%q err=%v", u, tok, err)
	}
	if _, err := client.FetchIssue(t.Context(), "", "", "iss-1"); err == nil {
		t.Fatal("expected redirect out of origin to fail")
	}
	if evilAuth.Load() {
		t.Fatal("bearer token leaked across cross-origin redirect")
	}
}

func TestAdminPostOriginAndBody(t *testing.T) {
	var writes atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	client := NewMulticaClient("", Credentials{PluginAPIURL: upstream.URL, InstallToken: "test"})
	h := NewAdminAPIHandler(NewService(nil, nil, nil, client, Config{}), nil)
	const base = "http://localhost"
	const gate = "/api/governance/projects/test/gate"
	const adopt = "/api/knowledge/test/adopt"
	const valid = `{"requireReceiptForDone":true}`
	for _, tc := range []struct {
		name, route, origin, body string
		status                    int
	}{
		{"CLI", gate, "", valid, 200},
		{"same origin", gate, "http://LOCALHOST:80", valid, 200},
		{"other host", gate, "http://other.example.test", valid, 403},
		{"other port", gate, "http://localhost:8100", valid, 403},
		{"other scheme", gate, "https://localhost", valid, 403},
		{"opaque", gate, "null", valid, 403},
		{"path", gate, base + "/path", valid, 403},
		{"adopt origin", adopt, "http://other.example.test", "", 403},
		{"gate oversized", gate, "", valid + strings.Repeat(" ", 2<<20), 413},
		{"adopt oversized", adopt, "", strings.Repeat(" ", (2<<20)+1), 413},
		{"gate malformed", gate, "", valid + "{}", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", base+tc.route, strings.NewReader(tc.body))
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			before := writes.Load()
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("got %d %s", w.Code, w.Body.String())
			}
			if writes.Load() != before+int32(boolToInt(tc.status == 200)) {
				t.Error("unexpected number of gate writes")
			}
		})
	}
}

func TestLedgerStoreCRUDAndMigration(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "ledger.db")

	// Seed minimal pre-migration tables without newer columns.
	legacy, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.ExecContext(ctx, `
		CREATE TABLE plugin_issues (
			issue_id TEXT PRIMARY KEY, identifier TEXT NOT NULL DEFAULT '', title TEXT NOT NULL DEFAULT '',
			workspace_id TEXT NOT NULL DEFAULT '', project_id TEXT NOT NULL DEFAULT '', multica_status TEXT NOT NULL DEFAULT '',
			repo_path TEXT NOT NULL DEFAULT '', base_ref TEXT NOT NULL DEFAULT '', prd_version INTEGER NOT NULL DEFAULT 0,
			tech_plan_version INTEGER NOT NULL DEFAULT 0, stage_sops_json TEXT NOT NULL DEFAULT '{}',
			active_run_id TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		);
		CREATE TABLE plugin_verification_runs (
			id TEXT PRIMARY KEY, issue_id TEXT NOT NULL, status TEXT NOT NULL, trigger_src TEXT NOT NULL DEFAULT '',
			prd_version INTEGER NOT NULL DEFAULT 0, tech_plan_version INTEGER NOT NULL DEFAULT 0,
			repo_path TEXT NOT NULL DEFAULT '', base_ref TEXT NOT NULL DEFAULT '', head_commit TEXT NOT NULL DEFAULT '',
			checker_passed INTEGER NOT NULL DEFAULT 0, checker_report_json TEXT NOT NULL DEFAULT '',
			error_message TEXT NOT NULL DEFAULT '', started_at TEXT NOT NULL, finished_at TEXT
		);`); err != nil {
		t.Fatal(err)
	}
	_ = legacy.Close()

	ledger, err := OpenLedgerStore(ctx, dbPath)
	if err != nil {
		t.Fatalf("open and migrate ledger: %v", err)
	}
	defer func() { _ = ledger.Close() }()

	if err := ledger.UpsertIssue(ctx, GovernedIssue{IssueID: "iss-1", Identifier: "AP-1", Title: "Smoke", Revision: 2}); err != nil {
		t.Fatal(err)
	}
	got, err := ledger.GetIssue(ctx, "iss-1")
	if err != nil || got.Title != "Smoke" {
		t.Fatalf("get issue: %+v, %v", got, err)
	}
	if ok, err := ledger.TryClaimAutoCheck(ctx, "iss-1", 2); err != nil || !ok {
		t.Fatalf("first TryClaimAutoCheck failed: ok=%t err=%v", ok, err)
	}
	if ok, err := ledger.TryClaimAutoCheck(ctx, "iss-1", 2); err != nil || ok {
		t.Fatalf("duplicate TryClaimAutoCheck claimed twice: ok=%t err=%v", ok, err)
	}
	if err := ledger.UpsertDraft(ctx, ArtifactDraft{IssueID: "iss-1", ArtifactType: ArtifactTypePRD, Summary: "ok", Content: "# PRD", ContentHash: "h1", Source: "agent_draft"}); err != nil {
		t.Fatal(err)
	}
	if d, err := ledger.GetDraft(ctx, "iss-1", ArtifactTypePRD); err != nil || d == nil || d.Content != "# PRD" {
		t.Fatalf("get draft failed: %+v, %v", d, err)
	}
}
