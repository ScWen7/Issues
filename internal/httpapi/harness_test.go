package httpapi_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/httpapi"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func TestHarnessHTTPAPIAndEndToEndDelivery(t *testing.T) {
	ctx := t.Context()
	store := pgtest.Open(t)

	now := time.Now().UTC()
	repoDir := initSmokeGitRepo(t)
	proj := domain.Project{
		ID:                "proj-harness-http",
		Name:              "HarnessHTTP",
		RepoPath:          repoDir,
		DefaultWorkflowID: domain.TemplateIDStandardDelivery,
		DefaultModelAlias: "implementer",
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := store.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}

	var implPrompts []string
	mockExec := &runtime.MockExecutor{Handler: func(callCtx context.Context, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
		if req.GateTool == "submit_implement_result" {
			implPrompts = append(implPrompts, req.Prompt)
		}
		return (&runtime.MockExecutor{}).Execute(callCtx, req)
	}}
	engine := workflow.NewEngine(store, mockExec, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	engine.WorktreeRoot = t.TempDir()
	srv := httpapi.NewServer(store, engine, knowledge.NewService(store), nil)

	doReq := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(method, path, rdr))
		return rec
	}

	// 1. Create Team Rule draft -> publish v1 -> edit draft (v1 stays published).
	rec := doReq(http.MethodPost, "/api/harness/assets", map[string]any{
		"projectId":   "",
		"kind":        "rule",
		"slug":        "compat-rule",
		"name":        "接口兼容守则",
		"description": "保留既有响应结构",
		"content":     "HTTP_TEAM_RULE_V1\n禁止破坏响应结构。",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create harness rule expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var teamRule domain.HarnessAsset
	_ = json.Unmarshal(rec.Body.Bytes(), &teamRule)

	rec = doReq(http.MethodPost, "/api/harness/assets/"+teamRule.ID+"/publish", map[string]any{"releaseNote": "v1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("publish expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	draftV2 := "HTTP_TEAM_RULE_DRAFT_V2\n未发布草稿。"
	rec = doReq(http.MethodPut, "/api/harness/assets/"+teamRule.ID+"/draft", map[string]any{"content": draftV2})
	if rec.Code != http.StatusOK {
		t.Fatalf("update draft expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Markdown Import Preview & Apply (unpublished draft).
	rec = doReq(http.MethodPost, "/api/harness/import/preview", map[string]any{
		"projectId": proj.ID,
		"items": []map[string]any{
			{"filename": "error-format.md", "content": "# Error Format\nAlways return JSON error."},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("import preview expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = doReq(http.MethodPost, "/api/harness/import/apply", map[string]any{
		"projectId": proj.ID,
		"items": []map[string]any{
			{"filename": "error-format.md", "content": "# Error Format\nAlways return JSON error.", "action": "create"},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("import apply expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Bind Team Rule to all implement stages, verify /api/harness/resolve returns v1.
	rec = doReq(http.MethodPost, "/api/harness/bindings", map[string]any{
		"projectId": "",
		"assetId":   teamRule.ID,
		"stageKey":  "implement",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create binding expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = doReq(http.MethodGet, "/api/harness/resolve?projectId="+proj.ID+"&stageKey=implement&stepKey=implement", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resolvedSnap domain.HarnessStepSnapshot
	_ = json.Unmarshal(rec.Body.Bytes(), &resolvedSnap)
	if len(resolvedSnap.Items) != 1 || resolvedSnap.Items[0].VersionNo != 1 {
		t.Fatalf("expected 1 resolved v1 rule, got %+v", resolvedSnap)
	}

	// 4. Drive task clarify -> plan -> implement -> verify published v1 (not unpublished v2!) and 4-layer events.
	created, err := engine.CreateTaskAndRun(ctx, workflow.CreateTaskInput{ProjectID: proj.ID, Title: "HTTP Harness Flow", BusinessSymptom: "验证 HTTP 投放"})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		path string
		body any
	}{
		{"/api/runs/" + created.Run.ID + "/advance", map[string]any{}},
		{"/api/runs/" + created.Run.ID + "/nodes/clarify/confirm", map[string]any{"autoAdvance": true}},
		{"/api/runs/" + created.Run.ID + "/nodes/plan/confirm", map[string]any{"autoAdvance": true}},
	} {
		rec = doReq(http.MethodPost, step.path, step.body)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s expected 200, got %d: %s", step.path, rec.Code, rec.Body.String())
		}
	}

	if len(implPrompts) != 1 || !strings.Contains(implPrompts[0], "HTTP_TEAM_RULE_V1") || strings.Contains(implPrompts[0], "HTTP_TEAM_RULE_DRAFT_V2") {
		t.Fatalf("expected implement to receive published v1 rule, got %+v", implPrompts)
	}
	rec = doReq(http.MethodGet, "/api/runs/"+created.Run.ID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET run expected 200, got %d", rec.Code)
	}
	var runResp struct {
		Events []domain.AttemptEvent `json:"events"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &runResp)
	foundEvidence := 0
	for _, ev := range runResp.Events {
		if strings.Contains(ev.PayloadJSON, `"harness_evidence"`) {
			foundEvidence++
		}
	}
	if foundEvidence < 4 {
		t.Fatalf("expected >=4 harness_evidence events on run, got %d", foundEvidence)
	}

	// 5. ZIP multipart upload preview + Local Dir preview + Bundle Apply.
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	if w, _ := zw.Create("deploy-check/SKILL.md"); w != nil {
		_, _ = w.Write([]byte("---\nname: 发布巡检\ndescription: 核对镜像与配置\n---\n# Check\n"))
	}
	if w, _ := zw.Create("deploy-check/references/checklist.md"); w != nil {
		_, _ = w.Write([]byte("Checklist body"))
	}
	_ = zw.Close()

	var mpBody bytes.Buffer
	mw := multipart.NewWriter(&mpBody)
	_ = mw.WriteField("projectId", proj.ID)
	fw, _ := mw.CreateFormFile("file", "deploy-check.zip")
	_, _ = fw.Write(zipBuf.Bytes())
	_ = mw.Close()

	mpReq := httptest.NewRequest(http.MethodPost, "/api/harness/import/zip/preview", &mpBody)
	mpReq.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, mpReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("zip preview expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var zipPrevResp struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &zipPrevResp)
	if len(zipPrevResp.Items) != 1 || zipPrevResp.Items[0]["slug"] != "deploy-check" {
		t.Fatalf("unexpected zip preview response: %+v", zipPrevResp)
	}

	localDir := filepath.Join(t.TempDir(), "local-skill")
	_ = os.MkdirAll(localDir, 0o755)
	_ = os.WriteFile(filepath.Join(localDir, "SKILL.md"), []byte("# Local Skill\nBody"), 0o644)
	rec = doReq(http.MethodPost, "/api/harness/import/dir/preview", map[string]any{
		"projectId": proj.ID,
		"dirPath":   localDir,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("dir preview expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var dirPrevResp struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &dirPrevResp)
	if len(dirPrevResp.Items) != 1 || dirPrevResp.Items[0]["slug"] != "local-skill" {
		t.Fatalf("unexpected dir preview response: %+v", dirPrevResp)
	}

	rec = doReq(http.MethodPost, "/api/harness/import/bundle/apply", map[string]any{
		"projectId": proj.ID,
		"items":     append(zipPrevResp.Items, dirPrevResp.Items...),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("bundle apply expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var applyResp struct {
		Assets []domain.HarnessAsset `json:"assets"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &applyResp)
	if len(applyResp.Assets) != 2 || applyResp.Assets[0].Kind != domain.HarnessKindSkill {
		t.Fatalf("expected 2 created skill assets, got %+v", applyResp)
	}
}
