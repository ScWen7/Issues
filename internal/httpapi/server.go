package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

// Server exposes the AgentPlatform REST API, SSE stream, and embedded React SPA.
type Server struct {
	store     repo.Store
	engine    *workflow.Engine
	knowledge *knowledge.Service
	webFS     fs.FS
	mux       *http.ServeMux
}

// NewServer constructs the HTTP handler with all API routes and optional embedded web assets.
func NewServer(store repo.Store, engine *workflow.Engine, knowledgeSvc *knowledge.Service, webFS fs.FS) *Server {
	s := &Server{
		store:     store,
		engine:    engine,
		knowledge: knowledgeSvc,
		webFS:     webFS,
		mux:       http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /api/health", s.handleHealth)

	// Projects & Workflows
	s.mux.HandleFunc("GET /api/projects", s.handleListProjects)
	s.mux.HandleFunc("POST /api/projects", s.handleCreateProject)
	s.mux.HandleFunc("GET /api/projects/{id}", s.handleGetProject)
	s.mux.HandleFunc("PATCH /api/projects/{id}", s.handleUpdateProject)
	s.mux.HandleFunc("GET /api/workflows", s.handleListWorkflows)
	s.mux.HandleFunc("GET /api/aliases", s.handleGetAliases)

	// Tasks, Agreement versioning & Business Acceptance
	s.mux.HandleFunc("GET /api/tasks", s.handleListTasks)
	s.mux.HandleFunc("POST /api/tasks", s.handleCreateTask)
	s.mux.HandleFunc("GET /api/tasks/{id}", s.handleGetTask)
	s.mux.HandleFunc("POST /api/tasks/{id}/agreement", s.handleUpdateAgreement)
	s.mux.HandleFunc("POST /api/tasks/{id}/accept", s.handleDecideAcceptance)

	// Runs, Multi-turn Alignment (reply/confirm), Advance, Single-Node Retry, SSE Stream & Human Gates
	s.mux.HandleFunc("GET /api/runs/{id}", s.handleGetRun)
	s.mux.HandleFunc("GET /api/runs/{id}/events", s.handleRunEventsSSE)
	s.mux.HandleFunc("POST /api/runs/{id}/advance", s.handleAdvanceRun)
	s.mux.HandleFunc("POST /api/runs/{id}/nodes/{nodeKey}/reply", s.handleReplyStage)
	s.mux.HandleFunc("POST /api/runs/{id}/nodes/{nodeKey}/confirm", s.handleConfirmStage)
	s.mux.HandleFunc("POST /api/runs/{id}/nodes/{nodeKey}/retry", s.handleRetryNode)
	s.mux.HandleFunc("POST /api/human-gates/{id}/resolve", s.handleResolveHumanGate)

	// Knowledge Flywheel
	s.mux.HandleFunc("GET /api/knowledge", s.handleListKnowledge)
	s.mux.HandleFunc("POST /api/knowledge", s.handleCreateKnowledge)
	s.mux.HandleFunc("POST /api/knowledge/{id}/adopt", s.handleAdoptKnowledge)
	s.mux.HandleFunc("POST /api/knowledge/{id}/dismiss", s.handleDismissKnowledge)
	s.mux.HandleFunc("POST /api/knowledge/{id}/feedback", s.handleKnowledgeFeedback)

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
	now := time.Now().UTC()
	if in.ID == "" {
		in.ID = uuid.NewString()
	}
	if in.DefaultWorkflowID == "" {
		in.DefaultWorkflowID = domain.TemplateIDStandardDelivery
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
		Name               *string `json:"name"`
		Description        *string `json:"description"`
		RepoPath           *string `json:"repoPath"`
		PreviewURLTemplate *string `json:"previewUrlTemplate"`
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
	if patch.PreviewURLTemplate != nil {
		proj.PreviewURLTemplate = strings.TrimSpace(*patch.PreviewURLTemplate)
	}
	proj.UpdatedAt = time.Now().UTC()
	if err := s.store.UpdateProject(r.Context(), proj); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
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

func (s *Server) handleListWorkflows(w http.ResponseWriter, r *http.Request) {
	tpls, err := s.store.ListWorkflowTemplates(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"workflows": tpls})
}

func (s *Server) handleGetAliases(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.engine.Aliases())
}

func (s *Server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	projectID := r.URL.Query().Get("projectId")
	tasks, err := s.store.ListTasks(r.Context(), projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if tasks == nil {
		tasks = []domain.Task{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	var in workflow.CreateTaskInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	res, err := s.engine.CreateTaskAndRun(r.Context(), in)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, repo.ErrNotFound) {
			status = http.StatusNotFound
		}
		writeErr(w, status, err)
		return
	}
	if in.AutoStart && len(res.Run.TemplateSnapshot.Nodes) > 0 {
		entryKey := res.Run.TemplateSnapshot.Nodes[0].Key
		if entryKey == "implement" {
			_, _ = s.engine.StartAdvanceAsync(r.Context(), workflow.AdvanceRunInput{
				RunID:      res.Run.ID,
				ModelAlias: in.ClarifyModelAlias,
				Async:      true,
			})
		} else {
			_ = s.engine.StartNodeAsync(workflow.ExecuteNodeInput{
				RunID:       res.Run.ID,
				NodeKey:     entryKey,
				TriggeredBy: "initial",
				ModelAlias:  in.ClarifyModelAlias,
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
	runs, _ := s.store.ListRunsByTask(r.Context(), id)
	receipts, _ := s.store.ListDeliveryReceiptsByTask(r.Context(), id)
	decisions, _ := s.store.ListAcceptanceDecisionsByTask(r.Context(), id)
	breakpoints, _ := s.store.ListBreakpointEvents(r.Context(), id)
	writeJSON(w, http.StatusOK, map[string]any{
		"task":                task,
		"runs":                nonNil(runs),
		"deliveryReceipts":    nonNil(receipts),
		"acceptanceDecisions": nonNil(decisions),
		"breakpoints":         nonNil(breakpoints),
	})
}

func (s *Server) handleUpdateAgreement(w http.ResponseWriter, r *http.Request) {
	var in workflow.UpdateAgreementInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.TaskID = r.PathValue("id")
	task, err := s.engine.UpdateAgreement(r.Context(), in)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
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
	decision, err := s.engine.DecideAcceptance(r.Context(), in)
	if errors.Is(err, workflow.ErrStaleReceipt) || errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, decision)
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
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
	task, _ := s.store.GetTask(r.Context(), run.TaskID)
	activations, _ := s.store.ListNodeActivations(r.Context(), runID)
	attempts, _ := s.store.ListNodeAttempts(r.Context(), runID)
	gates, _ := s.store.ListHumanGatesByRun(r.Context(), runID)
	receipts, _ := s.store.ListDeliveryReceiptsByTask(r.Context(), run.TaskID)
	decisions, _ := s.store.ListAcceptanceDecisionsByTask(r.Context(), run.TaskID)
	ctxReceipts, _ := s.store.ListContextReceiptsByRun(r.Context(), runID)
	events, _ := s.store.ListRunEvents(r.Context(), runID, 0)
	workspaceState := s.engine.InspectWorkspaceState(r.Context(), run, receipts)

	writeJSON(w, http.StatusOK, map[string]any{
		"run":                 run,
		"task":                task,
		"activations":         nonNil(activations),
		"attempts":            nonNil(attempts),
		"humanGates":          nonNil(gates),
		"deliveryReceipts":    nonNil(receipts),
		"acceptanceDecisions": nonNil(decisions),
		"contextReceipts":     nonNil(ctxReceipts),
		"events":              nonNil(events),
		"workspaceState":      workspaceState,
	})
}

func (s *Server) handleAdvanceRun(w http.ResponseWriter, r *http.Request) {
	var in workflow.AdvanceRunInput
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&in)
	}
	in.RunID = r.PathValue("id")
	if in.Async {
		plan, err := s.engine.StartAdvanceAsync(r.Context(), in)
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
	if errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) || errors.Is(err, workflow.ErrInvalidAdvance) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, attempt)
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
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&in)
	}
	in.RunID = r.PathValue("id")
	in.NodeKey = r.PathValue("nodeKey")
	res, err := s.engine.ConfirmStage(r.Context(), in)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, workflow.ErrRunBusy) || errors.Is(err, workflow.ErrWorkspaceBusy) || errors.Is(err, workflow.ErrStageConflict) || errors.Is(err, workflow.ErrInvalidAdvance) {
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
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&in)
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
	gate, err := s.engine.ResolveHumanGate(r.Context(), in)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, gate)
}

