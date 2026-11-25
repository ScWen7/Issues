package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// GateSubmission is the validated structured output captured by the built-in Gate MCP server.
type GateSubmission struct {
	ToolName    string          `json:"toolName"`
	Verdict     string          `json:"verdict"`
	Payload     json.RawMessage `json:"payload"`
	SubmittedAt time.Time       `json:"submittedAt"`
}

// GateToolDefinition describes one MCP tool exposed by `agentplatform gate-mcp`.
type GateToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// BuiltInGateTools returns the strong-schema MCP tools exposed by the built-in Gate MCP.
func BuiltInGateTools() []GateToolDefinition {
	return []GateToolDefinition{
		{
			Name:        "submit_clarify_result",
			Description: "提交产品需求多轮梳理草案（纯业务视角，不含代码细节：简短对话回复、一句话目标、用户故事、功能边界、业务验收场景、可选待确认点）",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"verdict", "restatement", "acs"},
				"properties": map[string]any{
					"verdict":         map[string]any{"type": "string", "enum": []string{"pass", "need_human", "fail"}},
					"assistant_reply": map[string]any{"type": "string", "description": "给用户的自然对话回复（不超过3行，说明本轮改了什么、还待确认什么）"},
					"restatement":     map[string]any{"type": "string", "description": "一句话核心产品目标"},
					"user_stories":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "用户故事列表（作为…我想…以便…）"},
					"in_scope":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "本期做什么（功能边界内）"},
					"out_of_scope":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "本期明确不做什么（功能边界外）"},
					"acs": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"id", "text", "source"},
							"properties": map[string]any{
								"id":        map[string]any{"type": "string"},
								"text":      map[string]any{"type": "string"},
								"source":    map[string]any{"type": "string", "enum": []string{"original", "inferred", "decision"}},
								"confirmed": map[string]any{"type": "boolean"},
							},
						},
					},
					"inferred_assumptions": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"questions": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"id", "kind", "prompt"},
							"properties": map[string]any{
								"id":          map[string]any{"type": "string"},
								"kind":        map[string]any{"type": "string", "enum": []string{"choice", "open"}},
								"prompt":      map[string]any{"type": "string"},
								"required":    map[string]any{"type": "boolean"},
								"options":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
								"recommended": map[string]any{"type": "string"},
							},
						},
					},
					"knowledge_feedback": knowledgeFeedbackSchema(),
				},
			},
		},
		{
			Name:        "submit_plan_result",
			Description: "提交技术对齐与施工图方案（读源码后的简短对话回复、技术边界与需求冲突发现、分步骤与文件、对抗自审风险点、可选技术取舍）",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"verdict", "summary", "steps"},
				"properties": map[string]any{
					"verdict":              map[string]any{"type": "string", "enum": []string{"pass", "need_human", "rework", "fail"}},
					"assistant_reply":      map[string]any{"type": "string", "description": "给研发/负责人的自然对话回复（不超过3行，说明本轮看源码后的判断或修改了什么）"},
					"summary":              map[string]any{"type": "string"},
					"technical_boundaries": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "读源码识别出的现有架构约束与技术边界"},
					"product_conflicts": map[string]any{
						"type":        "array",
						"description": "发现与冻结产品需求存在冲突或高成本的条目",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"product_item", "technical_reality"},
							"properties": map[string]any{
								"product_item":        map[string]any{"type": "string"},
								"technical_reality":   map[string]any{"type": "string"},
								"tradeoff_suggestion": map[string]any{"type": "string"},
							},
						},
					},
					"upstream_samples": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "需要核对的上游/接口真实报文样例"},
					"steps": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"title", "files"},
							"properties": map[string]any{
								"title":      map[string]any{"type": "string"},
								"files":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
								"checkpoint": map[string]any{"type": "string"},
							},
						},
					},
					"adversarial_self_review": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"questions": map[string]any{
						"type":  "array",
						"items": map[string]any{"type": "object"},
					},
					"knowledge_feedback": knowledgeFeedbackSchema(),
				},
			},
		},
		{
			Name:        "submit_implement_result",
			Description: "提交手术刀式编码结果、变更范围、发现但不碰清单与可验版本/体验入口",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"verdict", "summary", "changed_files"},
				"properties": map[string]any{
					"verdict":             map[string]any{"type": "string", "enum": []string{"pass", "rework", "fail"}},
					"summary":             map[string]any{"type": "string"},
					"changed_files":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"found_but_untouched": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"verifiable_version":  map[string]any{"type": "string"},
					"experience_entry":    map[string]any{"type": "string"},
					"knowledge_feedback":  knowledgeFeedbackSchema(),
				},
			},
		},
		{
			Name:        "submit_review_result",
			Description: "提交异构模型交叉审查结果（改善即批准、6条安全红线核对、逐条AC覆盖与阻塞项）",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"verdict", "review_summary", "ac_coverage"},
				"properties": map[string]any{
					"verdict":                map[string]any{"type": "string", "enum": []string{"pass", "rework", "fail"}},
					"review_summary":         map[string]any{"type": "string"},
					"ac_coverage":            map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
					"security_checks":        map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
					"blocking_issues":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"non_blocking_notes":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"found_but_untouched":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"manual_confirm_items":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"verifiable_version":     map[string]any{"type": "string"},
					"experience_entry":       map[string]any{"type": "string"},
					"knowledge_feedback":     knowledgeFeedbackSchema(),
				},
			},
		},
		{
			Name:        "submit_distill_result",
			Description: "提交交付后轻量知识与红线候选（0-2条带证据锚点的候选条目）",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"verdict", "candidates"},
				"properties": map[string]any{
					"verdict": map[string]any{"type": "string", "enum": []string{"pass"}},
					"candidates": map[string]any{
						"type":     "array",
						"maxItems": 2,
						"items": map[string]any{
							"type":     "object",
							"required": []string{"kind", "title", "content", "evidence_anchor"},
							"properties": map[string]any{
								"kind":            map[string]any{"type": "string", "enum": []string{"architecture", "pitfall", "plan_template", "prd_template", "redline_candidate"}},
								"title":           map[string]any{"type": "string"},
								"content":         map[string]any{"type": "string"},
								"repo":            map[string]any{"type": "string"},
								"tags":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
								"evidence_anchor": map[string]any{"type": "string"},
								"ttl_days":        map[string]any{"type": "integer"},
							},
						},
					},
				},
			},
		},
	}
}

