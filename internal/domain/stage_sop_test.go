package domain

import (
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
