package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/puddle/v2"

	"github.com/ScWen7/AgentPlatform/internal/chat"
	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/harness"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/runner"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

// SettingKeyGlobalAliases is the app_settings key storing user-edited local model alias mappings.
const SettingKeyGlobalAliases = "global_aliases"

// Server exposes the AgentPlatform REST API, SSE stream, and embedded React SPA.
type Server struct {
	runnerHub     *runner.Hub
	runnerHandler http.Handler
	publicBaseURL *url.URL
	store         repo.Store
	engine        *workflow.Engine
	knowledge     *knowledge.Service
	harness       *harness.Service
	chat          *chat.Service
	appEvents     *appEventHub
	copilotTokens *copilotTokenStore
	contextTokens *contextTokenStore
	webFS         fs.FS
	mux           *http.ServeMux
}

// NewServer constructs the HTTP handler with all API routes and optional embedded web assets.
func NewServer(store repo.Store, engine *workflow.Engine, knowledgeSvc *knowledge.Service, webFS fs.FS) *Server {
	var harnessSvc *harness.Service
	if engine != nil && engine.HarnessService() != nil {
		harnessSvc = engine.HarnessService()
	} else if store != nil {
		harnessSvc = harness.NewService(store)
	}
	s := &Server{
		store:         store,
		engine:        engine,
		knowledge:     knowledgeSvc,
		harness:       harnessSvc,
		appEvents:     newAppEventHub(),
		copilotTokens: newCopilotTokenStore(),
		contextTokens: newContextTokenStore(),
		webFS:         webFS,
		mux:           http.NewServeMux(),
	}
	if s.engine != nil {
		s.engine.OnEntityChanged = s.emitEntityChanged
		s.engine.OnNotificationCreated = s.emitNotificationCreated
	}
	s.registerRoutes()
	return s
}

