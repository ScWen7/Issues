package domain

import (
	"maps"
	"strings"
	"testing"
)

func TestExprEvalAndExtractRefs(t *testing.T) {
	env := map[string]any{
		"pass":      2,
		"itemIndex": 1,
		"item": map[string]any{
			"name":   "auth",
			"passed": true,
		},
		"nodes": map[string]any{
			"be": map[string]any{
				"status": "succeeded",
				"output": map[string]any{
					"verdict":  "pass",
					"findings": []any{"a", "b"},
				},
			},
			"fe": map[string]any{
				"results": []any{
					map[string]any{"passed": true, "score": 90},
					map[string]any{"passed": false, "score": 50},
				},
			},
		},
	}

	ok, err := EvalBoolExpr(`nodes.be.status == "succeeded" && length(nodes.be.output.findings) >= 2`, env)
	if err != nil || !ok {
		t.Fatalf("expected true, got ok=%v err=%v", ok, err)
	}
	ok, err = EvalBoolExpr(`any(nodes.fe.results, item.passed == false) && !all(nodes.fe.results, item.passed == true)`, env)
	if err != nil || !ok {
		t.Fatalf("expected any/all predicate true, got ok=%v err=%v", ok, err)
	}
	filtered, err := EvalExpr(`filter(nodes.fe.results, item.score > 60)`, env)
	if err != nil || len(toAnySlice(filtered)) != 1 {
		t.Fatalf("expected 1 filtered item, got %v err=%v", filtered, err)
	}
	ok, err = EvalBoolExpr(`contains(nodes.be.output.findings, "b") && nodes.missing.error == null`, env)
	if err != nil || !ok {
		t.Fatalf("expected contains + nil safe check true, got ok=%v err=%v", ok, err)
	}

	refs, err := ExtractReferencedNodeIDs(`nodes.be.output.verdict == "pass" && any(nodes["fe"].results, item.passed == true)`)
	if err != nil {
		t.Fatalf("extract refs: %v", err)
	}
	if len(refs) != 2 {
		t.Fatalf("expected 2 node refs (be, fe), got %v", refs)
	}

	rendered := RenderExprTemplate("模块 {{item.name}} 第 {{itemIndex}} 项 pass={{pass}}", env)
	if rendered != "模块 auth 第 1 项 pass=2" {
		t.Fatalf("unexpected rendered template: %q", rendered)
	}
}

