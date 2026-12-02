package bootstrap

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

const DefaultReportHubProjectID = "reporthub"

// Keep the legacy path exports for callers that probe the developer checkout.
// A missing home directory must never turn either path into a relative lookup.
var (
	DefaultReportHubWorkspaceRoot = reportHubHomePath("ReportExcel")
	DefaultReportHubRepoPath      = reportHubHomePath("ReportExcel", "reportHub-api")
)

func reportHubHomePath(parts ...string) string {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return ""
	}
	return filepath.Join(append([]string{home}, parts...)...)
}

func reportHubSeedWorkspace() (string, []domain.ProjectRepo) {
	root := os.Getenv("AGENTPLATFORM_SEED_REPORTHUB_ROOT")
	if root == "" {
		root = reportHubHomePath("ReportExcel")
	}
	if root == "" {
		return "", nil
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return "", nil
	}
	if repos := discoverReportHubRepos(root); len(repos) > 0 {
		return root, repos
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		return root, []domain.ProjectRepo{{Name: filepath.Base(root), Path: root, Primary: true}}
	}
	return "", nil
}

func discoverReportHubRepos(root string) []domain.ProjectRepo {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	roles := map[string]string{
		"reportHub-api":        "核心后端 API",
		"reportHub-base":       "基础公共库",
		"reportHub-manage":     "管理后台前端",
		"reportHub-app":        "移动端/应用端",
		"reportHub-doc":        "中央规范与排障文档",
		"reportHub-build":      "构建与部署脚本",
		"reporthub-runner":     "任务执行器",
		"reporthub-authsqjygj": "鉴权扩展",
		"reporthub-authwdgj":   "鉴权扩展",
	}
	var repos []domain.ProjectRepo
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(root, e.Name())
		if _, err := os.Stat(filepath.Join(p, ".git")); err == nil {
			repos = append(repos, domain.ProjectRepo{
				Name:    e.Name(),
				Path:    p,
				Role:    roles[e.Name()],
				Primary: e.Name() == "reportHub-api",
			})
		}
	}
	sort.Slice(repos, func(i, j int) bool {
		if repos[i].Primary != repos[j].Primary {
			return repos[i].Primary
		}
		return repos[i].Name < repos[j].Name
	})
	return repos
}