func (s *Server) handleRunEventsSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, fmt.Errorf("streaming unsupported"))
		return
	}
	runID := r.PathValue("id")
	afterSeq, _ := strconv.ParseInt(r.URL.Query().Get("afterSeq"), 10, 64)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// Replay historical events first.
	history, err := s.store.ListRunEvents(r.Context(), runID, afterSeq)
	if err == nil {
		for _, ev := range history {
			writeSSE(w, ev)
		}
		flusher.Flush()
	}

	ch, unsub := s.engine.Hub().Subscribe(runID)
	defer unsub()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-ch:
			writeSSE(w, ev)
			flusher.Flush()
		case <-ticker.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}

func writeSSE(w http.ResponseWriter, ev domain.AttemptEvent) {
	b, _ := json.Marshal(ev)
	_, _ = fmt.Fprintf(w, "id: %d\nevent: attempt_event\ndata: %s\n\n", ev.Seq, b)
}

func (s *Server) handleListKnowledge(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListKnowledgeItems(r.Context(), repo.KnowledgeFilter{
		ProjectID: r.URL.Query().Get("projectId"),
		Repo:      r.URL.Query().Get("repo"),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nonNil(items)})
}

func (s *Server) handleCreateKnowledge(w http.ResponseWriter, r *http.Request) {
	var in domain.KnowledgeItem
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	item, err := s.knowledge.CreateItem(r.Context(), in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, item)
}

func (s *Server) handleAdoptKnowledge(w http.ResponseWriter, r *http.Request) {
	item, err := s.knowledge.AdoptCandidate(r.Context(), r.PathValue("id"))
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleDismissKnowledge(w http.ResponseWriter, r *http.Request) {
	item, err := s.knowledge.DismissCandidate(r.Context(), r.PathValue("id"))
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleKnowledgeFeedback(w http.ResponseWriter, r *http.Request) {
	var fb domain.KnowledgeFeedback
	if err := json.NewDecoder(r.Body).Decode(&fb); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	fb.KnowledgeItemID = r.PathValue("id")
	item, err := s.knowledge.ApplyFeedback(r.Context(), fb)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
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

func writeErr(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]any{"error": err.Error()})
}

func nonNil[T any](in []T) []T {
	if in == nil {
		return []T{}
	}
	return in
}
