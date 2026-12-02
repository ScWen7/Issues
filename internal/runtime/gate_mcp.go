package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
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
	Annotations map[string]any `json:"annotations,omitempty"`
}

func gateSubmitToolAnnotations() map[string]any {
	return map[string]any{
		"destructiveHint": false,
		"idempotentHint":  true,
		"openWorldHint":   false,
	}
}

func knowledgeReadOnlyAnnotations() map[string]any {
	return map[string]any{
		"readOnlyHint":    true,
		"destructiveHint": false,
		"idempotentHint":  true,
		"openWorldHint":   false,
	}
}

// BuiltInGateTools returns the strong-schema MCP tools exposed by the built-in Gate MCP.
func BuiltInGateTools() []GateToolDefinition {
	return []GateToolDefinition{
		{
			Name:        "submit_clarify_result",
			Description: "提交产品需求草案（纯业务视角：简短对话回复、自由 Markdown 需求正文 draft_markdown、可勾选业务验收场景 acs、可选待拍板决策 questions）",
			Annotations: gateSubmitToolAnnotations(),
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"verdict", "draft_markdown", "acs"},
				"properties": map[string]any{
					"verdict":         map[string]any{"type": "string", "enum": []string{"pass", "need_human", "fail"}},
					"assistant_reply": map[string]any{"type": "string", "description": "给用户的自然对话回复（不超过3行，说明本轮改了什么、还待确认什么）"},
					"draft_markdown":  map[string]any{"type": "string", "description": "自由组织的 Markdown 产品需求正文（推荐含「背景与目标」「本期做/不做边界」「关键规则或流程」等，保留导入原文的有效表格与细节）"},
					"acs": map[string]any{
						"type":        "array",
						"description": "可勾选确认的白话业务验收场景列表（支持对象或纯字符串）",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"text"},
							"properties": map[string]any{
								"id":        map[string]any{"type": "string"},
								"text":      map[string]any{"type": "string"},
								"source":    map[string]any{"type": "string", "enum": []string{"original", "inferred", "decision"}},
								"confirmed": map[string]any{"type": "boolean"},
							},
						},
					},
					"questions": map[string]any{
						"type":        "array",
						"description": "可选：仅当存在真正影响边界的未决点时提出 1-3 个待拍板问题",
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
					// Legacy optional fields kept for backward compatibility with existing agents/prompts.
					"restatement":          map[string]any{"type": "string", "description": "可选：一句话核心目标（若未填将自动从 draft_markdown 提取）"},
					"user_stories":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"in_scope":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"out_of_scope":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"inferred_assumptions": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"knowledge_feedback":   knowledgeFeedbackSchema(),
				},
			},
		},
		{
			Name:        "submit_plan_result",
			Description: "提交技术方案草案（读源码后的简短对话回复、自由 Markdown 技术方案正文 plan_markdown、可选待拍板技术取舍 questions）",
			Annotations: gateSubmitToolAnnotations(),
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"verdict", "plan_markdown"},
				"properties": map[string]any{
					"verdict":         map[string]any{"type": "string", "enum": []string{"pass", "need_human", "rework", "fail"}},
					"assistant_reply": map[string]any{"type": "string", "description": "给研发/负责人的自然对话回复（不超过3行，说明本轮看源码后的关键判断或修改了什么）"},
					"plan_markdown":   map[string]any{"type": "string", "description": "自由组织的 Markdown 技术方案正文（推荐含「方案概述」「改造步骤与涉及文件」「源码技术边界与冲突提示（如有）」「风险与验证点」，支持表格/代码块/图示）"},
					"questions": map[string]any{
						"type":        "array",
						"description": "可选：仅在存在需要研发拍板的技术路线取舍时提 1-2 个轻量建议项",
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
					// Legacy optional fields kept for backward compatibility with older agents/prompts.
					"summary":                 map[string]any{"type": "string", "description": "可选：一句话方案摘要（未填时自动从 plan_markdown 提取）"},
					"technical_boundaries":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"product_conflicts":       map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
					"upstream_samples":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"steps":                   map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
					"adversarial_self_review": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"execution_plan": map[string]any{
						"type":        "object",
						"description": "可选（多模板/多仓任务必填）：结构化开发实现分工计划 DAG，指定工作包、使用的开发模板 sopKey、目标仓库 repoKey 及 needs / when / checkpoint / forEach / loop 编排。",
						"properties": map[string]any{
							"version": map[string]any{
								"type":        "integer",
								"enum":        []int{domain.ExecutionPlanSchemaVersion},
								"description": "执行计划格式版本，与草案修订轮次无关。可省略，由平台填写。",
							},
							"summary":     map[string]any{"type": "string"},
							"maxParallel": map[string]any{"type": "integer"},
							"nodes": map[string]any{
								"type": "array",
								"items": map[string]any{
									"type":     "object",
									"required": []string{"id", "title"},
									"properties": map[string]any{
										"id":                map[string]any{"type": "string"},
										"title":             map[string]any{"type": "string"},
										"kind":              map[string]any{"type": "string", "enum": []string{"sub_sop", "checkpoint"}},
										"sopKey":            map[string]any{"type": "string"},
										"repoKey":           map[string]any{"type": "string"},
										"objective":         map[string]any{"type": "string"},
										"acIds":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
										"needs":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
										"when":              map[string]any{"type": "string"},
										"continueOnFailure": map[string]any{"type": "boolean"},
										"forEach":           map[string]any{"type": "object"},
										"loop":              map[string]any{"type": "object"},
										"checkpoint":        map[string]any{"type": "object"},
									},
								},
							},
						},
					},
					"knowledge_feedback": knowledgeFeedbackSchema(),
				},
			},
		},
		{
			Name:        "submit_implement_result",
			Description: "提交手术刀式编码结果、变更范围、发现但不碰清单与可验版本/体验入口；遇到基建或契约阻塞时设 verdict=\"need_human\" 上报仲裁",
			Annotations: gateSubmitToolAnnotations(),
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"verdict", "summary", "changed_files"},
				"properties": map[string]any{
					"verdict":             map[string]any{"type": "string", "enum": []string{"pass", "need_human", "rework", "fail"}},
					"summary":             map[string]any{"type": "string"},
					"escalation_reason":   map[string]any{"type": "string", "description": "当 verdict=\"need_human\" 时必填：说明发现的技术/测试基建冲突、需新增依赖或触及不触碰边界，以及建议裁决选项"},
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
			Description: "提交异构模型交叉审查结果（仅 P0/P1 允许触发 rework，P2 放 non_blocking_notes；无法收敛或规范争议时设 verdict=\"need_human\"）",
			Annotations: gateSubmitToolAnnotations(),
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"verdict", "review_summary", "ac_coverage"},
				"properties": map[string]any{
					"verdict":           map[string]any{"type": "string", "enum": []string{"pass", "rework", "need_human", "fail"}},
					"review_summary":    map[string]any{"type": "string"},
					"escalation_reason": map[string]any{"type": "string", "description": "当 verdict=\"need_human\" 时必填：说明规格/测试基建争议或需负责人仲裁的问题（允许零阻塞项）"},
					"ac_coverage":       map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
					"security_checks":   map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
					"prior_issues_check": map[string]any{
						"type": "array", "description": "复审时逐项核对上轮阻塞项的结论列表",
						"items": map[string]any{
							"type": "object", "required": []string{"issue", "status", "evidence"},
							"properties": map[string]any{
								"issue":    map[string]any{"type": "string"},
								"status":   map[string]any{"type": "string", "enum": []string{"resolved", "unresolved", "regressed"}},
								"evidence": map[string]any{"type": "string"},
							},
						},
					},
					"blocking_items": map[string]any{
						"type":        "array",
						"description": "推荐：结构化阻断条目（仅 P0/P1 允许触发 rework，P2 请放入 non_blocking_notes；复审仅允许 prior_unresolved 或 inter_round_regression）",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"severity", "origin", "summary"},
							"properties": map[string]any{
								"severity":    map[string]any{"type": "string", "enum": []string{"P0", "P1", "P2"}},
								"origin":      map[string]any{"type": "string", "enum": []string{"plan_ac", "prior_unresolved", "inter_round_regression"}},
								"summary":     map[string]any{"type": "string"},
								"file_line":   map[string]any{"type": "string"},
								"prior_index": map[string]any{"type": "integer"},
							},
						},
					},
					"blocking_issues": map[string]any{
						"type":        "array",
						"description": "兼容阻塞字符串列表（仅填写必须返工修复的 P0/P1 交付阻塞项，建议带 [P0]/[P1] 前缀）；verdict=\"rework\" 时需至少 1 项 P0/P1（P2 建议请放 non_blocking_notes）；verdict=\"pass\" 时必须为空或省略。",
						"items":       map[string]any{"type": "string"},
					},
					"non_blocking_notes": map[string]any{
						"type":        "array",
						"description": "本次改动中的非阻塞改进建议（含 P2/P3、测试形式偏好、可维护性提示），不触发返工。",
						"items":       map[string]any{"type": "string"},
					},
					"found_but_untouched": map[string]any{
						"type":        "array",
						"description": "与本工作包无因果关系的旁支/历史既有问题（若本包新增调用或输入触发了既有路径故障，仍属本包责任，不归入此类）。",
						"items":       map[string]any{"type": "string"},
					},
					"manual_confirm_items": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"verifiable_version":   map[string]any{"type": "string"},
					"experience_entry":     map[string]any{"type": "string"},
					"knowledge_feedback":   knowledgeFeedbackSchema(),
				},
			},
		},
		{
			Name:        "submit_distill_result",
			Description: "提交交付后轻量知识与红线候选（0-2条带证据锚点的候选条目）",
			Annotations: gateSubmitToolAnnotations(),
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
								"kind":            map[string]any{"type": "string", "enum": domain.KnowledgeKinds()},
								"title":           map[string]any{"type": "string"},
								"content":         map[string]any{"type": "string"},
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

type KnowledgeDetail struct {
	domain.KnowledgeSummary
	Content string `json:"content"`
}
type KnowledgeCatalogItem = domain.KnowledgeItem
type KnowledgeCatalogFile struct {
	ProjectID string                 `json:"projectId"`
	Items     []KnowledgeCatalogItem `json:"items"`
}
type KnowledgeExecutionInput = KnowledgeCatalogFile
type KnowledgeReceiptEvent struct {
	Action          string               `json:"action"`
	Query           string               `json:"query,omitempty"`
	HitCount        int                  `json:"hitCount"`
	KnowledgeItemID string               `json:"knowledgeItemId,omitempty"`
	Version         int                  `json:"version,omitempty"`
	Title           string               `json:"title,omitempty"`
	Kind            domain.KnowledgeKind `json:"kind,omitempty"`
	Scope           string               `json:"scope,omitempty"`
	Reason          string               `json:"reason,omitempty"`
	Detail          string               `json:"detail,omitempty"`
	CreatedAt       time.Time            `json:"createdAt"`
}

type HarnessRuleCatalogFile struct {
	Rules []HarnessRuleInput `json:"rules"`
}

type HarnessRuleReadReceipt struct {
	AssetID   string    `json:"assetId"`
	VersionID string    `json:"versionId"`
	VersionNo int       `json:"versionNo"`
	Slug      string    `json:"slug"`
	Bytes     int       `json:"bytes"`
	ReadAt    time.Time `json:"readAt"`
}

// HarnessSkillCatalogFile serializes frozen step skills passed to `agentplatform gate-mcp --skills-catalog`.
type HarnessSkillCatalogFile struct {
	Skills []HarnessSkillInput `json:"skills"`
}

// HarnessSkillReadReceipt records one successful on-demand `read_skill` invocation.
type HarnessSkillReadReceipt struct {
	AssetID   string    `json:"assetId"`
	VersionID string    `json:"versionId"`
	VersionNo int       `json:"versionNo"`
	Slug      string    `json:"slug"`
	Path      string    `json:"path"`
	Bytes     int       `json:"bytes"`
	ReadAt    time.Time `json:"readAt"`
}

// ReviewGateContext carries server-verified review round metadata and open prior blockers
// into `agentplatform gate-mcp --review-context` for convergence & severity enforcement.
type ReviewGateContext struct {
	ReviewRound int      `json:"reviewRound"`
	DiffMode    string   `json:"diffMode,omitempty"`
	PriorIssues []string `json:"priorIssues,omitempty"`
}

// GateMCPServer serves newline-delimited JSON-RPC 2.0 MCP requests over stdio.
// When a tool call is validated, it writes the GateSubmission to OutputPath (if set)
// and invokes OnSubmit (if set).
type GateMCPServer struct {
	AllowedTool          string // optional: restrict to the active node's gate tool
	OutputPath           string
	PlanCatalog          *domain.PlanCatalog
	ReviewContext        *ReviewGateContext
	TaskContext          *TaskContextSnapshot
	OnSubmit             func(GateSubmission) error
	Knowledge            *KnowledgeCatalogFile
	KnowledgeReceiptPath string
	Rules                []HarnessRuleInput
	RulesReceiptPath     string
	Skills               []HarnessSkillInput
	SkillsReceiptPath    string
	DisableGateTools     bool
	tools                map[string]GateToolDefinition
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

func harnessSkillMCPTools() []GateToolDefinition {
	return []GateToolDefinition{
		{
			Name:        "list_skills",
			Description: "列出当前步骤可用的受控平台技能目录与附件路径（仅返回摘要与文件清单，不展开正文）",
			Annotations: knowledgeReadOnlyAnnotations(),
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "可选：按名称、slug 或说明过滤"},
				},
			},
		},
		{
			Name:        "read_skill",
			Description: "按 skill slug 与相对路径按需读取受控技能的 SKILL.md 正文或 references/scripts 等附件内容",
			Annotations: knowledgeReadOnlyAnnotations(),
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"slug"},
				"properties": map[string]any{
					"slug": map[string]any{"type": "string", "description": "技能 slug"},
					"path": map[string]any{"type": "string", "description": "包内相对路径，默认 SKILL.md"},
				},
			},
		},
	}
}