func TestValidateExecutionPlanRules(t *testing.T) {
	cat := PlanCatalog{
		ProjectID:   "proj-1",
		MaxParallel: 2,
		SubSOPs: []PlanCatalogSOPItem{
			{SOPKey: "default", Name: "默认"},
			{SOPKey: "backend", Name: "后端", TargetRepo: "backend"},
			{SOPKey: "frontend", Name: "前端", TargetRepo: "frontend"},
			{SOPKey: "verify", Name: "联调"},
		},
		Repos: []PlanCatalogRepoItem{
			{Name: "backend", Primary: true},
			{Name: "frontend"},
		},
		ACIDs: []string{"AC-1", "AC-2"},
	}

	t.Run("valid multi-repo diamond + checkpoint + bounded loop + warnings", func(t *testing.T) {
		plan := ExecutionPlan{
			Summary: "前后端联调交付",
			Nodes: []PlanNodeSpec{
				{ID: "api", Title: "后端接口", SOPKey: "backend", ACIDs: []string{"AC-1"}},
				{ID: "ui", Title: "前端页面", SOPKey: "frontend"},
				{ID: "gate1", Kind: PlanNodeKindCheckpoint, Needs: []string{"api"}, Checkpoint: &PlanCheckpointSpec{Prompt: "确认接口契约"}},
				{ID: "intg", Title: "联调修复", SOPKey: "verify", Needs: []string{"gate1", "ui"}, RepoKey: "backend"},
				{ID: "recheck", Title: "复检", SOPKey: "verify", Needs: []string{"intg"}, RepoKey: "backend", Loop: &PlanLoopSpec{BackTo: "intg", Until: `nodes.recheck.output.verdict == "pass"`, MaxIterations: 3}},
			},
		}
		norm, issues, err := ValidateExecutionPlan(&plan, cat)
		if err != nil {
			t.Fatalf("expected valid plan, got err=%v", err)
		}
		if norm.Nodes[0].RepoKey != "backend" {
			t.Fatalf("expected inherited targetRepo backend, got %q", norm.Nodes[0].RepoKey)
		}
		batches, err := ComputePlanBatches(norm.Nodes)
		if err != nil || batches["api"] != 0 || batches["ui"] != 0 || batches["gate1"] != 1 || batches["intg"] != 2 || batches["recheck"] != 3 {
			t.Fatalf("unexpected batches: %+v err=%v", batches, err)
		}
		if len(issues) == 0 || !strings.Contains(issues[0].Message, "AC-2") {
			t.Fatalf("expected uncovered_ac warning for AC-2, got %+v", issues)
		}
	})

	t.Run("reject cycle", func(t *testing.T) {
		_, _, err := ValidateExecutionPlan(&ExecutionPlan{
			Nodes: []PlanNodeSpec{
				{ID: "a", Title: "A", Needs: []string{"b"}},
				{ID: "b", Title: "B", Needs: []string{"a"}},
			},
		}, cat)
		if err == nil || !strings.Contains(err.Error(), "循环依赖") {
			t.Fatalf("expected cycle error, got %v", err)
		}
	})

	t.Run("reject targetRepo mismatch & unknown sopKey & _final_gate", func(t *testing.T) {
		if _, _, err := ValidateExecutionPlan(&ExecutionPlan{
			Nodes: []PlanNodeSpec{{ID: "n1", Title: "N1", SOPKey: "backend", RepoKey: "frontend"}},
		}, cat); err == nil {
			t.Fatalf("expected targetRepo mismatch error")
		}
		if _, _, err := ValidateExecutionPlan(&ExecutionPlan{
			Nodes: []PlanNodeSpec{{ID: "n1", Title: "N1", SOPKey: "nonexistent"}},
		}, cat); err == nil {
			t.Fatalf("expected unknown sopKey error")
		}
		if _, _, err := ValidateExecutionPlan(&ExecutionPlan{
			Nodes: []PlanNodeSpec{{ID: "_final_gate", Title: "FG", SOPKey: "default"}},
		}, cat); err == nil {
			t.Fatalf("expected reserved node id error")
		}
	})

	t.Run("reject when reading sibling instead of upstream", func(t *testing.T) {
		_, _, err := ValidateExecutionPlan(&ExecutionPlan{
			Nodes: []PlanNodeSpec{
				{ID: "a", Title: "A"},
				{ID: "b", Title: "B", When: `nodes.a.status == "succeeded"`},
			},
		}, cat)
		if err == nil || !strings.Contains(err.Error(), "上游") {
			t.Fatalf("expected upstream-only when error, got %v", err)
		}
	})

	t.Run("reject forEach static cycle & loop overlapping ranges & loop+forEach", func(t *testing.T) {
		if _, _, err := ValidateExecutionPlan(&ExecutionPlan{
			Nodes: []PlanNodeSpec{
				{ID: "fe", Title: "FE", ForEach: &PlanForEachSpec{
					Items: []any{
						map[string]any{"id": "x", "after": []any{"y"}},
						map[string]any{"id": "y", "after": []any{"x"}},
					},
				}},
			},
		}, cat); err == nil {
			t.Fatalf("expected forEach static after cycle error")
		}

		if _, _, err := ValidateExecutionPlan(&ExecutionPlan{
			Nodes: []PlanNodeSpec{
				{ID: "a", Title: "A", ForEach: &PlanForEachSpec{Items: []any{"1"}}},
				{ID: "b", Title: "B", Needs: []string{"a"}, Loop: &PlanLoopSpec{BackTo: "a", Until: "nodes.b.pass >= 1"}},
			},
		}, cat); err == nil {
			t.Fatalf("expected loop+forEach conflict error")
		}

		if _, _, err := ValidateExecutionPlan(&ExecutionPlan{
			Nodes: []PlanNodeSpec{
				{ID: "a", Title: "A"},
				{ID: "b", Title: "B", Needs: []string{"a"}},
				{ID: "l1", Title: "L1", Needs: []string{"b"}, Loop: &PlanLoopSpec{BackTo: "a", Until: "nodes.l1.pass >= 1"}},
				{ID: "l2", Title: "L2", Needs: []string{"l1"}, Loop: &PlanLoopSpec{BackTo: "b", Until: "nodes.l2.pass >= 1"}},
			},
		}, cat); err == nil {
			t.Fatalf("expected overlapping loop range error")
		}
	})
}

