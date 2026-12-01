package workflow

import (
	"strings"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func TestReviewResumePromptCarriesCurrentEvidence(t *testing.T) {
	task := domain.Task{
		Title: "权限核验", AgreementVersion: 2, BusinessSymptom: "原始业务背景",
		Agreement: domain.WorkAgreement{SpecMarkdown: "完整原始规格", ACs: []domain.AcceptanceCriterion{{ID: "AC-1", Text: "完整验收原文"}}},
	}
	node := domain.WorkflowNodeSpec{Key: "review", Kind: "review", Name: "后端审查", GateTool: "submit_review_result", PromptTemplate: "首审角色全文"}
	for _, tc := range []struct {
		mode, heading string
		wantDiff      bool
	}{
		{"inter_round", "自第 1 次审查以来的轮间 Git Diff", true},
		{"same_tree", "轮间变更（代码未变化）", false},
		{"fallback_cumulative", "本次任务累计 Git Diff", true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			in := ExecuteNodeInput{
				PlanNodeKey: "api", PlanSummary: "完整原始施工方案",
				PriorReviewAttemptNum: 1, PriorReviewIssues: []string{"[P1] 数组越权", "[P1] 日志泄露"},
				PriorReviewHeadCommit: "first:old", HeadCommit: "first:new",
				ReviewDiffMode: tc.mode, ReviewDeltaPaths: []string{"src/permission.go"},
				ChangedPaths: []string{"src/permission.go", "src/other.go"}, ReviewDiff: "- old_permission\n+ fixed_permission",
				CheckerReport:  &domain.CheckerReport{ProfileID: "current-check", Passed: true},
				PromptOverride: "新增人工要求",
			}
			prompt := buildReviewResumePrompt(task, node, in)
			for _, want := range []string{"api", "工作约定 v2", "[P1] 数组越权", "[P1] 日志泄露", "current-check", tc.heading, "新增人工要求", "prior_issues_check", "ac_coverage", "inter_round_regression", "submit_review_result"} {
				if !strings.Contains(prompt, want) {
					t.Fatalf("resume prompt lacks %q", want)
				}
			}
			for _, old := range []string{task.BusinessSymptom, task.Agreement.SpecMarkdown, task.Agreement.ACs[0].Text, node.PromptTemplate, in.PlanSummary} {
				if strings.Contains(prompt, old) {
					t.Fatalf("resume prompt repeated prior input %q", old)
				}
			}
			if strings.Contains(prompt, in.ReviewDiff) != tc.wantDiff {
				t.Fatalf("wrong diff content for %s", tc.mode)
			}
			// The full fresh-session prompt remains a complete recovery path.
			full := buildNodePrompt(task, node, "", in)
			if !strings.Contains(full, task.Agreement.SpecMarkdown) || !strings.Contains(full, in.PlanSummary) || !strings.Contains(full, tc.heading) {
				t.Fatal("fresh-session prompt lost frozen context or review evidence")
			}
		})
	}
}
