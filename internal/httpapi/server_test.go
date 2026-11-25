package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/httpapi"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/sqlite"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func TestHTTPAPIEndToEndSmoke(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	kSvc := knowledge.NewService(store)
	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, kSvc, runtime.DefaultAliasConfig(), nil)
	srv := httpapi.NewServer(store, engine, kSvc, nil)

	// 1. Health check
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health expected 200, got %d", rec.Code)
	}

	// 2. Create project
	projBody := `{"name":"ReportHub","repoPath":"/tmp/reporthub"}`
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/projects", bytes.NewBufferString(projBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create project expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var proj domain.Project
	_ = json.Unmarshal(rec.Body.Bytes(), &proj)

	// 3. Minimalist task creation (only projectId + title + businessSymptom)
	taskBody, _ := json.Marshal(map[string]any{
		"projectId":       proj.ID,
		"title":           "验证单二进制 API",
		"businessSymptom": "需要从业务现象发起任务并跟踪进度",
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/tasks", bytes.NewReader(taskBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create task expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var created workflow.CreateTaskResult
	_ = json.Unmarshal(rec.Body.Bytes(), &created)

	// 4. Retry review node to produce a receipt
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/runs/"+created.Run.ID+"/nodes/review/retry", bytes.NewBufferString(`{"mode":"retry_single"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("retry node expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 5. Fetch run detail and verify receipt exists
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/runs/"+created.Run.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("get run expected 200, got %d", rec.Code)
	}
	var detail struct {
		DeliveryReceipts []domain.DeliveryReceipt `json:"deliveryReceipts"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &detail)
	if len(detail.DeliveryReceipts) != 1 {
		t.Fatalf("expected 1 delivery receipt, got %d", len(detail.DeliveryReceipts))
	}

	// 6. Bump agreement via API -> old receipt becomes stale -> accept returns 409 Conflict!
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/tasks/"+created.Task.ID+"/agreement", bytes.NewBufferString(`{"addAcs":[{"id":"AC-NEW","text":"新增校验"}]}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("update agreement expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	acceptBody, _ := json.Marshal(map[string]any{
		"deliveryReceiptId": detail.DeliveryReceipts[0].ID,
		"outcome":           "accepted",
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/tasks/"+created.Task.ID+"/accept", bytes.NewReader(acceptBody)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on stale receipt acceptance, got %d: %s", rec.Code, rec.Body.String())
	}

	// 7. POST /api/runs/{id}/advance advances to clarify -> plan cleanly
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/runs/"+created.Run.ID+"/advance", bytes.NewBufferString(`{}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("advance run expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}
