package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

type wireMessage struct {
	Role       string               `json:"role"`
	Content    string               `json:"content"`
	ToolCallID string               `json:"tool_call_id"`
	ToolCalls  []completionToolCall `json:"tool_calls"`
	Metadata   string               `json:"reasoning_content"`
}

type wireRequest struct {
	Model    string        `json:"model"`
	Messages []wireMessage `json:"messages"`
	Tools    []struct {
		Type     string
		Function struct {
			Name, Description string
			Parameters        map[string]any
		}
	}
}

func fixtureHTTPBackend(t *testing.T, key string, handler http.HandlerFunc) *HTTPLLMBackend {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("AGENTPLATFORM_LLM_BASE_URL", server.URL+"/v1///")
	t.Setenv("AGENTPLATFORM_LLM_API_KEY", key)
	b := NewHTTPLLMBackendFromEnv()
	b.Client = server.Client()
	return b
}

func scriptedCompletions(t *testing.T, key string, round func(int, wireRequest) any) *HTTPLLMBackend {
	t.Helper()
	var count atomic.Int32
	return fixtureHTTPBackend(t, key, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		wantAuth := ""
		if key != "" {
			wantAuth = "Bearer " + key
		}
		if r.Header.Get("Authorization") != wantAuth {
			t.Error("incorrect Authorization header")
		}
		var req wireRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) == 0 || req.Model != "fixture" {
			t.Errorf("invalid completion request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := json.NewEncoder(w).Encode(round(int(count.Add(1)), req)); err != nil {
			t.Errorf("write completion: %v", err)
		}
	})
}

func toolCall(id, name, args string) map[string]any {
	return map[string]any{"type": "function", "id": id, "function": map[string]string{"name": name, "arguments": args}}
}

func completion(text string, calls ...map[string]any) map[string]any {
	msg := map[string]any{"role": "assistant", "content": text}
	if len(calls) > 0 {
		msg["content"], msg["tool_calls"], msg["reasoning_content"] = nil, calls, "preserve"
	}
	return map[string]any{"id": "completion-id", "choices": []any{map[string]any{"message": msg}}}
}

func collectHTTP(t *testing.T, b *HTTPLLMBackend, opts BackendExecOptions) ([]BackendMessage, BackendResult) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sess, err := b.Execute(ctx, "http-llm", "user prompt", opts)
	if err != nil {
		t.Fatal(err)
	}
	var messages []BackendMessage
	for msg := range sess.Messages {
		messages = append(messages, msg)
	}
	res, ok := <-sess.Result
	if !ok {
		t.Fatal("missing terminal result")
	}
	if _, ok := <-sess.Result; ok {
		t.Fatal("multiple terminal results")
	}
	return messages, res
}

const clarifyArgs = `{"verdict":"pass","draft_markdown":"产品草案","acs":["可确认"]}`

