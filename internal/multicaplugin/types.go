package multicaplugin

import (
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
)

// GateStatus represents the unified, single-source-of-truth delivery gate status
// shared across Multica's issue_panel, native wide modal, and Multica's done-transition hard gate.
type GateStatus string

const (
	GateStatusUnverified         GateStatus = "unverified"
	GateStatusVerifying          GateStatus = "verifying"
	GateStatusNeedsFix           GateStatus = "needs_fix"
	GateStatusAwaitingAcceptance GateStatus = "awaiting_acceptance"
	GateStatusReadyToClose       GateStatus = "ready_to_close"
)

// StageSOP defines a selectable SOP / Rule / Checklist bundle for an automated workflow stage.
// Human-only stages (e.g. review_accept) intentionally have no SOP.
type StageSOP struct {
	ID          string   `json:"id"`
	SkillSlug   string   `json:"skillSlug"` // Synced 1:1 to Multica native /skills
	Stage       string   `json:"stage"`     // clarify | tech_plan | coding | auto_check
	Name        string   `json:"name"`
	Summary     string   `json:"summary"`
	Rules       []string `json:"rules"`
	Checklist   []string `json:"checklist"`
	Recommended bool     `json:"recommended,omitempty"`
}

// ChecklistEvidenceItem records honest per-item verification evidence for an SOP checklist item.
// Items without concrete evidence are marked Evidenced=false ("未自证") rather than faked green.
type ChecklistEvidenceItem struct {
	Item      string `json:"item"`
	Evidenced bool   `json:"evidenced"`
	Evidence  string `json:"evidence,omitempty"`
}

// ArtifactDraft represents the latest un-frozen PRD or TechPlan draft ready for 1-click freeze.
type ArtifactDraft struct {
	IssueID     string       `json:"issueId"`
	ArtifactType ArtifactType `json:"artifactType"` // prd | tech_plan
	Summary     string       `json:"summary"`
	Content     string       `json:"content"`
	ContentHash string       `json:"contentHash"`
	Source      string       `json:"source"` // agent_draft | auto_comment
	Author      string       `json:"author,omitempty"`
	UpdatedAt   time.Time    `json:"updatedAt"`
}

// GovernedIssue stores per-issue AgentPlatform governance metadata keyed by Multica issue UUID.
type GovernedIssue struct {
	IssueID             string            `json:"issueId"`
	Identifier          string            `json:"identifier"`
	Title               string            `json:"title"`
	WorkspaceID         string            `json:"workspaceId"`
	ProjectID           string            `json:"projectId"`
	MulticaStatus       string            `json:"multicaStatus"`
	Revision            int64             `json:"revision"`
	LastCheckedRevision int64             `json:"lastCheckedRevision"`
	RepoPath            string            `json:"repoPath"`
	BaseRef             string            `json:"baseRef,omitempty"`
	PRDVersion          int               `json:"prdVersion"`
	TechPlanVersion     int               `json:"techPlanVersion"`
	StageSOPs           map[string]string `json:"stageSops"`
	ActiveRunID         string            `json:"activeRunId,omitempty"`
	CreatedAt           time.Time         `json:"createdAt"`
	UpdatedAt           time.Time         `json:"updatedAt"`
}

// ArtifactType distinguishes PRD and technical plan version streams.
type ArtifactType string

const (
	ArtifactTypePRD      ArtifactType = "prd"
	ArtifactTypeTechPlan ArtifactType = "tech_plan"
)

// ArtifactVersion is an immutable frozen snapshot of a PRD or technical plan.
type ArtifactVersion struct {
	ID          string       `json:"id"`
	IssueID     string       `json:"issueId"`
	ArtifactType ArtifactType `json:"artifactType"`
	Version     int          `json:"version"`
	Summary     string       `json:"summary"`
	Content     string       `json:"content"`
	ContentHash string       `json:"contentHash"`
	FrozenBy    string       `json:"frozenBy,omitempty"`
	Stale       bool         `json:"stale"`
	StaleReason string       `json:"staleReason,omitempty"`
	BoundPRDVer int          `json:"boundPrdVersion,omitempty"`
	CreatedAt   time.Time    `json:"createdAt"`
}