// SetChatService attaches the Platform Copilot chat service for /api/chat/* endpoints.
func (s *Server) SetChatService(chatSvc *chat.Service) {
	s.chat = chatSvc
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	runnerRequest := strings.HasPrefix(r.URL.Path, "/api/runner/")
	if strings.HasPrefix(r.URL.Path, "/api/") {
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			if !runnerRequest && !s.allowOrigin(r) {
				writeErr(w, http.StatusForbidden, errors.New("拒绝跨源写请求"))
				return
			}
			limit := int64(2 << 20)
			if strings.HasPrefix(r.URL.Path, "/api/harness/import/") || isRunnerCallback(r.URL.Path) {
				limit = 20 << 20
			}
			if r.ContentLength > limit {
				writeErr(w, http.StatusRequestEntityTooLarge, &http.MaxBytesError{Limit: limit})
				return
			}
			if r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, limit)
				if r.ContentLength < 0 && !runnerRequest {
					b, err := io.ReadAll(r.Body)
					if err != nil {
						writeErr(w, http.StatusBadRequest, err)
						return
					}
					r.Body = io.NopCloser(bytes.NewReader(b))
				}
			}
		}
	}
	if runnerRequest {
		s.mux.ServeHTTP(w, r)
		return
	}
	s.serveAuthenticated(w, r)
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("/api/runner/", s.handleRunner)
	s.mux.HandleFunc("GET /api/runners", s.handleListRunners)
	s.mux.HandleFunc("GET /api/me/runner-tokens", s.handleListRunnerTokens)
	s.mux.HandleFunc("POST /api/me/runner-tokens", s.handleCreateRunnerToken)
	s.mux.HandleFunc("DELETE /api/me/runner-tokens/{id}", s.handleRevokeRunnerToken)
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/events", s.handleAppEventsSSE)
	s.mux.HandleFunc("POST /api/copilot/tool", s.handleCopilotTool)
	s.mux.HandleFunc("POST /api/context-mcp/tool", s.handleContextMCPTool)
	s.registerAuthRoutes()
	s.mux.HandleFunc("GET /api/notifications", s.handleListNotifications)
	s.mux.HandleFunc("POST /api/notifications/{id}/read", s.handleReadNotification)
	s.mux.HandleFunc("POST /api/notifications/read-all", s.handleReadAllNotifications)

	// Layer-1 Delivery Flows & Layer-2 Stage SOPs
	s.mux.HandleFunc("GET /api/flows", s.handleListFlows)
	s.mux.HandleFunc("POST /api/flows", s.handleCreateFlow)
	s.mux.HandleFunc("GET /api/flows/{id}", s.handleGetFlow)
	s.mux.HandleFunc("PUT /api/flows/{id}", s.handleUpdateFlow)
	s.mux.HandleFunc("DELETE /api/flows/{id}", s.handleDeleteFlow)
	s.mux.HandleFunc("GET /api/stage-sops", s.handleListPlatformStageSOPs)
	s.mux.HandleFunc("PUT /api/stage-sops/{stageKey}", s.handleUpdatePlatformStageSOP)
	s.mux.HandleFunc("GET /api/projects/{id}/stage-sops", s.handleListProjectStageSOPs)
	s.mux.HandleFunc("GET /api/projects/{id}/stage-sops/{stageKey}", s.handleGetProjectStageSOP)
	s.mux.HandleFunc("PUT /api/projects/{id}/stage-sops/{stageKey}", s.handleUpdateProjectStageSOP)
	s.mux.HandleFunc("DELETE /api/projects/{id}/stage-sops/{stageKey}", s.handleDeleteProjectStageSOP)
	s.mux.HandleFunc("GET /api/projects/{id}/stage-sops/{stageKey}/{sopKey}", s.handleGetProjectStageSOPByKey)
	s.mux.HandleFunc("PUT /api/projects/{id}/stage-sops/{stageKey}/{sopKey}", s.handleUpdateProjectStageSOPByKey)
	s.mux.HandleFunc("DELETE /api/projects/{id}/stage-sops/{stageKey}/{sopKey}", s.handleDeleteProjectStageSOPByKey)

	// Projects, Agents & Legacy SOP Workflows (compat)
	s.mux.HandleFunc("GET /api/projects", s.handleListProjects)
	s.mux.HandleFunc("POST /api/projects", s.handleCreateProject)
	s.mux.HandleFunc("GET /api/projects/{id}", s.handleGetProject)
	s.mux.HandleFunc("PATCH /api/projects/{id}", s.handleUpdateProject)
	s.mux.HandleFunc("GET /api/projects/{id}/files", s.handleListProjectFiles)
	s.mux.HandleFunc("GET /api/projects/{id}/git", s.handleGetProjectGit)
	s.mux.HandleFunc("GET /api/projects/{id}/worktrees", s.handleListProjectWorktrees)
	s.mux.HandleFunc("GET /api/runtime/availability", s.handleGetRuntimeAvailability)
	s.mux.HandleFunc("GET /api/runtime/providers", s.handleGetRuntimeProviders)
	s.mux.HandleFunc("GET /api/analytics", s.handleGetAnalytics)
	s.mux.HandleFunc("GET /api/agents", s.handleListAgents)
	s.mux.HandleFunc("POST /api/agents", s.handleCreateAgent)
	s.mux.HandleFunc("GET /api/agents/{id}", s.handleGetAgent)
	s.mux.HandleFunc("PUT /api/agents/{id}", s.handleUpdateAgent)
	s.mux.HandleFunc("DELETE /api/agents/{id}", s.handleDeleteAgent)
	s.mux.HandleFunc("GET /api/workflows", s.handleListWorkflows)
	s.mux.HandleFunc("POST /api/workflows", s.handleCreateWorkflow)
	s.mux.HandleFunc("GET /api/workflows/{id}", s.handleGetWorkflow)
	s.mux.HandleFunc("PUT /api/workflows/{id}", s.handleUpdateWorkflow)
	s.mux.HandleFunc("DELETE /api/workflows/{id}", s.handleDeleteWorkflow)
	s.mux.HandleFunc("GET /api/aliases", s.handleGetAliases)
	s.mux.HandleFunc("PUT /api/aliases", s.handleUpdateAliases)
	s.mux.HandleFunc("GET /api/me/aliases", s.handleGetAliases)
	s.mux.HandleFunc("PUT /api/me/aliases", s.handleUpdateAliases)

	// Tasks, Agreement versioning & Business Acceptance
	s.mux.HandleFunc("GET /api/tasks", s.handleListTasks)
	s.mux.HandleFunc("POST /api/tasks", s.handleCreateTask)
	s.mux.HandleFunc("GET /api/tasks/{id}", s.handleGetTask)
	s.mux.HandleFunc("DELETE /api/tasks/{id}", s.handleDeleteTask)
	s.mux.HandleFunc("POST /api/tasks/{id}/agreement", s.handleUpdateAgreement)
	s.mux.HandleFunc("POST /api/tasks/{id}/accept", s.handleDecideAcceptance)
	s.mux.HandleFunc("POST /api/tasks/{id}/assign", s.handleAssignTask)

	// Runs, Multi-turn Alignment (reply/confirm), Advance, Check bounce, Stop, Diff, Retry, SSE Stream & Human Gates
	s.mux.HandleFunc("GET /api/runs/{id}", s.handleGetRun)
	s.mux.HandleFunc("GET /api/runs/{id}/workspace-state", s.handleRunWorkspaceState)
	s.mux.HandleFunc("GET /api/attempts/{id}/events", s.handleAttemptHistory)
	s.mux.HandleFunc("GET /api/runs/{id}/diff", s.handleGetRunDiff)
	s.mux.HandleFunc("GET /api/runs/{id}/events", s.handleRunEventsSSE)
	s.mux.HandleFunc("POST /api/runs/{id}/advance", s.handleAdvanceRun)
	s.mux.HandleFunc("POST /api/runs/{id}/stop", s.handleStopRun)
	s.mux.HandleFunc("POST /api/runs/{id}/switch-worktree", s.handleSwitchQueuedRunToWorktree)
	s.mux.HandleFunc("POST /api/runs/{id}/takeover", s.handleTakeoverRun)
	s.mux.HandleFunc("POST /api/runs/{id}/handback", s.handleHandbackRun)
	s.mux.HandleFunc("POST /api/runs/{id}/steer", s.handleSteerRun)
	s.mux.HandleFunc("POST /api/runs/{id}/open-workspace", s.handleOpenWorkspace)
	s.mux.HandleFunc("POST /api/runs/{id}/context-token", s.handleMintContextToken)
	s.mux.HandleFunc("PATCH /api/runs/{id}/workflow", s.handleSwitchRunWorkflow)
	s.mux.HandleFunc("POST /api/runs/{id}/nodes/{nodeKey}/reply", s.handleReplyStage)
	s.mux.HandleFunc("POST /api/runs/{id}/nodes/{nodeKey}/confirm", s.handleConfirmStage)
	s.mux.HandleFunc("POST /api/runs/{id}/nodes/{nodeKey}/retry", s.handleRetryNode)
	s.mux.HandleFunc("POST /api/runs/{id}/nodes/{nodeKey}/return-to-implement", s.handleReturnCheckToImplement)
	s.mux.HandleFunc("POST /api/runs/{id}/stages/{stageKey}/steps/{stepKey}/retry", s.handleRetryStageStep)
	s.mux.HandleFunc("POST /api/runs/{id}/stages/{stageKey}/steps/{stepKey}/retry-latest-check", s.handleRetryStageStep)
	s.mux.HandleFunc("POST /api/runs/{id}/stages/{stageKey}/steps/{stepKey}/waive", s.handleWaiveStageStep)
	s.mux.HandleFunc("POST /api/runs/{id}/stages/{stageKey}/plan-nodes/{nodeKey}/retry", s.handleRetryPlanNode)
	s.mux.HandleFunc("POST /api/runs/{id}/plan-nodes/{nodeKey}/signal", s.handleSignalPlanNode)
	s.mux.HandleFunc("POST /api/runs/{id}/stages/{stageKey}/rework", s.handleReworkStage)
	s.mux.HandleFunc("POST /api/runs/{id}/stages/{stageKey}/skip", s.handleSkipStage)
	s.mux.HandleFunc("POST /api/runs/{id}/distill", s.handleTriggerDistill)
	s.mux.HandleFunc("POST /api/human-gates/{id}/resolve", s.handleResolveHumanGate)

	// Built-in Read-only Chatbot
	s.registerChatRoutes()

	s.mux.HandleFunc("GET /api/knowledge", s.handleListKnowledge)
	s.mux.HandleFunc("GET /api/knowledge/search", s.handleTrialSearch)
	s.mux.HandleFunc("GET /api/knowledge/access-logs", s.handleKnowledgeLogs)
	s.mux.HandleFunc("GET /api/knowledge/health", s.handleKnowledgeHealth)
	s.mux.HandleFunc("GET /api/knowledge/{id}", s.handleGetKnowledge)
	s.mux.HandleFunc("POST /api/knowledge", s.handleCreateKnowledge)
	s.mux.HandleFunc("PUT /api/knowledge/{id}", s.handleUpdateKnowledge)
	for _, action := range []string{"adopt", "reject", "confirm", "deprecate", "reactivate", "dismiss", "feedback"} {
		s.mux.HandleFunc("POST /api/knowledge/{id}/"+action, s.handleKnowledgeAction)
	}
	s.mux.HandleFunc("POST /api/knowledge/{id}/promote-rule", s.handlePromoteKnowledge)

	// Team & Project Harness (Rules & Skills)
	s.mux.HandleFunc("GET /api/harness/assets", s.handleListHarnessAssets)
	s.mux.HandleFunc("POST /api/harness/assets", s.handleCreateHarnessAsset)
	s.mux.HandleFunc("GET /api/harness/assets/{id}", s.handleGetHarnessAsset)
	s.mux.HandleFunc("PUT /api/harness/assets/{id}/draft", s.handleUpdateHarnessDraft)
	s.mux.HandleFunc("POST /api/harness/assets/{id}/publish", s.handlePublishHarnessAsset)
	s.mux.HandleFunc("DELETE /api/harness/assets/{id}", s.handleArchiveHarnessAsset)
	s.mux.HandleFunc("POST /api/harness/import/preview", s.handlePreviewHarnessImport)
	s.mux.HandleFunc("POST /api/harness/import/apply", s.handleApplyHarnessImport)
	s.mux.HandleFunc("POST /api/harness/import/zip/preview", s.handlePreviewHarnessZIPImport)
	s.mux.HandleFunc("POST /api/harness/import/dir/preview", s.handlePreviewHarnessDirImport)
	s.mux.HandleFunc("POST /api/harness/import/bundle/apply", s.handleApplyHarnessBundleImport)
	s.mux.HandleFunc("GET /api/harness/bindings", s.handleListHarnessBindings)
	s.mux.HandleFunc("POST /api/harness/bindings", s.handleCreateHarnessBinding)
	s.mux.HandleFunc("DELETE /api/harness/bindings/{id}", s.handleDeleteHarnessBinding)
	s.mux.HandleFunc("GET /api/harness/resolve", s.handleResolveHarness)

	// Embedded Web SPA fallback
	s.mux.HandleFunc("/", s.handleSPA)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"time":   time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := s.store.ListProjects(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if projects == nil {
		projects = []domain.Project{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": projects})
}

func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var in domain.Project
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("name is required"))
		return
	}
	if err := workflow.ValidateStageOwners(r.Context(), s.store, in.DefaultStageOwners); err != nil {
		writeAssignmentError(w, err)
		return
	}
	now := time.Now().UTC()
	if in.ID == "" {
		in.ID = uuid.NewString()
	}
	if in.DefaultWorkflowID == "" {
		in.DefaultWorkflowID = domain.TemplateIDStandardDelivery
	} else if domain.IsDeprecatedLegacyFlowID(in.DefaultWorkflowID) {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("流程 %q 已停用，项目默认流程需使用四阶段研发流程", in.DefaultWorkflowID))
		return
	}
	if in.DefaultWorkflowID != domain.TemplateIDStandardDelivery {
		if _, err := s.store.GetWorkflowTemplate(r.Context(), in.DefaultWorkflowID); err != nil {
			if errors.Is(err, repo.ErrNotFound) {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("流程 %q 不存在", in.DefaultWorkflowID))
			} else {
				writeStoreErr(w, err)
			}
			return
		}
	}
	if in.DefaultModelAlias == "" {
		in.DefaultModelAlias = "implementer"
	}
	in.CreatedAt = now
	in.UpdatedAt = now
	if err := s.store.CreateProject(r.Context(), in); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.emitEntityChanged("project", in.ID, in.ID, "created")
	writeJSON(w, http.StatusCreated, in)
}

