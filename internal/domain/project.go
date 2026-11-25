package domain

import "time"

// ModelSpec defines the concrete CLI provider and model selected by an alias.
type ModelSpec struct {
	Provider       string   `json:"provider" yaml:"provider"` // codebuddy | codex | mock
	Model          string   `json:"model" yaml:"model"`
	SandboxMode    string   `json:"sandboxMode,omitempty" yaml:"sandbox_mode,omitempty"`
	PermissionMode string   `json:"permissionMode,omitempty" yaml:"permission_mode,omitempty"`
	ExtraArgs      []string `json:"extraArgs,omitempty" yaml:"extra_args,omitempty"`
}

// Project binds default repository, workflow template, model aliases, checker profile,
// and knowledge directory so business requesters can start tasks without technical setup.
type Project struct {
	ID                 string               `json:"id"`
	Name               string               `json:"name"`
	Description        string               `json:"description,omitempty"`
	RepoPath           string               `json:"repoPath"`
	GitRemote          string               `json:"gitRemote,omitempty"`
	DefaultWorkflowID  string               `json:"defaultWorkflowId"`
	DefaultModelAlias  string               `json:"defaultModelAlias"`
	ModelAliases       map[string]ModelSpec `json:"modelAliases,omitempty"`
	CheckerProfileRef  string               `json:"checkerProfileRef,omitempty"`
	KnowledgeDir       string               `json:"knowledgeDir,omitempty"`
	PreviewURLTemplate string               `json:"previewUrlTemplate,omitempty"`
	CreatedAt          time.Time            `json:"createdAt"`
	UpdatedAt          time.Time            `json:"updatedAt"`
}