func knowledgeFeedbackSchema() map[string]any {
	return map[string]any{
		"type": "array",
		"items": map[string]any{
			"type":     "object",
			"required": []string{"knowledge_item_id", "reason"},
			"properties": map[string]any{
				"knowledge_item_id": map[string]any{"type": "string"},
				"reason":            map[string]any{"type": "string", "enum": []string{"outdated", "conflict", "irrelevant"}},
				"detail":            map[string]any{"type": "string"},
			},
		},
	}
}

// KnowledgeReader enables progressive on-demand knowledge lookup through the built-in MCP server.
type KnowledgeReader interface {
	Search(ctx context.Context, query string, limit int) ([]KnowledgeSummary, error)
	Read(ctx context.Context, id string) (KnowledgeDetail, error)
}

// KnowledgeSummary is a compact 1-line index entry returned by search_knowledge.
type KnowledgeSummary struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Kind           string   `json:"kind"`
	Repo           string   `json:"repo,omitempty"`
	Tags           []string `json:"tags,omitempty"`
	EvidenceAnchor string   `json:"evidenceAnchor,omitempty"`
	Version        int      `json:"version"`
}

// KnowledgeDetail is the full knowledge entry returned on demand by read_knowledge.
type KnowledgeDetail struct {
	KnowledgeSummary
	Content string `json:"content"`
}

// GateMCPServer serves newline-delimited JSON-RPC 2.0 MCP requests over stdio.
// When a tool call is validated, it writes the GateSubmission to OutputPath (if set)
// and invokes OnSubmit (if set).
type GateMCPServer struct {
	AllowedTool string // optional: restrict to the active node's gate tool
	OutputPath  string
	OnSubmit    func(GateSubmission) error
	Knowledge   KnowledgeReader
	tools       map[string]GateToolDefinition
}

// NewGateMCPServer constructs a GateMCPServer optionally filtered to a single gate tool.
func NewGateMCPServer(allowedTool, outputPath string) *GateMCPServer {
	all := BuiltInGateTools()
	m := make(map[string]GateToolDefinition, len(all))
	for _, t := range all {
		if allowedTool == "" || t.Name == allowedTool {
			m[t.Name] = t
		}
	}
	return &GateMCPServer{
		AllowedTool: allowedTool,
		OutputPath:  outputPath,
		tools:       m,
	}
}

func knowledgeMCPTools() []GateToolDefinition {
	return []GateToolDefinition{
		{
			Name:        "search_knowledge",
			Description: "按关键词检索项目知识库目录（仅返回 1 行索引与 ID，不返回正文）",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string"},
					"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 10},
				},
			},
		},
		{
			Name:        "read_knowledge",
			Description: "按知识条目 ID 按需展开完整正文与证据锚点",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id": map[string]any{"type": "string"},
				},
			},
		},
	}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// ServeStdio processes JSON-RPC 2.0 MCP messages line by line until EOF or context cancellation.
func (s *GateMCPServer) ServeStdio(ctx context.Context, in io.Reader, out io.Writer) error {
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

		resp := s.handleRequest(req)
		// JSON-RPC notifications (no ID) receive no response.
		if req.ID == nil && strings.HasPrefix(req.Method, "notifications/") {
			continue
		}
		if err := enc.Encode(resp); err != nil {
			return fmt.Errorf("encode mcp response: %w", err)
		}
	}
	return scanner.Err()
}