func TestExecutionPlanAdmissionErrors(t *testing.T) {
	cat := PlanCatalog{SubSOPs: []PlanCatalogSOPItem{{SOPKey: "default"}, {SOPKey: "bad/key"}}}
	prompt := &PlanCheckpointSpec{Prompt: "review"}
	items := &PlanForEachSpec{Items: []any{"a"}}
	loop := &PlanLoopSpec{BackTo: "b", Until: "true"}
	for _, tt := range []struct {
		name    string
		node    PlanNodeSpec
		message string
	}{
		{"duplicate normalized ID", PlanNodeSpec{ID: " a "}, "重复"},
		{"invalid ID", PlanNodeSpec{ID: "-bad"}, "不合法"},
		{"overlong ID", PlanNodeSpec{ID: strings.Repeat("a", 49)}, "不合法"},
		{"self dependency", PlanNodeSpec{Needs: []string{" b "}}, "自身"},
		{"unknown dependency", PlanNodeSpec{Needs: []string{"missing"}}, "不存在"},
		{"unknown kind", PlanNodeSpec{Kind: "unknown"}, "kind"},
		{"invalid catalog slug", PlanNodeSpec{SOPKey: "bad/key"}, "sopKey"},
		{"reserved SOP", PlanNodeSpec{SOPKey: SOPKeyFinalGate}, "保留"},
		{"when syntax", PlanNodeSpec{When: "a &&"}, "when"},
		{"unknown call in skipped branch", PlanNodeSpec{When: "true || unknown_call()"}, "不支持的函数"},
		{"dynamic node read", PlanNodeSpec{When: "nodes[nodes.a.output.key].status", Needs: []string{"a"}}, "索引"},
		{"checkpoint missing kind", PlanNodeSpec{Checkpoint: prompt}, "kind"},
		{"checkpoint missing prompt", PlanNodeSpec{Kind: PlanNodeKindCheckpoint, Checkpoint: &PlanCheckpointSpec{Prompt: "  "}}, "prompt"},
		{"checkpoint with iteration", PlanNodeSpec{Kind: PlanNodeKindCheckpoint, Checkpoint: prompt, ForEach: items}, "forEach"},
		{"checkpoint with loop", PlanNodeSpec{Kind: PlanNodeKindCheckpoint, Checkpoint: prompt, Loop: loop}, "loop"},
		{"both iterations", PlanNodeSpec{ForEach: items, Loop: loop}, "同时"},
		{"no items source", PlanNodeSpec{ForEach: &PlanForEachSpec{}}, "二选一"},
		{"two items sources", PlanNodeSpec{ForEach: &PlanForEachSpec{Items: []any{0}, ItemsExpr: "nodes.a.output"}}, "二选一"},
		{"items syntax", PlanNodeSpec{ForEach: &PlanForEachSpec{ItemsExpr: "nodes.a["}}, "itemsExpr"},
		{"items reference to sibling", PlanNodeSpec{ForEach: &PlanForEachSpec{ItemsExpr: "nodes.a.output"}}, "上游"},
		{"items overflow", PlanNodeSpec{ForEach: &PlanForEachSpec{Items: make([]any, 21)}}, "20"},
		{"after unknown", PlanNodeSpec{ForEach: &PlanForEachSpec{Items: []any{map[string]any{"id": "x", "after": []string{"y"}}}}}, "不存在"},
		{"after malformed", PlanNodeSpec{ForEach: &PlanForEachSpec{Items: []any{map[string]any{"id": "x", "after": "y"}}}}, "字符串数组"},
		{"after truncated", PlanNodeSpec{ForEach: &PlanForEachSpec{MaxItems: 1, Items: []any{
			map[string]any{"id": "x", "after": []string{"y"}}, map[string]any{"id": "y"},
		}}}, "maxItems"},
		{"loop without target", PlanNodeSpec{Loop: &PlanLoopSpec{Until: "true"}}, "backTo"},
		{"loop target sibling", PlanNodeSpec{Loop: &PlanLoopSpec{BackTo: "a", Until: "true"}}, "上游"},
		{"loop missing until", PlanNodeSpec{Loop: &PlanLoopSpec{BackTo: "b", Until: " "}}, "终止条件"},
		{"loop until syntax", PlanNodeSpec{Loop: &PlanLoopSpec{BackTo: "b", Until: "a ||"}}, "until"},
		{"loop until sibling", PlanNodeSpec{Loop: &PlanLoopSpec{BackTo: "b", Until: "nodes.a.output"}}, "上游"},
		{"loop underflow", PlanNodeSpec{Loop: &PlanLoopSpec{BackTo: "b", Until: "true", MaxIterations: -1}}, "1..10"},
		{"loop overflow", PlanNodeSpec{Loop: &PlanLoopSpec{BackTo: "b", Until: "true", MaxIterations: 11}}, "1..10"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n := tt.node
			if n.ID == "" {
				n.ID = "b"
			}
			n.Title = "work"
			plan := ExecutionPlan{Nodes: []PlanNodeSpec{{ID: "a", Title: "root"}, n}}
			if _, _, err := ValidateExecutionPlan(&plan, cat); err == nil || !strings.Contains(err.Error(), tt.message) {
				t.Fatalf("wanted %q diagnostic, got %v", tt.message, err)
			}
		})
	}
}

