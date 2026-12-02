package gitlab

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func TestIssueAndMergeRequest(t *testing.T) {
	for _, tc := range []struct{ input, key, kind string }{
		{"org/sub/proj#23", "org/sub/proj#23", "issues"},
		{"/git/org/sub/proj/-/issues/23", "org/sub/proj#23", "issues"},
		{"/git/org/sub/proj/issues/23", "org/sub/proj#23", "issues"},
		{"/git/org/sub/proj/-/merge_requests/23#note_1", "org/sub/proj!23", "merge_requests"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			route := "/git/api/v4/projects/org%2Fsub%2Fproj/" + tc.kind + "/23"
			var posted atomic.Bool
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("PRIVATE-TOKEN") != "test-token" {
					t.Error("missing PRIVATE-TOKEN")
				}
				switch {
				case r.Method == "GET" && r.URL.EscapedPath() == route:
					fmt.Fprintf(w, `{"id":401,"title":"Title","description":"Body","web_url":"http://%s/git/org/sub/proj/-/%s/23"}`, r.Host, tc.kind)
				case r.Method == "GET" && r.URL.EscapedPath() == route+"/notes":
					if r.URL.Query().Get("per_page") != "10" || r.URL.Query().Get("sort") != "asc" {
						t.Error("wrong notes query")
					}
					fmt.Fprint(w, `[{"body":"one"},{"body":"two"}]`)
				case r.Method == "POST" && r.URL.EscapedPath() == route+"/notes":
					var msg struct{ Body string }
					if err := json.NewDecoder(r.Body).Decode(&msg); err != nil || !strings.Contains(msg.Body, "检查: 未通过") || !strings.Contains(msg.Body, "abcde") {
						t.Errorf("receipt %q: %v", msg.Body, err)
					}
					posted.Store(true)
					w.WriteHeader(201)
				default:
					http.NotFound(w, r)
				}
			}))
			defer s.Close()
			a := Adapter{BaseURL: s.URL + "/git", Token: "test-token", HTTPClient: s.Client()}
			input := tc.input
			if strings.HasPrefix(input, "/") {
				input = s.URL + input
			}
			got, err := a.FetchIssue(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			if got.Ref.Adapter != a.Name() || got.Ref.ExternalID != "401" || got.Ref.ExternalKey != tc.key || got.Title != "Title" || got.Description != "Body" || strings.Join(got.Comments, ",") != "one,two" {
				t.Fatalf("unexpected result: %+v", got)
			}
			if tc.kind == "merge_requests" {
				got.Ref.URL = ""
			}
			if err := a.PublishDeliveryReceipt(t.Context(), got.Ref, domain.DeliveryReceipt{VerifiableVersion: "abcde"}); err != nil || !posted.Load() {
				t.Fatalf("publish: %v", err)
			}
		})
	}
}

func TestResourceErrors(t *testing.T) {
	a := Adapter{}
	for _, key := range []string{"project#23", "org/proj#0", "org/../proj#23", "https://gitlab.com/group/proj/pipelines/23", "file://gitlab.com/group/proj/issues/23", "https://elsewhere.example/group/proj/issues/23"} {
		if _, _, err := a.resource(key); err == nil {
			t.Errorf("accepted %q", key)
		}
	}
	for _, failNotes := range []bool{false, true} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost || strings.HasSuffix(r.URL.Path, "/notes") == failNotes {
				http.Error(w, "unavailable", 503)
				return
			}
			fmt.Fprint(w, "{}")
		}))
		a.BaseURL = s.URL
		ref := domain.ExternalRef{URL: s.URL + "/org/proj/-/merge_requests/23"}
		if _, err := a.FetchIssue(t.Context(), ref.URL); err == nil || !strings.Contains(err.Error(), "503") {
			t.Errorf("fetch: %v", err)
		}
		if err := a.PublishDeliveryReceipt(t.Context(), ref, domain.DeliveryReceipt{}); err == nil || !strings.Contains(err.Error(), "503") {
			t.Errorf("publish: %v", err)
		}
		s.Close()
	}
}
