package domain

import (
	"fmt"
	"strings"
	"time"
)

// StageKey identifies a canonical Layer-1 macro delivery stage.
type StageKey string

const (
	StageClarify   StageKey = "clarify"
	StagePlan      StageKey = "plan"
	StageImplement StageKey = "implement"
	StageAccept    StageKey = "accept"
)

// IsValidStageKey returns true when k is one of the canonical L1 macro stages.
func IsValidStageKey(k StageKey) bool {
	switch k {
	case StageClarify, StagePlan, StageImplement, StageAccept:
		return true
	default:
		return false
	}
}

// SupportsStageSOP returns true for stages whose internal work can be customized via StageSOP.
// Human acceptance (accept) is strictly human-only and never accepts a StageSOP.
func SupportsStageSOP(k StageKey) bool {
	switch k {
	case StageClarify, StagePlan, StageImplement:
		return true
	default:
		return false
	}
}

// SOPSupportedStages returns the canonical order of stages that allow StageSOP configuration.
func SOPSupportedStages() []StageKey {
	return []StageKey{StageClarify, StagePlan, StageImplement}
}

// StageDisplayName returns the human-readable Chinese label for a canonical macro stage.
func StageDisplayName(k StageKey) string {
	switch k {
	case StageClarify:
		return "需求澄清"
	case StagePlan:
		return "技术方案"
	case StageImplement:
		return "开发实现"
	case StageAccept:
		return "人工验收"
	default:
		return string(k)
	}
}

// StageSpec defines one Layer-1 delivery stage inside a DeliveryFlow.
type StageSpec struct {
	Key               StageKey `json:"key"`
	Name              string   `json:"name"`
	RequiresHumanGate bool     `json:"requiresHumanGate,omitempty"`
	CanSkip           bool     `json:"canSkip,omitempty"`
	BackStageKey      StageKey `json:"backStageKey,omitempty"`
}

// DeliveryFlow defines a Layer-1 macro delivery lifecycle (stage sequence + human gates + post-accept distill).
// It intentionally contains no stage-internal prompts, model bindings, or check commands.
type DeliveryFlow struct {
	ID                 string      `json:"id"`
	ProjectID          string      `json:"projectId,omitempty"`
	Name               string      `json:"name"`
	Description        string      `json:"description,omitempty"`
	BuiltIn            bool        `json:"builtIn"`
	Stages             []StageSpec `json:"stages"`
	DistillAfterAccept bool        `json:"distillAfterAccept"`
}

// HasStage returns true when the flow contains stage key k.
func (f DeliveryFlow) HasStage(k StageKey) bool {
	_, ok := f.StageByKey(k)
	return ok
}

// StageByKey looks up a stage specification by key.
func (f DeliveryFlow) StageByKey(k StageKey) (StageSpec, bool) {
	for _, st := range f.Stages {
		if st.Key == k {
			return st, true
		}
	}
	return StageSpec{}, false
}

// EntryStage returns the first stage of the delivery flow.
func (f DeliveryFlow) EntryStage() (StageSpec, bool) {
	if len(f.Stages) == 0 {
		return StageSpec{}, false
	}
	return f.Stages[0], true
}

// NextStage returns the stage immediately following k, if any.
func (f DeliveryFlow) NextStage(k StageKey) (StageSpec, bool) {
	for i, st := range f.Stages {
		if st.Key == k && i+1 < len(f.Stages) {
			return f.Stages[i+1], true
		}
	}
	return StageSpec{}, false
}

// DownstreamStages returns all stages strictly after k in the delivery flow.
func (f DeliveryFlow) DownstreamStages(k StageKey) []StageKey {
	for i, st := range f.Stages {
		if st.Key == k && i+1 < len(f.Stages) {
			out := make([]StageKey, 0, len(f.Stages)-i-1)
			for j := i + 1; j < len(f.Stages); j++ {
				out = append(out, f.Stages[j].Key)
			}
			return out
		}
	}
	return nil
}

