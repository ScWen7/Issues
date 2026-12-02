package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/runner"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

const contextTokenTTL = 8 * time.Hour

type contextTokenScope struct {
	UserID    string
	RunID     string
	TaskID    string
	ProjectID string
	CreatedAt time.Time
	ExpiresAt time.Time
}

type contextTokenStore struct {
	mu     sync.RWMutex
	tokens map[string]contextTokenScope
}

func newContextTokenStore() *contextTokenStore {
	return &contextTokenStore{tokens: make(map[string]contextTokenScope)}
}

func (c *contextTokenStore) Mint(run domain.Run, userID string) (string, contextTokenScope, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", contextTokenScope{}, err
	}
	tok := "apctx_" + hex.EncodeToString(raw[:])
	now := time.Now().UTC()
	sc := contextTokenScope{
		UserID:    userID,
		RunID:     run.ID,
		TaskID:    run.TaskID,
		ProjectID: run.ProjectID,
		CreatedAt: now,
		ExpiresAt: now.Add(contextTokenTTL),
	}
	c.mu.Lock()
	for k, existing := range c.tokens {
		if now.After(existing.ExpiresAt) {
			delete(c.tokens, k)
		}
	}
	c.tokens[domain.RunnerTokenDigest(tok)] = sc
	c.mu.Unlock()
	return tok, sc, nil
}

func (c *contextTokenStore) Validate(tok string) (contextTokenScope, bool) {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return contextTokenScope{}, false
	}
	now := time.Now().UTC()
	digest := domain.RunnerTokenDigest(tok)
	c.mu.RLock()
	sc, ok := c.tokens[digest]
	c.mu.RUnlock()
	if !ok {
		return contextTokenScope{}, false
	}
	if now.After(sc.ExpiresAt) {
		c.mu.Lock()
		delete(c.tokens, digest)
		c.mu.Unlock()
		return contextTokenScope{}, false
	}
	return sc, true
}

func (c *contextTokenStore) RevokeByTask(taskID string) {
	if strings.TrimSpace(taskID) == "" {
		return
	}
	c.mu.Lock()
	for k, sc := range c.tokens {
		if sc.TaskID == taskID {
			delete(c.tokens, k)
		}
	}
	c.mu.Unlock()
}

func (c *contextTokenStore) RevokeByRun(runID string) {
	if strings.TrimSpace(runID) == "" {
		return
	}
	c.mu.Lock()
	for k, sc := range c.tokens {
		if sc.RunID == runID {
			delete(c.tokens, k)
		}
	}
	c.mu.Unlock()
}

func maskToken(tok string) string {
	if len(tok) <= 14 {
		return "****"
	}
	return tok[:10] + "..." + tok[len(tok)-4:]
}

// isLoopbackRequest validates the TCP peer address directly (never trusting Host/X-Forwarded-For).
func isLoopbackRequest(r *http.Request) bool {
	if r == nil || strings.TrimSpace(r.RemoteAddr) == "" {
		return false
	}
	host := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return isLoopbackHost(strings.Trim(host, "[]"))
}

func isLoopbackHost(host string) bool {
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Unmap().IsLoopback()
	}
	return strings.EqualFold(host, "localhost")
}

func isSameOriginOrNonBrowser(r *http.Request) bool {
	return matchesOrigin(r, nil, true)
}

func (s *Server) allowOrigin(r *http.Request) bool {
	hasUsers, err := s.hasUsers(r.Context())
	return matchesOrigin(r, s.publicBaseURL, err == nil && !hasUsers)
}

func matchesOrigin(r *http.Request, publicURL *url.URL, allowLoopbackPorts bool) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) != 1 {
		return false
	}
	u, err := url.Parse(origins[0])
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	target := &url.URL{Scheme: scheme, Host: r.Host}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if u.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	same := func(target *url.URL) bool {
		return target != nil && u.Scheme == target.Scheme && strings.EqualFold(u.Hostname(), target.Hostname()) && port(u) == port(target)
	}
	return same(target) || same(publicURL) || (allowLoopbackPorts && isLoopbackRequest(r) && isLoopbackHost(target.Hostname()) && isLoopbackHost(u.Hostname()))
}

// openWorkspaceCmdFn is swappable in tests so unit tests never launch real GUI apps.
var openWorkspaceCmdFn = runtime.OpenWorkspaceInTool

