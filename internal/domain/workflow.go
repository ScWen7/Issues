package domain

import (
	"fmt"
	"strings"
	"time"
)

// HandoffTarget specifies who/what executes a workflow stage.
type HandoffTarget string

const (
	HandoffHuman   HandoffTarget = "human"
	HandoffAgent   HandoffTarget = "agent"
	HandoffChecker HandoffTarget = "checker"
)

// WorkflowNodeSpec defines one editable step in a WorkflowTemplate.
type WorkflowNodeSpec struct {
	Key            string        `json:"key" yaml:"key"`
	Name           string        `json:"name" yaml:"name"`
	Kind           string        `json:"kind" yaml:"kind"` // clarify | plan | implement | check | review | accept | distill | custom
	Handoff        HandoffTarget `json:"handoff" yaml:"handoff"`
	AgentID        string        `json:"agentId,omitempty" yaml:"agent_id,omitempty"`
	Provider       string        `json:"provider,omitempty" yaml:"provider,omitempty"`
	Model          string        `json:"model,omitempty" yaml:"model,omitempty"`
	ModelAlias     string        `json:"modelAlias,omitempty" yaml:"model_alias,omitempty"`
	GateTool       string        `json:"gateTool,omitempty" yaml:"gate_tool,omitempty"`
	PromptTemplate string        `json:"promptTemplate,omitempty" yaml:"prompt_template,omitempty"`
	Commands       []string      `json:"commands,omitempty" yaml:"commands,omitempty"`
	CanSkip        bool          `json:"canSkip,omitempty" yaml:"can_skip,omitempty"`
	NextNodeKey    string        `json:"nextNodeKey,omitempty" yaml:"next_node_key,omitempty"`
	BackNodeKey    string        `json:"backNodeKey,omitempty" yaml:"back_node_key,omitempty"`
	AllowFanOut    bool          `json:"allowFanOut,omitempty" yaml:"allow_fan_out,omitempty"`
}

// WorkflowEdgeSpec connects two workflow nodes with an optional condition expression.
type WorkflowEdgeSpec struct {
	From string `json:"from" yaml:"from"`
	To   string `json:"to" yaml:"to"`
	When string `json:"when,omitempty" yaml:"when,omitempty"` // default: "success"
}

// WorkflowTemplateKindDeliveryFlow marks a WorkflowTemplate record that stores a pure Layer-1 DeliveryFlow
// (kept distinct from legacy custom WorkflowTemplates so L2 StageSOP resolution never shadows platform/project SOPs).
const WorkflowTemplateKindDeliveryFlow = "delivery_flow"

// WorkflowTemplate defines an editable deterministic SOP workflow graph.
// ProjectID is empty for global/shared SOP templates, or set to a project ID for project-specific SOPs.
type WorkflowTemplate struct {
	ID          string             `json:"id" yaml:"id"`
	ProjectID   string             `json:"projectId,omitempty" yaml:"project_id,omitempty"`
	Kind        string             `json:"kind,omitempty" yaml:"kind,omitempty"`
	Name        string             `json:"name" yaml:"name"`
	Description string             `json:"description,omitempty" yaml:"description,omitempty"`
	BuiltIn     bool               `json:"builtIn" yaml:"built_in"`
	Nodes       []WorkflowNodeSpec `json:"nodes" yaml:"nodes"`
	Edges       []WorkflowEdgeSpec `json:"edges" yaml:"edges"`
	CreatedAt   time.Time          `json:"createdAt" yaml:"created_at,omitempty"`
	UpdatedAt   time.Time          `json:"updatedAt" yaml:"updated_at,omitempty"`
}

// NodeByKey finds a node specification by key.
func (w WorkflowTemplate) NodeByKey(key string) (WorkflowNodeSpec, bool) {
	for _, n := range w.Nodes {
		if n.Key == key {
			return n, true
		}
	}
	return WorkflowNodeSpec{}, false
}

// NodeByKind finds the first node specification matching kind.
func (w WorkflowTemplate) NodeByKind(kind string) (WorkflowNodeSpec, bool) {
	for _, n := range w.Nodes {
		if n.Kind == kind {
			return n, true
		}
	}
	return WorkflowNodeSpec{}, false
}

// NextNode returns the next sequential node after nodeKey using edges first, falling back to slice order.
func (w WorkflowTemplate) NextNode(nodeKey string) (WorkflowNodeSpec, bool) {
	for _, e := range w.Edges {
		if e.From == nodeKey && (e.When == "" || e.When == "success") {
			if n, ok := w.NodeByKey(e.To); ok {
				return n, true
			}
		}
	}
	for i, n := range w.Nodes {
		if n.Key == nodeKey && i+1 < len(w.Nodes) {
			return w.Nodes[i+1], true
		}
	}
	return WorkflowNodeSpec{}, false
}

