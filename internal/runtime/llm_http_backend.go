package runtime

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

const maxCompletionRounds = 16
const maxCompletionBytes = 16 << 20

var errLLMSessionBusy = errors.New("HTTP LLM 会话正忙")

// HTTPLLMBackend calls an OpenAI-compatible Chat Completions endpoint.
type HTTPLLMBackend struct {
	Client  *http.Client
	baseURL string
	apiKey  string

	mu       sync.Mutex
	sessions map[string]httpLLMSession
	inFlight map[string]bool
}

type httpLLMSession struct {
	messages  []json.RawMessage
	expiresAt time.Time
}

func llmBaseURL() string {
	return strings.TrimRight(strings.TrimSpace(os.Getenv("AGENTPLATFORM_LLM_BASE_URL")), "/")
}

func NewHTTPLLMBackendFromEnv() *HTTPLLMBackend {
	return &HTTPLLMBackend{
		Client:   &http.Client{},
		baseURL:  llmBaseURL(),
		apiKey:   strings.TrimSpace(os.Getenv("AGENTPLATFORM_LLM_API_KEY")),
		sessions: make(map[string]httpLLMSession),
		inFlight: make(map[string]bool),
	}
}

func (b *HTTPLLMBackend) beginSession(id string) (string, []json.RawMessage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	for key, session := range b.sessions {
		if !b.inFlight[key] && !now.Before(session.expiresAt) {
			delete(b.sessions, key)
		}
	}
	var history []json.RawMessage
	if id == "" {
		id = httpLLMProvider + "-" + rand.Text()
	} else {
		if b.inFlight[id] {
			return "", nil, errLLMSessionBusy
		}
		session, ok := b.sessions[id]
		if !ok {
			return "", nil, errors.New("HTTP LLM 会话已过期或不存在")
		}
		history = slices.Clone(session.messages)
	}
	b.inFlight[id] = true
	return id, history, nil
}

func (b *HTTPLLMBackend) Execute(ctx context.Context, _ string, prompt string, opts BackendExecOptions) (*BackendSession, error) {
	if b.baseURL == "" {
		return nil, errors.New("请设置 AGENTPLATFORM_LLM_BASE_URL 以启用 HTTP LLM API")
	}
	if strings.TrimSpace(opts.Model) == "" {
		return nil, errors.New("请为 HTTP LLM API 指定模型名称")
	}
	req := completionRequest{Model: opts.Model}
	for _, d := range inProcessToolDefinitions(opts.InProcessTools) {
		req.Tools = append(req.Tools, map[string]any{"type": "function", "function": map[string]any{
			"name": d.Name, "description": d.Description, "parameters": d.InputSchema,
		}})
	}

	id, history, err := b.beginSession(opts.ResumeSessionID)
	if err != nil {
		return nil, err
	}
	req.Messages = append(history, chatText("user", prompt, ""))
	messages := make(chan BackendMessage)
	result := make(chan BackendResult, 1)
	go func() {
		start := time.Now()
		if opts.Timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, opts.Timeout)
			defer cancel()
		}
		res := BackendResult{SessionID: id}
		defer func() {
			if recover() != nil {
				res.Status, res.Error = "failed", "HTTP LLM 执行异常"
			}
			b.mu.Lock()
			if res.Status == "completed" {
				b.sessions[id] = httpLLMSession{messages: req.Messages, expiresAt: time.Now().Add(2 * time.Hour)}
			}
			delete(b.inFlight, id)
			b.mu.Unlock()
			res.DurationMs = time.Since(start).Milliseconds()
			close(messages)
			result <- res
			close(result)
		}()
		err := b.run(ctx, &req, opts.InProcessTools, messages, &res)
		switch {
		case ctx.Err() != nil:
			res.Status, res.Error = "aborted", ctx.Err().Error()
		case err != nil:
			res.Status, res.Error = "failed", err.Error()
		default:
			res.Status = "completed"
		}
	}()
	return &BackendSession{Messages: messages, Result: result}, nil
}

type completionRequest struct {
	Model string `json:"model"`
	// Preserve complete assistant messages, including provider-specific tool metadata, for replay.
	Messages []json.RawMessage `json:"messages"`
	Tools    []map[string]any  `json:"tools,omitempty"`
}

func chatText(role, text, callID string) json.RawMessage {
	msg := map[string]string{"role": role, "content": text}
	if callID != "" {
		msg["tool_call_id"] = callID
	}
	raw, _ := json.Marshal(msg)
	return raw
}

