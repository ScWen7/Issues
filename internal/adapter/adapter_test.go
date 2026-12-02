package adapter_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/adapter"
	"github.com/ScWen7/AgentPlatform/internal/adapter/github"
	"github.com/ScWen7/AgentPlatform/internal/adapter/gitlab"
)

func TestTrackerResponseLimits(t *testing.T) {
	for _, extra := range []int{0, 1} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/1") {
				const issue = `{"title":"accepted"}`
				fmt.Fprint(w, issue, strings.Repeat(" ", (8<<20)-len(issue)+extra))
				return
			}
			fmt.Fprint(w, "[]")
		}))
		for _, tracker := range []adapter.TrackerAdapter{github.Adapter{BaseURL: s.URL}, gitlab.Adapter{BaseURL: s.URL}} {
			t.Run(fmt.Sprintf("%s/extra=%d", tracker.Name(), extra), func(t *testing.T) {
				issue, err := tracker.FetchIssue(t.Context(), "team/repo#1")
				if extra == 0 && (err != nil || issue.Title != "accepted") || extra > 0 && (err == nil || !strings.Contains(err.Error(), "8 MiB")) {
					t.Fatalf("size limit: %v", err)
				}
			})
		}
		s.Close()
	}
}