func TestHTTPLLMToolCallsAndReceipts(t *testing.T) {
	const gate = "submit_clarify_result"
	dir := t.TempDir()
	mcp := NewGateMCPServer(gate, filepath.Join(dir, "gate.json"))
	mcp.Knowledge = &KnowledgeCatalogFile{ProjectID: "proj", Items: []KnowledgeCatalogItem{{
		ID: "k1", ProjectID: "proj", Version: 3, Title: "发布约定", Content: "仅展开后可见", Status: domain.KnowledgeStatusActive,
	}}}
	mcp.KnowledgeReceiptPath = filepath.Join(dir, "knowledge.jsonl")
	mcp.Skills = []HarnessSkillInput{{AssetID: "s1", Slug: "guide", Files: []domain.HarnessFile{{Path: "SKILL.md", Content: "技能正文"}}}}
	mcp.SkillsReceiptPath = filepath.Join(dir, "skills.jsonl")
	b := scriptedCompletions(t, "fixture-token", func(round int, req wireRequest) any {
		last := req.Messages[len(req.Messages)-1]
		checkTool := func(m wireMessage, id, text string) {
			if m.Role != "tool" || m.ToolCallID != id || !strings.Contains(m.Content, text) {
				t.Errorf("round %d: expected tool %q containing %q, got %+v", round, id, text, m)
			}
		}
		switch round {
		case 1:
			var names []string
			for _, tool := range req.Tools {
				names = append(names, tool.Function.Name)
				if tool.Type != "function" || tool.Function.Parameters["type"] != "object" || tool.Function.Description == "" {
					t.Error("tool schema or description missing")
				}
			}
			if want := []string{gate, "search_knowledge", "read_knowledge", "flag_knowledge", "list_skills", "read_skill"}; !slices.Equal(names, want) {
				t.Errorf("tools: %v", names)
			}
			return completion("", toolCall("search", "search_knowledge", `{"query":"发布"}`))
		case 2:
			checkTool(last, "search", "k1")
			if strings.Contains(last.Content, "仅展开后可见") {
				t.Error("search returned the full knowledge body")
			}
			return completion("", toolCall("read", "read_knowledge", `{"id":"k1"}`), toolCall("skill", "read_skill", `{"slug":"guide"}`))
		case 3:
			if n := len(req.Messages); n == 6 {
				assistant := req.Messages[3]
				if assistant.Role != "assistant" || len(assistant.ToolCalls) != 2 || assistant.Metadata != "preserve" {
					t.Error("assistant tool-call message was not replayed intact")
				}
				checkTool(req.Messages[4], "read", "仅展开后可见")
			} else {
				t.Errorf("message count after parallel calls: %d", n)
			}
			checkTool(last, "skill", "技能正文")
			return completion("", toolCall("bad", gate, "{}"))
		case 4:
			checkTool(last, "bad", "Gate schema validation failed:")
			reply := completion("", toolCall("good", gate, clarifyArgs))
			reply["usage"] = map[string]any{"prompt_tokens": 20, "completion_tokens": 6, "prompt_tokens_details": map[string]int{"cached_tokens": 8}}
			return reply
		case 5:
			checkTool(last, "good", "Gate submission accepted")
			reply := completion("草案已提交")
			reply["usage"] = map[string]int{"prompt_tokens": 4, "completion_tokens": 2}
			return reply
		default:
			t.Errorf("unexpected round %d", round)
			return completion("")
		}
	})
	events, res := collectHTTP(t, b, BackendExecOptions{Model: "fixture", InProcessTools: mcp})
	if res.Status != "completed" || res.Output != "草案已提交" || !strings.HasPrefix(res.SessionID, "http-llm-") ||
		res.Usage["fixture"] != (domain.TokenUsage{InputTokens: 16, CacheReadTokens: 8, OutputTokens: 8}) {
		t.Fatalf("terminal result: %+v", res)
	}
	if len(events) != 11 || events[10].Type != "text" || events[10].Content != res.Output {
		t.Fatalf("unexpected events: %+v", events)
	}
	for i, id := range []string{"search", "read", "skill", "bad", "good"} {
		call, result := events[i*2], events[i*2+1]
		if call.Type != "tool-use" || call.Input == nil || result.Type != "tool-result" || call.Tool != result.Tool ||
			call.CallID != id || result.CallID != id || call.SessionID != res.SessionID || result.SessionID != res.SessionID ||
			(result.Status == "failed") != (id == "bad") {
			t.Fatalf("tool events %q: %+v %+v", id, call, result)
		}
	}
	sub, err := ReadGateSubmission(mcp.OutputPath)
	if err != nil || sub == nil || sub.Verdict != "pass" || sub.ToolName != gate {
		t.Fatalf("gate receipt: %+v %v", sub, err)
	}
	k, err := ReadKnowledgeReceiptsFile(mcp.KnowledgeReceiptPath)
	if err != nil || len(k) != 2 || k[0].Action != "search" || k[0].HitCount != 1 || k[1].Action != "read" || k[1].Version != 3 || k[1].KnowledgeItemID != "k1" {
		t.Fatalf("knowledge receipts: %+v %v", k, err)
	}
	if got := ReadSkillReceiptsFile(mcp.SkillsReceiptPath); !slices.Equal(got["s1"], []string{"SKILL.md"}) {
		t.Fatalf("skill receipts: %v", got)
	}
}