// BuiltInDeliveryFlows returns the canonical mandatory 4-stage built-in Layer-1 DeliveryFlow.
// Legacy `tech-plan` and `quick-fix` template IDs are no longer exposed for new Runs so clarify and plan cannot be bypassed.
func BuiltInDeliveryFlows() []DeliveryFlow {
	return []DeliveryFlow{
		{
			ID:          TemplateIDStandardDelivery,
			Name:        "标准端到端交付（强制四阶段）",
			Description: "需求澄清 → 技术方案 → 开发实现 → 人工验收（全必经不可跳过；验收后触发可选知识蒸馏）",
			BuiltIn:     true,
			Stages: []StageSpec{
				{Key: StageClarify, Name: "需求澄清", RequiresHumanGate: true, CanSkip: false},
				{Key: StagePlan, Name: "技术方案", RequiresHumanGate: true, CanSkip: false, BackStageKey: StageClarify},
				{Key: StageImplement, Name: "开发实现", CanSkip: false, BackStageKey: StagePlan},
				{Key: StageAccept, Name: "人工验收", RequiresHumanGate: true, CanSkip: false, BackStageKey: StageImplement},
			},
			DistillAfterAccept: true,
		},
	}
}

// IsBuiltInFlowID returns true for any built-in (including deprecated legacy) flow/template ID.
func IsBuiltInFlowID(id string) bool {
	switch strings.TrimSpace(id) {
	case TemplateIDStandardDelivery, TemplateIDTechPlan, TemplateIDQuickFix:
		return true
	default:
		return false
	}
}

// IsDeprecatedLegacyFlowID returns true for historical flows that bypassed clarify or plan.
func IsDeprecatedLegacyFlowID(id string) bool {
	switch strings.TrimSpace(id) {
	case TemplateIDTechPlan, TemplateIDQuickFix:
		return true
	default:
		return false
	}
}

// DeliveryFlowByID returns a built-in DeliveryFlow by ID.
func DeliveryFlowByID(id string) (DeliveryFlow, bool) {
	for _, f := range BuiltInDeliveryFlows() {
		if f.ID == id {
			return f, true
		}
	}
	return DeliveryFlow{}, false
}

// DeliveryFlowFromTemplate derives a Layer-1 DeliveryFlow projection from a WorkflowTemplate
// so legacy templates and historical Runs seamlessly map to L1 stages (with CanSkip always disabled).
func DeliveryFlowFromTemplate(tpl WorkflowTemplate) DeliveryFlow {
	var (
		stages  []StageSpec
		seen    = make(map[StageKey]bool)
		distill bool
	)
	for _, n := range tpl.Nodes {
		if n.Kind == "distill" {
			distill = true
			continue
		}
		sk := StageKey(n.Kind)
		if !IsValidStageKey(sk) || seen[sk] {
			continue
		}
		seen[sk] = true
		stages = append(stages, StageSpec{
			Key:               sk,
			Name:              StageDisplayName(sk),
			RequiresHumanGate: sk == StageClarify || sk == StagePlan || sk == StageAccept,
			CanSkip:           false,
			BackStageKey:      StageKey(n.BackNodeKey),
		})
	}
	if len(stages) == 0 {
		if built, ok := DeliveryFlowByID(tpl.ID); ok {
			return built
		}
		if built, ok := DeliveryFlowByID(TemplateIDStandardDelivery); ok {
			return built
		}
	}
	for i := range stages {
		if stages[i].Name == "" {
			stages[i].Name = StageDisplayName(stages[i].Key)
		}
		if stages[i].BackStageKey != "" && !seen[stages[i].BackStageKey] {
			stages[i].BackStageKey = ""
		}
		if stages[i].BackStageKey == "" && i > 0 {
			stages[i].BackStageKey = stages[i-1].Key
		}
	}
	name := strings.TrimSpace(tpl.Name)
	if name == "" {
		name = tpl.ID
	}
	return DeliveryFlow{
		ID:                 tpl.ID,
		ProjectID:          tpl.ProjectID,
		Name:               name,
		Description:        tpl.Description,
		BuiltIn:            tpl.BuiltIn,
		Stages:             stages,
		DistillAfterAccept: distill,
	}
}

