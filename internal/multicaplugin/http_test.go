package multicaplugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
)

func TestHookBodyAndInput(t *testing.T) {
	key, _ := signTestHook("", nil)
	h := NewHookHandler(NewService(nil, nil, nil, NewMulticaClient("", Credentials{SigningSecret: key}), Config{}))
	const limit = 2 << 20
	for _, tc := range []struct {
		name, route, body string
		status            int
	}{
		{"body at limit", "unknown", "{}" + strings.Repeat(" ", limit-2), 404},
		{"oversized", "unknown", "{}" + strings.Repeat(" ", limit-1), 413},
		{"malformed envelope", "unknown", "{\"input\":{", 400},
		{"input must be an object", "unknown", "{\"input\":[]}", 400},
		{"typed draft field", "submit_draft", "{\"input\":{\"summary\":2,\"issue_id\":\"test\"}}", 400},
		{"null input", "unknown", "{\"input\":null}", 404},
		{"omitted input", "unknown", "{}", 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/hooks/"+tc.route, strings.NewReader(tc.body))
			timestamp := strconv.FormatInt(time.Now().Unix(), 10)
			_, sig := signTestHook(timestamp, []byte(tc.body))
			r.Header.Set("X-Multica-Timestamp", timestamp)
			r.Header.Set("X-Multica-Signature", sig)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Errorf("got %d %s", w.Code, w.Body.String())
			}
		})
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
	const valid = "{\"requireReceiptForDone\":true}"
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

func TestAdminKnowledgeAdoptionAndExpiry(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)
	k := knowledge.NewService(store)
	h := NewAdminAPIHandler(NewService(nil, k, store, nil, Config{}), store)
	req := func(method, path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		if w.Code != status {
			t.Fatalf("%s %s returned %d %s", method, path, w.Code, w.Body.String())
		}
		return w
	}
	candidate, err := k.CreateItem(ctx, domain.KnowledgeItem{SourceType: "distill", Kind: domain.KnowledgeKindPitfall, Title: "Candidate", Content: "Evidence"})
	if err != nil {
		t.Fatal(err)
	}
	req("POST", "/api/knowledge/missing/adopt", 404)
	req("POST", "/api/knowledge/"+candidate.ID+"/adopt", 200)
	req("POST", "/api/knowledge/"+candidate.ID+"/adopt", 409)
	now := time.Now()
	expired := now.Add(-time.Hour)
	var ids []string
	for _, project := range []string{"p1", "p2"} {
		if err := store.CreateProject(ctx, domain.Project{ID: project, Name: project, RepoPath: "/tmp/" + project, DefaultWorkflowID: domain.TemplateIDStandardDelivery, DefaultModelAlias: "fast", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
		item, err := k.CreateItem(ctx, domain.KnowledgeItem{ProjectID: project, Kind: domain.KnowledgeKindPitfall, Title: project, Content: "Expired"})
		if err != nil {
			t.Fatal(err)
		}
		item.ExpiresAt = &expired
		if err := store.UpdateKnowledgeItem(ctx, item); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, item.ID)
	}
	w := req("GET", "/api/knowledge?projectId=p1", 200)
	var list struct{ Items []domain.KnowledgeItem }
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, item := range list.Items {
		if item.ID == ids[0] {
			seen = item.Status == domain.KnowledgeStatusNeedsReview
		}
		if item.ID == ids[1] {
			t.Fatal("other project listed")
		}
	}
	if !seen {
		t.Fatal("response omitted refreshed item")
	}
	for i, status := range []domain.KnowledgeStatus{domain.KnowledgeStatusNeedsReview, domain.KnowledgeStatusActive} {
		item, err := store.GetKnowledgeItem(ctx, ids[i])
		if err != nil || item.Status != status {
			t.Fatalf("project %d state = %s, %v", i+1, item.Status, err)
		}
	}
}

type adoptionErrorStore struct {
	repo.Store
	err error
}

func (s adoptionErrorStore) WithTransaction(context.Context, func(repo.Store) error) error {
	return s.err
}

func TestAdminAdoptionErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{knowledge.ErrNotAccessible, 400}, {knowledge.ErrInvalid, 400}, {errors.New("database failure"), 500},
	} {
		store := adoptionErrorStore{err: fmt.Errorf("private connection details: %w", tc.err)}
		h := NewAdminAPIHandler(NewService(nil, knowledge.NewService(store), store, nil, Config{}), store)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/api/knowledge/test/adopt", nil))
		if w.Code != tc.status || strings.Contains(w.Body.String(), "private") {
			t.Errorf("unexpected response: %d %s", w.Code, w.Body.String())
		}
	}
}