func TestHTTPLLMExecutorSessionRecovery(t *testing.T) {
	const gate = "submit_clarify_result"
	for _, expired := range []bool{false, true} {
		t.Run(fmt.Sprintf("expired=%t", expired), func(t *testing.T) {
			b := scriptedCompletions(t, "", func(round int, req wireRequest) any {
				switch round {
				case 1:
					if len(req.Tools) != 1 || req.Tools[0].Function.Name != gate || len(req.Messages) != 1 || req.Messages[0].Content != "完整上下文" {
						t.Error("fresh request did not carry the full context and frozen gate")
					}
					return completion("草案待提交")
				case 2:
					if len(req.Messages) != 3 || req.Messages[0].Content != "完整上下文" || req.Messages[1].Content != "草案待提交" ||
						req.Messages[2].Role != "user" || !strings.Contains(req.Messages[2].Content, gate) {
						t.Errorf("gate retry did not resume conversation: %+v", req.Messages)
					}
					return completion("", toolCall("submit", gate, clarifyArgs))
				case 3:
					return completion("完成")
				default:
					t.Errorf("unexpected round %d", round)
					return completion("")
				}
			})
			var retryID string
			req := ExecuteRequest{
				Model: domain.ModelSpec{Provider: " HTTP-LLM ", Model: "fixture"}, NoCodeAccess: true,
				Prompt: "完整上下文", ResumePrompt: "仅本次增量", GateTool: gate, MaxGateRetries: 1,
				OnEvent: func(ev StreamEvent) {
					if ev.Type == domain.EventTypeGateRetry {
						retryID, _ = ev.Payload["sessionId"].(string)
					}
					raw, _ := json.Marshal(ev)
					if strings.Contains(string(raw), b.baseURL) {
						t.Error("endpoint in execution event")
					}
				},
			}
			if expired {
				req.ResumeSession = "http-llm-old"
				b.sessions[req.ResumeSession] = httpLLMSession{messages: []json.RawMessage{chatText("user", "旧上下文", "")}, expiresAt: time.Now().Add(-time.Minute)}
			}
			exec := NewGateEnforcingExecutor(b, "/missing/cli")
			res, err := exec.Execute(t.Context(), req)
			if err != nil || res.GateSubmission == nil || res.GateSubmission.Verdict != "pass" || res.GateRetryCount != 1 ||
				res.SessionID == "" || retryID != res.SessionID || res.SessionID == req.ResumeSession || len(res.Usage) != 0 {
				t.Fatalf("recovery: %+v %v", res, err)
			}
			if _, ok := b.sessions["http-llm-old"]; ok {
				t.Fatal("expired history retained")
			}
		})
	}
}

func TestHTTPLLMTransportFailures(t *testing.T) {
	for _, code := range []int{401, 500, 200} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			b := fixtureHTTPBackend(t, "fixture-token", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
				fmt.Fprintf(w, `{"error":"%s"`, r.Header.Get("Authorization"))
			})
			_, res := collectHTTP(t, b, BackendExecOptions{Model: "fixture"})
			if res.Status != "failed" || res.Error == "" || strings.Contains(res.Error, "fixture-token") || strings.Contains(res.Error, b.baseURL) ||
				(code != 200 && !strings.Contains(res.Error, fmt.Sprint(code))) || (code == 200 && !strings.Contains(res.Error, "JSON")) || len(res.Usage) != 0 {
				t.Fatal("missing or unredacted transport error")
			}
		})
	}
}

