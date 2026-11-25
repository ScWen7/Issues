package bootstrap

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/knowledge"
	"github.com/ScWen7/AgentPlatform/internal/repo"
)

const (
	DefaultReportHubProjectID = "reporthub"
	DefaultReportHubRepoPath  = "/Users/scwen/ReportExcel"
)

// EnsureDefaults idempotently seeds the ready-to-use ReportHub pilot project
// (with default repo path, local codebuddy/codex aliases, and S0 empirical pitfall knowledge)
// so users can open the browser and try Step 1 immediately after `agentplatform serve`.
func EnsureDefaults(ctx context.Context, store repo.Store, knowledgeSvc *knowledge.Service) error {
	now := time.Now().UTC()

	repoPath := DefaultReportHubRepoPath
	if _, err := os.Stat(repoPath); err != nil {
		// Fall back to current working directory on hosts without /Users/scwen/ReportExcel.
		if cwd, cwdErr := os.Getwd(); cwdErr == nil {
			repoPath = cwd
		}
	}

	_, err := store.GetProject(ctx, DefaultReportHubProjectID)
	if errors.Is(err, repo.ErrNotFound) {
		proj := domain.Project{
			ID:                DefaultReportHubProjectID,
			Name:              "ReportHub",
			Description:       "ReportHub 试点多仓项目（默认继承仓库、标准交付模板、本机 codebuddy/codex 别名与首批避坑知识）",
			RepoPath:          repoPath,
			DefaultWorkflowID: domain.TemplateIDStandardDelivery,
			DefaultModelAlias: "fast",
			ModelAliases: map[string]domain.ModelSpec{
				"fast": {
					Provider: "codebuddy",
					Model:    "glm-5.3-flash",
				},
				"strong": {
					Provider: "codebuddy",
					Model:    "glm-5.3",
				},
				"implementer": {
					Provider: "codebuddy",
					Model:    "glm-5.3",
				},
				"codex-clarify": {
					Provider:    "codex",
					Model:       "",
					SandboxMode: "read-only",
				},
				"reviewer": {
					Provider:    "codex",
					Model:       "",
					SandboxMode: "read-only",
				},
			},
			CheckerProfileRef: "reporthub-default",
			CreatedAt:         now,
			UpdatedAt:         now,
		}
		if err := store.CreateProject(ctx, proj); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}

	// Seed empirical ReportHub pitfall knowledge from docs/research/s0-channel-and-pilot-baseline.md.
	seedItems := []domain.KnowledgeItem{
		{
			ID:             "rh-know-upstream-sample",
			ProjectID:      DefaultReportHubProjectID,
			Repo:           "",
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
			ProjectID:      DefaultReportHubProjectID,
			Repo:           "reportHub-api",
			Tags:           []string{"cors", "跨域", "nginx", "CorsConfig", "网关"},
			Kind:           domain.KnowledgeKindArchitecture,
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
			ProjectID:      DefaultReportHubProjectID,
			Repo:           "reportHub-manage",
			Tags:           []string{"wasm", "mime", "application/wasm", "nginx"},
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
			ProjectID:      DefaultReportHubProjectID,
			Repo:           "reportHub-manage",
			Tags:           []string{"vite", "rolldown", "reporthub-table", "package.json", "sigill", "构建节点"},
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

	return nil
}
