package httpapi

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/runner"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

var skippedDirNames = map[string]bool{
	".git":         true,
	"node_modules": true,
	"target":       true,
	"dist":         true,
	"build":        true,
	".next":        true,
	"vendor":       true,
	".tmp":         true,
	".idea":        true,
	".vscode":      true,
}

func (s *Server) handleGetRunDiff(w http.ResponseWriter, r *http.Request) {
	run, err := s.store.GetRun(r.Context(), r.PathValue("id"))
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	diff := s.runDiff(r.Context(), run)
	if run.RunnerID != "" {
		switch diff.Reason {
		case runner.ErrRunnerOffline.Error(), runner.ErrRunnerLost.Error():
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "执行机离线，暂时无法核验实时 diff"})
			return
		}
	}
	writeJSON(w, http.StatusOK, diff)
}

func (s *Server) runDiff(ctx context.Context, run domain.Run) runtime.RunDiffResult {
	primaryKey := ""
	if len(run.RepoWorkspaces) > 0 {
		if proj, pErr := s.store.GetProject(ctx, run.ProjectID); pErr == nil {
			primaryKey = proj.PrimaryRepoName()
		}
	}
	if run.RunnerID != "" {
		workspace := runner.NewRemoteWorkspace(s.runnerHub, run.RunnerID)
		return workspace.RunDiff(ctx, primaryKey, run.WorkspacePath, run.BaseCommit, run.RepoWorkspaces)
	}
	return runtime.ComputeMultiRepoRunDiff(ctx, primaryKey, run.WorkspacePath, run.BaseCommit, run.RepoWorkspaces)
}

func (s *Server) handleListProjectFiles(w http.ResponseWriter, r *http.Request) {
	proj, err := s.store.GetProject(r.Context(), r.PathValue("id"))
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	root := strings.TrimSpace(proj.PrimaryGitRepoPath())
	if root == "" {
		writeJSON(w, http.StatusOK, map[string]any{"files": []string{}})
		return
	}
	st, statErr := os.Stat(root)
	if statErr != nil || !st.IsDir() {
		writeJSON(w, http.StatusOK, map[string]any{"files": []string{}})
		return
	}

	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	limit := 30
	if rawLimit := r.URL.Query().Get("limit"); rawLimit != "" {
		if n, convErr := strconv.Atoi(rawLimit); convErr == nil && n > 0 && n <= 100 {
			limit = n
		}
	}

	files := listRepoFilesSafe(r.Context(), root, q, limit)
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

func listRepoFilesSafe(ctx context.Context, root, query string, limit int) []string {
	// Prefer fast git ls-files when inside a git repo (never follows external symlinks, respects .gitignore).
	cmd := exec.CommandContext(ctx, "git", "ls-files", "--cached", "--others", "--exclude-standard")
	cmd.Dir = root
	if out, err := cmd.Output(); err == nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		return filterAndRankFiles(lines, query, limit)
	}

	// Non-git fallback: safe non-symlink WalkDir with hard walk budget.
	var collected []string
	const maxWalk = 4000
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if len(collected) >= maxWalk {
			return filepath.SkipAll
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if p != root && skippedDirNames[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil || strings.HasPrefix(rel, "..") {
			return nil
		}
		collected = append(collected, filepath.ToSlash(rel))
		return nil
	})
	return filterAndRankFiles(collected, query, limit)
}

func filterAndRankFiles(candidates []string, query string, limit int) []string {
	type scored struct {
		path  string
		score int
	}
	var matches []scored
	for _, raw := range candidates {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if query == "" {
			matches = append(matches, scored{path: p, score: len(p)})
			continue
		}
		lower := strings.ToLower(p)
		base := strings.ToLower(filepath.Base(p))
		if strings.HasPrefix(base, query) {
			matches = append(matches, scored{path: p, score: 1})
		} else if strings.Contains(base, query) {
			matches = append(matches, scored{path: p, score: 2})
		} else if strings.Contains(lower, query) {
			matches = append(matches, scored{path: p, score: 3})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score < matches[j].score
		}
		return len(matches[i].path) < len(matches[j].path)
	})
	if len(matches) > limit {
		matches = matches[:limit]
	}
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = m.path
	}
	return out
}

