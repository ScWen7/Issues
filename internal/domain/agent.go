package domain

import (
	"fmt"
	"strings"
	"time"
)

// Agent represents a first-class reusable AI agent persona bound to an abstract model type/alias slot
// (global when ProjectID == "", or project-scoped when ProjectID != ""). Concrete CLI + model mapping is resolved on the developer machine.
type Agent struct {
	ID                 string    `json:"id"`
	ProjectID          string    `json:"projectId,omitempty"`
	Name               string    `json:"name"`
	Role               string    `json:"role,omitempty"`
	ModelAlias         string    `json:"modelAlias,omitempty"`
	Provider           string    `json:"provider,omitempty"`
	Model              string    `json:"model,omitempty"`
	ThinkingLevel      string    `json:"thinkingLevel,omitempty"`
	SystemPrompt       string    `json:"systemPrompt,omitempty"`
	SandboxMode        string    `json:"sandboxMode"` // read-only | workspace-write
	AllowPlatformTools bool      `json:"allowPlatformTools"`
	ExtraArgs          []string  `json:"extraArgs,omitempty"`
	BuiltIn            bool      `json:"builtIn"`
	CreatedAt          time.Time `json:"createdAt"`
	UpdatedAt          time.Time `json:"updatedAt"`
}

// Validate checks minimal required fields on an Agent definition.
func (a Agent) Validate() error {
	if strings.TrimSpace(a.Name) == "" {
		return fmt.Errorf("Agent 名称不能为空")
	}
	if strings.TrimSpace(a.ModelAlias) == "" && strings.TrimSpace(a.Provider) == "" {
		return fmt.Errorf("Agent 必须指定模型类型/别名槽位（如 fast / strong / implementer / reviewer）")
	}
	switch a.SandboxMode {
	case "", "read-only", "workspace-write":
	default:
		return fmt.Errorf("不支持的 sandboxMode %q（仅支持 read-only 或 workspace-write）", a.SandboxMode)
	}
	return nil
}

// EffectiveModelAlias returns the trimmed abstract model alias configured on this Agent.
func (a Agent) EffectiveModelAlias() string {
	return strings.TrimSpace(a.ModelAlias)
}

// EffectiveSandboxMode returns the effective repository sandbox mode, defaulting to read-only.
func (a Agent) EffectiveSandboxMode() string {
	if sb := strings.TrimSpace(a.SandboxMode); sb != "" {
		return sb
	}
	return "read-only"
}

// ApplyToModelSpec enforces this Agent's sandbox mode and extra args on top of a resolved ModelSpec.
func (a Agent) ApplyToModelSpec(spec ModelSpec) ModelSpec {
	out := spec
	out.SandboxMode = a.EffectiveSandboxMode()
	if out.SandboxMode == "read-only" {
		out.PermissionMode = ""
	}
	mergedArgs := make([]string, 0, len(spec.ExtraArgs)+len(a.ExtraArgs))
	mergedArgs = append(mergedArgs, spec.ExtraArgs...)
	mergedArgs = append(mergedArgs, a.ExtraArgs...)
	if len(mergedArgs) > 0 {
		out.ExtraArgs = mergedArgs
	} else {
		out.ExtraArgs = nil
	}
	return out
}

// ToModelSpec converts a legacy direct-provider Agent into the runtime ModelSpec passed to AgentExecutor.
func (a Agent) ToModelSpec() ModelSpec {
	return ModelSpec{
		Provider:      strings.TrimSpace(a.Provider),
		Model:         strings.TrimSpace(a.Model),
		ThinkingLevel: strings.TrimSpace(a.ThinkingLevel),
		SandboxMode:   a.EffectiveSandboxMode(),
		ExtraArgs:     append([]string(nil), a.ExtraArgs...),
	}
}
