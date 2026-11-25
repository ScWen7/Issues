# AGENTS.md

本文件面向在 `AgentPlatform` 仓库内工作的 AI Agent 与人类贡献者。

## 1. 权威设计入口（仅 3 份，保持清晰不跑偏）

当前仓库**仅以下文档为生效基线**，严禁以 `docs/archive/` 中的历史约束（旧版 `VS0–VS5`、`D5–D11`、`E0–E4` 等）推导或复杂化当前实现：

- [README.md](README.md)：项目总览与入口
- [CONTEXT.md](CONTEXT.md)：代码级核心术语（保持大白话）
- [docs/architecture/01-product-and-invariants.md](docs/architecture/01-product-and-invariants.md)：北极星目标、双飞轮与 6 条底线
- [docs/architecture/02-system-architecture.md](docs/architecture/02-system-architecture.md)：系统架构与代码复用蓝图
- [docs/architecture/03-roadmap.md](docs/architecture/03-roadmap.md)：按「用户可实际体验进度」拆解的 Step 1 → Step 5 实现计划

`docs/research/` 存放实证基线与底层避坑备忘（ReportHub 盘点、上游实测、[empirical-evidence-digest.md](docs/research/empirical-evidence-digest.md)），编码遇到具体细节时按需查阅，不要把边缘细节反灌进顶层设计。

## 2. 核心工程原则

1. **体验优先、小步闭环**：严格按 [03-roadmap.md](docs/architecture/03-roadmap.md) 的可体验步骤推进（先让用户能打开页面跑通真实 CLI 澄清与拍板，再跑通完整交付验收，再转知识飞轮），严禁一口气堆大量未经体验验证的功能导致返工。
2. **优先直接复用代码与既有机制**：
   - 本地多 CLI 运行时直接复用 `multica/server/pkg/agent`（Go 模块依赖，非外部 CLI 桥接；内部自用遵循 Multica License）；
   - Git worktree、确定性检查尽量复用成熟代码/模式与各仓库既有单测和 CI，不从零重复造轮子；
   - 外部工单/文档系统隔离在 `internal/adapter/`，不把外部 CLI 协议渗入核心领域，也不层层叠加桥接层。
3. **长期可演进的极简单二进制**：Go（`cmd/agentplatform` + `internal/{domain,repo,workflow,runtime,checker,knowledge,adapter,httpapi}`）+ SQLite（仓储接口预留 PostgreSQL）+ React/TypeScript/Vite（`web/` 经 `go:embed` 嵌入）。

## 3. 验证与变更规则

- 不做形式化文档仪式（已移除 `check_design_links.py`）；以真实的 `go test ./...`、前端构建和本地真机体验为准。
- 不向仓库提交任何密钥、Token、个人账号或私有内网敏感数据。