// ValidateAndNormalizeDeliveryFlow enforces mandatory 4-stage L1 delivery spine
// (clarify -> plan -> implement -> accept), fixed human gates, and CanSkip=false across all stages.
func ValidateAndNormalizeDeliveryFlow(f *DeliveryFlow) error {
	if f == nil {
		return fmt.Errorf("delivery flow is nil")
	}
	f.ID = strings.TrimSpace(f.ID)
	f.ProjectID = strings.TrimSpace(f.ProjectID)
	f.Name = strings.TrimSpace(f.Name)
	f.Description = strings.TrimSpace(f.Description)
	if f.Name == "" {
		return fmt.Errorf("研发流程名称不能为空")
	}
	if len(f.Stages) == 0 {
		return fmt.Errorf("研发流程必须包含完整四阶段：需求澄清 → 技术方案 → 开发实现 → 人工验收")
	}

	canonicalOrder := map[StageKey]int{
		StageClarify:   0,
		StagePlan:      1,
		StageImplement: 2,
		StageAccept:    3,
	}
	seen := make(map[StageKey]bool, 4)
	lastIdx := -1
	normalized := make([]StageSpec, 0, len(f.Stages))

	for i, st := range f.Stages {
		sk := StageKey(strings.TrimSpace(string(st.Key)))
		order, ok := canonicalOrder[sk]
		if !ok {
			return fmt.Errorf("第 %d 个阶段 %q 不合法（仅支持 clarify / plan / implement / accept）", i+1, st.Key)
		}
		if seen[sk] {
			return fmt.Errorf("阶段 %q 重复出现", sk)
		}
		if order <= lastIdx {
			return fmt.Errorf("研发流程阶段顺序必须遵循 需求澄清 → 技术方案 → 开发实现 → 人工验收")
		}
		seen[sk] = true
		lastIdx = order

		name := strings.TrimSpace(st.Name)
		if name == "" {
			name = StageDisplayName(sk)
		}
		var back StageKey
		if len(normalized) > 0 {
			back = normalized[len(normalized)-1].Key
		}
		normalized = append(normalized, StageSpec{
			Key:               sk,
			Name:              name,
			RequiresHumanGate: sk == StageClarify || sk == StagePlan || sk == StageAccept,
			CanSkip:           false,
			BackStageKey:      back,
		})
	}
	if !seen[StageClarify] {
		return fmt.Errorf("研发流程必须包含「需求澄清」阶段（不允许跳过或省略）")
	}
	if !seen[StagePlan] {
		return fmt.Errorf("研发流程必须包含「技术方案」阶段（不允许跳过或省略）")
	}
	if !seen[StageImplement] {
		return fmt.Errorf("研发流程必须包含「开发实现」阶段")
	}
	if !seen[StageAccept] {
		return fmt.Errorf("研发流程必须包含「人工验收」阶段")
	}
	if normalized[len(normalized)-1].Key != StageAccept {
		return fmt.Errorf("「人工验收」必须是研发流程的最后一个交付阶段")
	}
	f.Stages = normalized
	return nil
}

