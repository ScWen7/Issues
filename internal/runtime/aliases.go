package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// SettingKeyUserAliasesPrefix namespaces per-developer alias overrides in app_settings.
const SettingKeyUserAliasesPrefix = "user_aliases:"

// UserAliasesSettingKey returns the app_settings key storing one member's local alias mappings.
func UserAliasesSettingKey(userID string) string {
	return SettingKeyUserAliasesPrefix + userID
}

// LoadUserAliases fetches and parses one member's personal alias mapping; missing or malformed entries yield an empty config.
func LoadUserAliases(ctx context.Context, getSetting func(context.Context, string) (string, error), userID string) AliasConfig {
	userID = strings.TrimSpace(userID)
	if userID == "" || getSetting == nil {
		return AliasConfig{}
	}
	raw, err := getSetting(ctx, UserAliasesSettingKey(userID))
	if err != nil {
		return AliasConfig{}
	}
	var cfg AliasConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return AliasConfig{}
	}
	return cfg
}

// AliasConfig mirrors aliases.yaml for global or project-level model alias mappings.
type AliasConfig struct {
	DefaultAlias string                      `yaml:"default_alias" json:"defaultAlias"`
	Aliases      map[string]domain.ModelSpec `yaml:"aliases" json:"aliases"`
}

// Clone returns a deep copy of AliasConfig safe for concurrent readers/writers.
func (c AliasConfig) Clone() AliasConfig {
	out := AliasConfig{
		DefaultAlias: c.DefaultAlias,
		Aliases:      make(map[string]domain.ModelSpec, len(c.Aliases)),
	}
	for k, v := range c.Aliases {
		cp := v
		if len(v.ExtraArgs) > 0 {
			cp.ExtraArgs = append([]string(nil), v.ExtraArgs...)
		}
		out.Aliases[k] = cp
	}
	return out
}

// DefaultAliasConfig returns sensible local-first defaults (heterogeneous implementer vs reviewer).
func DefaultAliasConfig() AliasConfig {
	return AliasConfig{
		DefaultAlias: "implementer",
		Aliases: map[string]domain.ModelSpec{
			"fast": {
				Provider:       "codebuddy",
				Model:          "glm-5.3-flash",
				PermissionMode: "acceptEdits",
			},
			"strong": {
				Provider:       "codebuddy",
				Model:          "glm-5.3",
				PermissionMode: "acceptEdits",
			},
			"implementer": {
				Provider:       "codebuddy",
				Model:          "glm-5.3",
				PermissionMode: "acceptEdits",
			},
			"codex-clarify": {
				Provider:    "codex",
				Model:       "",
				SandboxMode: "read-only",
			},
			"reviewer": {
				Provider:    "codex",
				Model:       "",
				SandboxMode: "read-only",
			},
		},
	}
}

// LoadAliasConfig reads an aliases.yaml file and merges it on top of defaults.
func LoadAliasConfig(path string) (AliasConfig, error) {
	cfg := DefaultAliasConfig()
	if path == "" {
		return cfg, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, fmt.Errorf("read aliases config %q: %w", path, err)
	}
	var loaded AliasConfig
	if err := yaml.Unmarshal(raw, &loaded); err != nil {
		return cfg, fmt.Errorf("parse aliases yaml %q: %w", path, err)
	}
	if loaded.DefaultAlias != "" {
		cfg.DefaultAlias = loaded.DefaultAlias
	}
	for k, v := range loaded.Aliases {
		cfg.Aliases[k] = v
	}
	return cfg, nil
}

// ModelResolutionInput captures all layers of alias/model resolution.
// Priority: AttemptOverride > RunModelOverrides > UserAliases > ProjectAliases > GlobalDefaults.
type ModelResolutionInput struct {
	AttemptOverrideSpec  *domain.ModelSpec
	AttemptOverrideAlias string
	NodeAlias            string
	RunModelOverrides    map[string]domain.ModelSpec
	UserDefaultAlias     string
	UserAliases          map[string]domain.ModelSpec
	ProjectDefaultAlias  string
	ProjectAliases       map[string]domain.ModelSpec
	Global               AliasConfig
}

// ResolvedModel reports the effective alias, provider, and concrete model spec.
type ResolvedModel struct {
	Alias string
	Spec  domain.ModelSpec
}

// ResolveModel resolves the concrete ModelSpec following the architecture priority:
// single-retry override > run overrides > developer personal aliases > project aliases > global defaults.
func ResolveModel(in ModelResolutionInput) (ResolvedModel, error) {
	if in.AttemptOverrideSpec != nil && in.AttemptOverrideSpec.Provider != "" {
		alias := in.AttemptOverrideAlias
		if alias == "" {
			alias = "override"
		}
		return ResolvedModel{Alias: alias, Spec: *in.AttemptOverrideSpec}, nil
	}

	alias := firstNonEmpty(
		in.AttemptOverrideAlias,
		in.NodeAlias,
		in.ProjectDefaultAlias,
		in.UserDefaultAlias,
		in.Global.DefaultAlias,
		"implementer",
	)

	// Lookup spec for chosen alias from highest to lowest scope.
	if spec, ok := in.RunModelOverrides[alias]; ok && spec.Provider != "" {
		return ResolvedModel{Alias: alias, Spec: spec}, nil
	}
	if spec, ok := in.UserAliases[alias]; ok && spec.Provider != "" {
		return ResolvedModel{Alias: alias, Spec: spec}, nil
	}
	if spec, ok := in.ProjectAliases[alias]; ok && spec.Provider != "" {
		return ResolvedModel{Alias: alias, Spec: spec}, nil
	}
	if spec, ok := in.Global.Aliases[alias]; ok && spec.Provider != "" {
		return ResolvedModel{Alias: alias, Spec: spec}, nil
	}

	// Fallback to DefaultAliasConfig if Global wasn't populated.
	defaults := DefaultAliasConfig()
	if spec, ok := defaults.Aliases[alias]; ok {
		return ResolvedModel{Alias: alias, Spec: spec}, nil
	}

	return ResolvedModel{}, fmt.Errorf("unknown model alias %q", alias)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
