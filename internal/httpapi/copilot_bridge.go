package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

type copilotTokenScope struct {
	SessionID string
	ProjectID string
	CreatedAt time.Time
}

const copilotTokenTTL = 30 * time.Minute

var errCopilotScope = errors.New("工具调用超出当前项目范围")

type copilotTokenStore struct {
	mu     sync.Mutex
	tokens map[string]copilotTokenScope
}

func newCopilotTokenStore() *copilotTokenStore {
	return &copilotTokenStore{tokens: make(map[string]copilotTokenScope)}
}

// MintCopilotToken issues a per-turn cryptographic bearer token for `copilot-mcp`
// and returns a revoke function invoked immediately when the chat turn exits.
func (s *Server) MintCopilotToken(sessionID, projectID string) (string, func()) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		slog.Error("mint copilot token", "error", err)
		return "", func() {}
	}
	tok := hex.EncodeToString(raw[:])
	now := time.Now().UTC()
	s.copilotTokens.mu.Lock()
	for token, scope := range s.copilotTokens.tokens {
		if !now.Before(scope.CreatedAt.Add(copilotTokenTTL)) {
			delete(s.copilotTokens.tokens, token)
		}
	}
	s.copilotTokens.tokens[tok] = copilotTokenScope{
		SessionID: sessionID,
		ProjectID: projectID,
		CreatedAt: now,
	}
	s.copilotTokens.mu.Unlock()
	return tok, func() {
		s.copilotTokens.mu.Lock()
		delete(s.copilotTokens.tokens, tok)
		s.copilotTokens.mu.Unlock()
	}
}

func (s *Server) validateCopilotToken(r *http.Request) (copilotTokenScope, bool) {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(auth, "Bearer ") {
		return copilotTokenScope{}, false
	}
	tok := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	if tok == "" {
		return copilotTokenScope{}, false
	}
	s.copilotTokens.mu.Lock()
	defer s.copilotTokens.mu.Unlock()
	sc, ok := s.copilotTokens.tokens[tok]
	if ok && !time.Now().Before(sc.CreatedAt.Add(copilotTokenTTL)) {
		delete(s.copilotTokens.tokens, tok)
		return copilotTokenScope{}, false
	}
	return sc, ok
}

type copilotToolResp struct {
	Text   string                 `json:"text"`
	Action *domain.PlatformAction `json:"action,omitempty"`
	Data   any                    `json:"data,omitempty"`
}

