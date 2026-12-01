package workflow

import (
	"slices"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func TestMergeRepoCheckerReportsPreservesFileAndFindingOrigins(t *testing.T) {
	warn := domain.DiffFinding{RuleID: "rule", File: "main.go", Line: 9, Severity: domain.DiffSeverityWarn}
	other := warn
	other.Line = 10
	first := domain.CheckerReport{Passed: false, ChangedFiles: []string{"main.go"}, DiffFindings: []domain.DiffFinding{warn}}
	second := domain.CheckerReport{Passed: true, ChangedFiles: []string{"main.go", "go.mod"}, DiffFindings: []domain.DiffFinding{warn, other}}
	api := mergeCheckerReports(&first, second)
	if api.Passed || !slices.Equal(api.ChangedFiles, second.ChangedFiles) || !slices.Equal(api.DiffFindings, second.DiffFindings) {
		t.Fatalf("lossy single-repository merge: %+v", api)
	}
	reports := map[string]*domain.CheckerReport{"api": api, "worker": &first}
	all := mergeRepoCheckerReports(reports)
	if !slices.Equal(all.ChangedFiles, []string{"api:main.go", "api:go.mod", "worker:main.go"}) ||
		!slices.Equal(all.RepoChangedFiles["api"], api.ChangedFiles) ||
		!slices.Equal(all.RepoChangedFiles["worker"], first.ChangedFiles) {
		t.Fatalf("incorrect file origins: %+v", all)
	}
	if len(all.DiffFindings) != 3 || all.DiffFindings[0].File != "api:main.go" || all.DiffFindings[2].File != "worker:main.go" {
		t.Fatalf("incorrect finding origins: %+v", all.DiffFindings)
	}
	single := mergeRepoCheckerReports(map[string]*domain.CheckerReport{"api": api})
	if !slices.Equal(single.ChangedFiles, second.ChangedFiles) || single.DiffFindings[0].File != "main.go" {
		t.Fatalf("single-repository paths must remain relative: %+v", single)
	}
}