func TestHTTPLLMExecutorCatalogsWithoutGate(t *testing.T) {
	b := scriptedCompletions(t, "", func(round int, req wireRequest) any {
		if round == 1 {
			var names []string
			for _, tool := range req.Tools {
				names = append(names, tool.Function.Name)
			}
			if !slices.Equal(names, []string{"search_knowledge", "read_knowledge", "flag_knowledge", "list_skills", "read_skill"}) {
				t.Errorf("catalog-only tools: %v", names)
			}
			return completion("", toolCall("search", "search_knowledge", "{}"), toolCall("skill", "read_skill", `{"slug":"guide"}`))
		}
		last := req.Messages[len(req.Messages)-1]
		if round != 2 || last.ToolCallID != "skill" || last.Content != "skill body" {
			t.Errorf("catalog-only round %d: %+v", round, last)
		}
		return completion("完成")
	})
	var skillUsed bool
	res, err := NewGateEnforcingExecutor(b, "").Execute(t.Context(), ExecuteRequest{
		Model: domain.ModelSpec{Provider: "http-llm", Model: "fixture"}, Prompt: "检查",
		Knowledge: &KnowledgeExecutionInput{ProjectID: "p"},
		Harness: &HarnessExecutionInput{Skills: []HarnessSkillInput{{AssetID: "s1", Slug: "guide",
			Name: "Guide", Files: []domain.HarnessFile{{Path: "SKILL.md", Content: "skill body"}},
		}}},
		OnEvent: func(ev StreamEvent) {
			if ev.Payload["layer"] == "used" && ev.Payload["status"] == "ok" && ev.Payload["channel"] == "http_llm_messages" {
				skillUsed = true
			}
		},
	})
	if err != nil || len(res.KnowledgeEvents) != 1 || res.KnowledgeEvents[0].Action != "search" || !skillUsed || res.GateSubmission != nil {
		t.Fatalf("catalog-only result: %+v, skillUsed=%t, err=%v", res, skillUsed, err)
	}
}

func TestHTTPLLMFrozenRuleAndTaskContext(t *testing.T) {
	const ruleBody = "Review the frozen contract."
	const specBody = "Frozen requirement"
	b := scriptedCompletions(t, "", func(round int, req wireRequest) any {
		if round == 1 {
			var tools []string
			for _, tool := range req.Tools {
				tools = append(tools, tool.Function.Name)
			}
			if !slices.Equal(tools, []string{"read_rule", "read_task_context"}) {
				t.Errorf("unexpected context tools: %v", tools)
			}
			return completion("",
				toolCall("rule", "read_rule", `{"slug":"contract"}`),
				toolCall("spec", "read_task_context", `{"section":"spec"}`))
		}
		if round != 2 || len(req.Messages) != 4 ||
			req.Messages[2].ToolCallID != "rule" || !strings.Contains(req.Messages[2].Content, ruleBody) ||
			req.Messages[3].ToolCallID != "spec" || !strings.Contains(req.Messages[3].Content, specBody) {
			t.Errorf("frozen context was not returned on round %d", round)
		}
		return completion("verified")
	})
	var ruleRead bool
	res, err := NewGateEnforcingExecutor(b, "").Execute(t.Context(), ExecuteRequest{
		Model: domain.ModelSpec{Provider: "http-llm", Model: "fixture"}, Prompt: "review",
		TaskContext: &TaskContextSnapshot{AgreementVersion: 3, SpecMarkdown: specBody},
		Harness:     &HarnessExecutionInput{Rules: []HarnessRuleInput{{AssetID: "rule-1", Slug: "contract", Body: ruleBody}}},
		OnEvent: func(ev StreamEvent) {
			if ev.Payload["layer"] == "used" && ev.Payload["granularity"] == "on_demand_rule_read" &&
				ev.Payload["status"] == "ok" && ev.Payload["channel"] == "http_llm_messages" {
				ruleRead = true
			}
		},
	})
	if err != nil || !ruleRead || res.RawOutput != "verified" {
		t.Fatalf("rule read=%t, output=%q, err=%v", ruleRead, res.RawOutput, err)
	}
}