// WorkflowTemplateFromDeliveryFlow projects a validated L1 DeliveryFlow into a WorkflowTemplate
// with Kind=WorkflowTemplateKindDeliveryFlow so legacy callers & Run snapshots stay uniform.
func WorkflowTemplateFromDeliveryFlow(f DeliveryFlow) WorkflowTemplate {
	now := time.Now().UTC()
	nodes := make([]WorkflowNodeSpec, 0, len(f.Stages)+1)
	edges := make([]WorkflowEdgeSpec, 0, len(f.Stages))
	for i, st := range f.Stages {
		handoff := HandoffAgent
		if st.Key == StageAccept {
			handoff = HandoffHuman
		}
		var nextKey string
		if i+1 < len(f.Stages) {
			nextKey = string(f.Stages[i+1].Key)
		} else if f.DistillAfterAccept {
			nextKey = "distill"
		}
		nodes = append(nodes, WorkflowNodeSpec{
			Key:         string(st.Key),
			Name:        st.Name,
			Kind:        string(st.Key),
			Handoff:     handoff,
			GateTool:    DefaultGateToolForKind(string(st.Key)),
			CanSkip:     false,
			BackNodeKey: string(st.BackStageKey),
			NextNodeKey: nextKey,
		})
		if i > 0 {
			edges = append(edges, WorkflowEdgeSpec{
				From: string(f.Stages[i-1].Key),
				To:   string(st.Key),
				When: "success",
			})
		}
	}
	if f.DistillAfterAccept {
		nodes = append(nodes, WorkflowNodeSpec{
			Key:        "distill",
			Name:       "知识与经验蒸馏",
			Kind:       "distill",
			Handoff:    HandoffAgent,
			ModelAlias: "fast",
			GateTool:   "submit_distill_result",
		})
		edges = append(edges, WorkflowEdgeSpec{
			From: string(StageAccept),
			To:   "distill",
			When: "success",
		})
	}
	return WorkflowTemplate{
		ID:          f.ID,
		ProjectID:   f.ProjectID,
		Kind:        WorkflowTemplateKindDeliveryFlow,
		Name:        f.Name,
		Description: f.Description,
		BuiltIn:     f.BuiltIn,
		Nodes:       nodes,
		Edges:       edges,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
}

// StepKind classifies an intra-stage step inside a Layer-2 StageSOP.
type StepKind string

const (
	StepKindAgent  StepKind = "agent"
	StepKindCheck  StepKind = "check"
	StepKindReview StepKind = "review"
)

// StepOnFail controls behavior when a step fails or produces a blocking/rework verdict.
type StepOnFail string

const (
	StepOnFailBlock StepOnFail = "block"

	// SOPKeyDefault identifies the primary/default SOP for any stage (and legacy StageSOP rows).
	SOPKeyDefault = "default"
	// SOPKeyFinalGate identifies the mandatory final project check/review SOP appended to DAG implement execution.
	SOPKeyFinalGate = "_final_gate"
)

// StepSpec defines one ordered step inside a Layer-2 StageSOP.
type StepSpec struct {
	BindToCommit   bool       `json:"bindToCommit,omitempty"`
	TimeoutMinutes int        `json:"timeoutMinutes,omitempty"`
	Key            string     `json:"key"`
	Name           string     `json:"name"`
	Kind           StepKind   `json:"kind"` // agent | check | review
	AgentID        string     `json:"agentId,omitempty"`
	Provider       string     `json:"provider,omitempty"`
	Model          string     `json:"model,omitempty"`
	ModelAlias     string     `json:"modelAlias,omitempty"`
	GateTool       string     `json:"gateTool,omitempty"`
	PromptTemplate string     `json:"promptTemplate,omitempty"`
	Commands       []string   `json:"commands,omitempty"`
	OnFail         StepOnFail `json:"onFail,omitempty"`
}

// StageSOP defines a Layer-2 operational playbook for a specific (ProjectID, StageKey, SOPKey).
// Empty ProjectID indicates a platform-wide default inherited by projects without an override.
// SOPKey defaults to "default"; StageImplement also supports multiple named sub-SOPs plus "_final_gate".
type StageSOP struct {
	ID          string     `json:"id"`
	ProjectID   string     `json:"projectId,omitempty"`
	StageKey    StageKey   `json:"stageKey"`
	SOPKey      string     `json:"sopKey,omitempty"`
	WhenToUse   string     `json:"whenToUse,omitempty"`
	TargetRepo  string     `json:"targetRepo,omitempty"`
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	BuiltIn     bool       `json:"builtIn"`
	Steps       []StepSpec `json:"steps"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}

// EffectiveSOPKey returns the canonical sub-SOP key ("default" when unset).
func (s StageSOP) EffectiveSOPKey() string {
	if k := strings.TrimSpace(s.SOPKey); k != "" {
		return k
	}
	return SOPKeyDefault
}

func isValidStageSOPSlug(s string) bool {
	if len(s) == 0 || len(s) > 48 {
		return false
	}
	c0 := s[0]
	if !((c0 >= 'a' && c0 <= 'z') || (c0 >= 'A' && c0 <= 'Z') || (c0 >= '0' && c0 <= '9')) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// ValidateStageSOPKey normalizes sopKey and validates stage-specific rules including
// reserving non-default keys and _final_gate (check/review steps only) for StageImplement.
func ValidateStageSOPKey(stageKey StageKey, sopKey string, steps []StepSpec) (string, error) {
	if !SupportsStageSOP(stageKey) {
		return "", fmt.Errorf("阶段 %q 不支持配置 SOP", stageKey)
	}
	k := strings.TrimSpace(sopKey)
	if k == "" {
		k = SOPKeyDefault
	}
	if stageKey != StageImplement && k != SOPKeyDefault {
		return "", fmt.Errorf("仅「开发实现」阶段支持多开发模板（当前阶段 %s 仅支持 default）", stageKey)
	}
	if k != SOPKeyDefault && k != SOPKeyFinalGate && !isValidStageSOPSlug(k) {
		return "", fmt.Errorf("开发模板标识 %q 不合法（仅支持字母数字开头及 _/-，最长 48 字符）", k)
	}
	if k == SOPKeyFinalGate {
		for _, st := range steps {
			if st.Kind != StepKindCheck && st.Kind != StepKindReview {
				return "", fmt.Errorf("_final_gate 最终门禁仅允许包含 check 或 review 步骤，不能包含 agent 步骤 %q", st.Key)
			}
		}
	}
	return k, nil
}

// StepByKey looks up a step specification within the StageSOP.
func (s StageSOP) StepByKey(key string) (StepSpec, bool) {
	for _, st := range s.Steps {
		if st.Key == key {
			return st, true
		}
	}
	return StepSpec{}, false
}

// DownstreamStepKeys returns all step keys strictly after stepKey inside this StageSOP.
func (s StageSOP) DownstreamStepKeys(stepKey string) []string {
	for i, st := range s.Steps {
		if st.Key == stepKey && i+1 < len(s.Steps) {
			out := make([]string, 0, len(s.Steps)-i-1)
			for j := i + 1; j < len(s.Steps); j++ {
				out = append(out, s.Steps[j].Key)
			}
			return out
		}
	}
	return nil
}

// FirstVerificationStepKey returns the key of the first check or review step in the StageSOP, if any.
func (s StageSOP) FirstVerificationStepKey() string {
	for _, st := range s.Steps {
		if st.Kind == StepKindCheck || st.Kind == StepKindReview {
			return st.Key
		}
	}
	return ""
}

// PrimaryAgentStepKey returns the key of the first agent step in the StageSOP (or first step as fallback).
func (s StageSOP) PrimaryAgentStepKey() string {
	for _, st := range s.Steps {
		if st.Kind == StepKindAgent {
			return st.Key
		}
	}
	if len(s.Steps) > 0 {
		return s.Steps[0].Key
	}
	return ""
}

// SteerAgentStepKey resolves the executable coding agent step targeted by a mid-flight steer
// starting from fromStepKey. If fromStepKey is a check/review step, it walks backwards to the
// nearest preceding agent step; otherwise it falls back to the first agent step, or "" if none exists.
func (s StageSOP) SteerAgentStepKey(fromStepKey string) string {
	from := strings.TrimSpace(fromStepKey)
	if from != "" {
		for idx, st := range s.Steps {
			if st.Key != from {
				continue
			}
			if st.Kind == StepKindAgent {
				return st.Key
			}
			for back := idx - 1; back >= 0; back-- {
				if s.Steps[back].Kind == StepKindAgent {
					return s.Steps[back].Key
				}
			}
			break
		}
	}
	for _, st := range s.Steps {
		if st.Kind == StepKindAgent {
			return st.Key
		}
	}
	return ""
}

// DefaultStageSOPID returns the deterministic ID of a platform default StageSOP.
func DefaultStageSOPID(stageKey StageKey) string {
	return "sop-default-" + string(stageKey)
}

// ProjectStageSOPID returns the deterministic ID of a project-level StageSOP override or named sub-SOP.
// Preserves legacy IDs for default SOPs while isolating named sub-SOPs and _final_gate.
func ProjectStageSOPID(projectID string, stageKey StageKey, sopKey ...string) string {
	k := SOPKeyDefault
	if len(sopKey) > 0 && strings.TrimSpace(sopKey[0]) != "" {
		k = strings.TrimSpace(sopKey[0])
	}
	if k == SOPKeyDefault {
		return "sop-" + projectID + "-" + string(stageKey)
	}
	return "proj:" + projectID + ":stage:" + string(stageKey) + ":" + k
}

// DefaultStageSOP returns the platform default StageSOP for a supported stage key.
func DefaultStageSOP(stageKey StageKey) StageSOP {
	now := time.Now().UTC()
	switch stageKey {
	case StageClarify:
		return StageSOP{
			ID:          DefaultStageSOPID(StageClarify),
			StageKey:    StageClarify,
			Name:        "默认需求澄清 SOP",
			Description: "无代码沙箱多轮澄清业务目标、边界与验收场景，形成可执行工作约定草案",
			BuiltIn:     true,
			Steps: []StepSpec{
				{
					Key:        "clarify",
					Name:       "产品需求梳理",
					Kind:       StepKindAgent,
					ModelAlias: "fast",
					GateTool:   "submit_clarify_result",
					OnFail:     StepOnFailBlock,
				},
			},
			CreatedAt: now,
			UpdatedAt: now,
		}
	case StagePlan:
		return StageSOP{
			ID:          DefaultStageSOPID(StagePlan),
			StageKey:    StagePlan,
			Name:        "默认技术方案 SOP",
			Description: "只读核对真实源码，给出贴合仓库架构的施工方案与边界冲突提示",
			BuiltIn:     true,
			Steps: []StepSpec{
				{
					Key:        "plan",
					Name:       "技术对齐与施工方案",
					Kind:       StepKindAgent,
					ModelAlias: "strong",
					GateTool:   "submit_plan_result",
					OnFail:     StepOnFailBlock,
				},
			},
			CreatedAt: now,
			UpdatedAt: now,
		}
	case StageImplement:
		return StageSOP{
			ID:          DefaultStageSOPID(StageImplement),
			StageKey:    StageImplement,
			Name:        "默认开发实现 SOP",
			Description: "在隔离工作区按已批准方案编码实现；按需在项目中追加单测检查与异构审查步骤",
			BuiltIn:     true,
			Steps: []StepSpec{
				{
					Key:        "implement",
					Name:       "编码实现",
					Kind:       StepKindAgent,
					ModelAlias: "implementer",
					GateTool:   "submit_implement_result",
					OnFail:     StepOnFailBlock,
				},
			},
			CreatedAt: now,
			UpdatedAt: now,
		}
	default:
		return StageSOP{}
	}
}

// DefaultStageSOPs returns all platform default StageSOPs.
func DefaultStageSOPs() []StageSOP {
	return []StageSOP{
		DefaultStageSOP(StageClarify),
		DefaultStageSOP(StagePlan),
		DefaultStageSOP(StageImplement),
	}
}

// StageSOPFromLegacyTemplate translates intra-stage steps defined in a legacy WorkflowTemplate
// into a StageSOP for the requested stageKey.
// Pure L1 DeliveryFlow records (Kind=delivery_flow) never shadow platform/project StageSOPs.
func StageSOPFromLegacyTemplate(tpl WorkflowTemplate, stageKey StageKey) (StageSOP, bool) {
	if tpl.Kind == WorkflowTemplateKindDeliveryFlow || !SupportsStageSOP(stageKey) || len(tpl.Nodes) == 0 {
		return StageSOP{}, false
	}

	isMacroNode := func(kind string) bool {
		return kind == "clarify" || kind == "plan" || kind == "implement" || kind == "accept" || kind == "distill"
	}

	toStepSpec := func(n WorkflowNodeSpec) StepSpec {
		var kind StepKind
		switch n.Kind {
		case "check":
			kind = StepKindCheck
		case "review":
			kind = StepKindReview
		default:
			kind = StepKindAgent
		}
		gateTool := n.GateTool
		if kind == StepKindCheck {
			gateTool = ""
		} else if gateTool == "" {
			if kind == StepKindReview {
				gateTool = "submit_review_result"
			} else {
				gateTool = DefaultGateToolForKind(string(stageKey))
			}
		}
		modelAlias := n.ModelAlias
		if kind == StepKindReview && n.AgentID == "" && n.Provider == "" && modelAlias == "" {
			modelAlias = "reviewer"
		}
		cmds := make([]string, len(n.Commands))
		copy(cmds, n.Commands)
		return StepSpec{
			Key:            n.Key,
			Name:           n.Name,
			Kind:           kind,
			AgentID:        n.AgentID,
			Provider:       n.Provider,
			Model:          n.Model,
			ModelAlias:     modelAlias,
			GateTool:       gateTool,
			PromptTemplate: n.PromptTemplate,
			Commands:       cmds,
			OnFail:         StepOnFailBlock,
		}
	}

	var steps []StepSpec
	startIdx := -1
	for i, n := range tpl.Nodes {
		if n.Kind == string(stageKey) {
			startIdx = i
			break
		}
	}

	if startIdx >= 0 {
		steps = append(steps, toStepSpec(tpl.Nodes[startIdx]))
		for j := startIdx + 1; j < len(tpl.Nodes); j++ {
			n := tpl.Nodes[j]
			if isMacroNode(n.Kind) {
				break
			}
			steps = append(steps, toStepSpec(n))
		}
	} else if stageKey == StageImplement {
		// Handle custom templates that may only contain check/review steps before accept.
		for _, n := range tpl.Nodes {
			if n.Kind == "accept" || n.Kind == "distill" {
				break
			}
			if !isMacroNode(n.Kind) {
				steps = append(steps, toStepSpec(n))
			}
		}
	}

	if len(steps) == 0 {
		return StageSOP{}, false
	}
	if tpl.BuiltIn && len(steps) == 1 && steps[0].Kind == StepKindAgent && steps[0].PromptTemplate == "" && steps[0].AgentID == "" && steps[0].Provider == "" {
		return StageSOP{}, false
	}

	sop := StageSOP{
		ID:        "legacy-" + tpl.ID + "-" + string(stageKey),
		ProjectID: tpl.ProjectID,
		StageKey:  stageKey,
		Name:      fmt.Sprintf("%s · %s SOP", tpl.Name, StageDisplayName(stageKey)),
		BuiltIn:   false,
		Steps:     steps,
		CreatedAt: tpl.CreatedAt,
		UpdatedAt: tpl.UpdatedAt,
	}
	return sop, true
}

// ValidateAndNormalizeStageSOP validates a Layer-2 StageSOP and fills safe defaults.
func ValidateAndNormalizeStageSOP(sop *StageSOP) error {
	if sop == nil {
		return fmt.Errorf("stage SOP is nil")
	}
	sop.StageKey = StageKey(strings.TrimSpace(string(sop.StageKey)))
	if !IsValidStageKey(sop.StageKey) {
		return fmt.Errorf("阶段标识 %q 不合法", sop.StageKey)
	}
	if !SupportsStageSOP(sop.StageKey) {
		return fmt.Errorf("人工验收阶段不允许配置 SOP")
	}
	sop.Name = strings.TrimSpace(sop.Name)
	sop.Description = strings.TrimSpace(sop.Description)
	sop.WhenToUse = strings.TrimSpace(sop.WhenToUse)
	sop.TargetRepo = strings.TrimSpace(sop.TargetRepo)
	if sop.Name == "" {
		sop.Name = StageDisplayName(sop.StageKey) + " SOP"
	}
	if len(sop.Steps) == 0 {
		return fmt.Errorf("阶段 SOP 至少需要包含 1 个步骤")
	}

	seen := make(map[string]bool, len(sop.Steps))
	for i := range sop.Steps {
		st := &sop.Steps[i]
		st.Key = strings.TrimSpace(st.Key)
		st.Name = strings.TrimSpace(st.Name)
		st.Kind = StepKind(strings.TrimSpace(string(st.Kind)))
		st.AgentID = strings.TrimSpace(st.AgentID)
		st.Provider = strings.TrimSpace(st.Provider)
		st.Model = strings.TrimSpace(st.Model)
		st.ModelAlias = strings.TrimSpace(st.ModelAlias)
		st.GateTool = strings.TrimSpace(st.GateTool)
		st.PromptTemplate = strings.TrimSpace(st.PromptTemplate)
		st.OnFail = StepOnFail(strings.TrimSpace(string(st.OnFail)))

		if st.Key == "" {
			return fmt.Errorf("第 %d 个步骤的 key 不能为空", i+1)
		}
		if seen[st.Key] {
			return fmt.Errorf("存在重复的步骤 key: %q", st.Key)
		}
		seen[st.Key] = true
		if st.Name == "" {
			st.Name = st.Key
		}
		if st.Kind == "" {
			st.Kind = StepKindAgent
		}
		switch st.Kind {
		case StepKindAgent:
			if st.GateTool == "" {
				st.GateTool = DefaultGateToolForKind(string(sop.StageKey))
			}
		case StepKindCheck:
			st.TimeoutMinutes = 0
			st.GateTool = ""
			cleaned := make([]string, 0, len(st.Commands))
			for _, c := range st.Commands {
				if trimmed := strings.TrimSpace(c); trimmed != "" {
					cleaned = append(cleaned, trimmed)
				}
			}
			if len(cleaned) == 0 {
				return fmt.Errorf("检查步骤 %q 至少需要配置 1 条有效命令", st.Key)
			}
			st.Commands = cleaned
		case StepKindReview:
			if st.GateTool == "" {
				st.GateTool = "submit_review_result"
			}
			if st.AgentID == "" && st.Provider == "" && st.ModelAlias == "" {
				st.ModelAlias = "reviewer"
			}
		default:
			return fmt.Errorf("步骤 %q 的类型 %q 不合法（仅支持 agent / check / review）", st.Key, st.Kind)
		}

		if st.TimeoutMinutes < 0 || st.TimeoutMinutes > 240 {
			return fmt.Errorf("步骤 %q 的单次尝试超时上限须在 0–240 分钟之间", st.Key)
		}

		if st.OnFail == "" {
			st.OnFail = StepOnFailBlock
		} else if st.OnFail != StepOnFailBlock {
			return fmt.Errorf("步骤 %q 的失败处理策略 %q 不合法", st.Key, st.OnFail)
		}
	}
	normalizedKey, keyErr := ValidateStageSOPKey(sop.StageKey, sop.SOPKey, sop.Steps)
	if keyErr != nil {
		return keyErr
	}
	sop.SOPKey = normalizedKey
	return nil
}

// StepWaiverSummary summarizes an active human waiver on a review StepProgress.
type StepWaiverSummary struct {
	Reason              string    `json:"reason"`
	DecisionMode        string    `json:"decisionMode,omitempty"` // accept_non_blocking | waive
	WaivedBy            string    `json:"waivedBy,omitempty"`
	WaivedAt            time.Time `json:"waivedAt"`
	WaivedAttemptID     string    `json:"waivedAttemptId,omitempty"`
	WaivedAttemptNumber int       `json:"waivedAttemptNumber,omitempty"`
	BlockingIssues      []string  `json:"blockingIssues,omitempty"`
}

// StepProgress reports the server-derived status of one L2 step inside a StageActivation.
type StepProgress struct {
	Key                  string             `json:"key"`
	Name                 string             `json:"name"`
	Kind                 StepKind           `json:"kind"`
	Status               NodeStatus         `json:"status"`
	GateVerdict          string             `json:"gateVerdict,omitempty"`
	AttemptCount         int                `json:"attemptCount"`
	LatestAttemptID      string             `json:"latestAttemptId,omitempty"`
	ModelAlias           string             `json:"modelAlias,omitempty"`
	ResolvedProvider     string             `json:"resolvedProvider,omitempty"`
	ResolvedModel        string             `json:"resolvedModel,omitempty"`
	DurationMS           int64              `json:"durationMs,omitempty"`
	ErrorMessage         string             `json:"errorMessage,omitempty"`
	Stale                bool               `json:"stale,omitempty"`
	StaleReason          string             `json:"staleReason,omitempty"`
	EffectiveReworkCount int                `json:"effectiveReworkCount,omitempty"`
	PriorResolvedCount   int                `json:"priorResolvedCount,omitempty"`
	PriorTotalCount      int                `json:"priorTotalCount,omitempty"`
	BlockingIssueCount   int                `json:"blockingIssueCount,omitempty"`
	NeedsArbitration     bool               `json:"needsArbitration,omitempty"`
	EscalationReason     string             `json:"escalationReason,omitempty"`
	CanWaive             bool               `json:"canWaive,omitempty"`
	WaiveDisabledReason  string             `json:"waiveDisabledReason,omitempty"`
	Waived               bool               `json:"waived,omitempty"`
	Waiver               *StepWaiverSummary `json:"waiver,omitempty"`
}

// DistillProgress summarizes optional post-acceptance knowledge distillation for a Run.
type DistillProgress struct {
	Status         string `json:"status"` // not_started | running | succeeded | failed
	AttemptID      string `json:"attemptId,omitempty"`
	CandidateCount int    `json:"candidateCount,omitempty"`
	ErrorMessage   string `json:"errorMessage,omitempty"`
	DurationMS     int64  `json:"durationMs,omitempty"`
}

// StageProgress reports the server-derived status of one L1 stage and its L2 SOP steps.
type StageProgress struct {
	Key           StageKey           `json:"key"`
	Name          string             `json:"name"`
	Status        NodeStatus         `json:"status"`
	CanSkip       bool               `json:"canSkip,omitempty"`
	ActivationID  string             `json:"activationId,omitempty"`
	Round         int                `json:"round,omitempty"`
	TriggeredBy   string             `json:"triggeredBy,omitempty"`
	SupportsSOP   bool               `json:"supportsSop"`
	SOPID         string             `json:"sopId,omitempty"`
	SOPName       string             `json:"sopName,omitempty"`
	ActiveStepKey string             `json:"activeStepKey,omitempty"`
	Steps         []StepProgress     `json:"steps"`
	PlanNodes     []PlanNodeProgress `json:"planNodes,omitempty"`
}

// RunProgress is the authoritative 2-layer execution progress summary served by the backend.
type RunProgress struct {
	FlowID             string           `json:"flowId"`
	FlowName           string           `json:"flowName"`
	DistillAfterAccept bool             `json:"distillAfterAccept"`
	ActiveStageKey     StageKey         `json:"activeStageKey,omitempty"`
	ActiveStepKey      string           `json:"activeStepKey,omitempty"`
	Stages             []StageProgress  `json:"stages"`
	Distill            *DistillProgress `json:"distill,omitempty"`
}
