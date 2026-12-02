package domain

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRunnerTokenAndPublicURL(t *testing.T) {
	for raw, want := range map[string]string{
		" HTTPS://team.example/ ":     "https://team.example",
		"http://localhost:8080":       "http://localhost:8080",
		"https://[2001:db8::1]:8443/": "https://[2001:db8::1]:8443",
	} {
		u, err := ParsePublicBaseURL(raw)
		if err != nil || u.String() != want {
			t.Errorf("origin %q = %v, %v; want %q", raw, u, err, want)
		}
	}
	for _, raw := range []string{"", "team.example", "ftp://team.example", "https://user@team.example", "https://team.example/path", "https://team.example:0"} {
		if u, err := ParsePublicBaseURL(raw); err == nil || u != nil {
			t.Errorf("invalid origin %q accepted", raw)
		}
	}

	raw, tok, err := NewRunnerToken("user", "dev")
	if err != nil || !strings.HasPrefix(raw, "aprun_") || tok.TokenPrefix != raw[:10] || tok.TokenSHA256 == "" || tok.UserID != "user" {
		t.Fatalf("invalid token: %+v err=%v", tok, err)
	}
	if _, _, err := NewRunnerToken("", ""); err == nil {
		t.Fatal("issued token without owner")
	}
}

func TestProjectRunnerPathsAndReceiptCommitBinding(t *testing.T) {
	project := Project{
		ID: "demo", RepoPath: "/center/api",
		Repos: []ProjectRepo{
			{Name: "web", Path: "/center/web"},
			{Name: "api", Path: "/center/api", Primary: true},
		},
	}
	got := project.WithRunnerPaths(map[string]string{"web": "/runner/web", "demo:api": "/runner/api"})
	if got.RepoPath != "/runner/api" || got.Repos[0].Path != "/runner/web" || project.RepoPath != "/center/api" {
		t.Fatalf("runner path mapping failed: got=%+v orig=%+v", got, project)
	}

	receipt := DeliveryReceipt{
		RepoSnapshots:      map[string]string{"web": "old:ui", "api": "old:backend"},
		CheckerResultsJSON: `{"commitChecks":[{"step":"build","repoKey":"api","commit":"old"}]}`,
	}
	if stale, reason := receipt.EvaluateRepoSnapshotsStale(map[string]string{"web": "new:ui", "api": "old:backend"}); stale {
		t.Fatalf("unbound repo drift should not stale commitCheck: %s", reason)
	}
	if stale, _ := receipt.EvaluateRepoSnapshotsStale(map[string]string{"web": "new:ui", "api": "new:backend"}); !stale {
		t.Fatal("expected bound commit drift to mark receipt stale")
	}
}

func TestStageSOPValidation(t *testing.T) {
	sop := StageSOP{
		StageKey: " implement ", SOPKey: " backend ", TargetRepo: " main ",
		Steps: []StepSpec{
			{Key: "build"},
			{Key: "lint", Kind: StepKindCheck, TimeoutMinutes: 30, Commands: []string{" go test ./... "}},
			{Key: "review", Kind: StepKindReview, TimeoutMinutes: 15},
		},
	}
	if err := ValidateAndNormalizeStageSOP(&sop); err != nil {
		t.Fatal(err)
	}
	if sop.Steps[0].GateTool != "submit_implement_result" || sop.Steps[1].TimeoutMinutes != 0 ||
		sop.Steps[2].GateTool != "submit_review_result" || !slices.Equal(sop.Steps[1].Commands, []string{"go test ./..."}) {
		t.Fatalf("unexpected SOP normalization: %+v", sop.Steps)
	}
	if _, err := ValidateStageSOPKey(StageImplement, "_final_gate", []StepSpec{{Kind: StepKindAgent}}); err == nil {
		t.Fatal("expected _final_gate to reject agent steps")
	}
	if err := ValidateAndNormalizeStageSOP(&StageSOP{StageKey: StageImplement, Steps: []StepSpec{{Key: "s", Kind: StepKindAgent, TimeoutMinutes: 241}}}); err == nil {
		t.Fatal("expected out-of-range timeout to fail")
	}
}

func TestAgentAndHarnessBundleInvariants(t *testing.T) {
	ro := Agent{Name: "reviewer", ModelAlias: "reviewer", SandboxMode: "read-only"}
	spec := ro.ApplyToModelSpec(ModelSpec{Provider: "codebuddy", Model: "m", PermissionMode: "acceptEdits"})
	if spec.SandboxMode != "read-only" || spec.PermissionMode != "" {
		t.Fatalf("read-only sandbox did not clear permissionMode: %+v", spec)
	}

	b1 := HarnessBundle{Files: []HarnessFile{
		{Path: "scripts/check.sh", Content: "#!/bin/sh\n", Executable: true},
		{Path: "SKILL.md", Content: "---\nname: Audit\n---\n# Body\n"},
	}}
	b2 := HarnessBundle{Files: []HarnessFile{
		{Path: "./SKILL.md", Content: b1.Files[1].Content},
		{Path: "scripts\\check.sh", Content: b1.Files[0].Content, Executable: true},
	}}
	c1, sha1, err := CanonicalizeHarnessBundle(HarnessKindSkill, b1)
	if err != nil {
		t.Fatal(err)
	}
	if _, sha2, err := CanonicalizeHarnessBundle(HarnessKindSkill, b2); err != nil || sha1 != sha2 || c1.Files[0].Path != "SKILL.md" {
		t.Fatalf("expected deterministic bundle canonicalization: %v %s vs %s", err, sha1, sha2)
	}
	for _, bad := range []string{"/etc/passwd", "../secret.md"} {
		if _, err := NormalizeHarnessRelPath(bad); err == nil {
			t.Fatalf("bad path %q accepted", bad)
		}
	}

	snap := HarnessSnapshot{
		FrozenAt: time.Now().UTC(),
		Steps: map[string]HarnessStepSnapshot{
			"impl:code": {PlanNodeKey: "impl", StepKey: "code", Items: []HarnessResolvedItem{{Kind: HarnessKindRule, VersionID: "r1"}}},
		},
	}
	if got := snap.ForStep("impl[0]", "code"); got == nil || got.PlanNodeKey != "impl[0]" || len(got.Items) != 1 {
		t.Fatalf("forEach parent snapshot fallback failed: %+v", got)
	}
}
