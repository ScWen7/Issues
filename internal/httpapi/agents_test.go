package httpapi_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/httpapi"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
	"github.com/ScWen7/AgentPlatform/internal/runtime"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

func TestAgentsHTTPAbstractModelAliasAndLegacyUpgrade(t *testing.T) {
	store := pgtest.Open(t)

	engine := workflow.NewEngine(store, &runtime.MockExecutor{}, knowledge.NewService(store), runtime.DefaultAliasConfig(), nil)
	srv := httpapi.NewServer(store, engine, knowledge.NewService(store), nil)

	// 1. Create Agent using abstract modelAlias without concrete provider; concrete fields sent alongside must be cleared.
	reqBody := `{"name":"后端架构师","role":"技术调研","modelAlias":"strong","provider":"codebuddy","model":"glm-5.3","sandboxMode":"read-only"}`
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/agents", bytes.NewBufferString(reqBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/agents expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var created domain.Agent
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ModelAlias != "strong" || created.Provider != "" || created.Model != "" {
		t.Fatalf("expected abstract modelAlias=strong with cleared provider/model, got %+v", created)
	}

	// 2. Legacy direct-provider Agent upgrades cleanly when modelAlias is supplied via PUT.
	legacyBody := `{"name":"遗留审查员","provider":"codex","model":"gpt-6.2-sol","thinkingLevel":"high","sandboxMode":"read-only"}`
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/agents", bytes.NewBufferString(legacyBody)))
	if rec2.Code != http.StatusCreated {
		t.Fatalf("POST legacy agent expected 201, got %d: %s", rec2.Code, rec2.Body.String())
	}
	var legacy domain.Agent
	if err := json.Unmarshal(rec2.Body.Bytes(), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Provider != "codex" || legacy.Model != "gpt-6.2-sol" {
		t.Fatalf("expected legacy fields preserved until upgraded, got %+v", legacy)
	}

	updBody := `{"name":"双轴代码审查员","modelAlias":"reviewer","sandboxMode":"read-only"}`
	rec3 := httptest.NewRecorder()
	srv.ServeHTTP(rec3, httptest.NewRequest(http.MethodPut, "/api/agents/"+legacy.ID, bytes.NewBufferString(updBody)))
	if rec3.Code != http.StatusOK {
		t.Fatalf("PUT /api/agents/{id} expected 200, got %d: %s", rec3.Code, rec3.Body.String())
	}
	var upgraded domain.Agent
	if err := json.Unmarshal(rec3.Body.Bytes(), &upgraded); err != nil {
		t.Fatal(err)
	}
	if upgraded.ModelAlias != "reviewer" || upgraded.Provider != "" || upgraded.Model != "" || upgraded.ThinkingLevel != "" {
		t.Fatalf("expected legacy agent upgraded to reviewer alias cleanly, got %+v", upgraded)
	}

	// 3. Reject creating an agent with neither modelAlias nor provider.
	rec4 := httptest.NewRecorder()
	srv.ServeHTTP(rec4, httptest.NewRequest(http.MethodPost, "/api/agents", bytes.NewBufferString(`{"name":"无效Agent"}`)))
	if rec4.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when neither modelAlias nor provider is given, got %d", rec4.Code)
	}
}
