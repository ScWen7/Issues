package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/harness"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

func (s *Server) handleListHarnessAssets(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	assets, err := s.harness.ListAssets(r.Context(), repo.HarnessAssetFilter{
		Scope:           strings.TrimSpace(q.Get("scope")),
		ProjectID:       strings.TrimSpace(q.Get("projectId")),
		Kind:            domain.HarnessKind(strings.TrimSpace(q.Get("kind"))),
		IncludeArchived: q.Get("includeArchived") == "true" || q.Get("includeArchived") == "1",
	})
	if err != nil {
		writeHarnessErr(w, err)
		return
	}
	if assets == nil {
		assets = []domain.HarnessAsset{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"assets": assets})
}

func (s *Server) handleCreateHarnessAsset(w http.ResponseWriter, r *http.Request) {
	var in harness.CreateAssetInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	asset, err := s.harness.CreateAsset(r.Context(), in)
	if err != nil {
		writeHarnessErr(w, err)
		return
	}
	s.emitEntityChanged("harness", asset.ID, asset.ProjectID, "created")
	writeJSON(w, http.StatusCreated, asset)
}

func (s *Server) handleGetHarnessAsset(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	detail, err := s.harness.GetAssetDetail(r.Context(), id)
	if err != nil {
		writeHarnessErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handleUpdateHarnessDraft(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in harness.UpdateDraftInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.AssetID = id
	asset, err := s.harness.UpdateDraft(r.Context(), in)
	if err != nil {
		writeHarnessErr(w, err)
		return
	}
	s.emitEntityChanged("harness", asset.ID, asset.ProjectID, "updated")
	writeJSON(w, http.StatusOK, asset)
}

func (s *Server) handlePublishHarnessAsset(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		ReleaseNote string `json:"releaseNote"`
	}
	if !readOptionalJSON(w, r, &body) {
		return
	}
	asset, ver, created, err := s.harness.PublishAsset(r.Context(), id, body.ReleaseNote)
	if err != nil {
		writeHarnessErr(w, err)
		return
	}
	s.emitEntityChanged("harness", asset.ID, asset.ProjectID, "published")
	writeJSON(w, http.StatusOK, map[string]any{
		"asset":          asset,
		"version":        ver,
		"createdVersion": created,
	})
}

func (s *Server) handleArchiveHarnessAsset(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	asset, err := s.harness.ArchiveAsset(r.Context(), id)
	if err != nil {
		writeHarnessErr(w, err)
		return
	}
	s.emitEntityChanged("harness", asset.ID, asset.ProjectID, "archived")
	writeJSON(w, http.StatusOK, map[string]any{"asset": asset})
}

func (s *Server) handlePreviewHarnessImport(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID string                       `json:"projectId"`
		Items     []harness.MarkdownImportItem `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	items, err := s.harness.PreviewMarkdownImport(r.Context(), body.ProjectID, body.Items)
	if err != nil {
		writeHarnessErr(w, err)
		return
	}
	if items == nil {
		items = []harness.MarkdownImportPreviewItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleApplyHarnessImport(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID string                           `json:"projectId"`
		Items     []harness.MarkdownImportDecision `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	assets, err := s.harness.ApplyMarkdownImport(r.Context(), body.ProjectID, body.Items)
	if err != nil {
		writeHarnessErr(w, err)
		return
	}
	if assets == nil {
		assets = []domain.HarnessAsset{}
	}
	s.emitEntityChanged("harness", "", strings.TrimSpace(body.ProjectID), "imported")
	writeJSON(w, http.StatusOK, map[string]any{"assets": assets})
}

func (s *Server) handlePreviewHarnessZIPImport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, harness.MaxZipUploadBytes+512*1024)
	if err := r.ParseMultipartForm(harness.MaxZipUploadBytes); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	projectID := strings.TrimSpace(r.FormValue("projectId"))
	file, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, harness.MaxZipUploadBytes+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	items, err := s.harness.PreviewZIPImport(r.Context(), projectID, hdr.Filename, raw)
	if err != nil {
		writeHarnessErr(w, err)
		return
	}
	if items == nil {
		items = []harness.BundleImportPreviewItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func sensitiveImportRoot(dir string) bool {
	if filepath.Dir(dir) == dir {
		return true
	}
	switch strings.ToLower(filepath.ToSlash(dir)) {
	case "/etc", "/usr", "/bin", "/sbin", "/var", "/system", "/library", "/private", "/private/etc", "/private/var", "/dev", "/proc", "/sys":
		return true
	}
	return false
}

func (s *Server) handlePreviewHarnessDirImport(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackRequest(r) || !s.allowOrigin(r) {
		writeErr(w, http.StatusForbidden, errors.New("仅允许本机访问目录导入"))
		return
	}
	if count, err := s.store.CountUsers(r.Context()); err == nil && count > 1 {
		writeErr(w, http.StatusForbidden, errors.New("多用户模式请上传 ZIP 文件导入"))
		return
	}
	var body struct {
		ProjectID string `json:"projectId"`
		DirPath   string `json:"dirPath"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	dir := filepath.Clean(strings.TrimSpace(body.DirPath))
	if !filepath.IsAbs(dir) || sensitiveImportRoot(dir) {
		writeErr(w, http.StatusBadRequest, errors.New("请选择具体的资产目录绝对路径"))
		return
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil && sensitiveImportRoot(resolved) {
		writeErr(w, http.StatusBadRequest, errors.New("请选择具体的资产目录绝对路径"))
		return
	}
	items, err := s.harness.PreviewLocalDirImport(r.Context(), body.ProjectID, dir)
	if err != nil {
		writeHarnessErr(w, err)
		return
	}
	if items == nil {
		items = []harness.BundleImportPreviewItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleApplyHarnessBundleImport(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID string                         `json:"projectId"`
		Items     []harness.BundleImportDecision `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	assets, err := s.harness.ApplyBundleImport(r.Context(), body.ProjectID, body.Items)
	if err != nil {
		writeHarnessErr(w, err)
		return
	}
	if assets == nil {
		assets = []domain.HarnessAsset{}
	}
	s.emitEntityChanged("harness", "", strings.TrimSpace(body.ProjectID), "imported")
	writeJSON(w, http.StatusOK, map[string]any{"assets": assets})
}

func (s *Server) handleListHarnessBindings(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	includeTeam := true
	if raw := strings.TrimSpace(q.Get("includeTeamDefaults")); raw != "" {
		includeTeam = raw == "true" || raw == "1"
	}
	bindings, err := s.harness.ListBindings(r.Context(), repo.HarnessBindingFilter{
		ProjectID:           strings.TrimSpace(q.Get("projectId")),
		IncludeTeamDefaults: includeTeam,
		AssetID:             strings.TrimSpace(q.Get("assetId")),
	})
	if err != nil {
		writeHarnessErr(w, err)
		return
	}
	if bindings == nil {
		bindings = []domain.HarnessBinding{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"bindings": bindings})
}

func (s *Server) handleCreateHarnessBinding(w http.ResponseWriter, r *http.Request) {
	var in harness.CreateBindingInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	b, err := s.harness.CreateBinding(r.Context(), in)
	if err != nil {
		writeHarnessErr(w, err)
		return
	}
	s.emitEntityChanged("harness", b.AssetID, b.ProjectID, "bound")
	writeJSON(w, http.StatusCreated, b)
}

func (s *Server) handleDeleteHarnessBinding(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	b, _ := s.store.GetHarnessBinding(r.Context(), id)
	if err := s.harness.DeleteBinding(r.Context(), id); err != nil {
		writeHarnessErr(w, err)
		return
	}
	s.emitEntityChanged("harness", b.AssetID, b.ProjectID, "unbound")
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleResolveHarness(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	stageKey := domain.StageKey(strings.TrimSpace(q.Get("stageKey")))
	noCodeAccess := q.Get("noCodeAccess") == "true" || q.Get("noCodeAccess") == "1" || stageKey == domain.StageClarify
	snap, err := s.harness.ResolveForScope(r.Context(), harness.ResolveInput{
		ProjectID:    strings.TrimSpace(q.Get("projectId")),
		RepoKey:      strings.TrimSpace(q.Get("repoKey")),
		StageKey:     stageKey,
		SOPKey:       strings.TrimSpace(q.Get("sopKey")),
		StepKey:      strings.TrimSpace(q.Get("stepKey")),
		NoCodeAccess: noCodeAccess,
	})
	if err != nil {
		writeHarnessErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func writeHarnessErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, repo.ErrNotFound):
		writeErr(w, http.StatusNotFound, err)
	case errors.Is(err, harness.ErrInvalid):
		writeErr(w, http.StatusBadRequest, err)
	case errors.Is(err, harness.ErrConflict):
		writeErr(w, http.StatusConflict, err)
	default:
		writeErr(w, http.StatusInternalServerError, err)
	}
}