func (s *Server) handleUpdateProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	proj, err := s.store.GetProject(r.Context(), id)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	var patch struct {
		Name                 *string                      `json:"name"`
		Description          *string                      `json:"description"`
		RepoPath             *string                      `json:"repoPath"`
		Repos                *[]domain.ProjectRepo        `json:"repos"`
		DefaultWorkflowID    *string                      `json:"defaultWorkflowId"`
		DefaultModelAlias    *string                      `json:"defaultModelAlias"`
		PreviewURLTemplate   *string                      `json:"previewUrlTemplate"`
		ModelAliases         *map[string]domain.ModelSpec `json:"modelAliases"`
		ImplementMaxParallel *int                         `json:"implementMaxParallel"`
		DefaultStageOwners   map[domain.StageKey]string   `json:"defaultStageOwners"`
	}
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if patch.Name != nil && strings.TrimSpace(*patch.Name) != "" {
		proj.Name = strings.TrimSpace(*patch.Name)
	}
	if patch.Description != nil {
		proj.Description = strings.TrimSpace(*patch.Description)
	}
	if patch.RepoPath != nil {
		proj.RepoPath = strings.TrimSpace(*patch.RepoPath)
	}
	if patch.Repos != nil {
		proj.Repos = *patch.Repos
	}
	if patch.DefaultStageOwners != nil {
		if err := workflow.ValidateStageOwners(r.Context(), s.store, patch.DefaultStageOwners); err != nil {
			writeAssignmentError(w, err)
			return
		}
		proj.DefaultStageOwners = patch.DefaultStageOwners
	}
	if patch.DefaultWorkflowID != nil && strings.TrimSpace(*patch.DefaultWorkflowID) != "" {
		wfID := strings.TrimSpace(*patch.DefaultWorkflowID)
		if domain.IsDeprecatedLegacyFlowID(wfID) {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("流程 %q 已停用，项目默认流程需使用四阶段研发流程", wfID))
			return
		}
		if _, wfErr := s.store.GetWorkflowTemplate(r.Context(), wfID); wfErr != nil {
			if errors.Is(wfErr, repo.ErrNotFound) {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("workflow template %q not found", wfID))
				return
			}
			writeErr(w, http.StatusInternalServerError, wfErr)
			return
		}
		proj.DefaultWorkflowID = wfID
	}
	if patch.DefaultModelAlias != nil {
		proj.DefaultModelAlias = strings.TrimSpace(*patch.DefaultModelAlias)
	}
	if patch.PreviewURLTemplate != nil {
		proj.PreviewURLTemplate = strings.TrimSpace(*patch.PreviewURLTemplate)
	}
	if patch.ModelAliases != nil {
		cleaned := make(map[string]domain.ModelSpec, len(*patch.ModelAliases))
		for k, spec := range *patch.ModelAliases {
			key := strings.TrimSpace(k)
			spec.Provider = strings.TrimSpace(spec.Provider)
			spec.Model = strings.TrimSpace(spec.Model)
			spec.ThinkingLevel = strings.TrimSpace(spec.ThinkingLevel)
			if key == "" || spec.Provider == "" {
				continue
			}
			cleaned[key] = spec
		}
		proj.ModelAliases = cleaned
	}
	if patch.ImplementMaxParallel != nil {
		v := *patch.ImplementMaxParallel
		if v < 1 {
			v = 1
		}
		if v > 8 {
			v = 8
		}
		proj.ImplementMaxParallel = v
	}
	proj.UpdatedAt = time.Now().UTC()
	if err := s.store.UpdateProject(r.Context(), proj); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.emitEntityChanged("project", proj.ID, proj.ID, "updated")
	writeJSON(w, http.StatusOK, proj)
}

func (s *Server) handleGetProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.store.GetProject(r.Context(), r.PathValue("id"))
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) listWorkflowsForProject(ctx context.Context, projectID string) ([]domain.WorkflowTemplate, error) {
	tpls, err := s.store.ListWorkflowTemplates(ctx)
	if err != nil {
		return nil, err
	}
	if projectID == "" {
		return tpls, nil
	}
	out := make([]domain.WorkflowTemplate, 0, len(tpls))
	for _, t := range tpls {
		if t.ProjectID == "" || t.ProjectID == projectID {
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *Server) handleListWorkflows(w http.ResponseWriter, r *http.Request) {
	tpls, err := s.listWorkflowsForProject(r.Context(), strings.TrimSpace(r.URL.Query().Get("projectId")))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"workflows": nonNil(tpls)})
}

func (s *Server) handleGetWorkflow(w http.ResponseWriter, r *http.Request) {
	tpl, err := s.store.GetWorkflowTemplate(r.Context(), r.PathValue("id"))
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, tpl)
}

func (s *Server) handleCreateWorkflow(w http.ResponseWriter, r *http.Request) {
	var in domain.WorkflowTemplate
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(in.ID) == "" {
		in.ID = "sop-" + uuid.NewString()[:8]
	} else if _, err := s.store.GetWorkflowTemplate(r.Context(), strings.TrimSpace(in.ID)); err == nil {
		writeErr(w, http.StatusConflict, fmt.Errorf("SOP 模板 ID %q 已存在", in.ID))
		return
	}
	in.BuiltIn = false
	if err := domain.ValidateAndNormalizeWorkflowTemplate(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	flow := domain.DeliveryFlowFromTemplate(in)
	if err := domain.ValidateAndNormalizeDeliveryFlow(&flow); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("%w（开发子模板与阶段步骤配置请使用 /api/projects/{id}/stage-sops/{stageKey}/{sopKey}）", err))
		return
	}
	now := time.Now().UTC()
	in.CreatedAt = now
	in.UpdatedAt = now
	if err := s.store.UpsertWorkflowTemplate(r.Context(), in); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.emitEntityChanged("workflow", in.ID, in.ProjectID, "created")
	writeJSON(w, http.StatusCreated, in)
}

func (s *Server) handleUpdateWorkflow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, err := s.store.GetWorkflowTemplate(r.Context(), id)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if existing.BuiltIn {
		writeErr(w, http.StatusForbidden, fmt.Errorf("内置 SOP 模板只读，请点击「复制新建」自定义"))
		return
	}
	var in domain.WorkflowTemplate
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.ID = existing.ID
	in.BuiltIn = false
	in.CreatedAt = existing.CreatedAt
	in.UpdatedAt = time.Now().UTC()
	// Regenerate edges from updated nodes when edges weren't explicitly provided.
	if err := domain.ValidateAndNormalizeWorkflowTemplate(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	flow := domain.DeliveryFlowFromTemplate(in)
	if err := domain.ValidateAndNormalizeDeliveryFlow(&flow); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("%w（开发子模板与阶段步骤配置请使用 /api/projects/{id}/stage-sops/{stageKey}/{sopKey}）", err))
		return
	}
	if err := s.store.UpsertWorkflowTemplate(r.Context(), in); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.emitEntityChanged("workflow", in.ID, in.ProjectID, "updated")
	writeJSON(w, http.StatusOK, in)
}

func (s *Server) handleDeleteWorkflow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, err := s.store.GetWorkflowTemplate(r.Context(), id)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if existing.BuiltIn {
		writeErr(w, http.StatusBadRequest, errors.New("内置流程不可删除"))
		return
	}
	if err := s.store.DeleteWorkflowTemplate(r.Context(), id); err != nil {
		writeStoreErr(w, err)
		return
	}
	s.emitEntityChanged("workflow", id, existing.ProjectID, "deleted")
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) effectiveAliasesForUser(ctx context.Context, userID string) runtime.AliasConfig {
	base := s.engine.Aliases()
	if strings.TrimSpace(userID) == "" {
		return base
	}
	raw, err := s.store.GetSetting(ctx, runtime.UserAliasesSettingKey(userID))
	if err != nil {
		return base
	}
	var cfg runtime.AliasConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return base
	}
	if cfg.Aliases == nil {
		cfg.Aliases = make(map[string]domain.ModelSpec)
	}
	if cfg.DefaultAlias == "" {
		cfg.DefaultAlias = base.DefaultAlias
	}
	return cfg
}

