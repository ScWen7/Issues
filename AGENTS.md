# AGENTS.md

本文件面向在 `AgentPlatform` 仓库内工作的 AI Agent 与人类贡献者。

## 1. 权威设计入口（防跑偏规则）

当前仓库**仅以下文档为生效基线**，严禁以 `docs/archive/` 中的历史约束（如旧版 `VS0–VS5`、`D5–D11`、`E0–E4`、“禁止自建执行内核 / 一切 Run 归 Multica”等）推导或限制当前实现：

- [README.md](README.md)：项目总览与目录入口
- [CONTEXT.md](CONTEXT.md)：代码级核心术语
- [docs/architecture/01-product-and-invariants.md](docs/architecture/01-product-and-invariants.md)：产品定位、双飞轮与不可动摇的工程不变量
- [docs/architecture/02-system-architecture.md](docs/architecture/02-system-architecture.md)：长期可演进的系统架构、技术栈与模块边界
- [docs/architecture/03-roadmap.md](docs/architecture/03-roadmap.md)：统一里程碑路线（`M0 → M1 → M2 → M3`）与当前 M1 验收标准

`docs/research/` 仅保留当前在用的实证基线（试点项目盘点、上游实测结论、以及从历史 78 份归档调研中浓缩出的 [empirical-evidence-digest.md](docs/research/empirical-evidence-digest.md) 工程避坑清单），用于支撑设计决策与规避已知反例，不替代上述 3 份架构契约。

## 2. 长期技术栈与工程纪律

绝不为早期验证编写“后期必须推翻重写”的一次性玩具架构；所有代码按长期可演进底座组织：

- **核心后端与编排执行引擎**：Go（单进程启动、单二进制分发、内置 Gate MCP 与流式事件总线）。
- **持久化存储**：领域仓储接口抽象（`internal/repo`），默认 SQLite（零依赖单文件），保持 SQL 与模型可平滑切换 PostgreSQL。
- **前端工作台**：React + TypeScript + Vite（`web/`），开发期独立热更新，构建期通过 `go:embed` 嵌入 Go 单二进制。
- **领域隔离**：核心领域逻辑放在 `internal/domain`、`internal/workflow`、`internal/runtime`、`internal/knowledge`、`internal/repo`，HTTP/SSE 入口放在 `internal/httpapi`，外部工具集成全部隔离在 `internal/adapter/`。
- **外部系统去强耦合**：AgentPlatform 自身拥有原生 Task / Workflow / Run / Knowledge 领域；Multica CLI、飞书 CLI 等仅作为 `internal/adapter/` 下的**可选可插拔适配器**（例如 M1 快速验证期临时回写），严禁将其 CLI 协议或私有数据结构渗入核心领域与数据库模型。
- **底层执行层复用**：`internal/runtime` 通过极薄接口直接复用 `multica/server/pkg/agent`（27+ 本地 CLI 适配、零宿主机配置污染、MCP 注入与会话续跑），不从零重复手写各家 CLI 协议适配；组织内部自用遵循 Multica License（不对外提供托管 SaaS）。

## 3. 验证与变更规则

- 写代码前先对齐目标模块边界与接口契约，优先按垂直切片交付可运行、可观测的功能。
- 不做形式化文档仪式（已移除 `check_design_links.py` 等文档强检脚本）；质量验证以真实的 `go test ./...`、前端构建/测试和端到端实测为准。
- 不向仓库提交任何密钥、Token、个人账号或私有内网敏感数据。
