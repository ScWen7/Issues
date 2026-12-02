package domain

import (
	"cmp"
	"slices"
	"time"
)

// ModelSpec defines the concrete CLI provider and model selected by an alias or node.
type ModelSpec struct {
	Provider       string   `json:"provider" yaml:"provider"` // codebuddy | codex | claude | antigravity | devin | ...
	Model          string   `json:"model" yaml:"model"`
	ThinkingLevel  string   `json:"thinkingLevel,omitempty" yaml:"thinking_level,omitempty"`
	SandboxMode    string   `json:"sandboxMode,omitempty" yaml:"sandbox_mode,omitempty"`
	PermissionMode string   `json:"permissionMode,omitempty" yaml:"permission_mode,omitempty"`
	ExtraArgs      []string `json:"extraArgs,omitempty" yaml:"extra_args,omitempty"`
}

// ProjectRepo represents one Git repository belonging to a (potentially multi-repo) Project.
type ProjectRepo struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Role    string `json:"role,omitempty"`
	Primary bool   `json:"primary,omitempty"`
}

// Project binds a workspace root (and optionally multiple Git sub-repositories), default SOP template,
// checker profile, and knowledge directory.
type Project struct {
	ID                   string               `json:"id"`
	Name                 string               `json:"name"`
	Description          string               `json:"description,omitempty"`
	RepoPath             string               `json:"repoPath"` // workspace root or single repo path
	Repos                []ProjectRepo        `json:"repos,omitempty"`
	GitRemote            string               `json:"gitRemote,omitempty"`
	DefaultWorkflowID    string               `json:"defaultWorkflowId"`
	DefaultModelAlias    string               `json:"defaultModelAlias"`
	ModelAliases         map[string]ModelSpec `json:"modelAliases,omitempty"`
	KnowledgeDir         string               `json:"knowledgeDir,omitempty"`
	PreviewURLTemplate   string               `json:"previewUrlTemplate,omitempty"`
	ImplementMaxParallel int                  `json:"implementMaxParallel,omitempty"`
	DefaultStageOwners   map[StageKey]string  `json:"defaultStageOwners,omitempty"`
	CreatedAt            time.Time            `json:"createdAt"`
	UpdatedAt            time.Time            `json:"updatedAt"`
}

// WithRunnerPaths returns a project with its mapped repository paths on the runner.
func (p Project) WithRunnerPaths(repoPaths map[string]string) Project {
	p.Repos = slices.Clone(p.Repos)
	if len(p.Repos) == 0 {
		p.RepoPath = cmp.Or(repoPaths[p.ID], repoPaths[p.ID+":default"], repoPaths[p.ID+":primary"],
			repoPaths["default"], repoPaths["primary"], p.RepoPath)
		return p
	}
	primary := p.PrimaryRepoName()
	for i, r := range p.Repos {
		path := cmp.Or(repoPaths[p.ID+":"+r.Name], repoPaths[r.Name])
		if len(p.Repos) == 1 {
			path = cmp.Or(path, repoPaths[p.ID])
		}
		if path != "" {
			p.Repos[i].Path = path
			if r.Name == primary {
				p.RepoPath = path
			}
		}
	}
	return p
}

// EffectiveImplementMaxParallel returns the bounded concurrency limit for cross-repo
// implement DAG execution (default 1, maximum 8).
func (p Project) EffectiveImplementMaxParallel() int {
	if p.ImplementMaxParallel <= 0 {
		return 1
	}
	if p.ImplementMaxParallel > 8 {
		return 8
	}
	return p.ImplementMaxParallel
}

// FindRepo looks up a repository entry by name in Project.Repos.
func (p Project) FindRepo(name string) (ProjectRepo, bool) {
	for _, r := range p.Repos {
		if r.Name == name {
			return r, true
		}
	}
	return ProjectRepo{}, false
}

// PrimaryRepoName returns the name of the primary repository when Repos is configured,
// or empty string for single-repo projects without explicit Repos entries.
func (p Project) PrimaryRepoName() string {
	for _, r := range p.Repos {
		if r.Primary && r.Name != "" {
			return r.Name
		}
	}
	if len(p.Repos) > 0 && p.Repos[0].Name != "" {
		return p.Repos[0].Name
	}
	return ""
}

// PrimaryGitRepoPath returns the primary Git repository path for isolated worktree execution,
// falling back to RepoPath when no explicit sub-repos are configured.
func (p Project) PrimaryGitRepoPath() string {
	for _, r := range p.Repos {
		if r.Primary && r.Path != "" {
			return r.Path
		}
	}
	if len(p.Repos) > 0 && p.Repos[0].Path != "" {
		return p.Repos[0].Path
	}
	return p.RepoPath
}