func (s *Server) handleGetRuntimeAvailability(w http.ResponseWriter, r *http.Request) {
	if uid := currentUserID(r.Context()); uid != "" && s.runnerHub != nil {
		if details, _, ok := s.runnerHub.ProvidersForMember(uid); ok {
			writeJSON(w, http.StatusOK, map[string]any{"providers": details})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": runtime.LocalCLIAvailability()})
}

func (s *Server) handleGetAliases(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.effectiveAliasesForUser(r.Context(), currentUserID(r.Context())))
}

func (s *Server) handleUpdateAliases(w http.ResponseWriter, r *http.Request) {
	var in runtime.AliasConfig
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	cleaned := runtime.AliasConfig{
		DefaultAlias: strings.TrimSpace(in.DefaultAlias),
		Aliases:      make(map[string]domain.ModelSpec, len(in.Aliases)),
	}
	for rawKey, spec := range in.Aliases {
		key := strings.TrimSpace(rawKey)
		if key == "" {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("模型别名不能为空"))
			return
		}
		spec.Provider = strings.TrimSpace(spec.Provider)
		spec.Model = strings.TrimSpace(spec.Model)
		spec.ThinkingLevel = strings.TrimSpace(spec.ThinkingLevel)
		spec.SandboxMode = strings.TrimSpace(spec.SandboxMode)
		spec.PermissionMode = strings.TrimSpace(spec.PermissionMode)
		if spec.Provider == "" {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("模型别名 %q 必须指定本机 CLI 工具（provider）", key))
			return
		}
		cleaned.Aliases[key] = spec
	}
	if cleaned.DefaultAlias != "" {
		if _, ok := cleaned.Aliases[cleaned.DefaultAlias]; !ok && len(cleaned.Aliases) > 0 {
			for k := range cleaned.Aliases {
				cleaned.DefaultAlias = k
				break
			}
		}
	} else if _, ok := cleaned.Aliases["implementer"]; ok {
		cleaned.DefaultAlias = "implementer"
	} else {
		for k := range cleaned.Aliases {
			cleaned.DefaultAlias = k
			break
		}
	}

	raw, err := json.Marshal(cleaned)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if u := currentUserFromContext(r.Context()); u != nil {
		if err := s.store.SetSetting(r.Context(), runtime.UserAliasesSettingKey(u.ID), string(raw)); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		s.emitEntityChanged("aliases", u.ID, "", "updated")
		writeJSON(w, http.StatusOK, cleaned)
		return
	}
	if err := s.store.SetSetting(r.Context(), SettingKeyGlobalAliases, string(raw)); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.engine.UpdateAliases(cleaned)
	if s.chat != nil {
		s.chat.UpdateAliases(cleaned)
	}
	s.emitEntityChanged("aliases", "global", "", "updated")
	writeJSON(w, http.StatusOK, s.engine.Aliases())
}

type taskListItem struct {
	domain.Task
	LatestRunID           string           `json:"latestRunId,omitempty"`
	LatestRunStatus       domain.RunStatus `json:"latestRunStatus,omitempty"`
	WorkflowTemplateID    string           `json:"workflowTemplateId,omitempty"`
	WorkflowName          string           `json:"workflowName,omitempty"`
	WorktreeBranch        string           `json:"worktreeBranch,omitempty"`
	ActiveNodeKey         string           `json:"activeNodeKey,omitempty"`
	FlowID                string           `json:"flowId,omitempty"`
	FlowName              string           `json:"flowName,omitempty"`
	ActiveStageKey        domain.StageKey  `json:"activeStageKey,omitempty"`
	ActiveStageName       string           `json:"activeStageName,omitempty"`
	ActiveStageStatus     string           `json:"activeStageStatus,omitempty"`
	BlockedStepName       string           `json:"blockedStepName,omitempty"`
	DistillStatus         string           `json:"distillStatus,omitempty"`
	DistillCandidateCount int              `json:"distillCandidateCount,omitempty"`
	AttemptCount          int              `json:"attemptCount,omitempty"`
}

