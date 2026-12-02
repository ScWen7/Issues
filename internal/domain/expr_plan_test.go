package domain

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
)

func TestExprEvalDepthAndNodeRefs(t *testing.T) {
	env := map[string]any{
		"n": json.Number("3"), "nan": math.NaN(), "nums": []int{1, 3},
		"nodes": map[string]any{"be": map[string]any{"status": "succeeded", "items": []any{"a", "b"}}},
	}
	for src, want := range map[string]any{
		"false && unknown_call()": false,
		"true || unknown_call()":  true,
		"n == 3 && !(nan == nan)": true,
		"any(nums, item > 2)":     true,
		"contains(nodes.be.items, 'b') && nodes.be.status == 'succeeded'": true,
	} {
		if got, err := EvalExpr(src, env); err != nil || got != want {
			t.Fatalf("EvalExpr(%q) = %v, %v; want %v", src, got, err, want)
		}
	}
	if _, err := ParseExpr(strings.Repeat("(", 65) + "1" + strings.Repeat(")", 65)); err == nil {
		t.Fatal("expected 65-layer nesting limit error")
	}
	refs, err := ExtractReferencedNodeIDs(`nodes.be.output[nodes["ui"].idx] && !any(nodes.tests.results, item.passed)`)
	if err != nil || !slices.Equal(refs, []string{"be", "tests", "ui"}) {
		t.Fatalf("ExtractReferencedNodeIDs = %v, %v", refs, err)
	}
	for _, bad := range []string{"nodes[name]", "true || missing_func()"} {
		if _, err := ExtractReferencedNodeIDs(bad); err == nil {
			t.Errorf("accepted unverifiable expr %q", bad)
		}
	}
}

func TestValidateExecutionPlanInvariants(t *testing.T) {
	cat := PlanCatalog{
		ProjectID: "proj-1",
		SubSOPs: []PlanCatalogSOPItem{
			{SOPKey: "default"}, {SOPKey: "backend", TargetRepo: "backend"}, {SOPKey: "frontend", TargetRepo: "frontend"},
		},
		Repos: []PlanCatalogRepoItem{{Name: "backend", Primary: true}, {Name: "frontend"}},
		ACIDs: []string{"AC-1", "AC-2"},
	}

	plan := ExecutionPlan{
		Nodes: []PlanNodeSpec{
			{ID: "api", Title: "API", SOPKey: "backend", ACIDs: []string{"AC-1"}},
			{ID: "ui", Title: "UI", SOPKey: "frontend"},
			{ID: "gate", Kind: PlanNodeKindCheckpoint, Needs: []string{"api"}, Checkpoint: &PlanCheckpointSpec{Prompt: "confirm"}},
			{ID: "recheck", Title: "Recheck", Needs: []string{"gate", "ui"}, Loop: &PlanLoopSpec{BackTo: "gate", Until: "nodes.recheck.pass >= 1", MaxIterations: 3}},
		},
	}
	norm, issues, err := ValidateExecutionPlan(&plan, cat)
	if err != nil {
		t.Fatalf("valid plan rejected: %v", err)
	}
	batches, err := ComputePlanBatches(norm.Nodes)
	if err != nil || batches["api"] != 0 || batches["gate"] != 1 || batches["recheck"] != 2 {
		t.Fatalf("unexpected batches: %+v err=%v", batches, err)
	}
	if len(issues) == 0 || !strings.Contains(issues[0].Message, "AC-2") {
		t.Fatalf("expected uncovered AC-2 warning, got %+v", issues)
	}

	for name, badPlan := range map[string]ExecutionPlan{
		"cycle":            {Nodes: []PlanNodeSpec{{ID: "a", Needs: []string{"b"}}, {ID: "b", Needs: []string{"a"}}}},
		"repo mismatch":    {Nodes: []PlanNodeSpec{{ID: "a", SOPKey: "backend", RepoKey: "frontend"}}},
		"non-upstream":     {Nodes: []PlanNodeSpec{{ID: "a"}, {ID: "b", When: `nodes.a.status == "succeeded"`}}},
		"reserved id":      {Nodes: []PlanNodeSpec{{ID: "_final_gate"}}},
		"unknown sopKey":   {Nodes: []PlanNodeSpec{{ID: "a", SOPKey: "missing"}}},
		"bad forEach loop": {Nodes: []PlanNodeSpec{{ID: "a", ForEach: &PlanForEachSpec{Items: []any{"1"}}}, {ID: "b", Needs: []string{"a"}, Loop: &PlanLoopSpec{BackTo: "a", Until: "true"}}}},
	} {
		if _, _, err := ValidateExecutionPlan(&badPlan, cat); err == nil {
			t.Errorf("%s should be rejected", name)
		}
	}
}
