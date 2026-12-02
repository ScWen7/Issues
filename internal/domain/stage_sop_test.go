package domain

import (
	"slices"
	"strings"
	"testing"
)

func TestStageSOPStepTimeoutMinutes(t *testing.T) {
	for _, kind := range []StepKind{StepKindAgent, StepKindReview, StepKindCheck} {
		for _, minutes := range []int{-1, 0, 1, 240, 241} {
			sop := StageSOP{StageKey: StageImplement, Steps: []StepSpec{{Key: "step", Kind: kind, TimeoutMinutes: minutes, Commands: []string{"echo ok"}}}}
			err := ValidateAndNormalizeStageSOP(&sop)
			if kind != StepKindCheck && (minutes < 0 || minutes > 240) {
				if err == nil || !strings.Contains(err.Error(), `步骤 "step" 的单次尝试超时上限`) {
					t.Errorf("%s %d: %v", kind, minutes, err)
				}
				continue
			}
			want := minutes
			if kind == StepKindCheck {
				want = 0
			}
			if err != nil || sop.Steps[0].TimeoutMinutes != want {
				t.Errorf("%s %d: timeout=%d, err=%v", kind, minutes, sop.Steps[0].TimeoutMinutes, err)
			}
		}
	}
}

func TestStageSOPCatalogAndIDs(t *testing.T) {
	defaults := DefaultStageSOPs()
	var stages []StageKey
	for _, sop := range defaults {
		stages = append(stages, sop.StageKey)
		if !sop.BuiltIn || !SupportsStageSOP(sop.StageKey) || sop.EffectiveSOPKey() != SOPKeyDefault || sop.ID != DefaultStageSOPID(sop.StageKey) {
			t.Errorf("invalid catalog default for %s", sop.StageKey)
		}
		if err := ValidateAndNormalizeStageSOP(&sop); err != nil {
			t.Errorf("catalog default for %s: %v", sop.StageKey, err)
		}
	}
	if !slices.Equal(stages, []StageKey{StageClarify, StagePlan, StageImplement}) ||
		!slices.Equal(stages, SOPSupportedStages()) || DefaultStageSOP(StageAccept).ID != "" {
		t.Fatalf("unexpected catalog stages: %v", stages)
	}
	if id := ProjectStageSOPID("p", StageImplement); id != "sop-p-implement" {
		t.Fatalf("legacy default ID = %q", id)
	}
	for key, want := range map[string]string{"  ": "sop-p-implement", "default": "sop-p-implement",
		" backend ": "proj:p:stage:implement:backend", "_final_gate": "proj:p:stage:implement:_final_gate"} {
		if got := ProjectStageSOPID("p", StageImplement, key); got != want {
			t.Errorf("project ID for %q = %q; want %q", key, got, want)
		}
	}
}

func TestValidateStageSOPKey(t *testing.T) {
	maxKey := strings.Repeat("X", 48)
	for _, tt := range []struct {
		stage StageKey
		key   string
		steps []StepSpec
		want  string
	}{
		{StageClarify, "", nil, "default"}, {StagePlan, "  ", nil, "default"},
		{StageImplement, " 2-API_v1 ", nil, "2-API_v1"}, {StageImplement, maxKey, nil, maxKey},
		{StageImplement, " _final_gate ", []StepSpec{{Kind: StepKindCheck}, {Kind: StepKindReview}}, "_final_gate"},
		{StageImplement, "_final_gate", []StepSpec{{Kind: StepKindAgent}}, ""},
		{StageImplement, "_final_gate", []StepSpec{{Kind: "other"}}, ""},
		{StageImplement, "_reserved", nil, ""}, {StageImplement, "a/b", nil, ""}, {StageImplement, "a b", nil, ""},
		{StageImplement, "中文", nil, ""}, {StageImplement, maxKey + "x", nil, ""},
		{StagePlan, "backend", nil, ""}, {StageClarify, "_final_gate", nil, ""},
		{StageAccept, "default", nil, ""}, {"", "", nil, ""}, {"other", "default", nil, ""},
	} {
		key, err := ValidateStageSOPKey(tt.stage, tt.key, tt.steps)
		if (err == nil) != (tt.want != "") || key != tt.want {
			t.Errorf("stage %q, key %q = %q, %v; want %q", tt.stage, tt.key, key, err, tt.want)
		}
	}
}

func TestNormalizeStageSOPSteps(t *testing.T) {
	sop := StageSOP{StageKey: " implement ", SOPKey: " backend ", TargetRepo: " main ", Steps: []StepSpec{
		{Key: " build "}, {Key: " lint ", Kind: " check ", Commands: []string{"  ", " go vet ./... "}},
		{Key: "review", Kind: StepKindReview},
	}}
	if err := ValidateAndNormalizeStageSOP(&sop); err != nil {
		t.Fatal(err)
	}
	if sop.Name == "" || sop.StageKey != StageImplement || sop.EffectiveSOPKey() != "backend" || sop.TargetRepo != "main" {
		t.Fatal("stage and catalog key normalization failed")
	}
	first, ok := sop.StepByKey("build")
	if !ok || first.Name != "build" || first.Kind != StepKindAgent || first.GateTool != "submit_implement_result" || first.OnFail != StepOnFailBlock {
		t.Errorf("unexpected agent defaults: %+v", first)
	}
	if !slices.Equal(sop.Steps[1].Commands, []string{"go vet ./..."}) || sop.Steps[1].GateTool != "" ||
		sop.Steps[2].GateTool != "submit_review_result" || sop.Steps[2].ModelAlias != "reviewer" {
		t.Fatal("check or review defaults incorrect")
	}
	if sop.PrimaryAgentStepKey() != "build" || sop.FirstVerificationStepKey() != "lint" ||
		!slices.Equal(sop.DownstreamStepKeys("build"), []string{"lint", "review"}) {
		t.Fatal("step sequence incorrect")
	}
	for _, invalid := range []*StageSOP{nil, {StageKey: StageImplement}, {StageKey: StageAccept, Steps: []StepSpec{{Key: "do"}}},
		{StageKey: StageImplement, Steps: []StepSpec{{Key: " "}}},
		{StageKey: StageImplement, Steps: []StepSpec{{Key: "a"}, {Key: " a "}}},
		{StageKey: StageImplement, Steps: []StepSpec{{Key: "a", Kind: "other"}}},
		{StageKey: StageImplement, Steps: []StepSpec{{Key: "a", Kind: StepKindCheck, Commands: []string{" "}}}},
		{StageKey: StageImplement, Steps: []StepSpec{{Key: "a", OnFail: "ignore"}}},
	} {
		if err := ValidateAndNormalizeStageSOP(invalid); err == nil {
			t.Errorf("invalid SOP accepted: %+v", invalid)
		}
	}
}