func (s *Server) handleCopilotTool(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackRequest(r) {
		writeErr(w, http.StatusForbidden, errors.New("Copilot 工具仅允许本机访问"))
		return
	}
	scope, ok := s.validateCopilotToken(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, fmt.Errorf("invalid or expired copilot turn token"))
		return
	}
	var req struct {
		Tool      string         `json:"tool"`
		Args      map[string]any `json:"args"`
		ProjectID string         `json:"projectId"`
		SessionID string         `json:"sessionId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.Args == nil {
		req.Args = map[string]any{}
	}
	if scope.ProjectID != "" && req.ProjectID != "" && req.ProjectID != scope.ProjectID {
		writeErr(w, http.StatusForbidden, errCopilotScope)
		return
	}
	defaultProjID := scope.ProjectID
	if defaultProjID == "" {
		defaultProjID = req.ProjectID
	}

	ctx := context.WithValue(r.Context(), copilotScopeContextKey{}, scope)
	res, err := s.dispatchCopilotTool(ctx, req.Tool, req.Args, defaultProjID)
	if errors.Is(err, errCopilotScope) {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	if errors.Is(err, errKnowledgeUnavailable) {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	if err != nil {
		writeMutationErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func strArg(args map[string]any, key string) string {
	if v, ok := args[key]; ok && v != nil {
		return strings.TrimSpace(fmt.Sprint(v))
	}
	return ""
}

func boolArg(args map[string]any, key string, fallback bool) bool {
	if v, ok := args[key]; ok && v != nil {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return fallback
}

func strSliceArg(args map[string]any, key string) []string {
	raw, ok := args[key]
	if !ok || raw == nil {
		return nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, it := range arr {
		if s := strings.TrimSpace(fmt.Sprint(it)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (s *Server) dispatchCopilotTool(ctx context.Context, tool string, args map[string]any, defaultProjID string) (copilotToolResp, error) {
	projID := strArg(args, "projectId")
	scope, _ := ctx.Value(copilotScopeContextKey{}).(copilotTokenScope)
	if scope.ProjectID != "" && projID != "" && projID != scope.ProjectID {
		// Only these discovery tools explicitly accept a different project.
		switch tool {
		case "project_list", "project_git_status", "task_list", "agent_list":
		default:
			return copilotToolResp{}, errCopilotScope
		}
	}
	if projID == "" {
		projID = defaultProjID
	}

	switch tool {
	case "project_list":
		projects, err := s.store.ListProjects(ctx)
		if err != nil {
			return copilotToolResp{}, err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "共 %d 个已注册项目：\n", len(projects))
		for _, p := range projects {
			fmt.Fprintf(&b, "- `%s` **%s**：仓库 `%s`，默认 SOP `%s`，默认模型 `%s`\n", p.ID, p.Name, p.RepoPath, p.DefaultWorkflowID, p.DefaultModelAlias)
		}
		return copilotToolResp{Text: b.String(), Data: projects}, nil

	case "project_git_status":
		proj, err := s.store.GetProject(ctx, projID)
		if err != nil {
			return copilotToolResp{}, err
		}
		info := s.inspectProjectGit(ctx, proj)
		raw, _ := json.MarshalIndent(info, "", "  ")
		return copilotToolResp{Text: string(raw), Data: info}, nil

	case "project_create":
		name := strArg(args, "name")
		repoPath := strArg(args, "repoPath")
		if name == "" || repoPath == "" {
			return copilotToolResp{}, fmt.Errorf("name 和 repoPath 为必填项")
		}
		now := time.Now().UTC()
		wfID := strArg(args, "defaultWorkflowId")
		if wfID == "" {
			wfID = domain.TemplateIDStandardDelivery
		} else if domain.IsDeprecatedLegacyFlowID(wfID) {
			return copilotToolResp{}, fmt.Errorf("流程 %q 已停用，请使用四阶段标准流程 %q", wfID, domain.TemplateIDStandardDelivery)
		}
		proj := domain.Project{
			ID:                "proj-" + uuid.NewString()[:8],
			Name:              name,
			Description:       strArg(args, "description"),
			RepoPath:          repoPath,
			DefaultWorkflowID: wfID,
			DefaultModelAlias: "implementer",
			CreatedAt:         now,
			UpdatedAt:         now,
		}
		if err := s.store.CreateProject(ctx, proj); err != nil {
			return copilotToolResp{}, err
		}
		s.emitEntityChanged("project", proj.ID, proj.ID, "created")
		return copilotToolResp{
			Text: fmt.Sprintf("已注册新项目「%s」（ID: `%s`，仓库: `%s`）。", proj.Name, proj.ID, proj.RepoPath),
			Action: &domain.PlatformAction{
				ActionID:   uuid.NewString(),
				Status:     "completed",
				EntityType: "project",
				EntityID:   proj.ID,
				Title:      proj.Name,
				Action:     "create",
				Summary:    "仓库: " + proj.RepoPath,
				LinkTarget: "project:" + proj.ID,
			},
			Data: proj,
		}, nil

	case "project_update":
		proj, err := s.store.GetProject(ctx, projID)
		if err != nil {
			return copilotToolResp{}, err
		}
		if v := strArg(args, "name"); v != "" {
			proj.Name = v
		}
		if v := strArg(args, "description"); v != "" {
			proj.Description = v
		}
		if v := strArg(args, "defaultWorkflowId"); v != "" {
			if domain.IsDeprecatedLegacyFlowID(v) {
				return copilotToolResp{}, fmt.Errorf("流程 %q 已停用，请使用四阶段标准流程", v)
			}
			if _, err := s.store.GetWorkflowTemplate(ctx, v); err != nil {
				return copilotToolResp{}, fmt.Errorf("SOP 模板 %q 不存在", v)
			}
			proj.DefaultWorkflowID = v
		}
		if v := strArg(args, "defaultModelAlias"); v != "" {
			proj.DefaultModelAlias = v
		}
		proj.UpdatedAt = time.Now().UTC()
		if err := s.store.UpdateProject(ctx, proj); err != nil {
			return copilotToolResp{}, err
		}
		s.emitEntityChanged("project", proj.ID, proj.ID, "updated")
		return copilotToolResp{
			Text: fmt.Sprintf("已更新项目「%s」配置（默认 SOP: `%s`）。", proj.Name, proj.DefaultWorkflowID),
			Action: &domain.PlatformAction{
				ActionID:   uuid.NewString(),
				Status:     "completed",
				EntityType: "project",
				EntityID:   proj.ID,
				Title:      proj.Name,
				Action:     "update",
				Summary:    "默认 SOP: " + proj.DefaultWorkflowID,
				LinkTarget: "project:" + proj.ID,
			},
			Data: proj,
		}, nil

	case "runtime_providers":
		var projAliases map[string]domain.ModelSpec
		if projID != "" {
			if proj, err := s.store.GetProject(ctx, projID); err == nil {
				projAliases = proj.ModelAliases
			}
		}
		probed := runtime.ProbeLocalProviders(s.engine.Aliases(), projAliases)
		raw, _ := json.MarshalIndent(probed, "", "  ")
		return copilotToolResp{Text: string(raw), Data: probed}, nil

	case "agent_list":
		agents, err := s.store.ListAgents(ctx, projID)
		if err != nil {
			return copilotToolResp{}, err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "当前可用 Agent 共 %d 个：\n", len(agents))
		for _, a := range agents {
			scopeLabel := "全局"
			if a.ProjectID != "" {
				scopeLabel = "项目专属"
			}
			modelDesc := "槽位:" + a.EffectiveModelAlias()
			if a.EffectiveModelAlias() == "" {
				modelDesc = strings.TrimSuffix(a.Provider+"/"+a.Model, "/")
			}
			fmt.Fprintf(&b, "- `%s` **%s**（%s | %s | %s）：%s\n", a.ID, a.Name, scopeLabel, modelDesc, a.SandboxMode, a.Role)
		}
		return copilotToolResp{Text: b.String(), Data: agents}, nil

	case "agent_create":
		scopeStr := strArg(args, "scope")
		agProj := projID
		if scopeStr == "global" {
			agProj = ""
		}
		sb := strArg(args, "sandboxMode")
		if sb == "" {
			sb = "read-only"
		}
		modelAlias := strArg(args, "modelAlias")
		prov := strArg(args, "provider")
		mod := strArg(args, "model")
		if modelAlias != "" {
			prov = ""
			mod = ""
		}
		now := time.Now().UTC()
		ag := domain.Agent{
			ID:                 "agent-" + uuid.NewString()[:8],
			ProjectID:          agProj,
			Name:               strArg(args, "name"),
			Role:               strArg(args, "role"),
			ModelAlias:         modelAlias,
			Provider:           prov,
			Model:              mod,
			SystemPrompt:       strArg(args, "systemPrompt"),
			SandboxMode:        sb,
			AllowPlatformTools: boolArg(args, "allowPlatformTools", false),
			BuiltIn:            false,
			CreatedAt:          now,
			UpdatedAt:          now,
		}
		if err := ag.Validate(); err != nil {
			return copilotToolResp{}, err
		}
		if err := s.store.CreateAgent(ctx, ag); err != nil {
			return copilotToolResp{}, err
		}
		s.emitEntityChanged("agent", ag.ID, ag.ProjectID, "created")
		slotLabel := "槽位 " + ag.EffectiveModelAlias()
		if ag.EffectiveModelAlias() == "" {
			slotLabel = strings.TrimSpace(ag.Provider + " " + ag.Model)
		}
		return copilotToolResp{
			Text: fmt.Sprintf("已创建 Agent「%s」（ID: `%s`，模型类型: `%s`，权限: `%s`）。", ag.Name, ag.ID, slotLabel, ag.SandboxMode),
			Action: &domain.PlatformAction{
				ActionID:   uuid.NewString(),
				Status:     "completed",
				EntityType: "agent",
				EntityID:   ag.ID,
				Title:      ag.Name,
				Action:     "create",
				Summary:    fmt.Sprintf("%s · %s", slotLabel, ag.SandboxMode),
				LinkTarget: "agent:" + ag.ID,
			},
			Data: ag,
		}, nil

	case "agent_update":
		agID := strArg(args, "agentId")
		ag, err := s.store.GetAgent(ctx, agID)
		if err != nil {
			return copilotToolResp{}, err
		}
		if scope.ProjectID != "" && ag.ProjectID != "" && ag.ProjectID != scope.ProjectID {
			return copilotToolResp{}, errCopilotScope
		}
		if v := strArg(args, "name"); v != "" {
			ag.Name = v
		}
		if v := strArg(args, "role"); v != "" {
			ag.Role = v
		}
		if v := strArg(args, "modelAlias"); v != "" {
			ag.ModelAlias = v
			ag.Provider = ""
			ag.Model = ""
			ag.ThinkingLevel = ""
		} else {
			if v := strArg(args, "provider"); v != "" {
				ag.Provider = v
			}
			if _, has := args["model"]; has {
				ag.Model = strArg(args, "model")
			}
		}
		if _, has := args["systemPrompt"]; has {
			ag.SystemPrompt = strArg(args, "systemPrompt")
		}
		if v := strArg(args, "sandboxMode"); v != "" {
			ag.SandboxMode = v
		}
		if _, has := args["allowPlatformTools"]; has {
			ag.AllowPlatformTools = boolArg(args, "allowPlatformTools", ag.AllowPlatformTools)
		}
		ag.UpdatedAt = time.Now().UTC()
		if err := ag.Validate(); err != nil {
			return copilotToolResp{}, err
		}
		if err := s.store.UpdateAgent(ctx, ag); err != nil {
			return copilotToolResp{}, err
		}
		s.emitEntityChanged("agent", ag.ID, ag.ProjectID, "updated")
		slotLabel := "槽位 " + ag.EffectiveModelAlias()
		if ag.EffectiveModelAlias() == "" {
			slotLabel = strings.TrimSpace(ag.Provider + " · " + ag.Model)
		}
		return copilotToolResp{
			Text: fmt.Sprintf("已更新 Agent「%s」（`%s`）。", ag.Name, ag.ID),
			Action: &domain.PlatformAction{
				ActionID:   uuid.NewString(),
				Status:     "completed",
				EntityType: "agent",
				EntityID:   ag.ID,
				Title:      ag.Name,
				Action:     "update",
				Summary:    slotLabel,
				LinkTarget: "agent:" + ag.ID,
			},
			Data: ag,
		}, nil

	case "workflow_list":
		wfs, err := s.listWorkflowsForProject(ctx, projID)
		if err != nil {
			return copilotToolResp{}, err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "当前可用 SOP 流程共 %d 条：\n", len(wfs))
		for _, w := range wfs {
			tag := "全局"
			if w.ProjectID != "" {
				tag = "项目专属"
			}
			keys := make([]string, 0, len(w.Nodes))
			for _, n := range w.Nodes {
				keys = append(keys, n.Name)
			}
			fmt.Fprintf(&b, "- `%s` **%s**（%s，%d 节点）：%s\n", w.ID, w.Name, tag, len(w.Nodes), strings.Join(keys, " → "))
		}
		return copilotToolResp{Text: b.String(), Data: wfs}, nil

	case "workflow_get":
		wf, err := s.store.GetWorkflowTemplate(ctx, strArg(args, "workflowId"))
		if err != nil {
			return copilotToolResp{}, err
		}
		if scope.ProjectID != "" && wf.ProjectID != "" && wf.ProjectID != scope.ProjectID {
			return copilotToolResp{}, errCopilotScope
		}
		raw, _ := json.MarshalIndent(wf, "", "  ")
		return copilotToolResp{Text: string(raw), Data: wf}, nil

	case "workflow_create":
		rawNodes, _ := json.Marshal(args["nodes"])
		var nodes []domain.WorkflowNodeSpec
		if err := json.Unmarshal(rawNodes, &nodes); err != nil || len(nodes) == 0 {
			return copilotToolResp{}, fmt.Errorf("nodes 必须是非空节点数组")
		}
		scopeStr := strArg(args, "scope")
		wfProj := projID
		if scopeStr == "global" {
			wfProj = ""
		}
		id := strArg(args, "id")
		if id == "" {
			id = "sop-" + uuid.NewString()[:8]
		}
		if _, err := s.store.GetWorkflowTemplate(ctx, id); err == nil {
			return copilotToolResp{}, fmt.Errorf("SOP ID %q 已存在，请换一个 ID 或调用 workflow_update", id)
		}
		now := time.Now().UTC()
		for i := range nodes {
			nodes[i].CanSkip = false
		}
		tpl := domain.WorkflowTemplate{
			ID:          id,
			ProjectID:   wfProj,
			Name:        strArg(args, "name"),
			Description: strArg(args, "description"),
			BuiltIn:     false,
			Nodes:       nodes,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := domain.ValidateAndNormalizeWorkflowTemplate(&tpl); err != nil {
			return copilotToolResp{}, err
		}
		flow := domain.DeliveryFlowFromTemplate(tpl)
		if err := domain.ValidateAndNormalizeDeliveryFlow(&flow); err != nil {
			return copilotToolResp{}, fmt.Errorf("%w（若需创建开发阶段子 SOP / 多仓模板，请改用 stage_sop_upsert 工具，传入 stageKey=\"implement\" 与 sopKey）", err)
		}
		if err := s.store.UpsertWorkflowTemplate(ctx, tpl); err != nil {
			return copilotToolResp{}, err
		}
		if boolArg(args, "setAsProjectDefault", false) && projID != "" {
			if proj, err := s.store.GetProject(ctx, projID); err == nil {
				proj.DefaultWorkflowID = tpl.ID
				proj.UpdatedAt = now
				_ = s.store.UpdateProject(ctx, proj)
				s.emitEntityChanged("project", proj.ID, proj.ID, "updated")
			}
		}
		s.emitEntityChanged("workflow", tpl.ID, tpl.ProjectID, "created")
		return copilotToolResp{
			Text: fmt.Sprintf("已创建项目专属 SOP「%s」（ID: `%s`，共 %d 个节点）。", tpl.Name, tpl.ID, len(tpl.Nodes)),
			Action: &domain.PlatformAction{
				ActionID:   uuid.NewString(),
				Status:     "completed",
				EntityType: "workflow",
				EntityID:   tpl.ID,
				Title:      tpl.Name,
				Action:     "create",
				Summary:    fmt.Sprintf("%d 个编排节点 · %s", len(tpl.Nodes), tpl.ID),
				LinkTarget: "workflow:" + tpl.ID,
			},
			Data: tpl,
		}, nil

	case "workflow_update":
		wfID := strArg(args, "workflowId")
		existing, err := s.store.GetWorkflowTemplate(ctx, wfID)
		if err != nil {
			return copilotToolResp{}, err
		}
		if scope.ProjectID != "" && existing.ProjectID != "" && existing.ProjectID != scope.ProjectID {
			return copilotToolResp{}, errCopilotScope
		}
		if existing.BuiltIn {
			return copilotToolResp{}, fmt.Errorf("内置交付流程只读；若需定制阶段或子 SOP 请使用 stage_sop_upsert")
		}
		if v := strArg(args, "name"); v != "" {
			existing.Name = v
		}
		if _, has := args["description"]; has {
			existing.Description = strArg(args, "description")
		}
		if args["nodes"] != nil {
			rawNodes, _ := json.Marshal(args["nodes"])
			var nodes []domain.WorkflowNodeSpec
			if err := json.Unmarshal(rawNodes, &nodes); err != nil || len(nodes) == 0 {
				return copilotToolResp{}, fmt.Errorf("nodes 解析失败或为空")
			}
			for i := range nodes {
				nodes[i].CanSkip = false
			}
			existing.Nodes = nodes
			existing.Edges = nil // re-normalize cleanly
		}
		existing.UpdatedAt = time.Now().UTC()
		if err := domain.ValidateAndNormalizeWorkflowTemplate(&existing); err != nil {
			return copilotToolResp{}, err
		}
		flow := domain.DeliveryFlowFromTemplate(existing)
		if err := domain.ValidateAndNormalizeDeliveryFlow(&flow); err != nil {
			return copilotToolResp{}, fmt.Errorf("%w（若需定制或精简开发阶段子 SOP，请改用 stage_sop_upsert 工具，传入 stageKey=\"implement\" 与 sopKey）", err)
		}
		if err := s.store.UpsertWorkflowTemplate(ctx, existing); err != nil {
			return copilotToolResp{}, err
		}
		s.emitEntityChanged("workflow", existing.ID, existing.ProjectID, "updated")
		return copilotToolResp{
			Text: fmt.Sprintf("已更新 SOP「%s」（共 %d 个节点）。", existing.Name, len(existing.Nodes)),
			Action: &domain.PlatformAction{
				ActionID:   uuid.NewString(),
				Status:     "completed",
				EntityType: "workflow",
				EntityID:   existing.ID,
				Title:      existing.Name,
				Action:     "update",
				Summary:    fmt.Sprintf("%d 个节点", len(existing.Nodes)),
				LinkTarget: "workflow:" + existing.ID,
			},
			Data: existing,
		}, nil

	case "stage_sop_list":
		stageFilter := strArg(args, "stageKey")
		var filterStages []domain.StageKey
		if stageFilter != "" {
			sk, err := parseSupportedStageKey(stageFilter)
			if err != nil {
				return copilotToolResp{}, err
			}
			filterStages = []domain.StageKey{sk}
		} else {
			filterStages = []domain.StageKey{domain.StageClarify, domain.StagePlan, domain.StageImplement}
		}
		var all []domain.StageSOP
		var b strings.Builder
		fmt.Fprintf(&b, "当前项目 `%s` 的阶段 SOP 与开发子模板目录：\n", projID)
		for _, sk := range filterStages {
			list, err := s.store.ListStageSOPsByStage(ctx, projID, sk)
			if err != nil {
				return copilotToolResp{}, err
			}
			for _, item := range list {
				all = append(all, item)
				stepNames := make([]string, 0, len(item.Steps))
				for _, st := range item.Steps {
					stepNames = append(stepNames, fmt.Sprintf("%s(%s)", st.Name, st.Kind))
				}
				meta := ""
				if item.TargetRepo != "" {
					meta += " · 仓库:" + item.TargetRepo
				}
				if item.WhenToUse != "" {
					meta += " · " + item.WhenToUse
				}
				fmt.Fprintf(&b, "- `[%s / %s]` **%s**%s：%s\n", sk, item.EffectiveSOPKey(), item.Name, meta, strings.Join(stepNames, " → "))
			}
		}
		if len(all) == 0 {
			b.WriteString("（暂无项目定制记录，将沿用平台默认 SOP）\n")
		}
		return copilotToolResp{Text: b.String(), Data: all}, nil

	case "stage_sop_upsert":
		if projID == "" {
			return copilotToolResp{}, fmt.Errorf("未指定当前项目 projectId")
		}
		stageStr := strArg(args, "stageKey")
		if stageStr == "" {
			stageStr = string(domain.StageImplement)
		}
		sk, err := parseSupportedStageKey(stageStr)
		if err != nil {
			return copilotToolResp{}, err
		}
		sopKey := strArg(args, "sopKey")
		if sopKey == "" {
			sopKey = domain.SOPKeyDefault
		}
		rawSteps, _ := json.Marshal(args["steps"])
		var steps []domain.StepSpec
		if err := json.Unmarshal(rawSteps, &steps); err != nil || len(steps) == 0 {
			return copilotToolResp{}, fmt.Errorf("steps 必须是非空步骤数组")
		}
		for i := range steps {
			if strings.EqualFold(strings.TrimSpace(string(steps[i].Kind)), "implement") {
				steps[i].Kind = domain.StepKindAgent
			}
			if steps[i].Kind == domain.StepKindAgent && steps[i].GateTool == "" {
				steps[i].GateTool = domain.DefaultGateToolForKind(string(sk))
			} else if steps[i].Kind == domain.StepKindReview && steps[i].GateTool == "" {
				steps[i].GateTool = "submit_review_result"
			}
		}

		now := time.Now().UTC()
		isUpdate := false
		sop := domain.StageSOP{
			ProjectID:   projID,
			StageKey:    sk,
			SOPKey:      sopKey,
			Name:        strArg(args, "name"),
			Description: strArg(args, "description"),
			WhenToUse:   strArg(args, "whenToUse"),
			TargetRepo:  strArg(args, "targetRepo"),
			BuiltIn:     false,
			Steps:       steps,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if existing, getErr := s.store.GetStageSOPByKey(ctx, projID, sk, sopKey); getErr == nil {
			isUpdate = true
			sop.ID = existing.ID
			sop.CreatedAt = existing.CreatedAt
			if sop.Name == "" {
				sop.Name = existing.Name
			}
			if _, hasDesc := args["description"]; !hasDesc {
				sop.Description = existing.Description
			}
			if _, hasWhen := args["whenToUse"]; !hasWhen {
				sop.WhenToUse = existing.WhenToUse
			}
			if _, hasRepo := args["targetRepo"]; !hasRepo {
				sop.TargetRepo = existing.TargetRepo
			}
		}
		if err := domain.ValidateAndNormalizeStageSOP(&sop); err != nil {
			return copilotToolResp{}, err
		}
		sop.ID = domain.ProjectStageSOPID(projID, sk, sop.EffectiveSOPKey())
		if err := s.store.UpsertStageSOP(ctx, sop); err != nil {
			return copilotToolResp{}, err
		}
		actionKind := "created"
		if isUpdate {
			actionKind = "updated"
		}
		s.emitEntityChanged("stage_sop", sop.ID, projID, actionKind)
		verb := "已创建"
		if isUpdate {
			verb = "已更新"
		}
		return copilotToolResp{
			Text: fmt.Sprintf("%s「%s」阶段子 SOP「%s」（`sopKey=%s`，共 %d 个步骤），已同步显示在「研发流程」页面。", verb, domain.StageDisplayName(sk), sop.Name, sop.EffectiveSOPKey(), len(sop.Steps)),
			Action: &domain.PlatformAction{
				ActionID:   uuid.NewString(),
				Status:     "completed",
				EntityType: "stage_sop",
				EntityID:   sop.ID,
				Title:      sop.Name,
				Action:     actionKind,
				Summary:    fmt.Sprintf("%s · %s · %d 个步骤", domain.StageDisplayName(sk), sop.EffectiveSOPKey(), len(sop.Steps)),
				LinkTarget: fmt.Sprintf("stage-sop:%s:%s", sk, sop.EffectiveSOPKey()),
			},
			Data: sop,
		}, nil

	case "stage_sop_delete":
		if projID == "" {
			return copilotToolResp{}, fmt.Errorf("未指定当前项目 projectId")
		}
		sk, err := parseSupportedStageKey(strArg(args, "stageKey"))
		if err != nil {
			return copilotToolResp{}, err
		}
		sopKey := strArg(args, "sopKey")
		if sopKey == "" {
			sopKey = domain.SOPKeyDefault
		}
		if err := s.store.DeleteStageSOPByKey(ctx, projID, sk, sopKey); err != nil {
			return copilotToolResp{}, err
		}
		id := domain.ProjectStageSOPID(projID, sk, sopKey)
		s.emitEntityChanged("stage_sop", id, projID, "deleted")
		return copilotToolResp{
			Text: fmt.Sprintf("已删除「%s」阶段子 SOP `%s`。", domain.StageDisplayName(sk), sopKey),
			Data: map[string]any{"deleted": true, "stageKey": sk, "sopKey": sopKey},
		}, nil

	case "task_list":
		tasks, err := s.store.ListTasks(ctx, projID)
		if err != nil {
			return copilotToolResp{}, err
		}
		latestRuns, err := s.store.ListLatestRunsByProject(ctx, projID)
		if err != nil {
			return copilotToolResp{}, err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "当前项目共有 %d 条需求任务：\n", len(tasks))
		for _, t := range tasks {
			runInfo := ""
			if r, ok := latestRuns[t.ID]; ok {
				runInfo = fmt.Sprintf(" | Run `%.8s` (%s, SOP: %s)", r.ID, r.Status, r.TemplateSnapshot.Name)
			}
			fmt.Fprintf(&b, "- `%s` **%s** [%s]%s\n", t.ID, t.Title, t.Status, runInfo)
		}
		return copilotToolResp{Text: b.String(), Data: tasks}, nil

	case "task_create":
		title := strArg(args, "title")
		if title == "" {
			return copilotToolResp{}, fmt.Errorf("title 不能为空")
		}
		autoStart := boolArg(args, "autoStart", true)
		created, err := s.engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{
			ProjectID:          projID,
			Title:              title,
			BusinessSymptom:    strArg(args, "businessSymptom"),
			WorkflowTemplateID: strArg(args, "workflowTemplateId"),
			AutoStart:          autoStart,
		})
		if err != nil {
			return copilotToolResp{}, err
		}
		startedMsg := "（待启动）"
		if autoStart && len(created.Run.TemplateSnapshot.Nodes) > 0 {
			entry := created.Run.TemplateSnapshot.Nodes[0]
			if entry.Kind == "implement" {
				_, _ = s.engine.StartAdvanceAsync(ctx, workflow.AdvanceRunInput{RunID: created.Run.ID, Async: true})
			} else {
				_ = s.engine.StartNodeAsync(workflow.ExecuteNodeInput{
					PreferredMemberID: workflow.PreferredMemberID(ctx),
					RunID:             created.Run.ID,
					NodeKey:           entry.Key,
					TriggeredBy:       "initial",
				})
			}
			startedMsg = fmt.Sprintf("，已自动启动首节点「%s」", entry.Name)
		}
		s.emitEntityChanged("task", created.Task.ID, created.Task.ProjectID, "created")
		return copilotToolResp{
			Text: fmt.Sprintf("已创建需求任务「%s」（Task: `%s`，Run: `%s`，SOP: %s）%s。", created.Task.Title, created.Task.ID, created.Run.ID, created.Run.TemplateSnapshot.Name, startedMsg),
			Action: &domain.PlatformAction{
				ActionID:   uuid.NewString(),
				Status:     "completed",
				EntityType: "task",
				EntityID:   created.Task.ID,
				Title:      created.Task.Title,
				Action:     "create",
				Summary:    fmt.Sprintf("SOP: %s%s", created.Run.TemplateSnapshot.Name, startedMsg),
				LinkTarget: "task:" + created.Task.ID,
			},
			Data: created,
		}, nil

	case "run_advance":
		runID := strArg(args, "runId")
		run, err := s.store.GetRun(ctx, runID)
		if err != nil {
			return copilotToolResp{}, err
		}
		if scope.ProjectID != "" && run.ProjectID != "" && run.ProjectID != scope.ProjectID {
			return copilotToolResp{}, errCopilotScope
		}
		plan, err := s.engine.StartAdvanceAsync(ctx, workflow.AdvanceRunInput{RunID: runID, Async: true})
		if err != nil {
			return copilotToolResp{}, err
		}
		s.emitEntityChanged("run", runID, run.ProjectID, "advanced")
		return copilotToolResp{
			Text: fmt.Sprintf("已触发 Run `%s` 推进至下一节点 `%s`。", runID, plan.TargetNodeKey),
			Action: &domain.PlatformAction{
				ActionID:   uuid.NewString(),
				Status:     "completed",
				EntityType: "run",
				EntityID:   run.TaskID,
				Title:      "推进 SOP 执行",
				Action:     "advance",
				Summary:    "目标节点: " + plan.TargetNodeKey,
				LinkTarget: "task:" + run.TaskID,
			},
			Data: plan,
		}, nil

	case "run_return_to_implement":
		runID := strArg(args, "runId")
		run, err := s.store.GetRun(ctx, runID)
		if err != nil {
			return copilotToolResp{}, err
		}
		if scope.ProjectID != "" && run.ProjectID != "" && run.ProjectID != scope.ProjectID {
			return copilotToolResp{}, errCopilotScope
		}
		nodeKey := strArg(args, "nodeKey")
		if nodeKey == "" {
			nodeKey = "check"
		}
		plan, err := s.engine.StartReturnCheckToImplementAsync(ctx, workflow.ReturnToImplementInput{
			RunID:          runID,
			CheckNodeKey:   nodeKey,
			PromptOverride: strArg(args, "reason"),
			Async:          true,
		})
		if err != nil {
			return copilotToolResp{}, err
		}
		s.emitEntityChanged("run", runID, run.ProjectID, "advanced")
		return copilotToolResp{
			Text: fmt.Sprintf("已将 Run `%s` 退回编码节点 `%s` 修复。", runID, plan.TargetNodeKey),
			Action: &domain.PlatformAction{
				ActionID:   uuid.NewString(),
				Status:     "completed",
				EntityType: "run",
				EntityID:   run.TaskID,
				Title:      "退回编码修复",
				Action:     "return",
				Summary:    "目标节点: " + plan.TargetNodeKey,
				LinkTarget: "task:" + run.TaskID,
			},
			Data: plan,
		}, nil

	case "run_diff":
		runID := strArg(args, "runId")
		run, err := s.store.GetRun(ctx, runID)
		if err != nil {
			return copilotToolResp{}, err
		}
		if scope.ProjectID != "" && run.ProjectID != "" && run.ProjectID != scope.ProjectID {
			return copilotToolResp{}, errCopilotScope
		}
		diff := s.runDiff(ctx, run)
		raw, _ := json.MarshalIndent(diff, "", "  ")
		return copilotToolResp{Text: string(raw), Data: diff}, nil

	case "knowledge_search", "knowledge_list":
		if s.knowledge == nil {
			return copilotToolResp{}, errKnowledgeUnavailable
		}
		projID = defaultProjID
		limit := 20
		if raw := strArg(args, "limit"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 {
				return copilotToolResp{}, fmt.Errorf("limit 必须为正整数")
			}
			limit = min(parsed, 20)
		}
		query := strArg(args, "query")
		items, err := s.knowledge.SearchEffective(ctx, projID, query, domain.KnowledgeKind(strArg(args, "kind")), limit)
		if err != nil {
			return copilotToolResp{}, err
		}
		if err := s.logCopilotKnowledgeAccess(ctx, domain.KnowledgeAccessLog{ProjectID: projID, Action: "search", Query: query, HitCount: len(items)}); err != nil {
			return copilotToolResp{}, err
		}
		summaries := make([]domain.KnowledgeSummary, 0, len(items))
		for _, item := range items {
			summaries = append(summaries, item.Summary())
		}
		raw, _ := json.Marshal(summaries)
		return copilotToolResp{Text: string(raw), Data: summaries}, nil

	case "knowledge_read", "knowledge_flag":
		if s.knowledge == nil {
			return copilotToolResp{}, errKnowledgeUnavailable
		}
		projID = defaultProjID
		item, err := s.knowledge.ReadEffective(ctx, projID, strArg(args, "id"))
		if err != nil {
			return copilotToolResp{}, err
		}
		log := domain.KnowledgeAccessLog{ProjectID: projID, KnowledgeItemID: item.ID, KnowledgeVersion: item.Version}
		if tool == "knowledge_flag" {
			reason := strArg(args, "reason")
			updated, err := s.knowledge.ApplyFeedback(ctx, domain.KnowledgeFeedback{KnowledgeItemID: item.ID, Reason: reason, Detail: strArg(args, "detail")})
			if err != nil {
				return copilotToolResp{}, err
			}
			s.emitEntityChanged("knowledge", updated.ID, updated.ProjectID, "updated")
			log.Action, log.Reason = "flag", reason
			if err := s.logCopilotKnowledgeAccess(ctx, log); err != nil {
				return copilotToolResp{}, err
			}
			return copilotToolResp{Text: "已记录知识反馈。"}, nil
		}
		log.Action = "read"
		if err := s.logCopilotKnowledgeAccess(ctx, log); err != nil {
			return copilotToolResp{}, err
		}
		raw, _ := json.Marshal(item)
		return copilotToolResp{Text: string(raw), Data: item}, nil

	case "knowledge_create":
		if s.knowledge == nil {
			return copilotToolResp{}, errKnowledgeUnavailable
		}
		projID = defaultProjID
		kind := domain.KnowledgeKind(strArg(args, "kind"))
		if kind == "" {
			kind = domain.KnowledgeKindPitfall
		}
		itemProjectID := projID
		switch strArg(args, "scope") {
		case "team":
			itemProjectID = ""
		case "", "project":
		default:
			return copilotToolResp{}, fmt.Errorf("scope 必须为 team 或 project")
		}
		item, err := s.knowledge.CreateItem(ctx, domain.KnowledgeItem{
			ProjectID:      itemProjectID,
			SourceType:     "copilot",
			EvidenceAnchor: strArg(args, "evidenceAnchor"),
			Tags:           strSliceArg(args, "tags"),
			Kind:           kind,
			Title:          strArg(args, "title"),
			Content:        strArg(args, "content"),
			Status:         domain.KnowledgeStatusCandidate,
		})
		if err != nil {
			return copilotToolResp{}, err
		}
		s.emitEntityChanged("knowledge", item.ID, item.ProjectID, "created")
		return copilotToolResp{
			Text: fmt.Sprintf("已提交待采纳知识候选「%s」（ID: `%s`）。", item.Title, item.ID),
			Action: &domain.PlatformAction{
				ActionID:   uuid.NewString(),
				Status:     "completed",
				EntityType: "knowledge",
				EntityID:   item.ID,
				Title:      item.Title,
				Action:     "create",
				Summary:    "待采纳候选 · " + string(item.Kind),
				LinkTarget: "knowledge:" + item.ID,
			},
			Data: item,
		}, nil

	default:
		return copilotToolResp{}, fmt.Errorf("未知平台工具: %s", tool)
	}
}

type copilotScopeContextKey struct{}

func (s *Server) logCopilotKnowledgeAccess(ctx context.Context, log domain.KnowledgeAccessLog) error {
	log.Actor = "copilot"
	if scope, ok := ctx.Value(copilotScopeContextKey{}).(copilotTokenScope); ok {
		log.SessionID = scope.SessionID
	}
	return recordKnowledgeAccess(ctx, s.store, log)
}
