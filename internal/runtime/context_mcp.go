package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// ContextMCPServer implements L4 Contract 2: a strictly read-only stdio JSON-RPC 2.0
// MCP server that engineers can mount in external tools (Claude Code / Codex / Cursor / Windsurf)
// during human takeover. Every request is authenticated with a short-lived revocable Run-scoped
// bearer token and forwarded to the standalone read-only `/api/context-mcp/tool` endpoint.
type ContextMCPServer struct {
	APIBaseURL string
	Token      string
	Client     *http.Client
}

func NewContextMCPServer(apiBaseURL, token string) *ContextMCPServer {
	return &ContextMCPServer{
		APIBaseURL: strings.TrimRight(strings.TrimSpace(apiBaseURL), "/"),
		Token:      strings.TrimSpace(token),
		Client:     &http.Client{Timeout: 30 * time.Second},
	}
}

func (s *ContextMCPServer) ServeStdio(ctx context.Context, in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(out)

	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
			})
			continue
		}
		resp := s.handleRequest(ctx, req)
		if req.ID == nil {
			continue
		}
		if err := enc.Encode(resp); err != nil {
			return fmt.Errorf("encode context mcp response: %w", err)
		}
	}
	return scanner.Err()
}

func (s *ContextMCPServer) handleRequest(ctx context.Context, req rpcRequest) rpcResponse {
	switch req.Method {
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "agentplatform-context-mcp",
					"version": "0.1.0",
				},
			},
		}
	case "notifications/initialized":
		return rpcResponse{JSONRPC: "2.0"}
	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": contextMCPToolDefinitions(),
			},
		}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: err.Error()}}
		}
		return s.callRemoteTool(ctx, req.ID, p.Name, p.Arguments)
	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

func (s *ContextMCPServer) callRemoteTool(ctx context.Context, id any, name string, args map[string]any) rpcResponse {
	if args == nil {
		args = map[string]any{}
	}
	body, _ := json.Marshal(map[string]any{
		"tool": name,
		"args": args,
	})
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, s.APIBaseURL+"/api/context-mcp/tool", bytes.NewReader(body))
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Result: mcpErrorResult("构造请求失败: " + err.Error())}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+s.Token)

	resp, err := s.Client.Do(httpReq)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Result: mcpErrorResult("无法连接本机 AgentPlatform 服务: " + err.Error())}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))

	if resp.StatusCode >= 400 {
		var errBody map[string]any
		msg := strings.TrimSpace(string(raw))
		if json.Unmarshal(raw, &errBody) == nil {
			if e, ok := errBody["error"].(string); ok && e != "" {
				msg = e
			}
		}
		return rpcResponse{JSONRPC: "2.0", ID: id, Result: mcpErrorResult(fmt.Sprintf("只读工具 %s 调用失败（HTTP %d）: %s", name, resp.StatusCode, msg))}
	}

	var toolResp struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &toolResp); err != nil || toolResp.Text == "" {
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": string(raw)}},
			},
		}
	}
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"content": []map[string]any{{"type": "text", "text": toolResp.Text}},
		},
	}
}

func contextMCPToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "get_task_context",
			"description": "读取当前接手任务的完整上下文：需求描述、已冻结工作协议（验收标准/不做范围/风险）、最新方案 Markdown、工作区路径与多仓目录映射（只读）。",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			"name":        "get_latest_feedback",
			"description": "读取当前任务的最新失败检查输出、AI 代码审查意见以及最近一次人工验收退回理由，帮助快速定位待修复问题（只读）。",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			"name":        "search_knowledge",
			"description": "按关键词检索当前项目与全局已生效的坑点、业务规则与架构约定知识库条目，仅返回摘要列表（只读）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "搜索关键词或问题短语"},
					"kind":  map[string]any{"type": "string", "description": "按知识分类过滤", "enum": domain.KnowledgeKinds()},
					"limit": map[string]any{"type": "integer", "description": "返回条数上限（默认 8，最大 20）"},
				},
			},
		},
		{
			"name":        "read_knowledge",
			"description": "根据 search_knowledge 返回的知识条目 ID，展开阅读完整正文、来源与规则细节（只读）。",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id": map[string]any{"type": "string", "description": "知识条目 ID"},
				},
			},
		},
	}
}