// DownstreamKeys returns all node keys reachable from the given node key in topological/BFS order.
func (w WorkflowTemplate) DownstreamKeys(startKey string) []string {
	adj := make(map[string][]string)
	for _, e := range w.Edges {
		adj[e.From] = append(adj[e.From], e.To)
	}
	// Fallback to linear slice ordering if edges were omitted.
	if len(adj) == 0 {
		for i := 0; i+1 < len(w.Nodes); i++ {
			adj[w.Nodes[i].Key] = append(adj[w.Nodes[i].Key], w.Nodes[i+1].Key)
		}
	}
	seen := map[string]bool{startKey: true}
	queue := []string{startKey}
	var result []string
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, nxt := range adj[cur] {
			if !seen[nxt] {
				seen[nxt] = true
				result = append(result, nxt)
				queue = append(queue, nxt)
			}
		}
	}
	return result
}

var validNodeKinds = map[string]bool{
	"clarify":   true,
	"plan":      true,
	"implement": true,
	"check":     true,
	"review":    true,
	"accept":    true,
	"distill":   true,
	"custom":    true,
}

// DefaultGateToolForKind returns the built-in MCP gate tool name for an AI node kind.
func DefaultGateToolForKind(kind string) string {
	switch kind {
	case "clarify":
		return "submit_clarify_result"
	case "plan":
		return "submit_plan_result"
	case "implement":
		return "submit_implement_result"
	case "review":
		return "submit_review_result"
	case "distill":
		return "submit_distill_result"
	default:
		return ""
	}
}

// DefaultHandoffForKind returns the canonical execution target for a node kind.
func DefaultHandoffForKind(kind string) HandoffTarget {
	switch kind {
	case "check":
		return HandoffChecker
	case "accept":
		return HandoffHuman
	default:
		return HandoffAgent
	}
}

// ValidateAndNormalizeWorkflowTemplate validates SOP nodes/edges and fills default handoffs/edges.
func ValidateAndNormalizeWorkflowTemplate(tpl *WorkflowTemplate) error {
	if tpl == nil {
		return fmt.Errorf("workflow template is nil")
	}
	tpl.Name = strings.TrimSpace(tpl.Name)
	tpl.Description = strings.TrimSpace(tpl.Description)
	if tpl.Name == "" {
		return fmt.Errorf("SOP 名称不能为空")
	}
	if len(tpl.Nodes) == 0 {
		return fmt.Errorf("SOP 至少需要包含 1 个节点")
	}

	seen := make(map[string]bool, len(tpl.Nodes))
	for i := range tpl.Nodes {
		n := &tpl.Nodes[i]
		n.Key = strings.TrimSpace(n.Key)
		n.Name = strings.TrimSpace(n.Name)
		n.Kind = strings.TrimSpace(n.Kind)
		if n.Key == "" {
			return fmt.Errorf("第 %d 个节点的 key 不能为空", i+1)
		}
		if seen[n.Key] {
			return fmt.Errorf("存在重复的节点 key: %q", n.Key)
		}
		seen[n.Key] = true
		if n.Name == "" {
			n.Name = n.Key
		}
		if n.Kind == "" {
			n.Kind = "custom"
		}
		if !validNodeKinds[n.Kind] {
			return fmt.Errorf("节点 %q 的类型 %q 不合法", n.Key, n.Kind)
		}
		if n.Handoff == "" {
			n.Handoff = DefaultHandoffForKind(n.Kind)
		}
		if n.Kind == "check" {
			n.Handoff = HandoffChecker
			n.GateTool = ""
		} else if n.Kind == "accept" {
			n.Handoff = HandoffHuman
			n.GateTool = ""
		} else if n.GateTool == "" {
			n.GateTool = DefaultGateToolForKind(n.Kind)
		}
	}

	// Build sequential linear edges when edges are not explicitly supplied.
	if len(tpl.Edges) == 0 {
		edges := make([]WorkflowEdgeSpec, 0, len(tpl.Nodes)-1)
		for i := 0; i+1 < len(tpl.Nodes); i++ {
			tpl.Nodes[i].NextNodeKey = tpl.Nodes[i+1].Key
			edges = append(edges, WorkflowEdgeSpec{
				From: tpl.Nodes[i].Key,
				To:   tpl.Nodes[i+1].Key,
				When: "success",
			})
		}
		tpl.Edges = edges
	} else {
		adj := make(map[string][]string, len(tpl.Nodes))
		for _, e := range tpl.Edges {
			if !seen[e.From] || !seen[e.To] {
				return fmt.Errorf("流转边 %q -> %q 引用了不存在的节点", e.From, e.To)
			}
			if e.From == e.To {
				return fmt.Errorf("节点 %q 不允许自环边", e.From)
			}
			adj[e.From] = append(adj[e.From], e.To)
		}
		// Acyclic check via DFS 3-color marking.
		color := make(map[string]int, len(tpl.Nodes))
		var hasCycle func(u string) bool
		hasCycle = func(u string) bool {
			color[u] = 1
			for _, v := range adj[u] {
				if color[v] == 1 || (color[v] == 0 && hasCycle(v)) {
					return true
				}
			}
			color[u] = 2
			return false
		}
		for _, n := range tpl.Nodes {
			if color[n.Key] == 0 && hasCycle(n.Key) {
				return fmt.Errorf("SOP 流程图中存在非法环路，请保持主链为无环有向流")
			}
		}
	}
	return nil
}