// VerificationRun records one deterministic check execution in the auto_check stage.
type VerificationRun struct {
	ID              string                `json:"id"`
	IssueID         string                `json:"issueId"`
	Status          string                `json:"status"` // running | passed | failed
	Trigger         string                `json:"trigger"`
	EntryRevision   int64                 `json:"entryRevision,omitempty"`
	PRDVersion      int                   `json:"prdVersion"`
	TechPlanVersion int                   `json:"techPlanVersion"`
	RepoPath        string                `json:"repoPath"`
	BaseRef         string                `json:"baseRef,omitempty"`
	HeadCommit      string                `json:"headCommit,omitempty"`
	CheckerPassed   bool                  `json:"checkerPassed"`
	CheckerReport   *domain.CheckerReport `json:"checkerReport,omitempty"`
	DiffSnippet     string                `json:"diffSnippet,omitempty"`
	Summary         string                `json:"summary,omitempty"`
	ErrorMessage    string                `json:"errorMessage,omitempty"`
	StartedAt       time.Time             `json:"startedAt"`
	FinishedAt      *time.Time            `json:"finishedAt,omitempty"`
}

// DeliveryReceipt binds deterministic machine verification and explicit human business acceptance
// to an exact (PRDVersion, TechPlanVersion, CommitSHA) tuple.
type DeliveryReceipt struct {
	ID              string                `json:"id"`
	IssueID         string                `json:"issueId"`
	RunID           string                `json:"runId"`
	PRDVersion      int                   `json:"prdVersion"`
	TechPlanVersion int                   `json:"techPlanVersion"`
	CommitSHA       string                `json:"commitSha"`
	Verdict         string                `json:"verdict"` // pass | fail
	Accepted        bool                  `json:"accepted"`
	AcceptedBy      string                `json:"acceptedBy,omitempty"`
	AcceptedAt      *time.Time            `json:"acceptedAt,omitempty"`
	RejectReason    string                `json:"rejectReason,omitempty"`
	Stale           bool                  `json:"stale"`
	StaleReason     string                `json:"staleReason,omitempty"`
	Summary         string                `json:"summary"`
	CheckerReport   *domain.CheckerReport `json:"checkerReport,omitempty"`
	CreatedAt       time.Time             `json:"createdAt"`
}

// VerifyHint surfaces concrete "how to experience / verify" info during human acceptance.
type VerifyHint struct {
	RepoPath     string   `json:"repoPath"`
	BaseRef      string   `json:"baseRef,omitempty"`
	ChangedFiles []string `json:"changedFiles"`
	TestCommand  string   `json:"testCommand,omitempty"`
}

// GateState is the single authoritative governance projection rendered by Multica's
// issue_panel & native wide modal and synchronized to plugin_storage for the done hard gate.
type GateState struct {
	Status              GateStatus              `json:"status"`
	StatusLabel         string                  `json:"statusLabel"`
	Stage               string                  `json:"stage"`
	StageLabel          string                  `json:"stageLabel"`
	NextStage           string                  `json:"nextStage,omitempty"`
	NextStageLabel      string                  `json:"nextStageLabel,omitempty"`
	ActiveSOP           *StageSOP               `json:"activeSop,omitempty"`
	ActiveSOPChecklist  []ChecklistEvidenceItem `json:"activeSopChecklist,omitempty"`
	Stale               bool                    `json:"stale"`
	StaleReason         string                  `json:"staleReason,omitempty"`
	CanClose            bool                    `json:"canClose"`
	BlockReasons        []string                `json:"blockReasons"`
	PRDVersion          int                     `json:"prdVersion"`
	TechPlanVersion     int                     `json:"techPlanVersion"`
	CurrentCommit       string                  `json:"currentCommit,omitempty"`
	CurrentCommitShort  string                  `json:"currentCommitShort,omitempty"`
	LatestReceiptID     string                  `json:"latestReceiptId,omitempty"`
	LatestReceiptCommit string                  `json:"latestReceiptCommit,omitempty"`
	LatestReceiptPRD    int                     `json:"latestReceiptPrdVersion,omitempty"`
	LatestReceiptPlan   int                     `json:"latestReceiptPlanVersion,omitempty"`
	ActiveRunID         string                  `json:"activeRunId,omitempty"`
	VerifyHint          *VerifyHint             `json:"verifyHint,omitempty"`
}

// IssueGovernanceSnapshot aggregates everything Multica's native issue_panel and wide modal need.
type IssueGovernanceSnapshot struct {
	Issue                GovernedIssue                      `json:"issue"`
	Gate                 GateState                          `json:"gate"`
	PendingPRDDraft      *ArtifactDraft                     `json:"pendingPrdDraft,omitempty"`
	PendingTechPlanDraft *ArtifactDraft                     `json:"pendingTechPlanDraft,omitempty"`
	PRDVersions          []ArtifactVersion                  `json:"prdVersions"`
	TechPlanVersions     []ArtifactVersion                  `json:"techPlanVersions"`
	Runs                 []VerificationRun                  `json:"runs"`
	Receipts             []DeliveryReceipt                  `json:"receipts"`
	AvailableSOPs        map[string][]StageSOP              `json:"availableSops"`
	SOPEvidence          map[string][]ChecklistEvidenceItem `json:"sopEvidence"`
	MatchedKnowledge     []domain.KnowledgeItem             `json:"matchedKnowledge"`
	KnowledgeCandidates  []domain.KnowledgeItem             `json:"knowledgeCandidates"`
	ActiveKnowledgeCount int                                `json:"activeKnowledgeCount"`
}