func TestExecutionPlanValidTopologies(t *testing.T) {
	cat := PlanCatalog{SubSOPs: []PlanCatalogSOPItem{{SOPKey: ""}}}
	for rounds, want := range map[int]int{0: 3, 1: 1, 10: 10} {
		plan := ExecutionPlan{Nodes: []PlanNodeSpec{
			{ID: "review", Title: "check", Needs: []string{" expand ", "expand", ""}, When: `nodes.root.status == "succeeded"`,
				Loop: &PlanLoopSpec{BackTo: " review ", Until: " nodes.review.pass >= 1 ", MaxIterations: rounds}},
			{ID: "other", Title: "independent"},
			{ID: "root", Title: "collect"},
			{ID: "expand", Title: "expand", Needs: []string{"root"}, ForEach: &PlanForEachSpec{ItemsExpr: `nodes["root"].output.items`}},
		}}
		norm, _, err := ValidateExecutionPlan(&plan, cat)
		if err != nil {
			t.Fatal(err)
		}
		got, err := ComputePlanBatches(norm.Nodes)
		if err != nil || !maps.Equal(got, map[string]int{"root": 0, "other": 0, "expand": 1, "review": 2}) {
			t.Fatalf("batches = %v, %v", got, err)
		}
		node := norm.Nodes[0]
		if len(node.Needs) != 1 || node.Needs[0] != "expand" || node.Loop.MaxIterations != want ||
			node.Loop.BackTo != "review" || norm.Nodes[3].ForEach.MaxItems != 20 || plan.Nodes[0].Loop.MaxIterations != rounds {
			t.Fatalf("wrong defaults or input changed: rounds=%d, node=%+v", rounds, node)
		}
	}
	plan := ExecutionPlan{Nodes: []PlanNodeSpec{{ID: "jobs", Title: "run", ForEach: &PlanForEachSpec{MaxItems: 2, Items: []any{
		map[string]any{"id": "second", "after": []string{"first"}}, map[string]any{"id": "first"}, "discarded",
	}}}}}
	if _, _, err := ValidateExecutionPlan(&plan, cat); err != nil {
		t.Fatalf("valid bounded item DAG: %v", err)
	}
}
