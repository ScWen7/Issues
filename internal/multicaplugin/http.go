package multicaplugin

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

type hookEnvelope struct {
	Version      int    `json:"version"`
	InvocationID string `json:"invocation_id"`
	HookKey      string `json:"hook_key"`
	Trigger      string `json:"trigger"`
	EventType    string `json:"event_type"`
	WorkspaceID  string `json:"workspace_id"`
	Installation string `json:"installation_id"`
	IssueID      string `json:"issue_id"`
	Actor        struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"actor"`
	Input         json.RawMessage `json:"input"`
	CallbackToken string          `json:"callback_token"`
	CallbackURL   string          `json:"callback_url"`
}

// NewHookHandler builds the HTTPS signed Multica Plugin Hook server (/hooks/*).
func NewHookHandler(svc *Service) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		creds := svc.Multica().Credentials()
		writeJSON(w, http.StatusOK, map[string]any{
			"status":     "ok",
			"has_secret": creds.SigningSecret != "",
			"has_token":  creds.InstallToken != "",
			"time":       time.Now().UTC().Format(time.RFC3339),
		})
	})
	mux.HandleFunc("POST /hooks/{key}", func(w http.ResponseWriter, r *http.Request) {
		handlePluginHook(svc, w, r)
	})
	return mux
}

func readPluginBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	body, err := io.ReadAll(r.Body)
	if err == nil {
		return body, true
	}
	status := http.StatusBadRequest
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		status = http.StatusRequestEntityTooLarge
	}
	writeJSON(w, status, map[string]string{"error": http.StatusText(status)})
	return nil, false
}

func handlePluginHook(svc *Service, w http.ResponseWriter, r *http.Request) {
	rawBody, ok := readPluginBody(w, r)
	if !ok {
		return
	}
	creds := svc.Multica().Credentials()
	if err := VerifyHookSignature(
		creds.SigningSecret,
		r.Header.Get("X-Multica-Timestamp"),
		rawBody,
		r.Header.Get("X-Multica-Signature"),
		time.Now(),
	); err != nil {
		slog.Warn("multica hook signature rejected", "path", r.URL.Path, "err", err)
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": err.Error()})
		return
	}

	var env hookEnvelope
	if err := json.Unmarshal(rawBody, &env); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid hook payload"})
		return
	}
	hookKey := r.PathValue("key")
	if hookKey == "" {
		hookKey = env.HookKey
	}

	var inputMap map[string]any
	if len(env.Input) > 0 && json.Unmarshal(env.Input, &inputMap) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid hook input"})
		return
	}
	issueID := env.IssueID
	if issueID == "" {
		issueID = strField(inputMap, "issue_id")
	}

	ctx := r.Context()
	switch hookKey {
	case "get_governance_status":
		snap, err := svc.GetSnapshot(ctx, issueID, env.WorkspaceID, env.CallbackURL, env.CallbackToken)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, snap)

	case "get_stage_sop":
		stage := strField(inputMap, "stage")
		out, err := svc.GetStageSOP(ctx, issueID, stage)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, out)

	case "set_stage_sop":
		stage := strField(inputMap, "stage")
		sopID := strField(inputMap, "sop_id")
		iss, sop, err := svc.SetStageSOP(ctx, issueID, stage, sopID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"issue_id":   iss.IssueID,
			"stage":      sop.Stage,
			"sop":        sop,
			"stage_sops": iss.StageSOPs,
		})

	case "submit_draft":
		var parsed SubmitDraftInput
		if len(env.Input) > 0 && json.Unmarshal(env.Input, &parsed) != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid draft input"})
			return
		}
		if parsed.IssueID == "" {
			parsed.IssueID = issueID
		}
		if parsed.Author == "" {
			parsed.Author = env.Actor.Type + ":" + env.Actor.ID
		}
		draft, err := svc.SubmitDraft(ctx, parsed, env.WorkspaceID, env.CallbackURL, env.CallbackToken)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "draft": draft})

	case "freeze_artifact":
		artType := ArtifactType(strField(inputMap, "artifact_type"))
		advance := boolFieldDefault(inputMap, "advance", true)
		res, err := svc.FreezeArtifact(ctx, FreezeArtifactInput{
			IssueID:           issueID,
			ArtifactType:      artType,
			Summary:           strField(inputMap, "summary"),
			Content:           strField(inputMap, "content"),
			Note:              strField(inputMap, "note"),
			ExpectedDraftHash: strField(inputMap, "expected_draft_hash"),
			Advance:           advance,
			FrozenBy:          env.Actor.Type + ":" + env.Actor.ID,
		}, env.WorkspaceID, env.CallbackURL, env.CallbackToken)
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)

	case "trigger_verification":
		runID, already, err := svc.StartVerificationAsync(ctx, TriggerVerificationInput{
			IssueID:  issueID,
			RepoPath: strField(inputMap, "repo_path"),
			BaseRef:  strField(inputMap, "base_ref"),
			Trigger:  env.Trigger,
		}, env.WorkspaceID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"accepted":        true,
			"run_id":          runID,
			"already_running": already,
		})

	case "return_to_coding":
		target := strField(inputMap, "target_stage")
		reason := strField(inputMap, "reason")
		gate, movedTo, err := svc.ReturnToCoding(ctx, issueID, target, reason, env.Actor.Type+":"+env.Actor.ID, env.CallbackURL, env.CallbackToken)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "transitioned_to": movedTo, "gate": gate})

	case "decide_acceptance":
		advance := boolFieldDefault(inputMap, "advance", true)
		gate, rec, movedTo, err := svc.DecideAcceptance(ctx, DecideAcceptanceInput{
			IssueID:   issueID,
			Outcome:   strField(inputMap, "outcome"),
			Reason:    strField(inputMap, "reason"),
			DecidedBy: env.Actor.Type + ":" + env.Actor.ID,
			Advance:   advance,
		}, env.CallbackURL, env.CallbackToken)
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "gate": gate})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "gate": gate, "receipt": rec, "transitioned_to": movedTo})

	case "search_knowledge":
		query := strField(inputMap, "query")
		items, err := svc.Knowledge().SearchEffective(ctx, svc.Config().DefaultProjectID, query, "", 5)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": nonNilSlice(items)})

	case "manage_knowledge":
		action := strField(inputMap, "action")
		itemID := strField(inputMap, "item_id")
		switch action {
		case "adopt":
			it, err := svc.Knowledge().AdoptCandidate(ctx, itemID)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": it})
		case "dismiss":
			it, err := svc.Knowledge().DismissCandidate(ctx, itemID)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": it})
		case "create":
			it, err := svc.Knowledge().CreateItem(ctx, domain.KnowledgeItem{
				ProjectID: svc.Config().DefaultProjectID,
				Kind:      domain.KnowledgeKind(nonEmpty(strField(inputMap, "kind"), string(domain.KnowledgeKindPitfall))),
				Title:     strField(inputMap, "title"),
				Content:   strField(inputMap, "content"),
				Status:    domain.KnowledgeStatusActive,
				TTLDays:   90,
			})
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": it})
		default:
			items, err := svc.KnowledgeStore().ListKnowledgeItems(ctx, repo.KnowledgeFilter{Scope: "effective", ProjectID: svc.Config().DefaultProjectID})
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"items": nonNilSlice(items)})
		}

	case "on_issue_status_changed":
		toStatus := strField(inputMap, "status")
		var rev int64
		if issObj, ok := inputMap["issue"].(map[string]any); ok {
			if toStatus == "" {
				toStatus = strField(issObj, "status")
			}
			if rVal, ok := issObj["revision"].(float64); ok {
				rev = int64(rVal)
			}
		}
		if toStatus == "" {
			toStatus = strField(inputMap, "to_status")
		}
		out, err := svc.HandleStatusChangedEvent(ctx, issueID, env.WorkspaceID, toStatus, rev)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, out)

	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown hook key: " + hookKey})
	}
}

// NewAdminAPIHandler builds a lightweight loopback-only headless JSON admin API
// (no standalone web UI — 100% of user experience lives natively inside Multica).
func NewAdminAPIHandler(svc *Service, knowledgeStore repo.Store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "ok",
			"mode":   "multica_plugin_headless",
			"time":   time.Now().UTC().Format(time.RFC3339),
		})
	})
	mux.HandleFunc("GET /api/governance/issues/{id}", func(w http.ResponseWriter, r *http.Request) {
		snap, err := svc.GetSnapshot(r.Context(), r.PathValue("id"), "", "", "")
		if err != nil {
			writeAdminError(w, err, http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, snap)
	})
	mux.HandleFunc("POST /api/governance/projects/{id}/gate", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			RequireReceiptForDone bool `json:"requireReceiptForDone"`
		}
		data, ok := readPluginBody(w, r)
		if !ok {
			return
		}
		if err := json.Unmarshal(data, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid gate input"})
			return
		}
		if err := svc.EnableProjectGate(r.Context(), r.PathValue("id"), body.RequireReceiptForDone); err != nil {
			writeAdminError(w, err, http.StatusBadGateway)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "projectId": r.PathValue("id"), "requireReceiptForDone": body.RequireReceiptForDone})
	})
	mux.HandleFunc("GET /api/knowledge", func(w http.ResponseWriter, r *http.Request) {
		filter := repo.KnowledgeFilter{ProjectID: r.URL.Query().Get("projectId")}
		if filter.ProjectID != "" {
			filter.Scope = "effective"
		}
		if svc != nil && svc.Knowledge() != nil {
			if err := svc.Knowledge().ExpireStaleItems(r.Context(), filter.ProjectID); err != nil {
				writeAdminError(w, err, http.StatusInternalServerError)
				return
			}
		}
		items, err := knowledgeStore.ListKnowledgeItems(r.Context(), filter)
		if err != nil {
			writeAdminError(w, err, http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": nonNilSlice(items)})
	})
	mux.HandleFunc("POST /api/knowledge/{id}/adopt", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := readPluginBody(w, r); !ok {
			return
		}
		item, err := svc.Knowledge().AdoptCandidate(r.Context(), r.PathValue("id"))
		if err != nil {
			writeAdminError(w, err, http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, item)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && !allowAdminOrigin(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden origin"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func allowAdminOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) != 1 {
		return false
	}
	u, err := url.Parse(origins[0])
	if err != nil || u.User != nil || u.Path != "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if !strings.EqualFold(u.Hostname(), "localhost") && !net.ParseIP(u.Hostname()).IsLoopback() {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return sameOrigin(u, &url.URL{Scheme: scheme, Host: r.Host})
}

func writeAdminError(w http.ResponseWriter, err error, status int) {
	switch {
	case errors.Is(err, repo.ErrNotFound), errors.Is(err, ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, knowledge.ErrInvalidState):
		status = http.StatusConflict
	case errors.Is(err, errIssueIDRequired), errors.Is(err, knowledge.ErrInvalid), errors.Is(err, knowledge.ErrNotAccessible):
		status = http.StatusBadRequest
	}
	writeJSON(w, status, map[string]string{"error": http.StatusText(status)})
}

func strField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func boolFieldDefault(m map[string]any, key string, def bool) bool {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return def
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