// EnsureDefaults idempotently seeds the ready-to-use ReportHub multi-repo pilot project
// (with workspace root, all discovered git sub-repos, default SOP, built-in agents, and pitfall knowledge).
func EnsureDefaults(ctx context.Context, store repo.Store, knowledgeSvc *knowledge.Service) error {
	now := time.Now().UTC()

	workspaceRoot, discoveredRepos := reportHubSeedWorkspace()

	existing, err := store.GetProject(ctx, DefaultReportHubProjectID)
	if err == nil {
		needsUpdate := false
		if len(existing.Repos) == 0 && len(discoveredRepos) > 0 &&
			(existing.RepoPath == "" || existing.RepoPath == workspaceRoot || existing.RepoPath == DefaultReportHubRepoPath) {
			existing.RepoPath = workspaceRoot
			existing.Repos = discoveredRepos
			needsUpdate = true
		}
		if isLegacySeedReportHubAliases(existing.ModelAliases) {
			existing.ModelAliases = nil
			needsUpdate = true
		}
		if needsUpdate {
			existing.UpdatedAt = now
			if updErr := store.UpdateProject(ctx, existing); updErr != nil {
				return updErr
			}
		}
	} else if errors.Is(err, repo.ErrNotFound) {
		proj := domain.Project{
			ID:                DefaultReportHubProjectID,
			Name:              "ReportHub",
			Description:       "ReportHub 多仓研发项目（含 api / base / manage / app / doc 等全量仓库与首批避坑知识）",
			RepoPath:          workspaceRoot,
			Repos:             discoveredRepos,
			DefaultWorkflowID: domain.TemplateIDStandardDelivery,
			DefaultModelAlias: "",
			CreatedAt:         now,
			UpdatedAt:         now,
		}
		if err := store.CreateProject(ctx, proj); err != nil {
			return err
		}
	} else {
		return err
	}

	// Seed empirical ReportHub pitfall knowledge from docs/research/s0-channel-and-pilot-baseline.md.
	seedItems := []domain.KnowledgeItem{
		{
			ID:             "rh-know-upstream-sample",
			SourceType:     "seed",
			ProjectID:      DefaultReportHubProjectID,
			Tags:           []string{"upstream", "paging", "分页", "翻页", "风火轮", "上游", "封套", "空数组", "getReqListByPage"},
			Kind:           domain.KnowledgeKindPitfall,
			Title:          "上游接口响应形态与真实样例先行",
			Content:        "涉及上游接口或外部数据（如风火轮/多路径前缀/分页）时，开工前应尽量核对真实请求与响应样例，明确 data 为数组还是对象、空值/未知形态处理策略及分页默认值。历史 v0.0.24 曾因缺上游样例导致 36 个单测通过仍连修 6 轮。",
			EvidenceAnchor: "docs/research/s0-channel-and-pilot-baseline.md (v0.0.24 7072184..ec28734)",
			Confidence:     0.95,
			TTLDays:        180,
			Status:         domain.KnowledgeStatusActive,
			Version:        1,
		},
		{
			ID:             "rh-know-cors",
			SourceType:     "seed",
			ProjectID:      DefaultReportHubProjectID,
			Tags:           []string{"reportHub-api", "cors", "跨域", "nginx", "CorsConfig", "网关"},
			Kind:           domain.KnowledgeKindTechnical,
			Title:          "CORS 职责由 nginx 统一处理",
			Content:        "跨域头（CORS）由网关层 nginx 统一配置，严禁在后端 reportHub-api 中重复新增 CorsConfig（历史 commit 27d523f 加完次日即在 ab58ca3 回退，改由 ac8c36e 在 nginx 统一处理）。",
			EvidenceAnchor: "docs/research/s0-channel-and-pilot-baseline.md (27d523f/ab58ca3/ac8c36e)",
			Confidence:     0.95,
			TTLDays:        180,
			Status:         domain.KnowledgeStatusActive,
			Version:        1,
		},
		{
			ID:             "rh-know-wasm",
			SourceType:     "seed",
			ProjectID:      DefaultReportHubProjectID,
			Tags:           []string{"reportHub-manage", "wasm", "mime", "application/wasm", "nginx"},
			Kind:           domain.KnowledgeKindPitfall,
			Title:          "nginx 静态托管必须保证 WASM MIME 正确",
			Content:        "涉及表格引擎/前端 WASM 资源部署时，需核对 nginx 返回 application/wasm MIME 类型，防止浏览器加载失败（历史曾连修两轮 33406a3 / d3d837f）。",
			EvidenceAnchor: "docs/research/s0-channel-and-pilot-baseline.md (33406a3/d3d837f)",
			Confidence:     0.9,
			TTLDays:        180,
			Status:         domain.KnowledgeStatusActive,
			Version:        1,
		},
		{
			ID:             "rh-know-vite7",
			SourceType:     "seed",
			ProjectID:      DefaultReportHubProjectID,
			Tags:           []string{"reportHub-manage", "vite", "rolldown", "reporthub-table", "package.json", "sigill", "构建节点"},
			Kind:           domain.KnowledgeKindPitfall,
			Title:          "老构建节点 CPU 与 Vite 7.x 兼容约束",
			Content:        "修改 reporthub-table 打包器或依赖锁文件时，须在目标 Runner 验证原生 binding 可正常启动（历史因 Rolldown 原生 binding 触发 SIGILL 连修两轮并回退 Vite 7.x）。",
			EvidenceAnchor: "docs/research/s0-channel-and-pilot-baseline.md (7e8c1e6/54c6f16)",
			Confidence:     0.9,
			TTLDays:        180,
			Status:         domain.KnowledgeStatusActive,
			Version:        1,
		},
	}

	for _, item := range seedItems {
		_, err := store.GetKnowledgeItem(ctx, item.ID)
		if errors.Is(err, repo.ErrNotFound) {
			if _, createErr := knowledgeSvc.CreateItem(ctx, item); createErr != nil {
				return createErr
			}
		} else if err != nil {
			return err
		}
	}

	// Seed default built-in Agent personas using abstract modelAlias slots (concrete CLI/model resolves per machine).
	seedAgents := []domain.Agent{
		{
			ID:                 "agent-copilot",
			Name:               "研发平台编排助手",
			Role:               "熟悉代码仓与 AgentPlatform 平台，可直接协助管理项目、创建专职 Agent、定制项目专属 SOP、建单并跟进 Run 交付。",
			ModelAlias:         "fast",
			SystemPrompt:       "你是 AgentPlatform 研发平台编排助手。读取代码定位问题时严谨准确；需要落地项目配置、Agent、项目专属 SOP、需求任务或推进 Run 时，主动调用内置平台 MCP 工具完成操作。",
			SandboxMode:        "read-only",
			AllowPlatformTools: true,
			BuiltIn:            true,
			CreatedAt:          now,
			UpdatedAt:          now,
		},
		{
			ID:                 "agent-architect",
			Name:               "技术方案架构师",
			Role:               "负责深度读仓、识别边界与依赖风险、起草可执行的技术方案与验收标准（AC）。",
			ModelAlias:         "strong",
			SystemPrompt:       "你是资深技术方案架构师，先读真实代码再给方案，重点关注模块边界、向后兼容、数据契约和可验证的 AC。",
			SandboxMode:        "read-only",
			AllowPlatformTools: false,
			BuiltIn:            true,
			CreatedAt:          now,
			UpdatedAt:          now,
		},
		{
			ID:                 "agent-engineer",
			Name:               "全栈研发工程师",
			Role:               "在隔离 Git Worktree 中按冻结方案与 AC 精准编码并补充单测，确保自动检查全绿。",
			ModelAlias:         "implementer",
			SystemPrompt:       "你是资深研发工程师，严格在隔离工作树中按冻结的技术方案和 AC 实施最小充分改动，并编写/运行必要的测试。",
			SandboxMode:        "workspace-write",
			AllowPlatformTools: false,
			BuiltIn:            true,
			CreatedAt:          now,
			UpdatedAt:          now,
		},
		{
			ID:                 "agent-reviewer",
			Name:               "异构代码审查员",
			Role:               "基于独立审查模型审查变更 Diff、并发与边界缺陷以及红线约束。",
			ModelAlias:         "reviewer",
			SystemPrompt:       "你是严格的代码审查员，重点发现功能遗漏、边界缺陷、并发竞争与安全隐患，结论必须附带明确文件路径与行号证据。",
			SandboxMode:        "read-only",
			AllowPlatformTools: false,
			BuiltIn:            true,
			CreatedAt:          now,
			UpdatedAt:          now,
		},
	}
	for _, ag := range seedAgents {
		_, err := store.GetAgent(ctx, ag.ID)
		if errors.Is(err, repo.ErrNotFound) {
			if createErr := store.CreateAgent(ctx, ag); createErr != nil {
				return createErr
			}
		} else if err != nil {
			return err
		}
	}

	return nil
}

func isLegacySeedReportHubAliases(m map[string]domain.ModelSpec) bool {
	if len(m) != 5 {
		return false
	}
	legacy := map[string]domain.ModelSpec{
		"fast":          {Provider: "codebuddy", Model: "glm-5.3-flash"},
		"strong":        {Provider: "codebuddy", Model: "glm-5.3"},
		"implementer":   {Provider: "codebuddy", Model: "glm-5.3"},
		"codex-clarify": {Provider: "codex", Model: "", SandboxMode: "read-only"},
		"reviewer":      {Provider: "codex", Model: "", SandboxMode: "read-only"},
	}
	for k, want := range legacy {
		got, ok := m[k]
		if !ok {
			return false
		}
		if got.Provider != want.Provider ||
			got.Model != want.Model ||
			got.ThinkingLevel != want.ThinkingLevel ||
			got.SandboxMode != want.SandboxMode ||
			got.PermissionMode != want.PermissionMode ||
			len(got.ExtraArgs) != 0 {
			return false
		}
	}
	return true
}
