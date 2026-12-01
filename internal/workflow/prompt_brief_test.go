package workflow

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func TestWorkPackageBriefPromptCompression(t *testing.T) {
	task := domain.Task{
		Title: "跨仓对账单导出", AgreementVersion: 4,
		Agreement: domain.WorkAgreement{
			Summary:      "让财务按账期导出多门店的对账明细。",
			SpecMarkdown: "# 对账需求\n" + strings.Repeat("财务选择账期与门店后导出对账明细，历史账期沿用已确认的结算口径。\n", 76),
			Decisions:    []domain.DecisionRecord{{Prompt: "按哪个时区结账", Answer: "北京时间"}},
		},
	}
	for i := 1; i <= 12; i++ {
		task.Agreement.ACs = append(task.Agreement.ACs, domain.AcceptanceCriterion{
			ID: fmt.Sprintf("AC%d", i), Text: fmt.Sprintf("验收场景 %02d 的对账金额与台账一致。", i),
			Source: "original", Confirmed: true, UpdatedInVersion: 4,
		})
	}
	nodes := []domain.PlanNodeSpec{
		{ID: "schema", Title: "冻结账单格式", RepoKey: "contracts", Objective: "确认账单契约"},
		{ID: "doc", Title: "财务操作手册", RepoKey: "docs", Objective: "补充导出说明", Needs: []string{"schema"}},
		{ID: "api", Title: "对账导出接口", RepoKey: "backend", Objective: "实现导出接口", Needs: []string{"schema"}, ACIDs: []string{"AC1", "AC2"}},
	}
	plan := "# 跨仓施工方案\n" + strings.Repeat("contracts 冻结账单列定义，backend 接入按账期聚合的分页查询，docs 同步财务操作说明与样例。\n", 185)
	for _, spec := range nodes[1:] {
		for _, kind := range []string{"implement", "review"} {
			t.Run(spec.ID+"/"+kind, func(t *testing.T) {
				node := domain.WorkflowNodeSpec{Key: kind, Name: kind, Kind: kind, PromptTemplate: "遵循账期约定。"}
				in := ExecuteNodeInput{
					PlanNodeSpec: &spec, PlanNodeKey: spec.ID, PlanNodeCount: len(nodes), PlanSummary: plan,
					ItemPayloadJSON: `{"period":"2026-11"}`, UpstreamOutputs: map[string]map[string]any{"schema": {"artifact": "ledger-v2.json"}},
					PromptOverride: "保持历史账期兼容。", ReviewDiff: "+exportLedger()",
				}
				brief, parts := buildNodePromptWithBreakdown(task, node, "", in)
				in.PlanNodeCount = 1 // Same short objective and payload, legacy full-context path.
				full, old := buildNodePromptWithBreakdown(task, node, "", in)
				total, oldTotal := utf8.RuneCountInString(brief), utf8.RuneCountInString(full)
				taskReduction := 100 * (1 - float64(parts.TaskContextChars)/float64(old.TaskContextChars))
				totalReduction := 100 * (1 - float64(total)/float64(oldTotal))
				t.Logf("task context %d -> %d (%.2f%%), total %d -> %d (%.2f%%)", old.TaskContextChars, parts.TaskContextChars, taskReduction, oldTotal, total, totalReduction)
				if taskReduction < 65 || totalReduction < 65 {
					t.Fatal("expected at least 65% reduction for both measures")
				}
				if total != parts.TaskContextChars+parts.ReviewEvidenceChars+parts.StageDisciplineChars ||
					parts.ReviewEvidenceChars != old.ReviewEvidenceChars || parts.StageDisciplineChars != old.StageDisciplineChars ||
					(kind == "review") != (parts.ReviewEvidenceChars > 0) {
					t.Fatalf("incorrect prompt breakdown: %+v, baseline %+v", parts, old)
				}
				for _, want := range []string{"## 当前工作包简报", task.Agreement.Summary, spec.Title, spec.Objective, spec.RepoKey, "前置依赖：schema", "ledger-v2.json", in.ItemPayloadJSON, "按哪个时区结账 → **北京时间**", "read_task_context(", knowledgeToolGuidance, node.PromptTemplate, in.PromptOverride} {
					if !strings.Contains(brief, want) {
						t.Errorf("brief missing %q", want)
					}
				}
				for _, section := range []string{plan, task.Agreement.SpecMarkdown} {
					if strings.Contains(brief, section) || !strings.Contains(full, section) || strings.Contains(brief, strings.Split(section, "\n")[1]) {
						t.Error("unexpected spec or plan injection")
					}
				}
				if strings.Contains(brief, "本工作包未单独绑定业务验收标准（AC）") != (spec.ID == "doc") {
					t.Error("wrong message for unassigned ACs")
				}
				for i, ac := range task.Agreement.ACs {
					want := spec.ID == "api" && i < 2
					if strings.Contains(brief, "["+ac.ID+"]") != want || strings.Contains(brief, ac.Text) != want || !strings.Contains(full, ac.Text) {
						t.Errorf("wrong AC coverage for %s", ac.ID)
					}
				}
			})
		}
	}

	for _, tc := range []struct {
		key, sop string
		count    int
	}{
		{domain.SOPKeyFinalGate, "default", 3}, {"integration", domain.SOPKeyFinalGate, 3}, {"api", "default", 1},
	} {
		spec := nodes[2]
		spec.SOPKey = tc.sop
		in := ExecuteNodeInput{PlanNodeSpec: &spec, PlanNodeKey: tc.key, PlanSummary: plan, PlanNodeCount: tc.count}
		prompt := buildNodePrompt(task, domain.WorkflowNodeSpec{Kind: "review"}, "", in)
		for _, want := range []string{plan, task.Agreement.SpecMarkdown, task.Agreement.ACs[11].Text} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("full review context missing for %s (%s)", tc.key, tc.sop)
			}
		}
	}
}