func (s *Server) inspectProjectGit(ctx context.Context, proj domain.Project) map[string]any {
	primaryRepo := proj.PrimaryGitRepoPath()
	resp := map[string]any{
		"repoPath":    proj.RepoPath,
		"primaryRepo": primaryRepo,
		"isGitRepo":   false,
		"dirty":       false,
	}
	if strings.TrimSpace(primaryRepo) != "" {
		if snap, snapErr := runtime.SnapshotWorkspace(ctx, primaryRepo); snapErr == nil && snap.IsGitRepo {
			resp["isGitRepo"] = true
			resp["branch"] = snap.Branch
			resp["headCommit"] = snap.HeadCommit
			resp["dirty"] = snap.Dirty
		}
	}
	if len(proj.Repos) > 0 {
		repoStatuses := make([]map[string]any, 0, len(proj.Repos))
		for _, r := range proj.Repos {
			item := map[string]any{
				"name":      r.Name,
				"path":      r.Path,
				"role":      r.Role,
				"primary":   r.Primary,
				"isGitRepo": false,
				"dirty":     false,
			}
			if snap, err := runtime.SnapshotWorkspace(ctx, r.Path); err == nil && snap.IsGitRepo {
				item["isGitRepo"] = true
				item["branch"] = snap.Branch
				item["headCommit"] = snap.HeadCommit
				item["dirty"] = snap.Dirty
			}
			repoStatuses = append(repoStatuses, item)
		}
		resp["repos"] = repoStatuses
	}
	return resp
}

func (s *Server) handleGetProjectGit(w http.ResponseWriter, r *http.Request) {
	proj, err := s.store.GetProject(r.Context(), r.PathValue("id"))
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, s.inspectProjectGit(r.Context(), proj))
}

func (s *Server) handleListProjectWorktrees(w http.ResponseWriter, r *http.Request) {
	proj, err := s.store.GetProject(r.Context(), r.PathValue("id"))
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	// Allow querying a specific configured repo in multi-repo projects; default to primary git repo.
	targetRepo := proj.PrimaryGitRepoPath()
	if reqRepo := strings.TrimSpace(r.URL.Query().Get("repoPath")); reqRepo != "" {
		cleanReq := filepath.Clean(reqRepo)
		allowed := false
		if strings.TrimSpace(proj.RepoPath) != "" && filepath.Clean(proj.RepoPath) == cleanReq {
			allowed = true
		}
		for _, entry := range proj.Repos {
			if strings.TrimSpace(entry.Path) != "" && filepath.Clean(entry.Path) == cleanReq {
				allowed = true
				break
			}
		}
		if !allowed {
			writeErr(w, http.StatusBadRequest, errors.New("requested repoPath is not configured on this project"))
			return
		}
		targetRepo = cleanReq
	}

	if strings.TrimSpace(targetRepo) == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"repoPath":  proj.RepoPath,
			"isGitRepo": false,
			"worktrees": []runtime.GitWorktreeInfo{},
		})
		return
	}
	worktrees, wtErr := runtime.ListGitWorktrees(r.Context(), targetRepo)
	if wtErr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"repoPath":  targetRepo,
			"isGitRepo": false,
			"worktrees": []runtime.GitWorktreeInfo{},
		})
		return
	}
	if worktrees == nil {
		worktrees = []runtime.GitWorktreeInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"repoPath":  targetRepo,
		"isGitRepo": true,
		"worktrees": worktrees,
	})
}

func (s *Server) probeProvidersForUser(ctx context.Context, userID, projectID string, forceRefresh bool) runtime.RuntimeProvidersResponse {
	userAliases := s.effectiveAliasesForUser(ctx, userID)
	var projAliases map[string]domain.ModelSpec
	if projectID = strings.TrimSpace(projectID); projectID != "" {
		if proj, err := s.store.GetProject(ctx, projectID); err == nil {
			projAliases = proj.ModelAliases
		}
	}
	if userID != "" && s.runnerHub != nil {
		var details []runtime.ProviderHealth
		var hosts []string
		var ok bool
		if forceRefresh {
			details, hosts, ok = s.runnerHub.RefreshProvidersForMember(ctx, userID)
		} else {
			details, hosts, ok = s.runnerHub.ProvidersForMember(userID)
		}
		if ok {
			return runtime.BuildRuntimeProvidersResponse(details, userAliases, projAliases, "runner", hosts)
		}
	}
	return runtime.ProbeLocalProvidersWithOptions(ctx, userAliases, projAliases, forceRefresh)
}

func (s *Server) handleGetRuntimeProviders(w http.ResponseWriter, r *http.Request) {
	forceRefresh := r.URL.Query().Get("refresh") == "true" || r.URL.Query().Get("refresh") == "1"
	probe := s.probeProvidersForUser(r.Context(), currentUserID(r.Context()), r.URL.Query().Get("projectId"), forceRefresh)
	writeJSON(w, http.StatusOK, probe)
}
