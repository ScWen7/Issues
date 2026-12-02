package runtime

import (
	"github.com/ScWen7/AgentPlatform/internal/domain"

	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// CopilotMCPServer exposes AgentPlatform's platform-orchestration tools over stdio JSON-RPC 2.0
// by forwarding calls to the running `agentplatform serve` loopback API with a per-turn bearer token.
type CopilotMCPServer struct {
	APIBaseURL string
	Token      string
	ProjectID  string
	SessionID  string
	Client     *http.Client
}

func NewCopilotMCPServer(apiBaseURL, token, projectID, sessionID string) *CopilotMCPServer {
	return &CopilotMCPServer{
		APIBaseURL: strings.TrimRight(apiBaseURL, "/"),
		Token:      token,
		ProjectID:  projectID,
		SessionID:  sessionID,
		Client:     &http.Client{Timeout: 45 * time.Second},
	}
}

func (s *CopilotMCPServer) ServeStdio(ctx context.Context, in io.Reader, out io.Writer) error {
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
			return fmt.Errorf("encode copilot mcp response: %w", err)
		}
	}
	return scanner.Err()
}

func (s *CopilotMCPServer) handleRequest(ctx context.Context, req rpcRequest) rpcResponse {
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
					"name":    "agentplatform-copilot-mcp",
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
				"tools": copilotToolDefinitions(),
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

func (s *CopilotMCPServer) callRemoteTool(ctx context.Context, id any, name string, args map[string]any) rpcResponse {
	if args == nil {
		args = map[string]any{}
	}
	body, _ := json.Marshal(map[string]any{
		"tool":      name,
		"args":      args,
		"projectId": s.ProjectID,
		"sessionId": s.SessionID,
	})
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, s.APIBaseURL+"/api/copilot/tool", bytes.NewReader(body))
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
		return rpcResponse{JSONRPC: "2.0", ID: id, Result: mcpErrorResult(fmt.Sprintf("工具 %s 执行失败（HTTP %d）: %s", name, resp.StatusCode, msg))}
	}

	var toolResp struct {
		Text   string `json:"text"`
		Action any    `json:"action,omitempty"`
		Data   any    `json:"data,omitempty"`
	}
	if err := json.Unmarshal(raw, &toolResp); err != nil {
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": string(raw)}},
			},
		}
	}

	outText := toolResp.Text
	if toolResp.Action != nil {
		if ab, err := json.Marshal(toolResp.Action); err == nil {
			outText = strings.TrimSpace(outText) + "\n__PLATFORM_ACTION__:" + string(ab)
		}
	}
	res := map[string]any{
		"content": []map[string]any{{"type": "text", "text": outText}},
	}
	if toolResp.Action != nil {
		res["structuredContent"] = map[string]any{
			"action": toolResp.Action,
			"data":   toolResp.Data,
		}
	}
	return rpcResponse{JSONRPC: "2.0", ID: id, Result: res}
}

func mcpErrorResult(msg string) map[string]any {
	return map[string]any{
		"isError": true,
		"content": []map[string]any{{"type": "text", "text": msg}},
	}
}

func copilotToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "project_list",
			"description": "列出 AgentPlatform 中所有已注册研发项目（含仓库路径、默认 SOP、默认模型）。",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "project_git_status",
			"description": "查询指定项目（默认当前项目）的 Git 分支、工作区脏状态、Head Commit 与自动检查规则。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"projectId": map[string]any{"type": "string", "description": "项目 ID，留空默认当前会话绑定项目"},
				},
			},
		},
		{
			"name":        "project_create",
			"description": "在 AgentPlatform 注册一个新的研发项目。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":              map[string]any{"type": "string", "description": "项目名称"},
					"repoPath":          map[string]any{"type": "string", "description": "本机仓库绝对路径"},
					"description":       map[string]any{"type": "string", "description": "项目简介"},
					"defaultWorkflowId": map[string]any{"type": "string", "description": "默认 SOP 模板 ID"},
				},
				"required": []string{"name", "repoPath"},
			},
		},
		{
			"name":        "project_update",
			"description": "更新项目配置（如描述、默认 SOP 模板或默认模型别名）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"projectId":         map[string]any{"type": "string"},
					"name":              map[string]any{"type": "string"},
					"description":       map[string]any{"type": "string"},
					"defaultWorkflowId": map[string]any{"type": "string"},
					"defaultModelAlias": map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "runtime_providers",
			"description": "探测本机已安装且可用的 Coding CLI（codebuddy / codex / claude / opencode / qoder 等）及当前项目模型别名。",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "agent_list",
			"description": "列出当前项目可用及全局的 Agent 角色定义（包含绑定的抽象模型槽位 modelAlias、SystemPrompt 与权限策略）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"projectId": map[string]any{"type": "string", "description": "可选，默认当前项目（返回项目专属 + 全局 Agent）"},
				},
			},
		},
		{
			"name":        "agent_create",
			"description": "创建一个新的全局或项目专属 Agent 角色（绑定抽象模型类型/别名槽位，具体本机 CLI 与模型在开发者本机设置映射），可直接在对话助手与 SOP 节点中选用。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":               map[string]any{"type": "string", "description": "Agent 名称，如「Java 接口架构师」"},
					"role":               map[string]any{"type": "string", "description": "一句话职责描述"},
					"modelAlias":         map[string]any{"type": "string", "description": "抽象模型类型/别名槽位（如 fast / strong / implementer / reviewer 或自定义槽位），具体本机 CLI 与模型由开发者在平台设置中映射"},
					"systemPrompt":       map[string]any{"type": "string", "description": "角色系统提示词与约束"},
					"sandboxMode":        map[string]any{"type": "string", "enum": []string{"read-only", "workspace-write"}, "description": "仓库权限：read-only 或 workspace-write"},
					"allowPlatformTools": map[string]any{"type": "boolean", "description": "是否允许在对话中调用 AgentPlatform 平台管理工具"},
					"scope":              map[string]any{"type": "string", "enum": []string{"project", "global"}, "description": "作用域：project（当前项目专属）或 global（全局复用），默认 project"},
				},
				"required": []string{"name", "modelAlias"},
			},
		},
		{
			"name":        "agent_update",
			"description": "更新已有 Agent 的名称、职责、抽象模型槽位、提示词或权限设置。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"agentId":            map[string]any{"type": "string"},
					"name":               map[string]any{"type": "string"},
					"role":               map[string]any{"type": "string"},
					"modelAlias":         map[string]any{"type": "string", "description": "抽象模型类型/别名槽位（如 fast / strong / implementer / reviewer）"},
					"systemPrompt":       map[string]any{"type": "string"},
					"sandboxMode":        map[string]any{"type": "string", "enum": []string{"read-only", "workspace-write"}},
					"allowPlatformTools": map[string]any{"type": "boolean"},
				},
				"required": []string{"agentId"},
			},
		},
		{
			"name":        "workflow_list",
			"description": "列出所有全局与当前项目专属的 SOP 确定性编排流程模板。",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "workflow_get",
			"description": "读取指定 SOP 流程模板的完整节点定义、边连接和配置。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"workflowId": map[string]any{"type": "string"},
				},
				"required": []string{"workflowId"},
			},
		},
		{
			"name":        "workflow_create",
			"description": "创建完整的 L1 四阶段交付流程模板（必须包含 clarify → plan → implement → accept 四个必经阶段）。若要创建开发阶段的子 SOP / 多仓模板（如 backend-dev、frontend-dev）或 _final_gate，禁止使用本工具，必须改用 stage_sop_upsert。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":                  map[string]any{"type": "string", "description": "可选 slug ID，留空自动生成"},
					"name":                map[string]any{"type": "string", "description": "L1 四阶段交付流程名称"},
					"description":         map[string]any{"type": "string", "description": "适用场景说明"},
					"scope":               map[string]any{"type": "string", "enum": []string{"project", "global"}, "description": "默认 project（当前项目专属）"},
					"setAsProjectDefault": map[string]any{"type": "boolean", "description": "是否同时设为当前项目默认交付流程"},
					"nodes": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"key":            map[string]any{"type": "string"},
								"name":           map[string]any{"type": "string"},
								"kind":           map[string]any{"type": "string", "enum": []string{"clarify", "plan", "implement", "check", "review", "accept"}},
								"agentId":        map[string]any{"type": "string", "description": "可选，绑定具体 Agent ID"},
								"modelAlias":     map[string]any{"type": "string", "description": "未绑定 agentId 时的模型别名（fast/strong/implementer/reviewer）"},
								"promptTemplate": map[string]any{"type": "string"},
								"commands":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "check 节点运行的确定性命令列表"},
							},
							"required": []string{"key", "name", "kind"},
						},
					},
				},
				"required": []string{"name", "nodes"},
			},
		},
		{
			"name":        "workflow_update",
			"description": "更新已有的 L1 四阶段交付流程模板（仍必须保留 clarify → plan → implement → accept 四阶段）。若要配置开发子 SOP 或裁剪阶段内部步骤，必须使用 stage_sop_upsert。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"workflowId":  map[string]any{"type": "string"},
					"name":        map[string]any{"type": "string"},
					"description": map[string]any{"type": "string"},
					"nodes":       map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				},
				"required": []string{"workflowId"},
			},
		},
		{
			"name":        "stage_sop_list",
			"description": "列出当前项目的各阶段 SOP 与开发子模板目录（含 clarify / plan / implement、多仓子 SOP 如 backend-dev / frontend-dev 及 _final_gate），结果会直接展示在「研发流程」页面并供技术方案阶段编排选用。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"stageKey": map[string]any{"type": "string", "enum": []string{"clarify", "plan", "implement"}, "description": "可选，按阶段过滤"},
				},
			},
		},
		{
			"name":        "stage_sop_upsert",
			"description": "创建或更新项目的阶段 SOP / 开发阶段子 SOP 模板（如 backend-dev、frontend-dev、default 或 _final_gate）。专用于定制某阶段内部步骤（agent 编码 → check 检查 → review 审查），无需也不包含 clarify/plan/accept 外层阶段；创建后立即可在「研发流程」页面查看并在分工计划中引用。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"stageKey":    map[string]any{"type": "string", "enum": []string{"clarify", "plan", "implement"}, "description": "所属 L1 阶段，子 SOP 默认填 implement"},
					"sopKey":      map[string]any{"type": "string", "description": "子模板标识（小写字母/数字/短横线，如 backend-dev、frontend-dev、default，或 _final_gate）"},
					"name":        map[string]any{"type": "string", "description": "模板显示名称，如「后端开发阶段」"},
					"description": map[string]any{"type": "string", "description": "模板简要说明"},
					"whenToUse":   map[string]any{"type": "string", "description": "适用场景提示，供技术方案阶段智能选型"},
					"targetRepo":  map[string]any{"type": "string", "description": "可选，多仓项目绑定目标仓库名（如 reportHub-api / reportHub-manage）"},
					"steps": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"key":            map[string]any{"type": "string"},
								"name":           map[string]any{"type": "string"},
								"kind":           map[string]any{"type": "string", "enum": []string{"agent", "check", "review"}, "description": "agent=执行编码或出稿，check=运行 shell/mvn/pnpm 命令检查，review=独立代码/方案审查"},
								"agentId":        map[string]any{"type": "string", "description": "可选，绑定具体 Agent ID"},
								"provider":       map[string]any{"type": "string", "description": "可选，直接指定 CLI 工具（claude/codex/codebuddy）"},
								"model":          map[string]any{"type": "string", "description": "可选，直接指定模型名"},
								"modelAlias":     map[string]any{"type": "string", "description": "可选，模型别名（implementer/reviewer/strong/fast）"},
								"gateTool":       map[string]any{"type": "string", "description": "可选，如 submit_implement_result / submit_review_result"},
								"promptTemplate": map[string]any{"type": "string", "description": "该步骤专属指令与规范"},
								"commands":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "check 步骤要执行的命令列表"},
							},
							"required": []string{"key", "name", "kind"},
						},
					},
				},
				"required": []string{"name", "steps"},
			},
		},
		{
			"name":        "stage_sop_delete",
			"description": "删除当前项目中自定义的阶段 SOP 或开发子模板（恢复默认或移除子 SOP）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"stageKey": map[string]any{"type": "string", "enum": []string{"clarify", "plan", "implement"}},
					"sopKey":   map[string]any{"type": "string", "description": "默认 default，或子模板 sopKey（如 backend-dev）"},
				},
				"required": []string{"stageKey", "sopKey"},
			},
		},
		{
			"name":        "task_list",
			"description": "列出当前项目的需求任务及其最新 Run 状态、当前节点和工作树分支。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"projectId": map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "task_create",
			"description": "在当前项目创建一条新的研发需求任务，绑定指定 SOP 流程并可选择立即启动首节点。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title":              map[string]any{"type": "string", "description": "需求标题"},
					"businessSymptom":    map[string]any{"type": "string", "description": "完整需求背景、现象、目标与已知线索"},
					"workflowTemplateId": map[string]any{"type": "string", "description": "选用的 SOP 模板 ID，留空使用项目默认 SOP"},
					"autoStart":          map[string]any{"type": "boolean", "description": "创建后是否立即自动启动 SOP 首节点，默认 true"},
				},
				"required": []string{"title"},
			},
		},
		{
			"name":        "run_advance",
			"description": "推进指定 Run 进入下一个 SOP 阶段（如从规划推进到隔离 worktree 编码，或继续下一节点）。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"runId": map[string]any{"type": "string"},
				},
				"required": []string{"runId"},
			},
		},
		{
			"name":        "run_return_to_implement",
			"description": "当自动检查（check）节点未通过时，将 Run 显式退回编码节点修复并携带修复说明。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"runId":   map[string]any{"type": "string"},
					"nodeKey": map[string]any{"type": "string", "description": "检查节点 key，默认 check"},
					"reason":  map[string]any{"type": "string", "description": "退回修复的具体原因与定位建议"},
				},
				"required": []string{"runId"},
			},
		},
		{
			"name":        "run_diff",
			"description": "查看指定 Run 隔离 worktree 相对基线的真实代码变更文件列表和统计。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"runId": map[string]any{"type": "string"},
				},
				"required": []string{"runId"},
			},
		},
		{
			"name":        "knowledge_search",
			"description": "按需检索团队与当前项目的生效知识，仅返回目录摘要，使用 knowledge_read 展开全文。",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
				"query": map[string]any{"type": "string"},
				"kind":  map[string]any{"type": "string", "enum": domain.KnowledgeKinds()},
				"limit": map[string]any{"type": "integer", "minimum": 1},
			}},
		},
		{
			"name":        "knowledge_list",
			"description": "knowledge_search 的兼容别名，列出团队与当前项目的生效知识摘要。",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			"name":        "knowledge_read",
			"description": "按 ID 展开团队或当前项目的生效知识全文。",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}, "required": []string{"id"}},
		},
		{
			"name":        "knowledge_flag",
			"description": "标记已检索知识的过时、冲突或无关问题。",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
				"id":     map[string]any{"type": "string"},
				"reason": map[string]any{"type": "string", "enum": []string{"outdated", "conflict", "irrelevant"}},
				"detail": map[string]any{"type": "string"},
			}, "required": []string{"id", "reason"}},
		},
		{
			"name":        "knowledge_create",
			"description": "提交待人工采纳的知识候选。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title":          map[string]any{"type": "string"},
					"kind":           map[string]any{"type": "string", "enum": domain.KnowledgeKinds()},
					"content":        map[string]any{"type": "string"},
					"tags":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"scope":          map[string]any{"type": "string", "enum": []string{"project", "team"}},
					"evidenceAnchor": map[string]any{"type": "string"},
				},
				"required": []string{"title", "content"},
			},
		},
	}
}