func (s *GateMCPServer) handleRequest(req rpcRequest) rpcResponse {
	switch req.Method {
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
					"name":    "agentplatform-gate-mcp",
					"version": "0.1.0",
				},
			},
		}
	case "notifications/initialized":
		return rpcResponse{JSONRPC: "2.0"}
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		list := make([]GateToolDefinition, 0, len(s.tools)+2)
		for _, def := range BuiltInGateTools() {
			if _, ok := s.tools[def.Name]; ok {
				list = append(list, def)
			}
		}
		if s.Knowledge != nil {
			list = append(list, knowledgeMCPTools()...)
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": list},
		}
	case "tools/call":
		return s.handleToolCall(req)
	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)},
		}
	}
}

func (s *GateMCPServer) handleToolCall(req rpcRequest) rpcResponse {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32602, Message: "invalid params: " + err.Error()},
		}
	}
	if s.Knowledge != nil && (params.Name == "search_knowledge" || params.Name == "read_knowledge") {
		return s.handleKnowledgeToolCall(req.ID, params.Name, params.Arguments)
	}
	def, ok := s.tools[params.Name]
	if !ok {
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32602, Message: fmt.Sprintf("unknown or disallowed gate tool: %s", params.Name)},
		}
	}
	var argMap map[string]any
	if err := json.Unmarshal(params.Arguments, &argMap); err != nil {
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32602, Message: "arguments must be a JSON object: " + err.Error()},
		}
	}
	if err := validateRequiredFields(def, argMap); err != nil {
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"isError": true,
				"content": []map[string]any{
					{"type": "text", "text": "Gate schema validation failed: " + err.Error()},
				},
			},
		}
	}

	verdict, _ := argMap["verdict"].(string)
	sub := GateSubmission{
		ToolName:    params.Name,
		Verdict:     verdict,
		Payload:     params.Arguments,
		SubmittedAt: time.Now().UTC(),
	}
	if err := s.persistSubmission(sub); err != nil {
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32603, Message: "persist gate submission: " + err.Error()},
		}
	}
	if s.OnSubmit != nil {
		if err := s.OnSubmit(sub); err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32603, Message: "gate callback error: " + err.Error()},
			}
		}
	}

	return rpcResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"isError": false,
			"content": []map[string]any{
				{"type": "text", "text": fmt.Sprintf("Gate submission accepted: tool=%s verdict=%s", sub.ToolName, sub.Verdict)},
			},
		},
	}
}

func (s *GateMCPServer) handleKnowledgeToolCall(id any, toolName string, rawArgs json.RawMessage) rpcResponse {
	ctx := context.Background()
	switch toolName {
	case "search_knowledge":
		var args struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		items, err := s.Knowledge.Search(ctx, args.Query, args.Limit)
		if err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      id,
				Result: map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": err.Error()}},
				},
			}
		}
		b, _ := json.MarshalIndent(items, "", "  ")
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result: map[string]any{
				"isError": false,
				"content": []map[string]any{{"type": "text", "text": string(b)}},
			},
		}
	case "read_knowledge":
		var args struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.ID) == "" {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      id,
				Result: map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": "missing required field \"id\""}},
				},
			}
		}
		item, err := s.Knowledge.Read(ctx, args.ID)
		if err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      id,
				Result: map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": err.Error()}},
				},
			}
		}
		b, _ := json.MarshalIndent(item, "", "  ")
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result: map[string]any{
				"isError": false,
				"content": []map[string]any{{"type": "text", "text": string(b)}},
			},
		}
	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: -32602, Message: "unknown knowledge tool"},
		}
	}
}

func validateRequiredFields(def GateToolDefinition, args map[string]any) error {
	reqAny, ok := def.InputSchema["required"]
	if !ok {
		return nil
	}
	reqList, ok := reqAny.([]string)
	if !ok {
		return nil
	}
	for _, field := range reqList {
		v, exists := args[field]
		if !exists || v == nil {
			return fmt.Errorf("missing required field %q", field)
		}
		if str, isStr := v.(string); isStr && strings.TrimSpace(str) == "" {
			return fmt.Errorf("required field %q must be non-empty", field)
		}
	}
	// Validate verdict enum when defined.
	if props, ok := def.InputSchema["properties"].(map[string]any); ok {
		if vProp, ok := props["verdict"].(map[string]any); ok {
			if enumList, ok := vProp["enum"].([]string); ok {
				got, _ := args["verdict"].(string)
				valid := false
				for _, allowed := range enumList {
					if got == allowed {
						valid = true
						break
					}
				}
				if !valid {
					return fmt.Errorf("invalid verdict %q (allowed: %s)", got, strings.Join(enumList, ", "))
				}
			}
		}
	}
	return nil
}

func (s *GateMCPServer) persistSubmission(sub GateSubmission) error {
	if s.OutputPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.OutputPath), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(sub, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.OutputPath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.OutputPath)
}

// ReadGateSubmission loads a GateSubmission written by `agentplatform gate-mcp`.
func ReadGateSubmission(path string) (*GateSubmission, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var sub GateSubmission
	if err := json.Unmarshal(raw, &sub); err != nil {
		return nil, err
	}
	return &sub, nil
}