func knowledgeMCPTools() []GateToolDefinition {
	return []GateToolDefinition{
		{
			Name:        "search_knowledge",
			Description: "按关键词检索项目知识库目录（仅返回 1 行索引与 ID，不返回正文）",
			Annotations: knowledgeReadOnlyAnnotations(),
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string"},
					"kind":  map[string]any{"type": "string", "enum": domain.KnowledgeKinds()},
					"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 10},
				},
			},
		},
		{
			Name:        "read_knowledge",
			Description: "按知识条目 ID 按需展开完整正文与证据锚点",
			Annotations: knowledgeReadOnlyAnnotations(),
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "flag_knowledge",
			Description: "标记过时、冲突或无关知识",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id", "reason"},
				"properties": map[string]any{
					"id":     map[string]any{"type": "string"},
					"reason": map[string]any{"type": "string", "enum": []string{"outdated", "conflict", "irrelevant"}},
					"detail": map[string]any{"type": "string"},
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
	ID      any       `json:"id"`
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

		// JSON-RPC notifications (no ID) receive no response.
		resp := s.handleRequest(req)
		if req.ID == nil {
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
		list := make([]GateToolDefinition, 0, len(s.tools)+4)
		if !s.DisableGateTools {
			for _, def := range BuiltInGateTools() {
				if _, ok := s.tools[def.Name]; ok {
					list = append(list, def)
				}
			}
		}
		if s.Knowledge != nil {
			list = append(list, knowledgeMCPTools()...)
		}
		if len(s.Rules) > 0 {
			list = append(list, GateToolDefinition{
				Name:        "read_rule",
				Description: "按 rule slug 按需读取当前尝试冻结版本（固定 versionNo/sha256）的完整 RULE.md 规范与参考说明",
				Annotations: knowledgeReadOnlyAnnotations(),
				InputSchema: map[string]any{
					"type": "object", "required": []string{"slug"},
					"properties": map[string]any{"slug": map[string]any{"type": "string", "description": "规范 slug"}},
				},
			})
		}
		if len(s.Skills) > 0 {
			list = append(list, harnessSkillMCPTools()...)
		}
		if s.TaskContext != nil {
			list = append(list, GateToolDefinition{
				Name:        "read_task_context",
				Description: "按需查阅当前尝试冻结版本（固定 agreementVersion）的完整产品需求、技术方案、验收标准或已拍板决策",
				Annotations: knowledgeReadOnlyAnnotations(),
				InputSchema: map[string]any{
					"type": "object", "required": []string{"section"},
					"properties": map[string]any{
						"section": map[string]any{"type": "string", "enum": []string{"spec", "plan", "acs", "decisions", "all"}},
						"acIds":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "仅在读取 acs 或 all 时按 ID 筛选验收标准"},
					},
				},
			})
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
	if params.Name == "read_task_context" {
		return s.handleTaskContextToolCall(req.ID, params.Arguments)
	}
	if s.Knowledge != nil && (params.Name == "search_knowledge" || params.Name == "read_knowledge" || params.Name == "flag_knowledge") {
		return s.handleKnowledgeToolCall(req.ID, params.Name, params.Arguments)
	}
	if len(s.Rules) > 0 && params.Name == "read_rule" {
		return s.handleRuleRead(req.ID, params.Arguments)
	}
	if len(s.Skills) > 0 && (params.Name == "list_skills" || params.Name == "read_skill") {
		return s.handleSkillToolCall(req.ID, params.Name, params.Arguments)
	}
	if s.DisableGateTools {
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32602, Message: fmt.Sprintf("unknown or disallowed gate tool: %s", params.Name)},
		}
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
	var payload json.RawMessage
	var verdict string
	switch params.Name {
	case "submit_clarify_result":
		normPayload, normVerdict, normErr := NormalizeClarifyArguments(argMap)
		if normErr != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"isError": true,
					"content": []map[string]any{
						{"type": "text", "text": "Gate schema validation failed: " + normErr.Error()},
					},
				},
			}
		}
		payload = normPayload
		verdict = normVerdict
	case "submit_plan_result":
		normPayload, normVerdict, normErr := NormalizePlanArguments(argMap)
		if normErr != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"isError": true,
					"content": []map[string]any{
						{"type": "text", "text": "Gate schema validation failed: " + normErr.Error()},
					},
				},
			}
		}
		if s.PlanCatalog != nil {
			var normalizedMap map[string]any
			_ = json.Unmarshal(normPayload, &normalizedMap)
			var candidate domain.ExecutionPlan
			if rawEP, hasEP := normalizedMap["execution_plan"]; hasEP && rawEP != nil {
				epBytes, _ := json.Marshal(rawEP)
				if err := json.Unmarshal(epBytes, &candidate); err != nil {
					return rpcResponse{
						JSONRPC: "2.0",
						ID:      req.ID,
						Result: map[string]any{
							"isError": true,
							"content": []map[string]any{
								{"type": "text", "text": "Gate schema validation failed: execution_plan JSON 解析失败: " + err.Error()},
							},
						},
					}
				}
			} else {
				summaryStr, _ := normalizedMap["summary"].(string)
				if strings.TrimSpace(summaryStr) == "" {
					summaryStr = "按已批准技术方案执行开发实现与自检"
				}
				candidate = domain.ExecutionPlan{
					Version: domain.ExecutionPlanSchemaVersion,
					Summary: summaryStr,
					Nodes: []domain.PlanNodeSpec{{
						ID:        "impl-default",
						Title:     "默认开发实现",
						Kind:      domain.PlanNodeKindSubSOP,
						SOPKey:    domain.SOPKeyDefault,
						Objective: summaryStr,
					}},
				}
			}
			validPlan, _, valErr := domain.ValidateExecutionPlan(&candidate, *s.PlanCatalog)
			if valErr != nil {
				return rpcResponse{
					JSONRPC: "2.0",
					ID:      req.ID,
					Result: map[string]any{
						"isError": true,
						"content": []map[string]any{
							{"type": "text", "text": "Gate schema validation failed: execution_plan 校验失败: " + valErr.Error()},
						},
					},
				}
			}
			normalizedMap["execution_plan"] = validPlan
			if updatedBytes, err := json.Marshal(normalizedMap); err == nil {
				normPayload = updatedBytes
			}
		}
		payload = normPayload
		verdict = normVerdict
	case "submit_distill_result":
		if err := validateDistillSubmission(argMap); err != nil {
			return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{
				"isError": true,
				"content": []map[string]any{{"type": "text", "text": "Gate schema validation failed: " + err.Error()}},
			}}
		}
		verdict = "pass"
		payload = params.Arguments
	case "submit_implement_result":
		if err := validateImplementSubmission(def, argMap); err != nil {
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
		verdict, _ = argMap["verdict"].(string)
		payload = params.Arguments
	case "submit_review_result":
		normPayload, normVerdict, normErr := normalizeAndValidateReviewSubmission(def, argMap, s.ReviewContext)
		if normErr != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"isError": true,
					"content": []map[string]any{
						{"type": "text", "text": "Gate schema validation failed: " + normErr.Error()},
					},
				},
			}
		}
		payload = normPayload
		verdict = normVerdict
	default:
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
		verdict, _ = argMap["verdict"].(string)
		payload = params.Arguments
	}

	sub := GateSubmission{
		ToolName:    params.Name,
		Verdict:     verdict,
		Payload:     payload,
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

func (s *GateMCPServer) handleTaskContextToolCall(id any, rawArgs json.RawMessage) rpcResponse {
	snapshot := s.TaskContext
	if snapshot == nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Result: mcpErrorResult("当前尝试未配置任务上下文快照")}
	}
	var args struct {
		Section string   `json:"section"`
		ACIDs   []string `json:"acIds"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Result: mcpErrorResult(err.Error())}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# 任务上下文快照：%s（口径 v%d）\n", snapshot.Title, snapshot.AgreementVersion)
	all := args.Section == "all"
	switch args.Section {
	case "spec", "plan", "acs", "decisions", "all":
	default:
		return rpcResponse{JSONRPC: "2.0", ID: id, Result: mcpErrorResult(fmt.Sprintf("未知 section %q，可选 spec、plan、acs、decisions 或 all", args.Section))}
	}
	if all || args.Section == "spec" {
		b.WriteString("\n## 产品需求\n")
		for _, paragraph := range []string{snapshot.Summary, snapshot.BusinessSymptom, snapshot.SpecMarkdown} {
			if paragraph != "" {
				fmt.Fprintf(&b, "\n%s\n", paragraph)
			}
		}
		if strings.TrimSpace(snapshot.SpecMarkdown) == "" {
			if len(snapshot.UserStories) > 0 {
				b.WriteString("\n### 用户故事\n")
				for _, story := range snapshot.UserStories {
					fmt.Fprintf(&b, "- %s\n", story)
				}
			}
			if len(snapshot.Scope) > 0 || len(snapshot.OutOfScope) > 0 {
				b.WriteString("\n### 功能边界\n")
				for _, item := range snapshot.Scope {
					fmt.Fprintf(&b, "- 做：%s\n", item)
				}
				for _, item := range snapshot.OutOfScope {
					fmt.Fprintf(&b, "- 不做：%s\n", item)
				}
			}
		}
	}
	if all || args.Section == "plan" {
		fmt.Fprintf(&b, "\n## 技术方案\n%s\n", snapshot.PlanMarkdown)
	}
	if all || args.Section == "acs" {
		b.WriteString("\n## 验收标准（AC）\n")
		for _, ac := range snapshot.ACs {
			if len(args.ACIDs) == 0 || slices.Contains(args.ACIDs, ac.ID) {
				fmt.Fprintf(&b, "- [%s] %s\n", ac.ID, ac.Text)
			}
		}
	}
	if all || args.Section == "decisions" {
		b.WriteString("\n## 已拍板决策\n")
		for _, d := range snapshot.Decisions {
			fmt.Fprintf(&b, "- %s → **%s**\n", d.Prompt, d.Answer)
		}
	}
	return rpcResponse{JSONRPC: "2.0", ID: id, Result: map[string]any{
		"isError": false, "content": []map[string]any{{"type": "text", "text": b.String()}},
	}}
}

func (s *GateMCPServer) handleKnowledgeToolCall(id any, toolName string, rawArgs json.RawMessage) rpcResponse {
	var args struct {
		Query  string `json:"query"`
		Kind   string `json:"kind"`
		Limit  int    `json:"limit"`
		ID     string `json:"id"`
		Reason string `json:"reason"`
		Detail string `json:"detail"`
	}
	respond := func(value any, err error) rpcResponse {
		text := ""
		if err != nil {
			text = err.Error()
		} else {
			b, _ := json.Marshal(value)
			text = string(b)
		}
		return rpcResponse{JSONRPC: "2.0", ID: id, Result: map[string]any{"isError": err != nil, "content": []map[string]any{{"type": "text", "text": text}}}}
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return respond(nil, err)
	}
	event := KnowledgeReceiptEvent{Action: strings.TrimSuffix(toolName, "_knowledge"), CreatedAt: time.Now().UTC()}
	var result any
	if toolName == "search_knowledge" {
		kind := domain.NormalizeKnowledgeKind(args.Kind)
		if args.Kind != "" {
			if err := domain.ValidateKnowledgeKind(kind); err != nil {
				return respond(nil, err)
			}
		}
		items := knowledge.SearchCatalog(s.Knowledge.Items, s.Knowledge.ProjectID, args.Query, kind, args.Limit)
		summaries := make([]domain.KnowledgeSummary, 0, len(items))
		for _, item := range items {
			summaries = append(summaries, item.Summary())
		}
		result = summaries
		event.Query = args.Query
		event.HitCount = len(items)
	} else {
		var item *domain.KnowledgeItem
		for i := range s.Knowledge.Items {
			if s.Knowledge.Items[i].ID == args.ID {
				item = &s.Knowledge.Items[i]
				break
			}
		}
		if item == nil {
			return respond(nil, fmt.Errorf("knowledge %q is outside the frozen catalog", args.ID))
		}
		event.KnowledgeItemID = item.ID
		event.Version = item.Version
		event.Title = item.Title
		event.Kind = item.Kind
		event.Scope = item.Scope()
		if toolName == "read_knowledge" {
			result = KnowledgeDetail{KnowledgeSummary: item.Summary(), Content: item.Content}
		} else {
			switch args.Reason {
			case "outdated", "conflict", "irrelevant":
			default:
				return respond(nil, fmt.Errorf("invalid flag reason %q", args.Reason))
			}
			event.Reason = args.Reason
			event.Detail = args.Detail
			result = map[string]any{"accepted": true}
		}
	}
	if err := appendKnowledgeReceipt(s.KnowledgeReceiptPath, event); err != nil {
		return respond(nil, err)
	}
	return respond(result, nil)
}

func appendKnowledgeReceipt(path string, event KnowledgeReceiptEvent) error {
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	return json.NewEncoder(f).Encode(event)
}
func ReadKnowledgeReceiptsFile(path string) ([]KnowledgeReceiptEvent, error) {
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	} // No knowledge calls during this attempt.
	if err != nil {
		return nil, err
	}
	defer file.Close()

	var events []KnowledgeReceiptEvent
	decoder := json.NewDecoder(file)
	for {
		var event KnowledgeReceiptEvent
		switch err := decoder.Decode(&event); err {
		case io.EOF:
			return events, nil
		case nil:
			events = append(events, event)
		default:
			return events, fmt.Errorf("read knowledge receipts: %w", err)
		}
	}
}

func (s *GateMCPServer) handleRuleRead(id any, rawArgs json.RawMessage) rpcResponse {
	var args struct {
		Slug string `json:"slug"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Slug) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Result: mcpErrorResult(`missing required field "slug"`)}
	}
	slug := strings.TrimSpace(args.Slug)
	available := make([]string, 0, len(s.Rules))
	for _, r := range s.Rules {
		if !strings.EqualFold(slug, r.Slug) {
			available = append(available, r.Slug)
			continue
		}
		err := appendHarnessReceipt(s.RulesReceiptPath, HarnessRuleReadReceipt{
			AssetID: r.AssetID, VersionID: r.VersionID, VersionNo: r.VersionNo,
			Slug: r.Slug, Bytes: len(r.Body), ReadAt: time.Now().UTC(),
		})
		if err != nil {
			return rpcResponse{JSONRPC: "2.0", ID: id, Result: mcpErrorResult("record rule read receipt: " + err.Error())}
		}
		text := fmt.Sprintf("# %s (%s · v%d)\n\n%s", r.Name, r.Slug, r.VersionNo, r.Body)
		return rpcResponse{JSONRPC: "2.0", ID: id, Result: map[string]any{
			"isError": false, "content": []map[string]any{{"type": "text", "text": text}},
		}}
	}
	return rpcResponse{JSONRPC: "2.0", ID: id, Result: mcpErrorResult(fmt.Sprintf("unknown rule slug %q (available: %s)", slug, strings.Join(available, ", ")))}
}

