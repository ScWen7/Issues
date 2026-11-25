package domain

import "time"

// HandoffTarget specifies who/what executes a workflow stage.
type HandoffTarget string

const (
	HandoffHuman    HandoffTarget = "human"
	HandoffAgent    HandoffTarget = "agent"
	HandoffSOP      HandoffTarget = "sop"
	HandoffParallel HandoffTarget = "parallel"
)

// WorkflowNodeSpec defines one editable step in a WorkflowTemplate.
type WorkflowNodeSpec struct {
	Key            string        `json:"key" yaml:"key"`
	Name           string        `json:"name" yaml:"name"`
	Kind           string        `json:"kind" yaml:"kind"` // clarify | plan | implement | review | accept | distill | custom
	Handoff        HandoffTarget `json:"handoff" yaml:"handoff"`
	ModelAlias     string        `json:"modelAlias,omitempty" yaml:"model_alias,omitempty"`
	GateTool       string        `json:"gateTool,omitempty" yaml:"gate_tool,omitempty"`
	PromptTemplate string        `json:"promptTemplate,omitempty" yaml:"prompt_template,omitempty"`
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

// WorkflowTemplate defines an editable workflow graph.
type WorkflowTemplate struct {
	ID          string             `json:"id" yaml:"id"`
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

// DownstreamKeys returns all node keys reachable from the given node key in topological/BFS order.
func (w WorkflowTemplate) DownstreamKeys(startKey string) []string {
	adj := make(map[string][]string)
	for _, e := range w.Edges {
		adj[e.From] = append(adj[e.From], e.To)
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

const (
	TemplateIDStandardDelivery = "standard-delivery"
	TemplateIDTechPlan         = "tech-plan"
	TemplateIDQuickFix         = "quick-fix"
)

// StandardDeliveryTemplate returns the built-in M1 6-step end-to-end delivery template.
func StandardDeliveryTemplate() WorkflowTemplate {
	now := time.Now().UTC()
	return WorkflowTemplate{
		ID:          TemplateIDStandardDelivery,
		Name:        "标准端到端交付（产品需求起步）",
		Description: "产品需求（无代码多轮梳理）→ 技术方案（读源码判边界）→ 编码自检 → 异构审查 → 业务验收",
		BuiltIn:     true,
		Nodes: []WorkflowNodeSpec{
			{
				Key:         "clarify",
				Name:        "产品需求梳理",
				Kind:        "clarify",
				Handoff:     HandoffAgent,
				ModelAlias:  "fast",
				GateTool:    "submit_clarify_result",
				CanSkip:     true,
				NextNodeKey: "plan",
			},
			{
				Key:         "plan",
				Name:        "技术对齐与施工方案",
				Kind:        "plan",
				Handoff:     HandoffAgent,
				ModelAlias:  "strong",
				GateTool:    "submit_plan_result",
				CanSkip:     true,
				NextNodeKey: "implement",
				BackNodeKey: "clarify",
			},
			{
				Key:         "implement",
				Name:        "手术刀编码与确定性自检",
				Kind:        "implement",
				Handoff:     HandoffAgent,
				ModelAlias:  "implementer",
				GateTool:    "submit_implement_result",
				NextNodeKey: "review",
				BackNodeKey: "plan",
				AllowFanOut: true,
			},
			{
				Key:         "review",
				Name:        "异构交叉审查与交付回执",
				Kind:        "review",
				Handoff:     HandoffAgent,
				ModelAlias:  "reviewer",
				GateTool:    "submit_review_result",
				NextNodeKey: "accept",
				BackNodeKey: "implement",
			},
			{
				Key:         "accept",
				Name:        "可体验业务验收",
				Kind:        "accept",
				Handoff:     HandoffHuman,
				NextNodeKey: "distill",
				BackNodeKey: "implement",
			},
			{
				Key:        "distill",
				Name:       "知识与红线轻量蒸馏",
				Kind:       "distill",
				Handoff:    HandoffAgent,
				ModelAlias: "fast",
				GateTool:   "submit_distill_result",
				CanSkip:    true,
			},
		},
		Edges: []WorkflowEdgeSpec{
			{From: "clarify", To: "plan", When: "success"},
			{From: "plan", To: "implement", When: "success"},
			{From: "implement", To: "review", When: "success"},
			{From: "review", To: "accept", When: "success"},
			{From: "accept", To: "distill", When: "success"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

// TechPlanTemplate returns the built-in developer-first template that skips product clarify
// and starts directly from reading source code to produce a technical plan.
func TechPlanTemplate() WorkflowTemplate {
	now := time.Now().UTC()
	return WorkflowTemplate{
		ID:          TemplateIDTechPlan,
		Name:        "技术任务（读代码出方案）",
		Description: "技术方案（读源码）→ 编码自检 → 异构审查 → 业务验收（适合研发明确诉求，跳过产品梳理）",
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
				Name:        "手术刀编码与确定性自检",
				Kind:        "implement",
				Handoff:     HandoffAgent,
				ModelAlias:  "implementer",
				GateTool:    "submit_implement_result",
				NextNodeKey: "review",
				BackNodeKey: "plan",
				AllowFanOut: true,
			},
			{
				Key:         "review",
				Name:        "异构交叉审查与交付回执",
				Kind:        "review",
				Handoff:     HandoffAgent,
				ModelAlias:  "reviewer",
				GateTool:    "submit_review_result",
				NextNodeKey: "accept",
				BackNodeKey: "implement",
			},
			{
				Key:         "accept",
				Name:        "可体验业务验收",
				Kind:        "accept",
				Handoff:     HandoffHuman,
				BackNodeKey: "implement",
			},
		},
		Edges: []WorkflowEdgeSpec{
			{From: "plan", To: "implement", When: "success"},
			{From: "implement", To: "review", When: "success"},
			{From: "review", To: "accept", When: "success"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

// QuickFixTemplate returns the built-in lightweight 3-step fix template.
func QuickFixTemplate() WorkflowTemplate {
	now := time.Now().UTC()
	return WorkflowTemplate{
		ID:          TemplateIDQuickFix,
		Name:        "轻量快速修复",
		Description: "implement → review → accept（适合边界清晰的小修复）",
		BuiltIn:     true,
		Nodes: []WorkflowNodeSpec{
			{
				Key:         "implement",
				Name:        "快速修复与自检",
				Kind:        "implement",
				Handoff:     HandoffAgent,
				ModelAlias:  "implementer",
				GateTool:    "submit_implement_result",
				NextNodeKey: "review",
			},
			{
				Key:         "review",
				Name:        "异构审查与回执",
				Kind:        "review",
				Handoff:     HandoffAgent,
				ModelAlias:  "reviewer",
				GateTool:    "submit_review_result",
				NextNodeKey: "accept",
				BackNodeKey: "implement",
			},
			{
				Key:         "accept",
				Name:        "业务验收",
				Kind:        "accept",
				Handoff:     HandoffHuman,
				BackNodeKey: "implement",
			},
		},
		Edges: []WorkflowEdgeSpec{
			{From: "implement", To: "review", When: "success"},
			{From: "review", To: "accept", When: "success"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
}