func TestWorkPackageBriefSinglePackageThresholdAndSummary(t *testing.T) {
	task := domain.Task{BusinessSymptom: "业务原始目标", Agreement: domain.WorkAgreement{
		SpecMarkdown: "\n# 任务\n\n## 目标\n" + strings.Repeat("甲", 220),
		ACs:          []domain.AcceptanceCriterion{{ID: "AC1", Text: "验收场景"}},
	}}
	node := domain.WorkflowNodeSpec{Kind: "implement"}
	spec := domain.PlanNodeSpec{Objective: strings.Repeat("乙", 20)}
	in := ExecuteNodeInput{PlanNodeCount: 1, PlanNodeSpec: &spec}
	if shouldUseWorkPackageBrief(task, node, in) {
		t.Fatal("single package requires AC ownership or dependencies when there are ACs")
	}
	spec.Needs = []string{"schema"}
	if !shouldUseWorkPackageBrief(task, node, in) {
		t.Fatal("20-rune objective with dependencies should enable brief")
	}
	spec.Needs = nil
	spec.ACIDs = []string{"AC-missing"}
	prompt := buildNodePrompt(task, node, "", in)
	if !strings.Contains(prompt, strings.Repeat("甲", 199)+"…") || strings.Contains(prompt, strings.Repeat("甲", 201)) || !strings.Contains(prompt, "[AC-missing]") {
		t.Fatal("expected clipped first non-heading spec line and explicit unmatched AC")
	}
	task.Agreement.SpecMarkdown = "# 仅标题"
	if !strings.Contains(buildNodePrompt(task, node, "", in), task.BusinessSymptom) {
		t.Fatal("missing business symptom fallback")
	}
	spec.Objective = " " + strings.Repeat("乙", 19) + " "
	if shouldUseWorkPackageBrief(task, node, in) {
		t.Fatal("19-rune objective should keep full context")
	}
}

func TestWorkPackageBriefIncludesStructuredRequirements(t *testing.T) {
	task := domain.Task{Title: "跨仓对账单导出", Agreement: domain.WorkAgreement{
		UserStories: []string{"财务按账期下载明细", "店长核对本门店金额"},
		Scope:       []string{"账期筛选", "对账单导出"},
		OutOfScope:  []string{"历史账单重算"},
	}}
	spec := domain.PlanNodeSpec{ID: "api", Objective: "实现导出接口"}
	in := ExecuteNodeInput{PlanNodeKey: spec.ID, PlanNodeSpec: &spec, PlanNodeCount: 2}
	for _, kind := range []string{"implement", "review"} {
		t.Run(kind, func(t *testing.T) {
			prompt := buildNodePrompt(task, domain.WorkflowNodeSpec{Kind: kind}, "", in)
			for _, want := range []string{
				"## 当前工作包简报", "## 用户故事",
				"- 财务按账期下载明细", "- 店长核对本门店金额",
				"## 功能边界", "- 做：账期筛选", "- 做：对账单导出", "- 不做：历史账单重算",
			} {
				if !strings.Contains(prompt, want) {
					t.Errorf("brief missing %q", want)
				}
			}
		})
	}
}
