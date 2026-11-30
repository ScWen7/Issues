package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func TestGateMCPServerPlanCatalogValidationAndFallback(t *testing.T) {
	srv := NewGateMCPServer("submit_plan_result", "")
	srv.PlanCatalog = &domain.PlanCatalog{
		ProjectID: "proj-test",
		SubSOPs: []domain.PlanCatalogSOPItem{
			{SOPKey: "default", Name: "默认"},
			{SOPKey: "backend", Name: "后端", TargetRepo: "backend"},
		},
		Repos: []domain.PlanCatalogRepoItem{
			{Name: "backend", Primary: true},
			{Name: "frontend"},
		},
	}

	// 1. Invalid execution_plan (unknown sopKey) -> isError=true with actionable message.
	badCall := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"submit_plan_result","arguments":{"verdict":"pass","plan_markdown":"# 方案\n\n详情","execution_plan":{"version":1,"nodes":[{"id":"n1","title":"步骤1","sopKey":"nonexistent"}]}}}}` + "\n"
	var outBuf bytes.Buffer
	if err := srv.ServeStdio(context.Background(), strings.NewReader(badCall), &outBuf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outBuf.String(), `"isError":true`) || !strings.Contains(outBuf.String(), "nonexistent") {
		t.Fatalf("expected GateMCPServer to reject invalid sopKey with isError=true, got: %s", outBuf.String())
	}

	// 2. Omitted execution_plan when PlanCatalog is configured -> synthesizes normalized default 1-node plan with primary repo!
	var submitted GateSubmission
	srv.OnSubmit = func(sub GateSubmission) error {
		submitted = sub
		return nil
	}
	okCall := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"submit_plan_result","arguments":{"verdict":"pass","plan_markdown":"# 方案概述\n完成重构"}}}` + "\n"
	outBuf.Reset()
	if err := srv.ServeStdio(context.Background(), strings.NewReader(okCall), &outBuf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outBuf.String(), `"isError":false`) {
		t.Fatalf("expected GateMCPServer accept + synthesize plan, got: %s", outBuf.String())
	}
	var payload struct {
		ExecutionPlan domain.ExecutionPlan `json:"execution_plan"`
	}
	if err := json.Unmarshal(submitted.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.ExecutionPlan.Nodes) != 1 || payload.ExecutionPlan.Nodes[0].SOPKey != "default" || payload.ExecutionPlan.Nodes[0].RepoKey != "backend" {
		t.Fatalf("unexpected synthesized execution_plan: %+v", payload.ExecutionPlan)
	}

	// 3. BuildPlanFallbackSubmission also synthesizes explicit 1-node default execution_plan.
	fb := BuildPlanFallbackSubmission("# 回退技术方案\n说明")
	var fbPayload struct {
		ExecutionPlan domain.ExecutionPlan `json:"execution_plan"`
	}
	if err := json.Unmarshal(fb.Payload, &fbPayload); err != nil {
		t.Fatal(err)
	}
	if len(fbPayload.ExecutionPlan.Nodes) != 1 || fbPayload.ExecutionPlan.Nodes[0].SOPKey != "default" {
		t.Fatalf("expected explicit 1-node fallback execution_plan, got %+v", fbPayload.ExecutionPlan)
	}
}
