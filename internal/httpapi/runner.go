package httpapi

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/runner"
)

// SetRunnerHub attaches the runner endpoints before the HTTP listener starts.
func (s *Server) SetRunnerHub(hub *runner.Hub) {
	s.runnerHub = hub
	s.runnerHandler = nil
	if hub != nil {
		s.runnerHandler = hub.HTTPHandler(s.authenticateRunnerRequest)
	}
}

// SetPublicBaseURL sets the external HTTP(S) origin advertised to users for runner/MCP commands.
func (s *Server) SetPublicBaseURL(raw string) error {
	if strings.TrimSpace(raw) == "" {
		s.publicBaseURL = nil
		return nil
	}
	u, err := domain.ParsePublicBaseURL(raw)
	if err != nil {
		return err
	}
	s.publicBaseURL = u
	return nil
}

func (s *Server) handleRunner(w http.ResponseWriter, r *http.Request) {
	if s.runnerHandler == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "执行机服务未启用"})
		return
	}
	s.runnerHandler.ServeHTTP(w, r)
}

func isRunnerCallback(path string) bool {
	tail, ok := strings.CutPrefix(path, "/api/runner/calls/")
	id, action, _ := strings.Cut(tail, "/")
	return ok && id != "" && (action == "events" || action == "result")
}

func (s *Server) authenticateRunnerRequest(r *http.Request) (string, bool) {
	auth := r.Header.Get("Authorization")
	scheme, raw, _ := strings.Cut(auth, " ")
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if auth != "" || !isLoopbackRequest(r) {
			return "", false
		}
		hasUsers, err := s.hasUsers(r.Context())
		if err != nil || hasUsers {
			return "", false
		}
		return "local-operator", true
	}
	if !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	u, _, err := s.store.AuthenticateRunnerToken(r.Context(), raw)
	return u.ID, err == nil
}

func (s *Server) handleListRunners(w http.ResponseWriter, r *http.Request) {
	items := []runner.RunnerSummary{}
	if s.runnerHub != nil {
		items = s.runnerHub.ListOnlineRunners()
	}
	if u := currentUserFromContext(r.Context()); u != nil {
		for i, summary := range items {
			if summary.MemberID == u.ID {
				continue
			}
			if len(summary.Repos) > 0 {
				repos := make(map[string]string, len(summary.Repos))
				for key := range summary.Repos {
					repos[key] = ""
				}
				items[i].Repos = repos
			}
			if len(summary.ProviderDetails) > 0 {
				details := slices.Clone(summary.ProviderDetails)
				for j := range details {
					details[j].BinaryPath = ""
				}
				items[i].ProviderDetails = details
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string][]runner.RunnerSummary{"runners": items})
}

func (s *Server) handleListRunnerTokens(w http.ResponseWriter, r *http.Request) {
	u := currentUserFromContext(r.Context())
	if u == nil {
		writeErr(w, http.StatusUnauthorized, fmt.Errorf("请先登录"))
		return
	}
	tokens, err := s.store.ListRunnerTokensByUser(r.Context(), u.ID)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": nonNil(tokens)})
}

func (s *Server) handleCreateRunnerToken(w http.ResponseWriter, r *http.Request) {
	u := currentUserFromContext(r.Context())
	if u == nil {
		writeErr(w, http.StatusUnauthorized, fmt.Errorf("请先登录"))
		return
	}
	var in struct {
		Label string `json:"label"`
	}
	if !readOptionalJSON(w, r, &in) {
		return
	}
	base, err := s.clientBaseURL(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	raw, tok, err := domain.NewRunnerToken(u.ID, strings.TrimSpace(in.Label))
	if err == nil {
		err = s.store.CreateRunnerToken(r.Context(), tok)
	}
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	cmd := fmt.Sprintf("agentplatform runner --server %s --token %s --repo <projectKey>=<localPath>", shellQuote(base), raw)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":       raw,
		"tokenPrefix": tok.TokenPrefix,
		"label":       tok.Label,
		"serverUrl":   base,
		"command":     cmd,
	})
}

func (s *Server) handleRevokeRunnerToken(w http.ResponseWriter, r *http.Request) {
	u := currentUserFromContext(r.Context())
	if u == nil {
		writeErr(w, http.StatusUnauthorized, fmt.Errorf("请先登录"))
		return
	}
	if err := s.store.RevokeRunnerToken(r.Context(), u.ID, r.PathValue("id")); err != nil {
		writeStoreErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
