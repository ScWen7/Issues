package domain_test

import (
	"testing"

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