func TestHTTPLLMCancel(t *testing.T) {
	started := make(chan struct{})
	b := fixtureHTTPBackend(t, "", func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(started)
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sess, err := b.Execute(ctx, "http-llm", "hello", BackendExecOptions{Model: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("HTTP request did not start")
	}
	cancel()
	select {
	case res := <-sess.Result:
		if res.Status != "aborted" || res.Error != context.Canceled.Error() {
			t.Fatalf("cancel: %+v", res)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not stop the HTTP request")
	}
	if _, ok := <-sess.Messages; ok {
		t.Fatal("unexpected cancellation message")
	}
	if _, ok := <-sess.Result; ok {
		t.Fatal("duplicate terminal result")
	}
}

func TestHTTPLLMRoundLimitAndDisallowedTools(t *testing.T) {
	for _, mounted := range []bool{false, true} {
		t.Run(fmt.Sprintf("mounted=%t", mounted), func(t *testing.T) {
			b := scriptedCompletions(t, "", func(i int, req wireRequest) any {
				if i > 16 || len(req.Tools) != 0 {
					t.Errorf("unexpected request: round %d, tools %v", i, req.Tools)
				}
				return completion("", toolCall(fmt.Sprint(i), "submit_plan_result", "{}"))
			})
			opts := BackendExecOptions{Model: "fixture"}
			if mounted {
				opts.InProcessTools = NewGateMCPServer("", filepath.Join(t.TempDir(), "gate"))
				opts.InProcessTools.DisableGateTools = true
			}
			msgs, res := collectHTTP(t, b, opts)
			if res.Status != "failed" || !strings.Contains(res.Error, "16") || len(msgs) != 32 {
				t.Fatalf("round limit: %d events, %+v", len(msgs), res)
			}
			for i := 1; i < len(msgs); i += 2 {
				if msgs[i].Status != "failed" || msgs[i].Output == "" {
					t.Fatalf("unregistered tool: %+v", msgs[i])
				}
			}
		})
	}
}

func TestHTTPLLMConfiguration(t *testing.T) {
	t.Setenv("AGENTPLATFORM_LLM_BASE_URL", " ")
	b := NewHTTPLLMBackendFromEnv()
	if _, err := b.Execute(t.Context(), "http-llm", "", BackendExecOptions{Model: "fixture"}); err == nil || !strings.Contains(err.Error(), "AGENTPLATFORM_LLM_BASE_URL") {
		t.Fatalf("missing endpoint: %v", err)
	}
	t.Setenv("AGENTPLATFORM_LLM_BASE_URL", "http://example.invalid/v1")
	b = NewHTTPLLMBackendFromEnv()
	if _, err := b.Execute(t.Context(), "http-llm", "", BackendExecOptions{}); err == nil || !strings.Contains(err.Error(), "模型") {
		t.Fatalf("missing model: %v", err)
	}
}

func TestCredentialArgumentsRedacted(t *testing.T) {
	args := []string{"--api-key=", "--callback-token", "secret1", "--callback-token=secret2", "--api_key", "secret3", "Authorization: Bearer secret4",
		"--bearer", "secret5", "env_api_key=secret6", "--authorization", "Bearer", "secret7", "--header=Authorization: Bearer secret8",
		"http://example.test/?bearer=secret9", "--gateway=http://example.test/?api_key=secret10", "--model", "fixture"}
	want := []string{"--api-key=***", "--callback-token", "***", "--callback-token=***", "--api_key", "***", "Authorization:***",
		"--bearer", "***", "env_api_key=***", "--authorization", "***", "***", "--header=Authorization:***",
		"http://example.test/?bearer=%2A%2A%2A", "--gateway=http://example.test/?api_key=%2A%2A%2A", "--model", "fixture"}
	if got := redactExtraArgs(args); !slices.Equal(got, want) {
		t.Error("credential arguments were not redacted as expected")
	}
}

func TestHTTPLLMRejectsRedirect(t *testing.T) {
	var forwarded atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { forwarded.Add(1) }))
	defer target.Close()
	b := fixtureHTTPBackend(t, "", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	})
	_, result := collectHTTP(t, b, BackendExecOptions{Model: "fixture"})
	if result.Status != "failed" || !strings.Contains(result.Error, "307") || forwarded.Load() != 0 {
		t.Fatal("redirected completion was not rejected")
	}
}