func (s *GateMCPServer) handleSkillToolCall(id any, toolName string, rawArgs json.RawMessage) rpcResponse {
	switch toolName {
	case "list_skills":
		var args struct {
			Query string `json:"query"`
		}
		if len(strings.TrimSpace(string(rawArgs))) > 0 {
			_ = json.Unmarshal(rawArgs, &args)
		}
		q := strings.ToLower(strings.TrimSpace(args.Query))
		type skillFileSummary struct {
			Path       string `json:"path"`
			SizeBytes  int    `json:"sizeBytes"`
			Binary     bool   `json:"binary,omitempty"`
			Executable bool   `json:"executable,omitempty"`
		}
		type skillCatalogEntry struct {
			Slug        string             `json:"slug"`
			Name        string             `json:"name"`
			Description string             `json:"description,omitempty"`
			VersionNo   int                `json:"versionNo"`
			Scope       string             `json:"scope"`
			Mode        string             `json:"mode"`
			Files       []skillFileSummary `json:"files"`
		}
		entries := make([]skillCatalogEntry, 0, len(s.Skills))
		for _, sk := range s.Skills {
			if q != "" &&
				!strings.Contains(strings.ToLower(sk.Slug), q) &&
				!strings.Contains(strings.ToLower(sk.Name), q) &&
				!strings.Contains(strings.ToLower(sk.Description), q) {
				continue
			}
			scope := "team"
			if strings.TrimSpace(sk.ScopeProjectID) != "" {
				scope = "project"
			}
			files := make([]skillFileSummary, 0, len(sk.Files))
			for _, f := range sk.Files {
				sz := len(f.Content)
				if f.IsBinary() {
					if raw, err := f.RawBytes(); err == nil {
						sz = len(raw)
					}
				}
				files = append(files, skillFileSummary{
					Path:       f.Path,
					SizeBytes:  sz,
					Binary:     f.IsBinary(),
					Executable: f.Executable,
				})
			}
			entries = append(entries, skillCatalogEntry{
				Slug:        sk.Slug,
				Name:        sk.Name,
				Description: sk.Description,
				VersionNo:   sk.VersionNo,
				Scope:       scope,
				Mode:        string(sk.Mode),
				Files:       files,
			})
		}
		b, _ := json.MarshalIndent(entries, "", "  ")
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result: map[string]any{
				"isError": false,
				"content": []map[string]any{{"type": "text", "text": string(b)}},
			},
		}

	case "read_skill":
		var args struct {
			Slug string `json:"slug"`
			Path string `json:"path"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Slug) == "" {
			return skillToolErr(id, `missing required field "slug"`)
		}
		targetSlug := strings.TrimSpace(args.Slug)
		var matched *HarnessSkillInput
		for i := range s.Skills {
			if strings.EqualFold(s.Skills[i].Slug, targetSlug) {
				matched = &s.Skills[i]
				break
			}
		}
		if matched == nil {
			avail := make([]string, 0, len(s.Skills))
			for _, sk := range s.Skills {
				avail = append(avail, sk.Slug)
			}
			return skillToolErr(id, fmt.Sprintf("unknown skill slug %q (available: %s)", targetSlug, strings.Join(avail, ", ")))
		}
		reqPath := strings.TrimSpace(args.Path)
		if reqPath == "" {
			reqPath = domain.HarnessSkillEntryFile
		}
		normPath, err := domain.NormalizeHarnessRelPath(reqPath)
		if err != nil {
			return skillToolErr(id, err.Error())
		}
		var found *domain.HarnessFile
		availPaths := make([]string, 0, len(matched.Files))
		for i := range matched.Files {
			availPaths = append(availPaths, matched.Files[i].Path)
			if matched.Files[i].Path == normPath {
				found = &matched.Files[i]
			}
		}
		if found == nil {
			return skillToolErr(id, fmt.Sprintf("skill %q has no file %q (available: %s)", matched.Slug, normPath, strings.Join(availPaths, ", ")))
		}

		rawBytes, rawErr := found.RawBytes()
		byteLen := len(found.Content)
		if rawErr == nil {
			byteLen = len(rawBytes)
		}
		if err := s.appendSkillReadReceipt(*matched, found.Path, byteLen); err != nil {
			return skillToolErr(id, "record skill read receipt: "+err.Error())
		}

		var outText string
		if found.IsBinary() {
			outText = fmt.Sprintf("Skill %s (v%d) 二进制附件 `%s`（%d 字节，不可作为纯文本直接展示）。", matched.Slug, matched.VersionNo, found.Path, byteLen)
		} else {
			outText = found.Content
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result: map[string]any{
				"isError": false,
				"content": []map[string]any{{"type": "text", "text": outText}},
			},
		}

	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: -32602, Message: "unknown skill tool"},
		}
	}
}

func skillToolErr(id any, msg string) rpcResponse {
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"isError": true,
			"content": []map[string]any{{"type": "text", "text": msg}},
		},
	}
}

func (s *GateMCPServer) appendSkillReadReceipt(sk HarnessSkillInput, filePath string, byteCount int) error {
	rec := HarnessSkillReadReceipt{
		AssetID:   sk.AssetID,
		VersionID: sk.VersionID,
		VersionNo: sk.VersionNo,
		Slug:      sk.Slug,
		Path:      filePath,
		Bytes:     byteCount,
		ReadAt:    time.Now().UTC(),
	}
	return appendHarnessReceipt(s.SkillsReceiptPath, rec)
}

func appendHarnessReceipt(path string, rec any) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	return json.NewEncoder(f).Encode(rec)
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
	props, _ := def.InputSchema["properties"].(map[string]any)
	for _, field := range reqList {
		v, exists := args[field]
		if !exists || v == nil {
			return fmt.Errorf("missing required field %q", field)
		}
		property, _ := props[field].(map[string]any)
		if property["type"] == "array" {
			if _, ok := v.([]any); !ok {
				return fmt.Errorf("required field %q must be an array", field)
			}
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

type reviewBlockingItem struct {
	Severity   string
	Origin     string
	Summary    string
	FileLine   string
	PriorIndex int
}

var severityPrefixPattern = regexp.MustCompile(`(?i)^\s*\[(P[0-3])(?:\s+[^\]\r\n]+|\s*[^\w\r\n\]]+)?\]`)

func validateImplementSubmission(def GateToolDefinition, args map[string]any) error {
	if err := validateRequiredFields(def, args); err != nil {
		return err
	}
	verdict, _ := args["verdict"].(string)
	if verdict == "need_human" {
		reason, _ := args["escalation_reason"].(string)
		if strings.TrimSpace(reason) == "" {
			return fmt.Errorf(`verdict="need_human" requires non-empty escalation_reason`)
		}
	}
	return nil
}

func normalizeAndValidateReviewSubmission(def GateToolDefinition, args map[string]any, rctx *ReviewGateContext) (json.RawMessage, string, error) {
	if err := validateRequiredFields(def, args); err != nil {
		return nil, "", err
	}
	blockingIssues, err := readStringSliceField(args, "blocking_issues")
	if err != nil {
		return nil, "", err
	}
	nonBlockingNotes, err := readStringSliceField(args, "non_blocking_notes")
	if err != nil {
		return nil, "", err
	}
	manualConfirmItems, err := readStringSliceField(args, "manual_confirm_items")
	if err != nil {
		return nil, "", err
	}
	blockingItems, hasStructuredItems, err := parseReviewBlockingItems(args["blocking_items"])
	if err != nil {
		return nil, "", err
	}

	verdict, _ := args["verdict"].(string)
	if rctx != nil && len(rctx.PriorIssues) > 0 && (verdict == "pass" || verdict == "rework") {
		if err := validatePriorIssuesChecklist(args["prior_issues_check"], len(rctx.PriorIssues)); err != nil {
			return nil, "", err
		}
	}

	switch verdict {
	case "need_human":
		reason, _ := args["escalation_reason"].(string)
		if strings.TrimSpace(reason) == "" {
			return nil, "", fmt.Errorf(`verdict="need_human" requires non-empty escalation_reason`)
		}
		if len(blockingIssues) == 0 && len(blockingItems) > 0 {
			for _, it := range blockingItems {
				blockingIssues = appendUniqueNonEmpty(blockingIssues, formatBlockingItemText(it))
			}
			args["blocking_issues"] = blockingIssues
		}
	case "pass":
		if len(blockingIssues) > 0 || len(blockingItems) > 0 {
			return nil, "", fmt.Errorf(`verdict="pass" must not include non-empty blocking_issues (move suggestions to non_blocking_notes or unrelated findings to found_but_untouched)`)
		}
		if hasOpenPriorIssues(args["prior_issues_check"]) {
			return nil, "", fmt.Errorf(`verdict="pass" is inconsistent with unresolved/regressed entries in prior_issues_check`)
		}
	case "rework":
		totalCandidates := len(blockingIssues)
		if hasStructuredItems {
			totalCandidates = len(blockingItems)
		}
		if totalCandidates == 0 {
			return nil, "", fmt.Errorf(`verdict="rework" requires at least one non-empty entry in blocking_issues`)
		}

		shouldEnforceSeverity := hasStructuredItems || rctx != nil || anyEntryHasSeverityTag(blockingIssues)
		if !shouldEnforceSeverity {
			// Legacy un-tagged rework calls without ReviewGateContext keep backward compatibility.
			break
		}

		type candidateBlocker struct {
			severity  string
			origin    string
			text      string
			hasOrigin bool
		}
		candidates := make([]candidateBlocker, 0, totalCandidates)
		if hasStructuredItems {
			for _, it := range blockingItems {
				candidates = append(candidates, candidateBlocker{
					severity:  it.Severity,
					origin:    it.Origin,
					text:      formatBlockingItemText(it),
					hasOrigin: true,
				})
			}
		} else {
			for _, raw := range blockingIssues {
				sev := extractSeverityTag(raw)
				candidates = append(candidates, candidateBlocker{
					severity:  sev,
					text:      raw,
					hasOrigin: false,
				})
			}
		}

		isReReview := rctx != nil && (rctx.ReviewRound >= 2 || len(rctx.PriorIssues) > 0)
		hasOpenPrior := hasOpenPriorIssues(args["prior_issues_check"])
		sameTree := rctx != nil && rctx.DiffMode == "same_tree"

		var surviving []string
		var rawDisputed []string
		var movedP2Count, scopeEscalatedCount, unspecifiedCount int

		for _, cand := range candidates {
			rawDisputed = appendUniqueNonEmpty(rawDisputed, cand.text)
			switch cand.severity {
			case "P2", "P3":
				movedP2Count++
				nonBlockingNotes = appendUniqueNonEmpty(nonBlockingNotes, cand.text)
			case "P0", "P1":
				if isReReview {
					if cand.hasOrigin {
						switch cand.origin {
						case "prior_unresolved":
							if !hasOpenPrior {
								scopeEscalatedCount++
								continue
							}
						case "inter_round_regression":
							if sameTree {
								scopeEscalatedCount++
								continue
							}
						case "plan_ac":
							scopeEscalatedCount++
							manualConfirmItems = appendUniqueNonEmpty(manualConfirmItems, cand.text)
							continue
						}
					} else if !hasOpenPrior && sameTree {
						scopeEscalatedCount++
						continue
					}
				}
				surviving = appendUniqueNonEmpty(surviving, cand.text)
			default:
				// Unspecified severity when ReviewGateContext / structured enforcement is active.
				if isReReview && !hasOpenPrior && sameTree {
					scopeEscalatedCount++
				} else {
					unspecifiedCount++
				}
			}
		}

		if len(surviving) > 0 {
			args["blocking_issues"] = surviving
			if len(nonBlockingNotes) > 0 {
				args["non_blocking_notes"] = nonBlockingNotes
			}
			if len(manualConfirmItems) > 0 {
				args["manual_confirm_items"] = manualConfirmItems
			}
		} else {
			// Auto-escalate to need_human instead of rejecting in an error loop or silently passing.
			reason := buildAutoEscalationReason(movedP2Count, scopeEscalatedCount, unspecifiedCount, sameTree)
			verdict = "need_human"
			args["verdict"] = "need_human"
			args["auto_escalated_from"] = "rework"
			if existingReason, _ := args["escalation_reason"].(string); strings.TrimSpace(existingReason) == "" {
				args["escalation_reason"] = reason
			}
			// Keep original disputed items in blocking_issues so the operator can inspect and waive/accept cleanly.
			args["blocking_issues"] = rawDisputed
			if len(manualConfirmItems) > 0 {
				args["manual_confirm_items"] = manualConfirmItems
			}
		}
	}

	normBytes, err := json.Marshal(args)
	if err != nil {
		return nil, "", fmt.Errorf("marshal normalized review submission: %w", err)
	}
	return normBytes, verdict, nil
}

func buildAutoEscalationReason(movedP2Count, scopeEscalatedCount, unspecifiedCount int, sameTree bool) string {
	switch {
	case scopeEscalatedCount > 0 && sameTree:
		return "复审代码快照未变化（same_tree）或上轮阻塞项已全部核销后仍提出范围外阻断，系统已自动转为人工仲裁（need_human）。"
	case scopeEscalatedCount > 0:
		return "复审阶段仅允许未解决的上轮问题或轮间 P0/P1 严重回归触发返工，本轮仅含范围外/方案拓展问题，系统已自动转为人工仲裁（need_human）。"
	case movedP2Count > 0:
		return "审查仅提出 [P2/P3] 非阻断改进或测试偏好意见（无 P0/P1 严重阻塞），系统已自动转为人工仲裁（need_human），避免无效返工循环。"
	case unspecifiedCount > 0:
		return "审查未明确标注 [P0]/[P1] 严重级别，系统已自动转为人工仲裁（need_human）供负责人核定是否继续返工或放行。"
	default:
		return "审查未满足继续自动返工条件，系统已自动转为人工仲裁（need_human）。"
	}
}

func formatBlockingItemText(it reviewBlockingItem) string {
	loc := strings.TrimSpace(it.FileLine)
	sum := strings.TrimSpace(it.Summary)
	prefix := "[" + it.Severity + "]"
	if strings.HasPrefix(strings.ToUpper(sum), prefix) || strings.HasPrefix(strings.ToUpper(sum), "["+it.Severity+" ") {
		if loc != "" && !strings.Contains(sum, loc) {
			return fmt.Sprintf("%s %s", sum, loc)
		}
		return sum
	}
	if loc != "" {
		return fmt.Sprintf("%s %s：%s", prefix, loc, sum)
	}
	return fmt.Sprintf("%s %s", prefix, sum)
}

func extractSeverityTag(text string) string {
	m := severityPrefixPattern.FindStringSubmatch(text)
	if len(m) >= 2 {
		return strings.ToUpper(strings.TrimSpace(m[1]))
	}
	return ""
}

func anyEntryHasSeverityTag(items []string) bool {
	for _, s := range items {
		if extractSeverityTag(s) != "" {
			return true
		}
	}
	return false
}

func appendUniqueNonEmpty(dst []string, item string) []string {
	t := strings.TrimSpace(item)
	if t == "" || slices.Contains(dst, t) {
		return dst
	}
	return append(dst, t)
}

func readStringSliceField(args map[string]any, field string) ([]string, error) {
	raw, exists := args[field]
	if !exists || raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an array of strings", field)
	}
	var out []string
	for _, item := range items {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s entries must be strings", field)
		}
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out, nil
}

func parseReviewBlockingItems(raw any) ([]reviewBlockingItem, bool, error) {
	if raw == nil {
		return nil, false, nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, false, fmt.Errorf("blocking_items must be an array of objects")
	}
	if len(arr) == 0 {
		return nil, false, nil
	}
	out := make([]reviewBlockingItem, 0, len(arr))
	for i, el := range arr {
		obj, ok := el.(map[string]any)
		if !ok {
			return nil, false, fmt.Errorf("blocking_items[%d] must be an object", i)
		}
		sevRaw, _ := obj["severity"].(string)
		sev := strings.ToUpper(strings.TrimSpace(sevRaw))
		switch sev {
		case "P0", "P1", "P2":
		default:
			return nil, false, fmt.Errorf("blocking_items[%d].severity must be P0, P1, or P2", i)
		}
		originRaw, _ := obj["origin"].(string)
		origin := strings.ToLower(strings.TrimSpace(originRaw))
		switch origin {
		case "plan_ac", "prior_unresolved", "inter_round_regression":
		default:
			return nil, false, fmt.Errorf("blocking_items[%d].origin must be plan_ac, prior_unresolved, or inter_round_regression", i)
		}
		summary, _ := obj["summary"].(string)
		if strings.TrimSpace(summary) == "" {
			return nil, false, fmt.Errorf("blocking_items[%d].summary must be non-empty", i)
		}
		fileLine, _ := obj["file_line"].(string)
		priorIdx := 0
		if v, ok := obj["prior_index"].(float64); ok {
			priorIdx = int(v)
		}
		out = append(out, reviewBlockingItem{
			Severity:   sev,
			Origin:     origin,
			Summary:    strings.TrimSpace(summary),
			FileLine:   strings.TrimSpace(fileLine),
			PriorIndex: priorIdx,
		})
	}
	return out, len(out) > 0, nil
}

func validatePriorIssuesChecklist(raw any, expectedCount int) error {
	items, ok := raw.([]any)
	if !ok || len(items) < expectedCount {
		return fmt.Errorf("prior_issues_check must contain at least %d verified entries covering all prior blocking issues", expectedCount)
	}
	validCount := 0
	for i, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			return fmt.Errorf("prior_issues_check[%d] must be an object", i)
		}
		issue, _ := obj["issue"].(string)
		status, _ := obj["status"].(string)
		evidence, _ := obj["evidence"].(string)
		if strings.TrimSpace(issue) == "" {
			return fmt.Errorf("prior_issues_check[%d].issue must be non-empty", i)
		}
		switch strings.ToLower(strings.TrimSpace(status)) {
		case "resolved", "unresolved", "regressed":
		default:
			return fmt.Errorf("prior_issues_check[%d].status must be resolved, unresolved, or regressed", i)
		}
		if strings.TrimSpace(evidence) == "" {
			return fmt.Errorf("prior_issues_check[%d].evidence must be non-empty", i)
		}
		validCount++
	}
	if validCount < expectedCount {
		return fmt.Errorf("prior_issues_check must contain at least %d valid entries", expectedCount)
	}
	return nil
}

func hasOpenPriorIssues(raw any) bool {
	items, ok := raw.([]any)
	if !ok {
		return false
	}
	for _, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		st, _ := obj["status"].(string)
		switch strings.ToLower(strings.TrimSpace(st)) {
		case "unresolved", "regressed":
			return true
		}
	}
	return false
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

func validateDistillSubmission(args map[string]any) error {
	if args["verdict"] != "pass" {
		return fmt.Errorf("verdict must be pass")
	}
	candidates, ok := args["candidates"].([]any)
	if !ok || len(candidates) > 2 {
		return fmt.Errorf("candidates must be an array with at most 2 items")
	}
	for i, raw := range candidates {
		candidate, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("candidate %d must be an object", i+1)
		}
		for _, field := range []string{"title", "content", "evidence_anchor"} {
			value, _ := candidate[field].(string)
			if strings.TrimSpace(value) == "" {
				return fmt.Errorf("candidate %d requires %s", i+1, field)
			}
		}
		kind, _ := candidate["kind"].(string)
		if err := domain.ValidateKnowledgeKind(domain.NormalizeKnowledgeKind(kind)); err != nil {
			return err
		}
		if rawTTL, exists := candidate["ttl_days"]; exists {
			ttl, ok := rawTTL.(float64)
			if !ok || ttl < 0 || math.Trunc(ttl) != ttl {
				return fmt.Errorf("candidate %d ttl_days must be a nonnegative integer", i+1)
			}
		}
	}
	return nil
}