const (
	TemplateIDStandardDelivery = "standard-delivery"
	// Deprecated legacy template IDs preserved only so historical Runs remain readable.
	TemplateIDTechPlan = "tech-plan"
	TemplateIDQuickFix = "quick-fix"
)

// StandardDeliveryTemplate returns the built-in end-to-end SOP workflow:
// clarify -> plan -> implement -> accept (human) -> distill (all mandatory).
func StandardDeliveryTemplate() WorkflowTemplate {
	now := time.Now().UTC()
	return WorkflowTemplate{
		ID:          TemplateIDStandardDelivery,
		Name:        "标准端到端交付（强制四阶段）",
		Description: "产品需求（多轮梳理）→ 技术方案（只读看源码）→ 独立 worktree 编码 → 人工验收 → 知识蒸馏（全必经不可跳过）",
		BuiltIn:     true,
		Nodes: []WorkflowNodeSpec{
			{
				Key:         "clarify",
				Name:        "产品需求梳理",
				Kind:        "clarify",
				Handoff:     HandoffAgent,
				ModelAlias:  "fast",
				GateTool:    "submit_clarify_result",
				CanSkip:     false,
				NextNodeKey: "plan",
			},
			{
				Key:         "plan",
				Name:        "技术对齐与施工方案",
				Kind:        "plan",
				Handoff:     HandoffAgent,
				ModelAlias:  "strong",
				GateTool:    "submit_plan_result",
				CanSkip:     false,
				NextNodeKey: "implement",
				BackNodeKey: "clarify",
			},
			{
				Key:         "implement",
				Name:        "编码实现",
				Kind:        "implement",
				Handoff:     HandoffAgent,
				ModelAlias:  "implementer",
				GateTool:    "submit_implement_result",
				NextNodeKey: "accept",
				BackNodeKey: "plan",
				AllowFanOut: true,
			},
			{
				Key:         "accept",
				Name:        "人工验收",
				Kind:        "accept",
				Handoff:     HandoffHuman,
				NextNodeKey: "distill",
				BackNodeKey: "implement",
			},
			{
				Key:        "distill",
				Name:       "知识与经验蒸馏",
				Kind:       "distill",
				Handoff:    HandoffAgent,
				ModelAlias: "fast",
				GateTool:   "submit_distill_result",
			},
		},
		Edges: []WorkflowEdgeSpec{
			{From: "clarify", To: "plan", When: "success"},
			{From: "plan", To: "implement", When: "success"},
			{From: "implement", To: "accept", When: "success"},
			{From: "accept", To: "distill", When: "success"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

// TechPlanTemplate returns the built-in developer-first SOP that starts directly from reading source code.
func TechPlanTemplate() WorkflowTemplate {
	now := time.Now().UTC()
	return WorkflowTemplate{
		ID:          TemplateIDTechPlan,
		Name:        "技术任务（读代码出方案）",
		Description: "技术方案（只读看源码）→ 编码实现 → 人工验收（适合明确研发诉求，跳过产品梳理）",
		BuiltIn:     true,
		Nodes: []WorkflowNodeSpec{
			{
				Key:         "plan",
				Name:        "技术对齐与施工方案",
				Kind:        "plan",
				Handoff:     HandoffAgent,
				ModelAlias:  "strong",
				GateTool:    "submit_plan_result",
				NextNodeKey: "implement",
			},
			{
				Key:         "implement",
				Name:        "编码实现",
				Kind:        "implement",
				Handoff:     HandoffAgent,
				ModelAlias:  "implementer",
				GateTool:    "submit_implement_result",
				NextNodeKey: "accept",
				BackNodeKey: "plan",
				AllowFanOut: true,
			},
			{
				Key:         "accept",
				Name:        "人工验收",
				Kind:        "accept",
				Handoff:     HandoffHuman,
				BackNodeKey: "implement",
			},
		},
		Edges: []WorkflowEdgeSpec{
			{From: "plan", To: "implement", When: "success"},
			{From: "implement", To: "accept", When: "success"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

// QuickFixTemplate returns the built-in lightweight 2-step SOP.
func QuickFixTemplate() WorkflowTemplate {
	now := time.Now().UTC()
	return WorkflowTemplate{
		ID:          TemplateIDQuickFix,
		Name:        "轻量快速修复",
		Description: "编码实现 → 人工验收（适合边界清晰的小修复）",
		BuiltIn:     true,
		Nodes: []WorkflowNodeSpec{
			{
				Key:         "implement",
				Name:        "快速修复编码",
				Kind:        "implement",
				Handoff:     HandoffAgent,
				ModelAlias:  "implementer",
				GateTool:    "submit_implement_result",
				NextNodeKey: "accept",
			},
			{
				Key:         "accept",
				Name:        "人工验收",
				Kind:        "accept",
				Handoff:     HandoffHuman,
				BackNodeKey: "implement",
			},
		},
		Edges: []WorkflowEdgeSpec{
			{From: "implement", To: "accept", When: "success"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
}
