package github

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

func TestIssueAndReceipt(t *testing.T) {
	const route = "/api/v3/repos/team/my.repo/issues/12"
	var posts atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" || r.Header.Get("Accept") != "application/vnd.github+json" {
			t.Error("missing GitHub headers")
		}
		switch {
		case r.Method == "GET" && r.URL.Path == route:
			fmt.Fprintf(w, `{"id":89,"title":"Bug","body":"Details","html_url":"http://%s/team/my.repo/issues/12"}`, r.Host)
		case r.Method == "GET" && r.URL.Path == route+"/comments":
			if r.URL.Query().Get("per_page") != "10" {
				t.Error("missing comment limit")
			}
			notes := make([]map[string]string, 11)
			for i := range notes {
				notes[i] = map[string]string{"body": fmt.Sprint(i)}
			}
			json.NewEncoder(w).Encode(notes)
		case r.Method == "POST" && r.URL.Path == route+"/comments":
			var msg struct{ Body string }
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
				t.Error(err)
			}
			for _, want := range []string{"版本: 7", "abc123", "staging-v2", "检查: 通过", "main.go", "AC-9", "verified"} {
				if !strings.Contains(msg.Body, want) {
					t.Errorf("missing %q in receipt %q", want, msg.Body)
				}
			}
			posts.Add(1)
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	a := Adapter{BaseURL: s.URL + "/api/v3/", Token: "test-token", HTTPClient: s.Client()}
	for _, input := range []string{"team/my.repo#12", s.URL + "/team/my.repo/issues/12?tab=comments#issuecomment-1"} {
		got, err := a.FetchIssue(t.Context(), input)
		if err != nil {
			t.Fatal(err)
		}
		if got.Ref.Adapter != a.Name() || got.Ref.ExternalID != "89" || got.Ref.ExternalKey != "team/my.repo#12" || got.Ref.URL == "" || got.Title != "Bug" || got.Description != "Details" || len(got.Comments) != 10 || got.Comments[9] != "9" {
			t.Fatalf("unexpected issue: %+v", got)
		}
		ref := got.Ref
		if strings.Contains(input, "://") {
			ref.ExternalKey = ""
		} else {
			ref.URL = ""
		}
		if err := a.PublishDeliveryReceipt(t.Context(), ref, domain.DeliveryReceipt{AgreementVersion: 7, HeadCommit: "abc123", VerifiableVersion: "staging-v2", CheckerPassed: true, ChangeScope: []string{"main.go"}, ACCoverage: []domain.ACVerificationItem{{ACID: "AC-9", Status: "verified"}}}); err != nil {
			t.Fatal(err)
		}
	}
	if n := posts.Load(); n != 2 {
		t.Errorf("received %d posts", n)
	}
}

func TestIssueErrors(t *testing.T) {
	a := Adapter{}
	if project, id, err := a.parseIssue("https://github.com/owner/repo/issues/123"); err != nil || project != "owner/repo" || id != "123" {
		t.Fatalf("public issue URL: %s %s %v", project, id, err)
	}
	for _, input := range []string{"team#1", "a/..#12", "a/b#0", "https://github.com/owner/repo/pull/1", "owner/repo#1/extra", "https://elsewhere.example/owner/repo/issues/1"} {
		if _, _, err := a.parseIssue(input); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
	for _, failPath := range []string{"/repos/a/b/issues/1", "/repos/a/b/issues/1/comments"} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost || r.URL.Path == failPath {
				http.Error(w, "forbidden", 403)
				return
			}
			fmt.Fprint(w, "{}")
		}))
		a.BaseURL = s.URL
		if _, err := a.FetchIssue(t.Context(), "a/b#1"); err == nil || !strings.Contains(err.Error(), "403") {
			t.Errorf("fetch error: %v", err)
		}
		if err := a.PublishDeliveryReceipt(t.Context(), domain.ExternalRef{ExternalKey: "a/b#1"}, domain.DeliveryReceipt{}); err == nil || !strings.Contains(err.Error(), "403") {
			t.Errorf("publish error: %v", err)
		}
		s.Close()
	}
}