func (s *Server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projectID := r.URL.Query().Get("projectId")
	tasks, err := s.store.ListTasks(ctx, projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	latestRuns, err := s.store.ListLatestRunsByProject(ctx, projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	runIDs := make([]string, 0, len(latestRuns))
	for _, run := range latestRuns {
		runIDs = append(runIDs, run.ID)
	}
	batchInputs, err := s.store.ListRunProgressInputs(ctx, runIDs)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}

	allSOPs, err := s.store.ListStageSOPs(ctx, projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	defaultSOPs := make(map[domain.StageKey]domain.StageSOP)
	overrideSOPs := make(map[string]domain.StageSOP)
	for _, sop := range allSOPs {
		if sop.ProjectID == "" {
			defaultSOPs[sop.StageKey] = sop
		} else {
			overrideSOPs[sop.ProjectID+":"+string(sop.StageKey)] = sop
		}
	}

	out := make([]taskListItem, 0, len(tasks))
	for _, t := range tasks {
		item := taskListItem{Task: t}
		if run, ok := latestRuns[t.ID]; ok {
			item.LatestRunID = run.ID
			item.LatestRunStatus = run.Status
			item.WorkflowTemplateID = run.WorkflowTemplateID
			item.WorkflowName = run.TemplateSnapshot.Name
			item.WorktreeBranch = run.WorktreeBranch

			bd := batchInputs[run.ID]
			item.AttemptCount = len(bd.Attempts)
			prog := workflow.BuildRunProgressWithPlanNodes(
				t,
				run,
				bd.Activations,
				bd.Attempts,
				bd.HumanGates,
				bd.Receipts,
				bd.PlanNodes,
				func(sk domain.StageKey, act *domain.NodeActivation) domain.StageSOP {
					if act != nil && act.SOPSnapshot != nil && len(act.SOPSnapshot.Steps) > 0 {
						return *act.SOPSnapshot
					}
					if ov, ok := overrideSOPs[run.ProjectID+":"+string(sk)]; ok && len(ov.Steps) > 0 {
						return ov
					}
					if legacy, ok := domain.StageSOPFromLegacyTemplate(run.TemplateSnapshot, sk); ok {
						return legacy
					}
					if def, ok := defaultSOPs[sk]; ok && len(def.Steps) > 0 {
						return def
					}
					return domain.DefaultStageSOP(sk)
				},
			)
			item.FlowID = prog.FlowID
			item.FlowName = prog.FlowName
			if item.WorkflowName == "" {
				item.WorkflowName = prog.FlowName
			}
			item.ActiveStageKey = prog.ActiveStageKey
			item.ActiveNodeKey = string(prog.ActiveStageKey)
			for _, st := range prog.Stages {
				if st.Key != prog.ActiveStageKey {
					continue
				}
				item.ActiveStageName = st.Name
				item.ActiveStageStatus = string(st.Status)
				if len(st.Steps) > 1 && (st.Status == domain.NodeStatusBlocked || st.Status == domain.NodeStatusFailed) {
					for _, step := range st.Steps {
						if !step.Stale && (step.Status == domain.NodeStatusFailed || step.Status == domain.NodeStatusBlocked) {
							item.BlockedStepName = step.Name
							break
						}
					}
				}
				if st.ActiveStepKey != "" {
					item.ActiveNodeKey = st.ActiveStepKey
				}
				break
			}
			if prog.Distill != nil {
				item.DistillStatus = prog.Distill.Status
				item.DistillCandidateCount = prog.Distill.CandidateCount
			}
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": out})
}

func (s *Server) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := s.engine.DeleteTask(r.Context(), id)
	if errors.Is(err, workflow.ErrRunBusy) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.contextTokens.RevokeByTask(id)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	var in workflow.CreateTaskInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if in.CreatedBy == "" {
		in.CreatedBy = currentUserID(r.Context())
	}
	res, err := s.engine.CreateTaskAndRun(r.Context(), in)
	if err != nil {
		switch {
		case errors.Is(err, repo.ErrNotFound):
			writeErr(w, http.StatusNotFound, err)
		case errors.Is(err, workflow.ErrInvalidAdvance):
			writeErr(w, http.StatusBadRequest, err)
		case errors.Unwrap(err) != nil:
			writeErr(w, http.StatusInternalServerError, err)
		default:
			writeMutationErr(w, err)
		}
		return
	}
	seededClarify := in.SeedAsDraft && len(res.Run.TemplateSnapshot.Nodes) > 0 && res.Run.TemplateSnapshot.Nodes[0].Kind == "clarify"
	if in.AutoStart && !seededClarify && len(res.Run.TemplateSnapshot.Nodes) > 0 {
		entryKey := res.Run.TemplateSnapshot.Nodes[0].Key
		if entryKey == "implement" {
			_, _ = s.engine.StartAdvanceAsync(r.Context(), workflow.AdvanceRunInput{
				RunID:      res.Run.ID,
				ModelAlias: in.ClarifyModelAlias,
				Async:      true,
			})
		} else {
			_ = s.engine.StartNodeAsync(workflow.ExecuteNodeInput{
				PreferredMemberID: currentUserID(r.Context()),
				RunID:             res.Run.ID,
				NodeKey:           entryKey,
				TriggeredBy:       "initial",
				ModelAlias:        in.ClarifyModelAlias,
			})
		}
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleGetTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	task, err := s.store.GetTask(r.Context(), id)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	runs, err := s.store.ListRunsByTask(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	receipts, err := s.store.ListDeliveryReceiptsByTask(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	decisions, err := s.store.ListAcceptanceDecisionsByTask(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	breakpoints, err := s.store.ListBreakpointEvents(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	events, err := s.store.ListTaskAssignmentEvents(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"task":                task,
		"runs":                nonNil(runs),
		"deliveryReceipts":    nonNil(receipts),
		"acceptanceDecisions": nonNil(decisions),
		"breakpoints":         nonNil(breakpoints),
		"assignmentEvents":    nonNil(events),
	})
}

func (s *Server) handleUpdateAgreement(w http.ResponseWriter, r *http.Request) {
	var in workflow.UpdateAgreementInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.TaskID = r.PathValue("id")
	for i := range in.AddDecisions {
		in.AddDecisions[i].DecidedBy = auditActorLabel(r, in.AddDecisions[i].DecidedBy)
	}
	task, err := s.engine.UpdateAgreement(r.Context(), in)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) handleDecideAcceptance(w http.ResponseWriter, r *http.Request) {
	var in workflow.DecideAcceptanceInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.TaskID = r.PathValue("id")
	if u := currentUserFromContext(r.Context()); u != nil {
		in.ActorUserID = u.ID
	}
	in.DecidedBy = auditActorLabel(r, in.DecidedBy)
	decision, err := s.engine.DecideAcceptance(r.Context(), in)
	if errors.Is(err, workflow.ErrStaleReceipt) || errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) || errors.Is(err, workflow.ErrHumanTakeoverActive) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeMutationErr(w, err)
		return
	}
	if decision.Outcome == domain.AcceptanceOutcomeAccepted {
		s.contextTokens.RevokeByTask(in.TaskID)
	}
	writeJSON(w, http.StatusOK, decision)
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("id")
	workbench := r.URL.Query().Get("view") == "workbench"
	includeEvents := !workbench && r.URL.Query().Get("includeEvents") != "false"
	var eventCursor string
	if workbench {
		var err error
		eventCursor, err = s.store.LatestRunEventID(r.Context(), runID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
	}
	var events []domain.AttemptEvent
	if includeEvents {
		// Take the replay cursor before reading state: a transition after this point
		// can then be delivered over SSE even if the state queries straddle it.
		var err error
		events, err = s.store.ListRunEvents(r.Context(), runID, 0)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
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
	task, err := s.store.GetTask(r.Context(), run.TaskID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	activations, err := s.store.ListNodeActivations(r.Context(), runID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	attempts, err := s.store.ListNodeAttempts(r.Context(), runID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	gates, err := s.store.ListHumanGatesByRun(r.Context(), runID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	receipts, err := s.store.ListDeliveryReceiptsByTask(r.Context(), run.TaskID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	decisions, err := s.store.ListAcceptanceDecisionsByTask(r.Context(), run.TaskID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	ctxReceipts, err := s.store.ListContextReceiptsByRun(r.Context(), runID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	planNodes, err := s.store.ListStagePlanNodesByRun(r.Context(), runID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	progress := s.engine.BuildRunProgress(r.Context(), task, run, activations, attempts, gates, receipts)

	response := map[string]any{
		"run":                 run,
		"task":                task,
		"progress":            progress,
		"activations":         nonNil(activations),
		"attempts":            nonNil(attempts),
		"planNodes":           nonNil(planNodes),
		"humanGates":          nonNil(gates),
		"deliveryReceipts":    nonNil(receipts),
		"acceptanceDecisions": nonNil(decisions),
		"contextReceipts":     nonNil(ctxReceipts),
		"workspaceWait":       s.engine.WorkspaceWaitState(runID),
	}
	if includeEvents {
		response["events"] = nonNil(events)
	}
	if workbench {
		response["eventCursor"] = eventCursor
	} else if includeEvents || run.Status != domain.RunStatusRunning {
		response["workspaceState"] = s.engine.InspectWorkspaceState(r.Context(), run, receipts)
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleAttemptHistory(w http.ResponseWriter, r *http.Request) {
	events, err := s.store.ListAttemptEvents(r.Context(), r.PathValue("id"), 0)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": nonNil(events)})
}

func (s *Server) handleRunWorkspaceState(w http.ResponseWriter, r *http.Request) {
	run, err := s.store.GetRun(r.Context(), r.PathValue("id"))
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	receipts, err := s.store.ListDeliveryReceiptsByTask(r.Context(), run.TaskID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, s.engine.InspectWorkspaceState(r.Context(), run, receipts))
}

func (s *Server) handleAdvanceRun(w http.ResponseWriter, r *http.Request) {
	var in workflow.AdvanceRunInput
	if !readOptionalJSON(w, r, &in) {
		return
	}
	in.RunID = r.PathValue("id")
	if in.Async {
		plan, err := s.engine.StartAdvanceAsync(r.Context(), in)
		if errors.Is(err, repo.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		if errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) || errors.Is(err, workflow.ErrInvalidAdvance) || errors.Is(err, workflow.ErrCheckFailedNeedsAction) || errors.Is(err, workflow.ErrHumanTakeoverActive) || errors.Is(err, harness.ErrConflict) {
			writeErr(w, http.StatusConflict, err)
			return
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"accepted":            true,
			"runId":               in.RunID,
			"targetNodeKey":       plan.TargetNodeKey,
			"runDeliveryPipeline": plan.RunDeliveryPipeline,
		})
		return
	}

	attempt, err := s.engine.AdvanceRun(r.Context(), in)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) || errors.Is(err, workflow.ErrInvalidAdvance) || errors.Is(err, workflow.ErrCheckFailedNeedsAction) || errors.Is(err, workflow.ErrHumanTakeoverActive) || errors.Is(err, harness.ErrConflict) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, attempt)
}

func (s *Server) handleSwitchQueuedRunToWorktree(w http.ResponseWriter, r *http.Request) {
	run, err := s.engine.SwitchQueuedRunToWorktree(r.Context(), r.PathValue("id"))
	switch {
	case errors.Is(err, repo.ErrNotFound):
		writeErr(w, http.StatusNotFound, err)
	case errors.Is(err, workflow.ErrInvalidAdvance), errors.Is(err, workflow.ErrRunBusy), errors.Is(err, workflow.ErrHumanTakeoverActive):
		writeErr(w, http.StatusConflict, err)
	case err != nil:
		writeErr(w, http.StatusBadRequest, err)
	default:
		writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "run": run})
	}
}

func (s *Server) handleStopRun(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("id")
	stopped, err := s.engine.StopRunWait(r.Context(), runID)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if stopped {
		s.emitEntityChanged("run", runID, "", "updated")
	}
	writeJSON(w, http.StatusOK, map[string]any{"stopped": stopped, "runId": runID})
}

func (s *Server) handleSwitchRunWorkflow(w http.ResponseWriter, r *http.Request) {
	var body struct {
		WorkflowTemplateID string `json:"workflowTemplateId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	run, err := s.engine.SwitchRunWorkflow(r.Context(), r.PathValue("id"), body.WorkflowTemplateID)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrInvalidAdvance) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.emitEntityChanged("run", run.ID, run.ProjectID, "updated")
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) handleReturnCheckToImplement(w http.ResponseWriter, r *http.Request) {
	var in workflow.ReturnToImplementInput
	if !readOptionalJSON(w, r, &in) {
		return
	}
	in.RunID = r.PathValue("id")
	in.CheckNodeKey = r.PathValue("nodeKey")
	if in.Async {
		plan, err := s.engine.StartReturnCheckToImplementAsync(r.Context(), in)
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
		writeJSON(w, http.StatusAccepted, map[string]any{
			"accepted":      true,
			"runId":         in.RunID,
			"targetNodeKey": plan.TargetNodeKey,
		})
		return
	}
	att, err := s.engine.ReturnCheckToImplement(r.Context(), in)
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
	writeJSON(w, http.StatusOK, att)
}

func (s *Server) handleReplyStage(w http.ResponseWriter, r *http.Request) {
	var in workflow.ReplyStageInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.RunID = r.PathValue("id")
	in.NodeKey = r.PathValue("nodeKey")
	if in.Async {
		err := s.engine.StartReplyStageAsync(r.Context(), in)
		if errors.Is(err, repo.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		if errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) || errors.Is(err, workflow.ErrStageConflict) {
			writeErr(w, http.StatusConflict, err)
			return
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"accepted": true,
			"runId":    in.RunID,
			"nodeKey":  in.NodeKey,
		})
		return
	}
	att, err := s.engine.ReplyStage(r.Context(), in)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) || errors.Is(err, workflow.ErrStageConflict) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, att)
}

func (s *Server) handleConfirmStage(w http.ResponseWriter, r *http.Request) {
	var in workflow.ConfirmStageInput
	if !readOptionalJSON(w, r, &in) {
		return
	}
	in.RunID = r.PathValue("id")
	in.NodeKey = r.PathValue("nodeKey")
	in.ActorUserID = currentUserID(r.Context())
	res, err := s.engine.ConfirmStage(r.Context(), in)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) || errors.Is(err, workflow.ErrStageConflict) || errors.Is(err, workflow.ErrInvalidAdvance) || errors.Is(err, harness.ErrConflict) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	status := http.StatusOK
	if in.Async && res.NextStarted {
		status = http.StatusAccepted
	}
	writeJSON(w, status, res)
}

func (s *Server) handleRetryNode(w http.ResponseWriter, r *http.Request) {
	var in workflow.RetryNodeInput
	if !readOptionalJSON(w, r, &in) {
		return
	}
	in.RunID = r.PathValue("id")
	in.NodeKey = r.PathValue("nodeKey")
	if in.Async {
		if _, err := s.store.GetRun(r.Context(), in.RunID); err != nil {
			if errors.Is(err, repo.ErrNotFound) {
				writeErr(w, http.StatusNotFound, err)
				return
			}
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		in.PreferredMemberID = currentUserID(r.Context())
		if err := s.engine.StartRetryAsync(in); err != nil {
			if errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) {
				writeErr(w, http.StatusConflict, err)
				return
			}
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"accepted": true,
			"runId":    in.RunID,
			"nodeKey":  in.NodeKey,
		})
		return
	}
	attempt, err := s.engine.RetryNode(r.Context(), in)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, attempt)
}

func (s *Server) handleResolveHumanGate(w http.ResponseWriter, r *http.Request) {
	var in workflow.ResolveHumanGateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.GateID = r.PathValue("id")
	if u := currentUserFromContext(r.Context()); u != nil {
		in.ActorUserID = u.ID
	}
	gate, err := s.engine.ResolveHumanGate(r.Context(), in)
	if err != nil {
		writeStageMutationErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, gate)
}

func (s *Server) handleListFlows(w http.ResponseWriter, r *http.Request) {
	projectID := strings.TrimSpace(r.URL.Query().Get("projectId"))
	flows := domain.BuiltInDeliveryFlows()
	seen := make(map[string]bool, len(flows))
	for _, f := range flows {
		seen[f.ID] = true
	}
	tpls, err := s.store.ListWorkflowTemplates(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	for _, tpl := range tpls {
		if seen[tpl.ID] || tpl.Kind != domain.WorkflowTemplateKindDeliveryFlow {
			continue
		}
		if projectID != "" && tpl.ProjectID != "" && tpl.ProjectID != projectID {
			continue
		}
		seen[tpl.ID] = true
		flows = append(flows, domain.DeliveryFlowFromTemplate(tpl))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"flows": flows,
	})
}

func (s *Server) handleGetFlow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if built, ok := domain.DeliveryFlowByID(id); ok {
		writeJSON(w, http.StatusOK, built)
		return
	}
	tpl, err := s.store.GetWorkflowTemplate(r.Context(), id)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, domain.DeliveryFlowFromTemplate(tpl))
}

func (s *Server) handleCreateFlow(w http.ResponseWriter, r *http.Request) {
	var in domain.DeliveryFlow
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(in.ID) == "" {
		in.ID = "flow-" + uuid.NewString()[:8]
	} else if domain.IsBuiltInFlowID(in.ID) {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("不能使用内置研发流程 ID %q", in.ID))
		return
	} else if _, err := s.store.GetWorkflowTemplate(r.Context(), strings.TrimSpace(in.ID)); err == nil {
		writeErr(w, http.StatusConflict, fmt.Errorf("流程 ID %q 已存在", in.ID))
		return
	}
	in.BuiltIn = false
	if err := domain.ValidateAndNormalizeDeliveryFlow(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	tpl := domain.WorkflowTemplateFromDeliveryFlow(in)
	if err := s.store.UpsertWorkflowTemplate(r.Context(), tpl); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.emitEntityChanged("flow", in.ID, in.ProjectID, "created")
	writeJSON(w, http.StatusCreated, in)
}

func (s *Server) handleUpdateFlow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if domain.IsBuiltInFlowID(id) {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("内置研发流程为系统只读预设，不可直接编辑"))
		return
	}
	existing, err := s.store.GetWorkflowTemplate(r.Context(), id)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if existing.BuiltIn {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("内置研发流程不可修改"))
		return
	}
	var in domain.DeliveryFlow
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.ID = id
	in.BuiltIn = false
	if strings.TrimSpace(in.ProjectID) == "" {
		in.ProjectID = existing.ProjectID
	}
	if err := domain.ValidateAndNormalizeDeliveryFlow(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	tpl := domain.WorkflowTemplateFromDeliveryFlow(in)
	if !existing.CreatedAt.IsZero() {
		tpl.CreatedAt = existing.CreatedAt
	}
	if err := s.store.UpsertWorkflowTemplate(r.Context(), tpl); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.emitEntityChanged("flow", in.ID, in.ProjectID, "updated")
	writeJSON(w, http.StatusOK, in)
}

func (s *Server) handleDeleteFlow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if domain.IsBuiltInFlowID(id) {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("内置研发流程不可删除"))
		return
	}
	existing, err := s.store.GetWorkflowTemplate(r.Context(), id)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	projects, err := s.store.ListProjects(r.Context())
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	for _, p := range projects {
		if p.DefaultWorkflowID == id {
			writeErr(w, http.StatusConflict, fmt.Errorf("该流程正被项目「%s」设为默认流程，请先更改项目默认流程后再删除", p.Name))
			return
		}
	}
	if existing.BuiltIn {
		writeErr(w, http.StatusBadRequest, errors.New("内置流程不可删除"))
		return
	}
	if err := s.store.DeleteWorkflowTemplate(r.Context(), id); err != nil {
		writeStoreErr(w, err)
		return
	}
	s.emitEntityChanged("flow", id, existing.ProjectID, "deleted")
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) resolveDefaultStageSOP(ctx context.Context, stageKey domain.StageKey) domain.StageSOP {
	if def, err := s.store.GetStageSOP(ctx, "", stageKey); err == nil && len(def.Steps) > 0 {
		return def
	}
	return domain.DefaultStageSOP(stageKey)
}

func parseSupportedStageKey(raw string) (domain.StageKey, error) {
	sk := domain.StageKey(strings.TrimSpace(raw))
	if !domain.IsValidStageKey(sk) {
		return "", fmt.Errorf("阶段标识 %q 不合法", raw)
	}
	if !domain.SupportsStageSOP(sk) {
		return "", fmt.Errorf("人工验收阶段不允许配置或重跑 SOP")
	}
	return sk, nil
}

type stageSOPView struct {
	StageKey   domain.StageKey   `json:"stageKey"`
	StageName  string            `json:"stageName"`
	SOP        domain.StageSOP   `json:"sop"`
	IsOverride bool              `json:"isOverride"`
	DefaultSOP domain.StageSOP   `json:"defaultSop"`
	Templates  []domain.StageSOP `json:"templates,omitempty"`
}

func (s *Server) handleListPlatformStageSOPs(w http.ResponseWriter, r *http.Request) {
	stages := domain.SOPSupportedStages()
	out := make([]stageSOPView, 0, len(stages))
	for _, sk := range stages {
		def := s.resolveDefaultStageSOP(r.Context(), sk)
		out = append(out, stageSOPView{
			StageKey:   sk,
			StageName:  domain.StageDisplayName(sk),
			SOP:        def,
			IsOverride: false,
			DefaultSOP: def,
			Templates:  []domain.StageSOP{def},
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"stageSops": out,
	})
}

func (s *Server) handleListProjectStageSOPs(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")
	if _, err := s.store.GetProject(r.Context(), projectID); err != nil {
		if errors.Is(err, repo.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	rows, err := s.store.ListStageSOPs(r.Context(), projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	defaults := make(map[domain.StageKey]domain.StageSOP)
	overrides := make(map[domain.StageKey]domain.StageSOP)
	extraByStage := make(map[domain.StageKey][]domain.StageSOP)
	for _, sop := range rows {
		if sop.ProjectID == "" {
			if sop.EffectiveSOPKey() == domain.SOPKeyDefault {
				defaults[sop.StageKey] = sop
			}
		} else if sop.ProjectID == projectID {
			if sop.EffectiveSOPKey() == domain.SOPKeyDefault {
				overrides[sop.StageKey] = sop
			} else {
				extraByStage[sop.StageKey] = append(extraByStage[sop.StageKey], sop)
			}
		}
	}

	stages := domain.SOPSupportedStages()
	out := make([]stageSOPView, 0, len(stages))
	for _, sk := range stages {
		def, ok := defaults[sk]
		if !ok {
			def = domain.DefaultStageSOP(sk)
		}
		effective := def
		isOverride := false
		if ov, hasOv := overrides[sk]; hasOv {
			effective = ov
			isOverride = true
		}
		templates := make([]domain.StageSOP, 0, 1+len(extraByStage[sk]))
		templates = append(templates, effective)
		templates = append(templates, extraByStage[sk]...)
		out = append(out, stageSOPView{
			StageKey:   sk,
			StageName:  domain.StageDisplayName(sk),
			SOP:        effective,
			IsOverride: isOverride,
			DefaultSOP: def,
			Templates:  templates,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"projectId": projectID,
		"stageSops": out,
	})
}

func (s *Server) handleGetProjectStageSOP(w http.ResponseWriter, r *http.Request) {
	s.handleGetProjectStageSOPInternal(w, r, domain.SOPKeyDefault)
}

func (s *Server) handleGetProjectStageSOPByKey(w http.ResponseWriter, r *http.Request) {
	s.handleGetProjectStageSOPInternal(w, r, strings.TrimSpace(r.PathValue("sopKey")))
}

func (s *Server) handleGetProjectStageSOPInternal(w http.ResponseWriter, r *http.Request, sopKey string) {
	projectID := r.PathValue("id")
	if _, err := s.store.GetProject(r.Context(), projectID); err != nil {
		if errors.Is(err, repo.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	sk, err := parseSupportedStageKey(r.PathValue("stageKey"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if sopKey == "" {
		sopKey = domain.SOPKeyDefault
	}
	if sop, err := s.store.GetStageSOPByKey(r.Context(), projectID, sk, sopKey); err == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"stageKey":   sk,
			"stageName":  domain.StageDisplayName(sk),
			"sopKey":     sopKey,
			"sop":        sop,
			"isOverride": true,
		})
		return
	} else if !errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if sopKey != domain.SOPKeyDefault {
		writeErr(w, http.StatusNotFound, repo.ErrNotFound)
		return
	}
	def := s.resolveDefaultStageSOP(r.Context(), sk)
	writeJSON(w, http.StatusOK, map[string]any{
		"stageKey":   sk,
		"stageName":  domain.StageDisplayName(sk),
		"sopKey":     domain.SOPKeyDefault,
		"sop":        def,
		"isOverride": false,
	})
}

func (s *Server) handleUpdateProjectStageSOP(w http.ResponseWriter, r *http.Request) {
	s.handleUpdateProjectStageSOPInternal(w, r, domain.SOPKeyDefault)
}

func (s *Server) handleUpdateProjectStageSOPByKey(w http.ResponseWriter, r *http.Request) {
	s.handleUpdateProjectStageSOPInternal(w, r, strings.TrimSpace(r.PathValue("sopKey")))
}

func (s *Server) handleUpdateProjectStageSOPInternal(w http.ResponseWriter, r *http.Request, pathSOPKey string) {
	projectID := r.PathValue("id")
	if _, err := s.store.GetProject(r.Context(), projectID); err != nil {
		if errors.Is(err, repo.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	sk, err := parseSupportedStageKey(r.PathValue("stageKey"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var in domain.StageSOP
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if pathSOPKey != "" {
		in.SOPKey = pathSOPKey
	}
	if in.SOPKey == "" {
		in.SOPKey = domain.SOPKeyDefault
	}
	now := time.Now().UTC()
	if existing, err := s.store.GetStageSOPByKey(r.Context(), projectID, sk, in.SOPKey); err == nil {
		in.ID = existing.ID
		in.CreatedAt = existing.CreatedAt
	}
	in.ProjectID = projectID
	in.StageKey = sk
	in.BuiltIn = false
	in.UpdatedAt = now
	if err := domain.ValidateAndNormalizeStageSOP(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if in.ID == "" {
		in.ID = domain.ProjectStageSOPID(projectID, sk, in.EffectiveSOPKey())
	}
	if in.CreatedAt.IsZero() {
		in.CreatedAt = now
	}
	if err := s.store.UpsertStageSOP(r.Context(), in); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.emitEntityChanged("stage_sop", in.ID, projectID, "updated")
	writeJSON(w, http.StatusOK, map[string]any{
		"stageKey":   sk,
		"stageName":  domain.StageDisplayName(sk),
		"sopKey":     in.EffectiveSOPKey(),
		"sop":        in,
		"isOverride": true,
	})
}

func (s *Server) handleDeleteProjectStageSOP(w http.ResponseWriter, r *http.Request) {
	s.handleDeleteProjectStageSOPInternal(w, r, domain.SOPKeyDefault)
}

func (s *Server) handleDeleteProjectStageSOPByKey(w http.ResponseWriter, r *http.Request) {
	s.handleDeleteProjectStageSOPInternal(w, r, strings.TrimSpace(r.PathValue("sopKey")))
}

func (s *Server) handleDeleteProjectStageSOPInternal(w http.ResponseWriter, r *http.Request, sopKey string) {
	projectID := r.PathValue("id")
	if _, err := s.store.GetProject(r.Context(), projectID); err != nil {
		if errors.Is(err, repo.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	sk, err := parseSupportedStageKey(r.PathValue("stageKey"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if sopKey == "" {
		sopKey = domain.SOPKeyDefault
	}
	if err := s.store.DeleteStageSOPByKey(r.Context(), projectID, sk, sopKey); err != nil && !errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	def := s.resolveDefaultStageSOP(r.Context(), sk)
	id := domain.ProjectStageSOPID(projectID, sk, sopKey)
	s.emitEntityChanged("stage_sop", id, projectID, "deleted")
	resp := map[string]any{
		"deleted":    true,
		"stageKey":   sk,
		"sopKey":     sopKey,
		"isOverride": false,
	}
	if sopKey == domain.SOPKeyDefault {
		resp["sop"] = def
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSignalPlanNode(w http.ResponseWriter, r *http.Request) {
	var in workflow.SignalPlanNodeInput
	if !readOptionalJSON(w, r, &in) {
		return
	}
	in.RunID = r.PathValue("id")
	in.NodeKey = r.PathValue("nodeKey")
	pn, err := s.engine.SignalPlanNode(r.Context(), in)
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
	status := http.StatusOK
	if in.Async {
		status = http.StatusAccepted
	}
	writeJSON(w, status, pn)
}

func (s *Server) handleRetryPlanNode(w http.ResponseWriter, r *http.Request) {
	var in workflow.RetryPlanNodeInput
	if !readOptionalJSON(w, r, &in) {
		return
	}
	in.RunID = r.PathValue("id")
	in.StageKey = domain.StageKey(r.PathValue("stageKey"))
	in.NodeKey = r.PathValue("nodeKey")
	att, err := s.engine.RetryPlanNode(r.Context(), in)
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
	status := http.StatusOK
	if in.Async {
		status = http.StatusAccepted
	}
	writeJSON(w, status, att)
}

func (s *Server) handleUpdatePlatformStageSOP(w http.ResponseWriter, r *http.Request) {
	sk, err := parseSupportedStageKey(r.PathValue("stageKey"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var in domain.StageSOP
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	now := time.Now().UTC()
	if existing, err := s.store.GetStageSOP(r.Context(), "", sk); err == nil {
		in.CreatedAt = existing.CreatedAt
	}
	if in.CreatedAt.IsZero() {
		in.CreatedAt = now
	}
	in.ID = domain.DefaultStageSOPID(sk)
	in.ProjectID = ""
	in.StageKey = sk
	in.BuiltIn = true
	in.UpdatedAt = now
	if err := domain.ValidateAndNormalizeStageSOP(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.store.UpsertStageSOP(r.Context(), in); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.emitEntityChanged("stage_sop", in.ID, "", "updated")
	writeJSON(w, http.StatusOK, map[string]any{
		"stageKey": sk,
		"sop":      in,
	})
}

func (s *Server) handleRetryStageStep(w http.ResponseWriter, r *http.Request) {
	var in workflow.RetryStageStepInput
	if !readOptionalJSON(w, r, &in) {
		return
	}
	if strings.HasSuffix(r.Pattern, "/retry-latest-check") && len(in.LatestCheckCommands) == 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("请选择要执行的最新构建命令"))
		return
	}
	in.RunID = r.PathValue("id")
	in.StageKey = domain.StageKey(r.PathValue("stageKey"))
	in.StepKey = r.PathValue("stepKey")
	if in.Async {
		if err := s.engine.StartRetryStageStepAsync(r.Context(), in); err != nil {
			writeStageMutationErr(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"accepted": true,
			"runId":    in.RunID,
			"stageKey": in.StageKey,
			"stepKey":  in.StepKey,
		})
		return
	}
	att, err := s.engine.RetryStageStep(r.Context(), in)
	if err != nil {
		writeStageMutationErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, att)
}

func (s *Server) handleWaiveStageStep(w http.ResponseWriter, r *http.Request) {
	var in workflow.WaiveStageStepInput
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid waive payload: %w", err))
			return
		}
	}
	in.WaivedBy = auditActorLabel(r, in.WaivedBy)
	in.RunID = r.PathValue("id")
	in.StageKey = domain.StageKey(r.PathValue("stageKey"))
	in.StepKey = r.PathValue("stepKey")
	if in.Async {
		res, err := s.engine.StartWaiveStageStepAsync(r.Context(), in)
		if err != nil {
			writeStageMutationErr(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"accepted":      true,
			"runId":         in.RunID,
			"stageKey":      in.StageKey,
			"stepKey":       in.StepKey,
			"attempt":       res.Attempt,
			"alreadyWaived": res.AlreadyWaived,
			"continued":     res.Continued,
		})
		return
	}
	res, err := s.engine.WaiveStageStep(r.Context(), in)
	if err != nil {
		writeStageMutationErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleReworkStage(w http.ResponseWriter, r *http.Request) {
	var in workflow.ReworkStageInput
	if !readOptionalJSON(w, r, &in) {
		return
	}
	in.RunID = r.PathValue("id")
	in.StageKey = domain.StageKey(r.PathValue("stageKey"))
	if in.Async {
		if err := s.engine.StartReworkStageAsync(r.Context(), in); err != nil {
			writeStageMutationErr(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"accepted": true,
			"runId":    in.RunID,
			"stageKey": in.StageKey,
		})
		return
	}
	att, err := s.engine.ReworkStage(r.Context(), in)
	if err != nil {
		writeStageMutationErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, att)
}

func (s *Server) handleSkipStage(w http.ResponseWriter, r *http.Request) {
	var in workflow.SkipStageInput
	if !readOptionalJSON(w, r, &in) {
		return
	}
	in.RunID = r.PathValue("id")
	in.StageKey = domain.StageKey(r.PathValue("stageKey"))
	_, err := s.engine.SkipStage(r.Context(), in)
	writeErr(w, http.StatusBadRequest, err)
}

func (s *Server) handleTriggerDistill(w http.ResponseWriter, r *http.Request) {
	async := true
	if r.Body != nil {
		var body struct {
			Async *bool `json:"async,omitempty"`
		}
		if !readOptionalJSON(w, r, &body) {
			return
		}
		if body.Async != nil {
			async = *body.Async
		}
	}
	res, err := s.engine.TriggerDistill(r.Context(), r.PathValue("id"), async)
	if err != nil {
		writeStageMutationErr(w, err)
		return
	}
	if res.Accepted || res.AlreadyRunning {
		writeJSON(w, http.StatusAccepted, res)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func writeStageMutationErr(w http.ResponseWriter, err error) {
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, workflow.ErrWaiveInvalid) {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) || errors.Is(err, workflow.ErrInvalidAdvance) || errors.Is(err, workflow.ErrHumanTakeoverActive) || errors.Is(err, workflow.ErrWaiveConflict) || errors.Is(err, harness.ErrConflict) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	writeMutationErr(w, err)
}

func (s *Server) handleRunEventsSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, fmt.Errorf("streaming unsupported"))
		return
	}
	runID := r.PathValue("id")
	if _, err := s.store.GetRun(r.Context(), runID); err != nil {
		writeStoreErr(w, err)
		return
	}
	afterID := r.URL.Query().Get("afterEventId")
	uuidCursor := r.URL.Query().Has("afterEventId")
	if lastID := r.Header.Get("Last-Event-ID"); uuidCursor && uuid.Validate(lastID) == nil {
		afterID = lastID
	}
	var afterSeq int64
	if !uuidCursor {
		cursor := r.Header.Get("Last-Event-ID")
		if q := r.URL.Query(); q.Has("afterSeq") {
			cursor = q.Get("afterSeq")
		}
		if cursor != "" {
			n, err := strconv.ParseInt(cursor, 10, 64)
			if err != nil || n < 0 {
				writeErr(w, http.StatusBadRequest, errors.New("事件序号须为非负整数"))
				return
			}
			afterSeq = n
		}
	}
	ch, unsub := s.engine.Hub().Subscribe(runID)
	defer unsub()

	// Subscribe before reading history so events committed during replay are buffered.
	var history []domain.AttemptEvent
	var err error
	if uuidCursor {
		history, err = s.store.ListRunEventsAfterID(r.Context(), runID, afterID)
	} else {
		history, err = s.store.ListRunEvents(r.Context(), runID, afterSeq)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	send := func(ev domain.AttemptEvent) {
		if uuidCursor {
			writeSSEWithID(w, ev, ev.ID)
		} else {
			writeSSE(w, ev)
		}
	}
	lastSentSeq := afterSeq
	for _, ev := range history {
		send(ev)
		lastSentSeq = ev.Seq
	}
	flusher.Flush()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				// The subscriber fell behind. EventSource reconnects and replays from its cursor.
				return
			}
			if !uuidCursor && ev.Seq <= lastSentSeq {
				continue
			}
			// Replay may overlap buffered events in UUID mode. Clients deduplicate by UUID,
			// since concurrent workers may commit events in a different creation-time order.
			send(ev)
			if !uuidCursor {
				lastSentSeq = ev.Seq
			}
			flusher.Flush()
		case <-ticker.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}

func writeSSE(w http.ResponseWriter, ev domain.AttemptEvent) {
	writeSSEWithID(w, ev, strconv.FormatInt(ev.Seq, 10))
}

func writeSSEWithID(w http.ResponseWriter, ev domain.AttemptEvent, id string) {
	b, _ := json.Marshal(ev)
	_, _ = fmt.Fprintf(w, "id: %s\nevent: attempt_event\ndata: %s\n\n", id, b)
}

func (s *Server) handleSPA(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeErr(w, http.StatusNotFound, fmt.Errorf("api route not found"))
		return
	}
	if s.webFS == nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("AgentPlatform API running. Run `pnpm --dir web build` to embed frontend assets."))
		return
	}
	cleanPath := strings.TrimPrefix(r.URL.Path, "/")
	if cleanPath == "" {
		cleanPath = "index.html"
	}
	if _, err := fs.Stat(s.webFS, cleanPath); err == nil {
		http.FileServerFS(s.webFS).ServeHTTP(w, r)
		return
	}
	// SPA fallback to index.html
	if raw, err := fs.ReadFile(s.webFS, "index.html"); err == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("AgentPlatform API running. Build web/dist to serve UI."))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func readOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Body == nil {
		return true
	}
	d := json.NewDecoder(r.Body)
	err := d.Decode(dst)
	if errors.Is(err, io.EOF) {
		return true
	}
	if err == nil {
		if _, err = d.Token(); errors.Is(err, io.EOF) {
			return true
		}
		if err == nil {
			err = errors.New("请求体只接受一个 JSON 值")
		}
	}
	writeErr(w, http.StatusBadRequest, err)
	return false
}

func writeMutationErr(w http.ResponseWriter, err error) {
	var dbErr interface{ SQLState() string }
	var netErr net.Error
	var scanErr pgx.ScanArgError
	if errors.As(err, &dbErr) || errors.As(err, &scanErr) || pgconn.SafeToRetry(err) || errors.As(err, &netErr) || errors.Is(err, puddle.ErrClosedPool) || errors.Is(err, io.EOF) {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeErr(w, http.StatusBadRequest, err)
}

func writeStoreErr(w http.ResponseWriter, err error) {
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	writeErr(w, http.StatusInternalServerError, err)
}

func writeErr(w http.ResponseWriter, status int, err error) {
	if errors.Is(err, workflow.ErrEngineShuttingDown) {
		status = http.StatusServiceUnavailable
	}
	var sizeErr *http.MaxBytesError
	if errors.As(err, &sizeErr) {
		status = http.StatusRequestEntityTooLarge
	}
	message := http.StatusText(status)
	if status >= 500 {
		slog.Error("API request failed", "status", status, "error", err)
	} else if err != nil {
		message = err.Error()
	}
	writeJSON(w, status, map[string]any{"error": message})
}

func nonNil[T any](in []T) []T {
	if in == nil {
		return []T{}
	}
	return in
}
