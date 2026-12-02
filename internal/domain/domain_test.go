package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestRepoSnapshotsFailClosed(t *testing.T) {
	receipt := DeliveryReceipt{RepoSnapshots: map[string]string{"primary": "p", "secondary": "s"}}
	for _, current := range []map[string]string{
		{"primary": "p"},
		{"primary": "p", "secondary": ""},
		{"primary": "p", "secondary": "changed"},
	} {
		stale, reason := receipt.EvaluateRepoSnapshotsStale(current)
		if !stale || !strings.Contains(reason, "secondary") {
			t.Fatalf("snapshot %v: stale=%v reason=%s", current, stale, reason)
		}
	}
	if stale, reason := receipt.EvaluateRepoSnapshotsStale(map[string]string{"primary": "p", "secondary": "s"}); stale {
		t.Fatalf("fresh snapshot: %s", reason)
	}
	if stale, reason := (DeliveryReceipt{RepoSnapshots: map[string]string{"legacy": ""}}).EvaluateRepoSnapshotsStale(nil); stale {
		t.Fatalf("legacy empty snapshot: %s", reason)
	}
}

func TestReceiptBindsOnlyConfiguredRepositoryToCommit(t *testing.T) {
	receipt := DeliveryReceipt{
		RepoSnapshots:      map[string]string{"web": "old:ui", "api": "old:backend"},
		CheckerResultsJSON: `{"commitChecks":[{"step":"version build","repoKey":"api","commit":"old"}]}`,
	}
	live := map[string]string{"web": "new:ui", "api": "old:backend"}
	if stale, reason := receipt.EvaluateRepoSnapshotsStale(live); stale {
		t.Fatal(reason)
	}
	live["api"] = "new:backend"
	if stale, reason := receipt.EvaluateRepoSnapshotsStale(live); !stale || !strings.Contains(reason, "version build") {
		t.Fatal(reason)
	}
}

func TestProjectWithRunnerPaths(t *testing.T) {
	project := Project{ID: "demo", RepoPath: "/center"}
	for _, key := range []string{"demo", "demo:default", "demo:primary", "default", "primary"} {
		t.Run(key, func(t *testing.T) {
			got := project.WithRunnerPaths(map[string]string{key: "/runner"})
			if got.RepoPath != "/runner" || got.Repos != nil || project.RepoPath != "/center" {
				t.Fatalf("single repo mapping: original %v, mapped %v", project, got)
			}
		})
	}
	if got := project.WithRunnerPaths(map[string]string{"other": "/other"}); got.RepoPath != project.RepoPath {
		t.Fatalf("unmapped path changed to %q", got.RepoPath)
	}
	project.Repos = []ProjectRepo{
		{Name: "web", Path: "/center/web"},
		{Name: "api", Path: "/center/api", Primary: true},
	}
	for _, tc := range []struct {
		name           string
		paths          map[string]string
		root, web, api string
	}{
		{"all", map[string]string{"web": "/runner/web", "api": "/ignored", "demo:api": "/runner/api"}, "/runner/api", "/runner/web", "/runner/api"},
		{"only secondary", map[string]string{"web": "/runner/web"}, "/center", "/runner/web", "/center/api"},
		{"no match", map[string]string{"demo": "/runner"}, "/center", "/center/web", "/center/api"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := project.WithRunnerPaths(tc.paths)
			if got.RepoPath != tc.root || got.Repos[0].Path != tc.web || got.Repos[1].Path != tc.api {
				t.Fatalf("mapped paths: %v", got)
			}
			got.Repos[0].Path = "/changed"
			if project.Repos[0].Path != "/center/web" || project.Repos[1].Path != "/center/api" {
				t.Fatalf("mapping mutated original repos: %v", project.Repos)
			}
		})
	}
	project.Repos = project.Repos[:1]
	got := project.WithRunnerPaths(map[string]string{project.ID: "/runner"})
	if got.RepoPath != "/runner" || !reflect.DeepEqual(got.Repos, []ProjectRepo{{Name: "web", Path: "/runner"}}) {
		t.Fatalf("single named repo: %v", got)
	}
}

func TestParsePublicBaseURL(t *testing.T) {
	for raw, want := range map[string]string{
		" HTTPS://team.example/ ":     "https://team.example",
		"http://localhost:8080":       "http://localhost:8080",
		"http://127.0.0.1/":           "http://127.0.0.1",
		"https://[2001:db8::1]:8443/": "https://[2001:db8::1]:8443",
		"http://[fe80::1%25en0]":      "http://[fe80::1%25en0]",
	} {
		u, err := ParsePublicBaseURL(raw)
		if err != nil || u.String() != want {
			t.Errorf("origin %q = %v, %v; want %q", raw, u, err, want)
		}
	}
	for _, raw := range []string{
		"", "   ", "team.example", "//team.example", "ftp://team.example", "http:///path", "https://:80",
		"http://@team.example", "https://name:example@team.example", "https://team.example/path",
		"https://team.example//", "https://team.example/%2f", "https://team.example/%2e",
		"https://team.example?", "https://team.example?q=1", "https://team.example#frag", "https://team.example/#",
		"https://team.example:", "https://[::1]:", "https://team.example:0", "https://team.example:abc", "https://team.example:65536", "https://2001:db8::1",
		"https://[invalid]", "https://[::1", "http://te am.example", "http://test\n.example",
	} {
		if u, err := ParsePublicBaseURL(raw); err == nil || u != nil {
			t.Errorf("invalid origin %q accepted", raw)
		}
	}
}

func TestRunnerToken(t *testing.T) {
	raw, tok, err := NewRunnerToken("user", "本地构建")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(raw, "aprun_") || len(tok.TokenPrefix) != 10 || !strings.HasPrefix(raw, tok.TokenPrefix) {
		t.Fatal("incorrect credential prefix")
	}
	secret, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(raw, "aprun_"))
	if err != nil || len(secret) != 32 {
		t.Fatal("incorrect secret encoding")
	}
	hash := sha256.Sum256([]byte(raw))
	if tok.TokenSHA256 != hex.EncodeToString(hash[:]) || tok.UserID != "user" || tok.Label != "本地构建" || tok.CreatedAt.IsZero() || tok.RevokedAt != nil {
		t.Fatal("incorrect issued token metadata")
	}
	data, err := json.Marshal(tok)
	if err != nil || bytes.Contains(data, []byte(raw[len(tok.TokenPrefix):])) || bytes.Contains(data, []byte(tok.TokenSHA256)) || !bytes.Contains(data, []byte(tok.TokenPrefix)) {
		t.Fatal("incorrect public token metadata")
	}
	second, _, err := NewRunnerToken("user", "本地构建")
	if err != nil || raw == second {
		t.Fatal("expected an independent token")
	}
	if _, _, err := NewRunnerToken("", ""); err == nil {
		t.Fatal("issued token without an owner")
	}
}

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
