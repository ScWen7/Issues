package workflow

import (
	"context"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/harness"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

// HarnessService returns the platform's Harness Rule/Skill manager wired to Engine's store.
func (e *Engine) HarnessService() *harness.Service {
	return e.harness
}

func (e *Engine) freezeStageHarnessSnapshot(
	ctx context.Context,
	proj domain.Project,
	stageKey domain.StageKey,
	defaultSOP domain.StageSOP,
	plan *domain.ExecutionPlan,
	subSOPs map[string]domain.StageSOP,
) (*domain.HarnessSnapshot, error) {
	if e.harness == nil {
		return nil, nil
	}
	dummyAct := domain.NodeActivation{SubSOPSnapshots: subSOPs}
	return e.harness.BuildStageSnapshot(
		ctx,
		proj.ID,
		stageKey,
		defaultSOP,
		plan,
		subSOPs,
		func(spec domain.PlanNodeSpec) string {
			return effectivePlanNodeRepoKey(proj, dummyAct, spec)
		},
	)
}

func (e *Engine) resolveReplacedSlugs(ctx context.Context, replacedIDs []string) []string {
	var slugs []string
	for _, rid := range replacedIDs {
		if a, err := e.store.GetHarnessAsset(ctx, rid); err == nil && a.Slug != "" {
			slugs = append(slugs, a.Slug)
		}
	}
	return slugs
}

func (e *Engine) buildStepHarnessExecutionInput(
	ctx context.Context,
	act domain.NodeActivation,
	planNodeKey string,
	stepKey string,
	noCodeAccess bool,
) (*runtime.HarnessExecutionInput, error) {
	if e.harness == nil || act.HarnessSnapshot == nil {
		return nil, nil
	}
	stepSnap := act.HarnessSnapshot.ForStep(planNodeKey, stepKey)
	if stepSnap == nil || len(stepSnap.Items) == 0 {
		return nil, nil
	}
	loadedRules, err := e.harness.LoadStepRules(ctx, stepSnap)
	if err != nil {
		return nil, err
	}
	loadedSkills, err := e.harness.LoadStepSkills(ctx, stepSnap)
	if err != nil {
		return nil, err
	}
	if len(loadedRules) == 0 && len(loadedSkills) == 0 {
		return nil, nil
	}
	_ = noCodeAccess

	rules := make([]runtime.HarnessRuleInput, 0, len(loadedRules))
	for _, lr := range loadedRules {
		rules = append(rules, runtime.HarnessRuleInput{
			AssetID:        lr.Item.AssetID,
			VersionID:      lr.Item.VersionID,
			VersionNo:      lr.Item.VersionNo,
			Slug:           lr.Item.Slug,
			Name:           lr.Item.Name,
			ScopeProjectID: lr.Item.ScopeProjectID,
			ContentSHA256:  lr.Item.ContentSHA256,
			Body:           lr.Body,
			SourceLabels:   lr.Item.SourceLabels,
			ReplacedSlugs:  e.resolveReplacedSlugs(ctx, lr.Item.ReplacedAssetIDs),
		})
	}
	skills := make([]runtime.HarnessSkillInput, 0, len(loadedSkills))
	for _, ls := range loadedSkills {
		mode := ls.Item.Mode
		if mode != domain.HarnessModePinned {
			mode = domain.HarnessModeDefault
		}
		skills = append(skills, runtime.HarnessSkillInput{
			AssetID:        ls.Item.AssetID,
			VersionID:      ls.Item.VersionID,
			VersionNo:      ls.Item.VersionNo,
			Slug:           ls.Item.Slug,
			Name:           ls.Item.Name,
			Description:    ls.Item.Description,
			ScopeProjectID: ls.Item.ScopeProjectID,
			ContentSHA256:  ls.Item.ContentSHA256,
			Mode:           mode,
			EntryBody:      ls.EntryBody,
			Files:          ls.Bundle.Files,
			SourceLabels:   ls.Item.SourceLabels,
			ReplacedSlugs:  e.resolveReplacedSlugs(ctx, ls.Item.ReplacedAssetIDs),
		})
	}
	return &runtime.HarnessExecutionInput{
		SnapshotDigest: act.HarnessSnapshot.VersionDigest(),
		Rules:          rules,
		Skills:         skills,
	}, nil
}

func hasAttemptsForActivation(all []domain.NodeAttempt, activationID string) bool {
	for _, a := range all {
		if a.ActivationID == activationID {
			return true
		}
	}
	return false
}
