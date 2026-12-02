package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

func (s *Server) handleListAgents(w http.ResponseWriter, r *http.Request) {
	projectID := strings.TrimSpace(r.URL.Query().Get("projectId"))
	agents, err := s.store.ListAgents(r.Context(), projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if agents == nil {
		agents = []domain.Agent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": agents})
}

func (s *Server) handleGetAgent(w http.ResponseWriter, r *http.Request) {
	ag, err := s.store.GetAgent(r.Context(), r.PathValue("id"))
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, ag)
}

func (s *Server) handleCreateAgent(w http.ResponseWriter, r *http.Request) {
	var in domain.Agent
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.ModelAlias = strings.TrimSpace(in.ModelAlias)
	in.Provider = strings.TrimSpace(in.Provider)
	in.Model = strings.TrimSpace(in.Model)
	in.ThinkingLevel = strings.TrimSpace(in.ThinkingLevel)
	in.ProjectID = strings.TrimSpace(in.ProjectID)
	if in.ModelAlias != "" {
		// Platform/project Agent specs stay abstract; concrete CLI/model resolution happens per developer machine.
		in.Provider = ""
		in.Model = ""
		in.ThinkingLevel = ""
	}
	if in.SandboxMode == "" {
		in.SandboxMode = "read-only"
	}
	if err := in.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if in.ProjectID != "" {
		if _, err := s.store.GetProject(r.Context(), in.ProjectID); err != nil {
			if errors.Is(err, repo.ErrNotFound) {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("项目 %q 不存在", in.ProjectID))
			} else {
				writeStoreErr(w, err)
			}
			return
		}
	}
	now := time.Now().UTC()
	if strings.TrimSpace(in.ID) == "" {
		in.ID = "agent-" + uuid.NewString()[:8]
	}
	in.BuiltIn = false
	in.CreatedAt = now
	in.UpdatedAt = now
	if err := s.store.CreateAgent(r.Context(), in); err != nil {
		var dbErr interface{ SQLState() string }
		if errors.As(err, &dbErr) && dbErr.SQLState() == "23505" {
			writeErr(w, http.StatusConflict, errors.New("Agent ID 已存在"))
		} else {
			writeStoreErr(w, err)
		}
		return
	}
	s.emitEntityChanged("agent", in.ID, in.ProjectID, "created")
	writeJSON(w, http.StatusCreated, in)
}

func (s *Server) handleUpdateAgent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, err := s.store.GetAgent(r.Context(), id)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	var in domain.Agent
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.ID = id
	in.BuiltIn = existing.BuiltIn
	in.CreatedAt = existing.CreatedAt
	in.UpdatedAt = time.Now().UTC()
	in.Name = strings.TrimSpace(in.Name)
	in.ModelAlias = strings.TrimSpace(in.ModelAlias)
	in.Provider = strings.TrimSpace(in.Provider)
	in.Model = strings.TrimSpace(in.Model)
	in.ThinkingLevel = strings.TrimSpace(in.ThinkingLevel)
	in.ProjectID = strings.TrimSpace(in.ProjectID)
	if in.Name == "" {
		in.Name = existing.Name
	}
	if in.ModelAlias != "" {
		in.Provider = ""
		in.Model = ""
		in.ThinkingLevel = ""
	} else if in.Provider == "" {
		in.ModelAlias = existing.ModelAlias
		in.Provider = existing.Provider
		in.Model = existing.Model
		in.ThinkingLevel = existing.ThinkingLevel
	}
	if in.SandboxMode == "" {
		in.SandboxMode = existing.SandboxMode
	}
	if err := in.Validate(); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if in.ProjectID != "" {
		if _, err := s.store.GetProject(r.Context(), in.ProjectID); err != nil {
			if errors.Is(err, repo.ErrNotFound) {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("项目 %q 不存在", in.ProjectID))
			} else {
				writeStoreErr(w, err)
			}
			return
		}
	}
	if err := s.store.UpdateAgent(r.Context(), in); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.emitEntityChanged("agent", in.ID, in.ProjectID, "updated")
	writeJSON(w, http.StatusOK, in)
}

func (s *Server) handleDeleteAgent(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	existing, err := s.store.GetAgent(r.Context(), id)
	if errors.Is(err, repo.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if existing.BuiltIn {
		writeErr(w, http.StatusBadRequest, errors.New("内置 Agent 不可删除"))
		return
	}
	if err := s.store.DeleteAgent(r.Context(), id); err != nil {
		writeStoreErr(w, err)
		return
	}
	s.emitEntityChanged("agent", id, existing.ProjectID, "deleted")
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}