// StageDisplayLabel returns the human-readable Chinese label for a workflow stage key.
func StageDisplayLabel(stage string) string {
	switch stage {
	case "todo":
		return "待办"
	case "clarify":
		return "需求澄清"
	case "tech_plan":
		return "技术方案"
	case "coding":
		return "编码交付"
	case "auto_check":
		return "确定性检查"
	case "review_accept":
		return "人工验收"
	case "done":
		return "已完成"
	case "blocked":
		return "阻塞"
	case "cancelled":
		return "已取消"
	default:
		return stage
	}
}

// DefaultStageSOPCatalog returns the built-in multi-SOP catalog for automated workflow stages.
// Each SOP maps 1:1 to a native Multica Skill visible and editable at /skills.
// Human-only stages (review_accept) intentionally have no SOP.
func DefaultStageSOPCatalog() map[string][]StageSOP {
	return map[string][]StageSOP{
		"clarify": {
			{
				ID:          "clarify-feature",
				SkillSlug:   "sop-clarify-feature",
				Stage:       "clarify",
				Name:        "常规业务功能澄清 SOP",
				Summary:     "口径草案优先，核对真实代码现状并输出可客观验证的 AC 清单",
				Recommended: true,
				Rules: []string{
					"开工前先读目标隔离仓库相关代码与历史避坑知识，禁止凭空假设现状。",
					"描述充分时允许零追问，仅对真正影响业务后果的取舍提供清晰选项。",
					"每条 AC 必须可客观验证，明确区分「需求原文」与「合理推断」。",
					"产出草案后调用 submit_draft 同步完整正文与检查点自证证据，等待人工一键冻结。",
				},
				Checklist: []string{
					"已调用 search_knowledge 检查同类历史避坑经验",
					"已核查目标仓库相关代码现状并标注文件路径",
					"边界条件、空值/异常口径已落入可验证 AC",
					"已调用 submit_draft 提交完整 PRD 草案供一键冻结",
				},
			},
			{
				ID:        "clarify-hotfix",
				SkillSlug: "sop-clarify-hotfix",
				Stage:     "clarify",
				Name:      "线上紧急缺陷止血 SOP",
				Summary:   "聚焦最小复现路径、最小修复面与回滚方案，快速止血",
				Rules: []string{
					"先锁定复现输入、影响范围与紧急止血边界，禁止顺手扩大改造范围。",
					"明确回归验证命令与回滚预案后通过 submit_draft 提交草案。",
				},
				Checklist: []string{
					"已锁定最小复现输入与现象",
					"已确认不引入破坏性接口或表结构变更",
					"已提交完整止血 PRD 草案",
				},
			},
		},
		"tech_plan": {
			{
				ID:          "plan-standard",
				SkillSlug:   "sop-plan-standard",
				Stage:       "tech_plan",
				Name:        "标准模块施工方案 SOP",
				Summary:     "按冻结 PRD 输出文件改动清单、契约影响与确定性单测计划",
				Recommended: true,
				Rules: []string{
					"方案必须显式绑定当前冻结 PRD 版本，发现口径冲突立即指出并退回需求澄清。",
					"明确列出拟改文件、接口契约变更（R7）与 DDL 变更（R4）。",
					"给出可直接执行的定向测试命令（如 mvn test -Dtest=...），便于确定性检查阶段复验。",
					"产出方案后调用 submit_draft 提交完整技术方案正文与检查点证据，等待人工一键冻结。",
				},
				Checklist: []string{
					"已核对当前冻结 PRD 版本号与全部 AC",
					"已列出具体改动文件清单与核心设计",
					"已列出确定性单测用例与执行命令",
					"已调用 submit_draft 提交完整技术方案草案",
				},
			},
			{
				ID:        "plan-multi-repo",
				SkillSlug: "sop-plan-multi-repo",
				Stage:     "tech_plan",
				Name:      "多仓协同拆单 SOP",
				Summary:   "前后端或跨服务需求先锁定接口契约再拆分子单",
				Rules: []string{
					"优先锁定 DTO 字段名、错误码与分页约定，再并行派生后端/前端子单。",
					"子单全部完成前，父单不得跳过联调验收。",
				},
				Checklist: []string{
					"已定义前后端共享契约样例",
					"已明确各子仓验证命令与依赖顺序",
					"已调用 submit_draft 提交完整拆单方案",
				},
			},
		},
		"coding": {
			{
				ID:          "coding-reporthub-backend",
				SkillSlug:   "sop-coding-reporthub-backend",
				Stage:       "coding",
				Name:        "ReportHub 后端红线交付 SOP",
				Summary:     "仅在专属隔离 worktree 编码，严守 R1/R8/R9 红线并跑通定向单测",
				Recommended: true,
				Rules: []string{
					"只在本工单专属隔离 worktree 内修改代码，严禁改动原仓库主目录。",
					"R1：Service 层新增代码禁止直接 throw new RuntimeException(...)，必须使用业务异常。",
					"R8：MyBatis Mapper XML 新增行禁止使用 ${} 拼接 SQL。",
					"R9：严禁新增明文密钥/密码/Token 或在日志中打印敏感字段。",
					"编码并跑通定向单测后，直接将工单移入「确定性检查」(auto_check) 列，无需手动重复触发检查。",
				},
				Checklist: []string{
					"代码改动严格对齐已冻结的 PRD 与技术方案",
					"改动范围限定在工单专属隔离 worktree 内",
					"已补充边界单测且定向 mvn test 全部通过",
					"已移入「确定性检查」列接受独立机器门禁校验",
				},
			},
			{
				ID:        "coding-reporthub-frontend",
				SkillSlug: "sop-coding-reporthub-frontend",
				Stage:     "coding",
				Name:      "ReportHub 前端工程 SOP",
				Summary:   "兼顾 WASM MIME、Vite 7 兼容与静态类型/单元测试",
				Rules: []string{
					"涉及打包器或锁文件变更时核对 Vite 7 构建节点兼容性。",
					"涉及 WASM 资源加载时核对 application/wasm MIME 约定。",
					"提交前运行 oxlint / tsc / node --test 并移入「确定性检查」列。",
				},
				Checklist: []string{
					"类型检查与单元测试全绿",
					"敏感配置未硬编码进前端源码",
					"已移入「确定性检查」列",
				},
			},
			{
				ID:        "coding-quickfix",
				SkillSlug: "sop-coding-quickfix",
				Stage:     "coding",
				Name:      "轻量缺陷修复 SOP",
				Summary:   "最小增量改动 + 根因回归测试 + 安全红线",
				Rules: []string{
					"只改与缺陷直接相关的最小代码范围，不顺手重构无关模块。",
					"补一条覆盖根因的回归测试，确保同问题不再复发。",
				},
				Checklist: []string{
					"已补覆盖根因的回归测试并跑绿",
					"已移入「确定性检查」列接受红线校验",
				},
			},
		},
		"auto_check": {
			{
				ID:          "check-deterministic",
				SkillSlug:   "sop-check-deterministic",
				Stage:       "auto_check",
				Name:        "确定性检查门禁 SOP",
				Summary:     "独立环节自动执行增量 git diff 红线扫描与仓库定向构建/单测，100% 可复现",
				Recommended: true,
				Rules: []string{
					"对工单专属隔离 worktree 的增量 git diff 执行 R1/R8/R9 静态阻断红线与 R4/R7 人工提醒扫描。",
					"针对变更代码自动运行仓库确定性编译/定向单测命令（如 mvn test）。",
					"全部通过后自动生成待验收交付回执并推进至「人工验收」；任一项失败则停留在「确定性检查」列等待人工查看并决定是否退回编码修复。",
				},
				Checklist: []string{
					"增量 git diff 阻断红线命中数为 0",
					"仓库确定性编译与定向单测全部通过",
					"代码快照与已冻结 PRD/方案版本绑定一致（非 stale）",
				},
			},
		},
	}
}

// DefaultStageSOPSelection returns the default selected SOP ID per automated stage.
func DefaultStageSOPSelection() map[string]string {
	return map[string]string{
		"clarify":    "clarify-feature",
		"tech_plan":  "plan-standard",
		"coding":     "coding-reporthub-backend",
		"auto_check": "check-deterministic",
	}
}

// LookupStageSOP finds a StageSOP by stage and ID. Returns (sop, true) for automated stages,
// or (StageSOP{}, false) for human-only stages (e.g. review_accept, done, todo).
func LookupStageSOP(stage, sopID string) (StageSOP, bool) {
	catalog := DefaultStageSOPCatalog()
	list := catalog[stage]
	if len(list) == 0 {
		return StageSOP{}, false
	}
	for _, s := range list {
		if s.ID == sopID {
			return s, true
		}
	}
	return list[0], true
}