func TestHTTPLLMResponseLimit(t *testing.T) {
	for _, extra := range []int{0, 1} {
		t.Run(fmt.Sprint(extra), func(t *testing.T) {
			message := `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`
			b := fixtureHTTPBackend(t, "", func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, message, strings.Repeat(" ", maxCompletionBytes-len(message)+extra))
			})
			_, result := collectHTTP(t, b, BackendExecOptions{Model: "fixture"})
			if extra == 0 && result.Output != "ok" || extra > 0 && !strings.Contains(result.Error, "16 MiB") {
				t.Fatalf("unexpected size limit result: %+v", result)
			}
		})
	}
}

func TestHTTPLLMConcurrentSessions(t *testing.T) {
	entered, release := make(chan struct{}, 2), make(chan struct{})
	b := fixtureHTTPBackend(t, "", func(w http.ResponseWriter, r *http.Request) {
		var req wireRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.Messages[len(req.Messages)-1].Content == "hold" {
			entered <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		json.NewEncoder(w).Encode(completion("ok"))
	})
	opts := BackendExecOptions{Model: "fixture"}
	_, first := collectHTTP(t, b, opts)
	_, second := collectHTTP(t, b, opts)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	start := func(id string) *BackendSession {
		t.Helper()
		opts.ResumeSessionID = id
		s, err := b.Execute(ctx, "", "hold", opts)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("independent session did not reach upstream")
		}
		return s
	}
	a := start(first.SessionID)
	if _, err := b.Execute(ctx, "", "overlap", opts); !errors.Is(err, errLLMSessionBusy) {
		t.Fatalf("overlapping resume: %v", err)
	}
	executor := NewGateEnforcingExecutor(b, "")
	if _, err := executor.Execute(ctx, ExecuteRequest{Model: domain.ModelSpec{Provider: httpLLMProvider, Model: "fixture"}, ResumeSession: first.SessionID, NoCodeAccess: true}); !errors.Is(err, errLLMSessionBusy) {
		t.Fatalf("overlapping execution should report busy: %v", err)
	}
	c := start(second.SessionID)
	close(release)
	for _, s := range []*BackendSession{a, c} {
		for range s.Messages {
		}
		if res := <-s.Result; res.Status != "completed" {
			t.Fatal(res.Error)
		}
	}
}

func TestCookieArgumentsRedacted(t *testing.T) {
	args := []string{"--header", "Cookie: session=fixture-value", "--header=sEt-CoOkIe: sid=fixture-value",
		"COOKIE=fixture-value", "--cookie", "fixture-value", "Set-Cookie:", "fixture-value"}
	got := redactSensitiveArgs(args)
	raw, err := json.Marshal(got)
	if err != nil || strings.Contains(string(raw), "fixture-value") ||
		!slices.Equal(got, []string{"--header", "Cookie:***", "--header=sEt-CoOkIe:***", "COOKIE=***", "--cookie", "***", "Set-Cookie:***", "***"}) {
		t.Fatal("cookie values must be redacted while preserving header names")
	}
}

type panicCompletionTransport struct{}

func (panicCompletionTransport) RoundTrip(*http.Request) (*http.Response, error) {
	panic("fixture")
}

func TestHTTPLLMFailedResumeReleasesSession(t *testing.T) {
	var fail atomic.Bool
	b := fixtureHTTPBackend(t, "", func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		json.NewEncoder(w).Encode(completion("ok"))
	})
	opts := BackendExecOptions{Model: "fixture"}
	_, first := collectHTTP(t, b, opts)
	opts.ResumeSessionID = first.SessionID
	fail.Store(true)
	_, failed := collectHTTP(t, b, opts)
	if failed.Status != "failed" || !strings.Contains(failed.Error, "502") {
		t.Fatal(failed)
	}
	client := b.Client
	b.Client = &http.Client{Transport: panicCompletionTransport{}}
	_, panicked := collectHTTP(t, b, opts)
	if panicked.Status != "failed" {
		t.Fatal(panicked)
	}
	b.Client = client
	fail.Store(false)
	_, resumed := collectHTTP(t, b, opts)
	if resumed.Status != "completed" || resumed.SessionID != first.SessionID {
		t.Fatal(resumed)
	}
}