func (s *Server) handleTakeoverRun(w http.ResponseWriter, r *http.Request) {
	var in workflow.TakeoverRunInput
	if !readOptionalJSON(w, r, &in) {
		return
	}
	in.RunID = r.PathValue("id")
	in.TakenOverBy = auditActorLabel(r, in.TakenOverBy)
	res, err := s.engine.TakeoverRun(r.Context(), in)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) || errors.Is(err, workflow.ErrInvalidAdvance) || errors.Is(err, workflow.ErrHumanTakeoverActive) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeMutationErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleHandbackRun(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("id")
	var body struct {
		Mode        string `json:"mode"`
		Note        string `json:"note"`
		PlanNodeKey string `json:"planNodeKey"`
		ModelAlias  string `json:"modelAlias"`
		Async       *bool  `json:"async"`
	}
	if !readOptionalJSON(w, r, &body) {
		return
	}
	in := workflow.HandbackRunInput{
		RunID:       runID,
		ModelAlias:  strings.TrimSpace(body.ModelAlias),
		Mode:        workflow.HandbackMode(strings.TrimSpace(body.Mode)),
		Note:        body.Note,
		PlanNodeKey: strings.TrimSpace(body.PlanNodeKey),
	}
	useAsync := true
	if body.Async != nil {
		useAsync = *body.Async
	}
	if useAsync {
		res, err := s.engine.StartHandbackRunAsync(r.Context(), in)
		if errors.Is(err, repo.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		if errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) || errors.Is(err, workflow.ErrInvalidAdvance) {
			writeErr(w, http.StatusConflict, err)
			return
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		status := http.StatusAccepted
		if res.Action == "refresh_receipt" {
			status = http.StatusOK
		}
		writeJSON(w, status, res)
		return
	}
	res, err := s.engine.HandbackRun(r.Context(), in)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) || errors.Is(err, workflow.ErrInvalidAdvance) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSteerRun(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("id")
	var body struct {
		Instruction string `json:"instruction"`
		PlanNodeKey string `json:"planNodeKey"`
		StepKey     string `json:"stepKey"`
		ModelAlias  string `json:"modelAlias"`
		Async       *bool  `json:"async"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in := workflow.SteerRunInput{
		RunID:       runID,
		ModelAlias:  strings.TrimSpace(body.ModelAlias),
		Instruction: body.Instruction,
		PlanNodeKey: strings.TrimSpace(body.PlanNodeKey),
		StepKey:     strings.TrimSpace(body.StepKey),
	}
	useAsync := true
	if body.Async != nil {
		useAsync = *body.Async
	}
	if useAsync {
		res, err := s.engine.StartSteerRunAsync(r.Context(), in)
		if errors.Is(err, repo.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		if errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) || errors.Is(err, workflow.ErrInvalidAdvance) || errors.Is(err, workflow.ErrHumanTakeoverActive) {
			writeErr(w, http.StatusConflict, err)
			return
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusAccepted, res)
		return
	}
	res, err := s.engine.SteerRun(r.Context(), in)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) || errors.Is(err, workflow.ErrInvalidAdvance) || errors.Is(err, workflow.ErrHumanTakeoverActive) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleOpenWorkspace(w http.ResponseWriter, r *http.Request) {
	hasUsers, err := s.hasUsers(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	loopback := isLoopbackRequest(r)
	if !loopback && !hasUsers {
		writeErr(w, http.StatusForbidden, fmt.Errorf("仅允许本机 loopback 访问触发打开本地工作区"))
		return
	}
	if !s.allowOrigin(r) {
		writeErr(w, http.StatusForbidden, fmt.Errorf("拒绝跨源打开本地工作区请求"))
		return
	}
	runID := r.PathValue("id")
	var body struct {
		Tool    string `json:"tool"`
		RepoKey string `json:"repoKey"`
	}
	if !readOptionalJSON(w, r, &body) {
		return
	}
	tool := strings.ToLower(strings.TrimSpace(body.Tool))
	if tool == "" {
		tool = "finder"
	}
	switch tool {
	case "finder", "vscode", "cursor", "terminal":
	default:
		writeErr(w, http.StatusBadRequest, fmt.Errorf("不支持的本地工具 %q（仅支持 finder / vscode / cursor / terminal）", tool))
		return
	}

	run, err := s.store.GetRun(r.Context(), runID)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	if run.RunnerID == "" && !loopback {
		writeErr(w, http.StatusForbidden, fmt.Errorf("请接入在线 Runner 后打开工作区，或复制路径手动打开"))
		return
	}
	if run.RunnerID != "" && !s.authorizeRemoteOpen(w, r, run.RunnerID) {
		return
	}
	targetDir := ""
	repoKey := strings.TrimSpace(body.RepoKey)
	if repoKey != "" {
		if rw, ok := run.RepoWorkspaces[repoKey]; ok && strings.TrimSpace(rw.WorkspacePath) != "" {
			targetDir = strings.TrimSpace(rw.WorkspacePath)
		} else {
			writeErr(w, http.StatusNotFound, fmt.Errorf("仓库 %q 未在当前 Run 中建立工作区", repoKey))
			return
		}
	} else {
		targetDir = strings.TrimSpace(run.WorkspacePath)
		if targetDir == "" && len(run.RepoWorkspaces) > 0 {
			keys := make([]string, 0, len(run.RepoWorkspaces))
			for k := range run.RepoWorkspaces {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			targetDir = strings.TrimSpace(run.RepoWorkspaces[keys[0]].WorkspacePath)
		}
	}
	if targetDir == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("当前 Run 尚未分配本地工作区目录"))
		return
	}
	if run.RunnerID != "" {
		err := runner.NewRemoteWorkspace(s.runnerHub, run.RunnerID).Open(r.Context(), tool, targetDir)
		if errors.Is(err, runner.ErrRunnerOffline) || errors.Is(err, runner.ErrRunnerLost) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": runnerOfflineOpen})
			return
		}
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"opened": true, "tool": tool, "path": targetDir})
		return
	}
	cleanDir, err := filepath.Abs(targetDir)
	if err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("解析工作区路径失败: %w", err))
		return
	}
	st, err := os.Stat(cleanDir)
	if err != nil || !st.IsDir() {
		writeErr(w, http.StatusNotFound, fmt.Errorf("工作区目录不存在: %s", cleanDir))
		return
	}

	if err := openWorkspaceCmdFn(r.Context(), tool, cleanDir); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"opened": true,
		"tool":   tool,
		"path":   cleanDir,
	})
}

const runnerOfflineOpen = "执行机离线，请在执行机上线后打开目录"

func (s *Server) authorizeRemoteOpen(w http.ResponseWriter, r *http.Request, runnerID string) bool {
	if s.runnerHub != nil {
		actorID := currentUserID(r.Context())
		if actorID == "" {
			if !isLoopbackRequest(r) {
				writeErr(w, http.StatusForbidden, errors.New("仅执行机本人可远程打开目录，请复制路径在本地打开"))
				return false
			}
			actorID = "local-operator"
		}
		for _, online := range s.runnerHub.ListOnlineRunners() {
			if online.RunnerID != runnerID {
				continue
			}
			if actorID == online.MemberID {
				return true
			}
			writeErr(w, http.StatusForbidden, errors.New("仅执行机本人可远程打开目录，请复制路径在本地打开"))
			return false
		}
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": runnerOfflineOpen})
	return false
}

var commandHost = regexp.MustCompile(`^[A-Za-z0-9.\-:\[\]]+$`)

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

func (s *Server) clientBaseURL(r *http.Request) (string, error) {
	if s.publicBaseURL != nil {
		return s.publicBaseURL.String(), nil
	}
	if !isLoopbackRequest(r) {
		return "", errors.New("请先配置成员可访问的 public URL")
	}
	if r.Host == "" {
		return "http://127.0.0.1:8080", nil
	}
	if !commandHost.MatchString(r.Host) {
		return "", errors.New("无效的 Host")
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	u := &url.URL{Scheme: scheme, Host: r.Host}
	if hasUsers, _ := s.hasUsers(r.Context()); hasUsers && !isLoopbackHost(u.Hostname()) {
		return "", errors.New("请先配置成员可访问的 public URL")
	}
	return u.String(), nil
}

func (s *Server) handleMintContextToken(w http.ResponseWriter, r *http.Request) {
	hasUsers, err := s.hasUsers(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !hasUsers && !isLoopbackRequest(r) {
		writeErr(w, http.StatusForbidden, fmt.Errorf("仅允许本机 loopback 客户端签发只读上下文 MCP 凭证"))
		return
	}
	if !s.allowOrigin(r) {
		writeErr(w, http.StatusForbidden, fmt.Errorf("拒绝跨源签发上下文 MCP 凭证"))
		return
	}
	runID := r.PathValue("id")
	run, err := s.store.GetRun(r.Context(), runID)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	apiBaseURL, err := s.clientBaseURL(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	tok, scope, err := s.contextTokens.Mint(run, currentUserID(r.Context()))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	binPath := "agentplatform"
	if isLoopbackRequest(r) && (s.publicBaseURL == nil || isLoopbackHost(s.publicBaseURL.Hostname())) {
		if executable, err := os.Executable(); err == nil && executable != "" {
			binPath = executable
		}
	}
	mcpArgs := []string{"context-mcp", "--api", apiBaseURL, "--token", tok}
	mcpSnippet := map[string]any{
		"mcpServers": map[string]any{
			"agentplatform-context": map[string]any{
				"command": binPath,
				"args":    mcpArgs,
			},
		},
	}
	snippetBytes, _ := json.MarshalIndent(mcpSnippet, "", "  ")
	claudeCmd := fmt.Sprintf("claude mcp add agentplatform-context -- %s context-mcp --api %s --token %s", shellQuote(binPath), shellQuote(apiBaseURL), tok)

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"runId":         run.ID,
		"taskId":        run.TaskID,
		"projectId":     run.ProjectID,
		"token":         tok,
		"maskedToken":   maskToken(tok),
		"expiresAt":     scope.ExpiresAt,
		"apiBaseUrl":    apiBaseURL,
		"command":       binPath,
		"args":          mcpArgs,
		"mcpConfigJson": string(snippetBytes),
		"claudeAddCmd":  claudeCmd,
	})
}

func (s *Server) handleContextMCPTool(w http.ResponseWriter, r *http.Request) {
	hasUsers, err := s.hasUsers(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !hasUsers && !isLoopbackRequest(r) {
		writeErr(w, http.StatusForbidden, fmt.Errorf("只读上下文 MCP 仅允许本机 loopback 连接"))
		return
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(auth, "Bearer ") {
		writeErr(w, http.StatusUnauthorized, fmt.Errorf("缺少上下文 MCP Bearer Token"))
		return
	}
	tok := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	scope, ok := s.contextTokens.Validate(tok)
	if !ok {
		writeErr(w, http.StatusUnauthorized, fmt.Errorf("上下文 MCP Token 无效或已过期/撤销"))
		return
	}
	if scope.UserID != "" {
		u, err := s.store.GetUser(r.Context(), scope.UserID)
		if errors.Is(err, repo.ErrNotFound) || (err == nil && u.Disabled) {
			writeErr(w, http.StatusUnauthorized, fmt.Errorf("上下文 MCP 签发账号已失效或禁用"))
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
	}

	var req struct {
		Tool string         `json:"tool"`
		Args map[string]any `json:"args"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.Args == nil {
		req.Args = map[string]any{}
	}

	text, err := s.dispatchReadOnlyContextTool(r.Context(), scope, strings.TrimSpace(req.Tool), req.Args)
	if err != nil {
		writeMutationErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"text": text})
}

func (s *Server) dispatchReadOnlyContextTool(ctx context.Context, scope contextTokenScope, tool string, args map[string]any) (string, error) {
	switch tool {
	case "get_task_context":
		run, err := s.store.GetRun(ctx, scope.RunID)
		if err != nil {
			return "", err
		}
		task, err := s.store.GetTask(ctx, scope.TaskID)
		if err != nil {
			return "", err
		}
		proj, _ := s.store.GetProject(ctx, scope.ProjectID)
		attempts, _ := s.store.ListNodeAttempts(ctx, scope.RunID)

		var b strings.Builder
		fmt.Fprintf(&b, "# 任务上下文：%s\n\n", task.Title)
		fmt.Fprintf(&b, "- Task ID: `%s`\n- Run ID: `%s`（状态: `%s`）\n", task.ID, run.ID, run.Status)
		if proj.Name != "" {
			fmt.Fprintf(&b, "- 项目: `%s` (`%s`)\n", proj.Name, proj.ID)
		}
		if run.WorkspacePath != "" {
			fmt.Fprintf(&b, "- 主工作区目录: `%s`（分支: `%s`）\n", run.WorkspacePath, run.WorktreeBranch)
		}
		if len(run.RepoWorkspaces) > 0 {
			keys := make([]string, 0, len(run.RepoWorkspaces))
			for k := range run.RepoWorkspaces {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			b.WriteString("- 多仓工作区:\n")
			for _, k := range keys {
				rw := run.RepoWorkspaces[k]
				fmt.Fprintf(&b, "  - `%s`: `%s`（分支 `%s`）\n", k, rw.WorkspacePath, rw.Branch)
			}
		}
		if run.IsHumanTakeoverActive() {
			fmt.Fprintf(&b, "- 人工接手状态: **生效中**（接手时间: %s", run.HumanTakeover.TakenOverAt.Format(time.RFC3339))
			if run.HumanTakeover.Reason != "" {
				fmt.Fprintf(&b, "，原因: %s", run.HumanTakeover.Reason)
			}
			b.WriteString("）\n")
		}

		if strings.TrimSpace(task.BusinessSymptom) != "" {
			fmt.Fprintf(&b, "\n## 业务现象 / 需求背景\n%s\n", strings.TrimSpace(task.BusinessSymptom))
		}

		fmt.Fprintf(&b, "\n## 工作协议（v%d）\n", task.AgreementVersion)
		if strings.TrimSpace(task.Agreement.Summary) != "" {
			fmt.Fprintf(&b, "**摘要**: %s\n", strings.TrimSpace(task.Agreement.Summary))
		}
		if strings.TrimSpace(task.Agreement.SpecMarkdown) != "" {
			fmt.Fprintf(&b, "\n%s\n", strings.TrimSpace(task.Agreement.SpecMarkdown))
		}
		if len(task.Agreement.ACs) > 0 {
			b.WriteString("\n### 验收标准\n")
			for _, ac := range task.Agreement.ACs {
				fmt.Fprintf(&b, "- [%s] %s\n", ac.ID, ac.Text)
			}
		}
		if len(task.Agreement.OutOfScope) > 0 {
			b.WriteString("\n### 不做范围\n")
			for _, o := range task.Agreement.OutOfScope {
				fmt.Fprintf(&b, "- %s\n", o)
			}
		}
		if len(task.Agreement.OpenAssumptions) > 0 {
			b.WriteString("\n### 待确认假设 / 风险\n")
			for _, rk := range task.Agreement.OpenAssumptions {
				fmt.Fprintf(&b, "- %s\n", rk)
			}
		}

		// Attach latest plan markdown if available.
		for i := len(attempts) - 1; i >= 0; i-- {
			a := attempts[i]
			if a.EffectiveStageKey() == domain.StagePlan && a.GatePayloadJSON != "" {
				var p map[string]any
				if json.Unmarshal([]byte(a.GatePayloadJSON), &p) == nil {
					if md, ok := p["plan_markdown"].(string); ok && strings.TrimSpace(md) != "" {
						fmt.Fprintf(&b, "\n## 已确认技术方案\n%s\n", strings.TrimSpace(md))
						break
					}
				}
			}
		}
		return b.String(), nil

	case "get_latest_feedback":
		attempts, err := s.store.ListNodeAttempts(ctx, scope.RunID)
		if err != nil {
			return "", err
		}
		decisions, _ := s.store.ListAcceptanceDecisionsByTask(ctx, scope.TaskID)

		var b strings.Builder
		b.WriteString("# 最新检查 / 审查 / 验收反馈\n\n")
		foundAny := false

		// Latest rejected acceptance decision.
		for i := len(decisions) - 1; i >= 0; i-- {
			d := decisions[i]
			if d.Outcome == domain.AcceptanceOutcomeRejected {
				foundAny = true
				fmt.Fprintf(&b, "## 最近一次人工验收退回（%s）\n", d.CreatedAt.Format(time.RFC3339))
				if d.TargetReworkNode != "" {
					fmt.Fprintf(&b, "- 退回目标阶段: `%s`\n", d.TargetReworkNode)
				}
				if d.Reason != "" {
					fmt.Fprintf(&b, "- 意见: %s\n", d.Reason)
				}
				b.WriteString("\n")
				break
			}
		}

		// Latest failed or review attempts in implement stage (newest first, cap 5).
		shown := 0
		for i := len(attempts) - 1; i >= 0 && shown < 5; i-- {
			a := attempts[i]
			if a.Stale {
				continue
			}
			isFailed := a.Status == domain.NodeStatusFailed || strings.EqualFold(a.GateVerdict, "fail") || strings.EqualFold(a.GateVerdict, "reject")
			isReview := a.StepKind == domain.StepKindReview || a.StepKind == domain.StepKindCheck
			if !isFailed && !isReview {
				continue
			}
			foundAny = true
			shown++
			fmt.Fprintf(&b, "## 步骤 `%s`（阶段 `%s` / 状态 `%s`", a.EffectiveStepKey(), a.EffectiveStageKey(), a.Status)
			if a.GateVerdict != "" {
				fmt.Fprintf(&b, " / 结论 `%s`", a.GateVerdict)
			}
			b.WriteString("）\n")
			if strings.TrimSpace(a.ErrorMessage) != "" {
				fmt.Fprintf(&b, "- 错误信息: %s\n", strings.TrimSpace(a.ErrorMessage))
			}
			if strings.TrimSpace(a.GatePayloadJSON) != "" {
				payload := strings.TrimSpace(a.GatePayloadJSON)
				if len(payload) > 2000 {
					payload = payload[:2000] + "\n...(truncated)"
				}
				fmt.Fprintf(&b, "```json\n%s\n```\n", payload)
			} else if strings.TrimSpace(a.ArtifactsJSON) != "" {
				excerpt := strings.TrimSpace(a.ArtifactsJSON)
				if len(excerpt) > 1500 {
					excerpt = excerpt[:1500] + "\n...(truncated)"
				}
				fmt.Fprintf(&b, "```json\n%s\n```\n", excerpt)
			}
			b.WriteString("\n")
		}
		if !foundAny {
			b.WriteString("当前没有未解决的失败检查、审查阻塞或验收退回记录。\n")
		}
		return b.String(), nil

	case "search_knowledge":
		if s.knowledge == nil {
			return "", fmt.Errorf("知识服务未初始化")
		}
		query := strArg(args, "query")
		kind := domain.KnowledgeKind(strArg(args, "kind"))
		limit := 8
		if v, ok := args["limit"].(float64); ok && int(v) > 0 {
			limit = int(v)
			if limit > 20 {
				limit = 20
			}
		}
		items, err := s.knowledge.SearchEffective(ctx, scope.ProjectID, query, kind, limit)
		if err != nil {
			return "", err
		}
		if err := recordKnowledgeAccess(ctx, s.store, domain.KnowledgeAccessLog{
			Actor: "context-mcp", ProjectID: scope.ProjectID, TaskID: scope.TaskID, RunID: scope.RunID,
			Action: "search", Query: query, HitCount: len(items),
		}); err != nil {
			return "", err
		}
		if len(items) == 0 {
			return "未找到匹配的生效知识条目。", nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "共匹配 %d 条生效知识（调用 read_knowledge 展开正文）：\n", len(items))
		for _, it := range items {
			excerpt := strings.TrimSpace(it.Content)
			if len(excerpt) > 120 {
				excerpt = excerpt[:120] + "..."
			}
			fmt.Fprintf(&b, "- ID: `%s` | [%s] **%s** — %s\n", it.ID, it.Kind, it.Title, excerpt)
		}
		return b.String(), nil

	case "read_knowledge":
		if s.knowledge == nil {
			return "", fmt.Errorf("知识服务未初始化")
		}
		id := strArg(args, "id")
		if id == "" {
			return "", fmt.Errorf("id 为必填参数")
		}
		item, err := s.knowledge.ReadEffective(ctx, scope.ProjectID, id)
		if errors.Is(err, knowledge.ErrNotAccessible) || errors.Is(err, repo.ErrNotFound) {
			return "", fmt.Errorf("知识条目 %q 不存在或当前项目无权访问", id)
		}
		if err != nil {
			return "", err
		}
		if err := recordKnowledgeAccess(ctx, s.store, domain.KnowledgeAccessLog{
			Actor: "context-mcp", ProjectID: scope.ProjectID, TaskID: scope.TaskID, RunID: scope.RunID,
			Action: "read", KnowledgeItemID: item.ID, KnowledgeVersion: item.Version,
		}); err != nil {
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "# %s\n- ID: `%s`\n- 分类: `%s`\n", item.Title, item.ID, item.Kind)
		if item.EvidenceAnchor != "" {
			fmt.Fprintf(&b, "- 证据锚点: `%s`\n", item.EvidenceAnchor)
		}
		fmt.Fprintf(&b, "\n%s\n", item.Content)
		return b.String(), nil

	default:
		return "", fmt.Errorf("只读上下文 MCP 不支持工具 %q（仅允许 get_task_context / get_latest_feedback / search_knowledge / read_knowledge）", tool)
	}
}
