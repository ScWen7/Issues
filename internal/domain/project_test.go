package domain

import (
	"reflect"
	"testing"
)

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
