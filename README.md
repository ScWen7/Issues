# AgentPlatform · 团队 AI 研发能力平台

AgentPlatform 是一个面向研发团队的 **本地优先、可平滑演进为团队协作平台** 的 AI 研发交付与知识沉淀系统。

核心目标：**以任务为主线，把团队知识、确定性工程门禁（Harness）和多宿主本地 Agent 执行串成闭环**——开工前主动带入团队经验，过程中流式可见且单步可控，交付前由机器检查和异构审查锁住下限，终点落到验收人针对可体验版本的「通过 / 退回」，并把每次踩坑反哺给下一轮研发。

## 技术栈与复用原则

- **单二进制内核**：Go（HTTP/SSE 服务 + CLI + 内置 Gate MCP）+ React / TypeScript / Vite（`go:embed` 嵌入）。
- **持久化**：仓储接口抽象，单机阶段用纯 Go SQLite（零依赖单文件），团队阶段平滑切 PostgreSQL。
- **直接复用成熟代码，不重造轮子也不堆桥接层**：
  - 本地多 CLI 执行层直接复用 `multica/server/pkg/agent`（27+ 本地 CLI、零宿主机配置污染、MCP 注入与会话续跑，限内部自用）；
  - 机器检查直接复用各代码仓已有单测/构建/Lint，仅补齐增量 `git diff` 静态红线；
  - 外部工单/文档通过可插拔适配器隔离，核心系统可完全独立运行，长期不依赖外部 CLI 桥接。

## 生效设计文档（仅 3 份核心基线）

1. [01 · 北极星：产品目标、双飞轮与工程底线](docs/architecture/01-product-and-invariants.md)
2. [02 · 系统架构与代码复用蓝图](docs/architecture/02-system-architecture.md)
3. [03 · 实现计划（从可实际体验的进度出发）](docs/architecture/03-roadmap.md)

辅助参考：
- [核心术语表](CONTEXT.md) · [开发规范](AGENTS.md)
- 实证与避坑：[试点项目盘点（ReportHub）](docs/research/s0-channel-and-pilot-baseline.md) · [上游底座实测与实践吸收](docs/research/upstream-runtime-and-e2e-findings.md) · [78 份历史调研实证精华（编码按需查）](docs/research/empirical-evidence-digest.md)
- 历史归档：[docs/archive/](docs/archive/README.md)（仅供查阅历史脉络，不再约束当前实现）