type completionToolCall struct {
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type completionResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message json.RawMessage `json:"message"`
	} `json:"choices"`
	Usage *struct {
		Prompt     int64 `json:"prompt_tokens"`
		Completion int64 `json:"completion_tokens"`
		Details    struct {
			Cached int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
}

func (b *HTTPLLMBackend) complete(ctx context.Context, payload *completionRequest) (*completionResponse, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("编码 HTTP LLM 请求失败: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("AGENTPLATFORM_LLM_BASE_URL 地址无效")
	}
	req.Header.Set("Content-Type", "application/json")
	if b.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+b.apiKey)
	}
	client := *b.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		// Transport errors may include the configured URL or header values.
		return nil, errors.New("HTTP LLM 请求失败，请检查服务地址与网络连接")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Gateways can echo the Authorization header in their status text or body.
		return nil, fmt.Errorf("HTTP LLM 服务返回 HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCompletionBytes+1))
	if err != nil {
		return nil, errors.New("读取 HTTP LLM 响应失败")
	}
	if len(data) > maxCompletionBytes {
		return nil, errors.New("HTTP LLM 响应超过 16 MiB 上限")
	}
	var reply completionResponse
	if err := json.Unmarshal(data, &reply); err != nil {
		return nil, errors.New("HTTP LLM 服务返回了无效或不完整的 JSON")
	}
	if len(reply.Choices) == 0 {
		return nil, errors.New("HTTP LLM 响应缺少 choices")
	}
	return &reply, nil
}

func (b *HTTPLLMBackend) run(ctx context.Context, req *completionRequest, server *GateMCPServer, messages chan<- BackendMessage, res *BackendResult) error {
	emit := func(msg BackendMessage) error {
		msg.SessionID = res.SessionID
		select {
		case messages <- msg:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	for range maxCompletionRounds {
		reply, err := b.complete(ctx, req)
		if err != nil {
			return err
		}
		if u := reply.Usage; u != nil && (u.Prompt != 0 || u.Completion != 0) {
			model := reply.Model
			if model == "" {
				model = req.Model
			}
			cacheRead := min(u.Prompt, u.Details.Cached)
			res.Usage = mergeUsage(res.Usage, map[string]domain.TokenUsage{model: {
				InputTokens: u.Prompt - cacheRead, OutputTokens: u.Completion, CacheReadTokens: cacheRead,
			}})
		}
		raw := reply.Choices[0].Message
		var msg struct {
			Role      string               `json:"role"`
			Content   string               `json:"content"`
			ToolCalls []completionToolCall `json:"tool_calls"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil || msg.Role != "assistant" {
			return errors.New("HTTP LLM 响应缺少有效的 assistant 消息")
		}
		req.Messages = append(req.Messages, raw)
		if len(msg.ToolCalls) == 0 {
			res.Output = msg.Content
			return emit(BackendMessage{Type: "text", Content: msg.Content})
		}
		for _, call := range msg.ToolCalls {
			var args map[string]any
			parseErr := json.Unmarshal([]byte(call.Function.Arguments), &args)
			event := BackendMessage{Type: "tool-use", Tool: call.Function.Name, CallID: call.ID, Input: args}
			if err := emit(event); err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			event.Type, event.Input = "tool-result", nil
			if parseErr != nil || args == nil {
				event.Output, event.Status = "工具参数必须是 JSON 对象", "failed"
			} else {
				event.Output, event.Status = callInProcessTool(server, call)
			}
			if err := emit(event); err != nil {
				return err
			}
			req.Messages = append(req.Messages, chatText("tool", event.Output, call.ID))
		}
	}
	return fmt.Errorf("HTTP LLM 工具调用超过 %d 轮上限", maxCompletionRounds)
}

func inProcessToolDefinitions(server *GateMCPServer) []GateToolDefinition {
	if server == nil {
		return nil
	}
	resp := server.handleRequest(rpcRequest{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
	return resp.Result.(map[string]any)["tools"].([]GateToolDefinition)
}

func callInProcessTool(server *GateMCPServer, call completionToolCall) (string, string) {
	if server == nil {
		return "当前步骤未挂载任何工具", "failed"
	}
	params, _ := json.Marshal(struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}{call.Function.Name, json.RawMessage(call.Function.Arguments)})
	resp := server.handleRequest(rpcRequest{JSONRPC: "2.0", ID: call.ID, Method: "tools/call", Params: params})
	if resp.Error != nil {
		return resp.Error.Message, "failed"
	}
	result := resp.Result.(map[string]any)
	var text []string
	for _, part := range result["content"].([]map[string]any) {
		if s, ok := part["text"].(string); ok {
			text = append(text, s)
		}
	}
	status := "completed"
	if result["isError"] == true {
		status = "failed"
	}
	return strings.Join(text, "\n"), status
}
