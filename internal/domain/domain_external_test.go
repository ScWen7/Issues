package domain_test

import (
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

func TestAgentValidateAbstractAliasAndLegacyFallback(t *testing.T) {
	if err := (domain.Agent{
		Name:        "架构师",
		ModelAlias:  "strong",
		SandboxMode: "read-only",
	}).Validate(); err != nil {
		t.Fatalf("expected alias-only agent valid, got error: %v", err)
	}

	if err := (domain.Agent{
		Name:        "遗留直连角色",
		Provider:    "codex",
		Model:       "gpt-6.2-sol",
		SandboxMode: "read-only",
	}).Validate(); err != nil {
		t.Fatalf("expected legacy provider agent valid, got error: %v", err)
	}

	if err := (domain.Agent{
		Name:        "空配置角色",
		SandboxMode: "read-only",
	}).Validate(); err == nil {
		t.Fatalf("expected validation error when both modelAlias and provider are empty")
	}
}

func TestAgentApplyToModelSpecEnforcesSandboxAndPermission(t *testing.T) {
	ro := domain.Agent{
		Name:        "只读审查员",
		ModelAlias:  "reviewer",
		SandboxMode: "read-only",
		ExtraArgs:   []string{"--strict"},
	}
	resolved := ro.ApplyToModelSpec(domain.ModelSpec{
		Provider:       "codebuddy",
		Model:          "deepseek-v4.1-flash",
		PermissionMode: "acceptEdits",
		ExtraArgs:      []string{"--existing"},
	})
	if resolved.SandboxMode != "read-only" {
		t.Fatalf("expected read-only sandboxMode, got %q", resolved.SandboxMode)
	}
	if resolved.PermissionMode != "" {
		t.Fatalf("expected read-only agent to clear acceptEdits permissionMode, got %q", resolved.PermissionMode)
	}
	if len(resolved.ExtraArgs) != 2 || resolved.ExtraArgs[0] != "--existing" || resolved.ExtraArgs[1] != "--strict" {
		t.Fatalf("unexpected merged ExtraArgs: %+v", resolved.ExtraArgs)
	}

	rw := domain.Agent{
		Name:        "可写工程师",
		ModelAlias:  "implementer",
		SandboxMode: "workspace-write",
	}
	resolvedRW := rw.ApplyToModelSpec(domain.ModelSpec{
		Provider:       "codebuddy",
		Model:          "deepseek-v4.1-flash",
		PermissionMode: "acceptEdits",
	})
	if resolvedRW.SandboxMode != "workspace-write" || resolvedRW.PermissionMode != "acceptEdits" {
		t.Fatalf("expected workspace-write agent to preserve writable spec, got %+v", resolvedRW)
	}
}

func TestCanonicalizeHarnessBundleInvariantsAndHash(t *testing.T) {
	b1 := domain.HarnessBundle{
		Files: []domain.HarnessFile{
			{Path: "scripts/check.sh", Content: "#!/bin/sh\necho ok\n", Executable: true},
			{Path: "SKILL.md", Content: "---\nname: API Audit\ndescription: Check API diff\n---\n# API Audit\n"},
		},
	}
	b2 := domain.HarnessBundle{
		Files: []domain.HarnessFile{
			{Path: "./SKILL.md", Content: "---\nname: API Audit\ndescription: Check API diff\n---\n# API Audit\n"},
			{Path: "scripts\\check.sh", Content: "#!/bin/sh\necho ok\n", Executable: true},
		},
	}
	c1, sha1, err := domain.CanonicalizeHarnessBundle(domain.HarnessKindSkill, b1)
	if err != nil {
		t.Fatalf("canonicalize b1: %v", err)
	}
	c2, sha2, err := domain.CanonicalizeHarnessBundle(domain.HarnessKindSkill, b2)
	if err != nil {
		t.Fatalf("canonicalize b2: %v", err)
	}
	if sha1 == "" || sha1 != sha2 {
		t.Fatalf("expected identical canonical SHA for equivalent trees, got %s vs %s", sha1, sha2)
	}
	if c1.Files[0].Path != "SKILL.md" || c1.Files[1].Path != "scripts/check.sh" || c2.Files[1].Path != "scripts/check.sh" {
		t.Fatalf("unexpected sorted paths: %+v / %+v", c1.Files, c2.Files)
	}

	// Executable bit changes canonical hash.
	bNoExec := domain.HarnessBundle{
		Files: []domain.HarnessFile{
			{Path: "SKILL.md", Content: b1.Files[1].Content},
			{Path: "scripts/check.sh", Content: b1.Files[0].Content, Executable: false},
		},
	}
	_, shaNoExec, err := domain.CanonicalizeHarnessBundle(domain.HarnessKindSkill, bNoExec)
	if err != nil {
		t.Fatalf("canonicalize non-exec: %v", err)
	}
	if shaNoExec == sha1 {
		t.Fatalf("expected executable bit change to alter canonical SHA")
	}

	// Rule enforces single RULE.md.
	if _, _, err := domain.CanonicalizeHarnessBundle(domain.HarnessKindRule, domain.HarnessBundle{
		Files: []domain.HarnessFile{{Path: "other.md", Content: "hi"}},
	}); err == nil {
		t.Fatal("expected Rule without RULE.md to fail")
	}
	if _, _, err := domain.CanonicalizeHarnessBundle(domain.HarnessKindRule, domain.HarnessBundle{
		Files: []domain.HarnessFile{
			{Path: "RULE.md", Content: "hi"},
			{Path: "extra.md", Content: "bye"},
		},
	}); err == nil {
		t.Fatal("expected multi-file Rule to fail")
	}

	// Path traversal, absolute path, and duplicate paths fail.
	for _, badPath := range []string{"/etc/passwd", "../secret.md", "scripts/../check.sh", "C:\\foo.md"} {
		if _, err := domain.NormalizeHarnessRelPath(badPath); err == nil {
			t.Fatalf("expected bad path %q to be rejected", badPath)
		}
	}
	if _, _, err := domain.CanonicalizeHarnessBundle(domain.HarnessKindSkill, domain.HarnessBundle{
		Files: []domain.HarnessFile{
			{Path: "SKILL.md", Content: "# Ok"},
			{Path: "references/a.md", Content: "1"},
			{Path: "references\\a.md", Content: "2"},
		},
	}); err == nil {
		t.Fatal("expected duplicate normalized path to be rejected")
	}

	name, desc := domain.ParseHarnessFrontmatter("---\nname: \"Compat Rule\"\ndescription: 'Check compatibility'\n---\n# Ignored\n")
	if name != "Compat Rule" || desc != "Check compatibility" {
		t.Fatalf("unexpected frontmatter parse: name=%q desc=%q", name, desc)
	}
	hName, _ := domain.ParseHarnessFrontmatter("# First Heading\n\nBody")
	if hName != "First Heading" {
		t.Fatalf("expected heading fallback, got %q", hName)
	}

	snap := &domain.HarnessSnapshot{
		FrozenAt: time.Now().UTC(),
		Steps: map[string]domain.HarnessStepSnapshot{
			domain.HarnessStepSnapshotKey("api", "implement"): {
				PlanNodeKey: "api",
				StepKey:     "implement",
				Items:       []domain.HarnessResolvedItem{{AssetID: "a1", VersionID: "v1", ContentSHA256: "abc", Mode: domain.HarnessModeDefault}},
			},
		},
	}
	if got := snap.ForStep("api", "implement"); got == nil || len(got.Items) != 1 {
		t.Fatalf("expected snapshot ForStep match, got %+v", got)
	}
	if snap.VersionDigest() == "" {
		t.Fatal("expected non-empty snapshot digest")
	}
}

func TestHarnessForEachStepLookup(t *testing.T) {
	parent := domain.HarnessStepSnapshot{PlanNodeKey: "impl", StepKey: "code", Items: []domain.HarnessResolvedItem{
		{Kind: domain.HarnessKindRule, VersionID: "rule-v1"},
		{Kind: domain.HarnessKindSkill, VersionID: "skill-v1"},
	}}
	snapshot := domain.HarnessSnapshot{Steps: map[string]domain.HarnessStepSnapshot{
		"impl:code": parent, "impl[2]:code": {PlanNodeKey: "impl[2]", StepKey: "code"},
	}}
	for _, key := range []string{"impl[0]", "impl[svc-a]"} {
		got := snapshot.ForStep(key, "code")
		if got == nil || got.PlanNodeKey != key || len(got.Items) != 2 ||
			got.Items[0].VersionID != "rule-v1" || got.Items[1].VersionID != "skill-v1" {
			t.Fatalf("%s did not inherit parent versions: %+v", key, got)
		}
	}
	if exact := snapshot.ForStep("impl[2]", "code"); exact == nil || len(exact.Items) != 0 {
		t.Fatalf("explicit child snapshot overwritten: %+v", exact)
	}
	if snapshot.ForStep("impl[0]", "check") != nil || snapshot.ForStep("impl[0]extra", "code") != nil {
		t.Fatal("unrelated step inherited the parent snapshot")
	}
}
