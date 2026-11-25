# AgentPlatform · 团队 AI 研发能力平台

AgentPlatform 是一个面向研发团队的 **本地优先、可平滑演进为团队协作平台** 的 AI 研发交付与知识沉淀系统。

核心理念：**以任务为主线、以确定性工程门禁（Harness）锁住交付下限、以知识飞轮实现越用越懂团队与仓库**，让 AI 真正串联“需求澄清 → 方案拍板 → 手术刀编码与自检 → 异构交叉审查 → 知识蒸馏复用”的完整研发闭环。

## 技术栈（长期可演进，单二进制交付）

- **后端与执行编排内核**：Go（单进程服务 + CLI + 内置 Gate MCP + 流式 SSE/WebSocket）
- **数据存储**：SQLite（首期零依赖单文件，通过仓储接口可平滑切换 PostgreSQL）
- **前端工作台**：React + TypeScript + Vite（发布期通过 `go:embed` 嵌入 Go 单二进制）
- **本地 Agent 执行**：直连本机 `codebuddy` / `codex` CLI（零宿主机配置污染、不强制 Docker 与隐藏克隆）
- **外部集成**：可插拔适配器（`TrackerAdapter` / `DocSourceAdapter`），初期可选桥接 Multica / 飞书，长期不依赖外部 CLI

## 生效设计文档（仅 3 份核心基线）

1. [产品定位与工程不变量](docs/architecture/01-product-and-invariants.md)：目标、双飞轮与 7 条架构不变量
2. [系统架构与模块蓝图](docs/architecture/02-system-architecture.md)：长期可演进的 Go + SQLite/PG + React/TS 架构、工作流引擎、运行时、知识飞轮与适配器边界
3. [里程碑路线与当前 M1 目标](docs/architecture/03-roadmap.md)：统一里程碑 `M0 → M1 → M2 → M3` 及 ReportHub 首次真实测验标准

辅助材料：
- [核心术语表](CONTEXT.md) · [开发规范](AGENTS.md)
- 当前在用实证：[试点项目只读基线（ReportHub）](docs/research/s0-channel-and-pilot-baseline.md) · [上游底座实测与端到端实践吸收](docs/research/upstream-runtime-and-e2e-findings.md) · [历史 78 份深度调研实证精华（工程避坑）](docs/research/empirical-evidence-digest.md)
- 历史演进归档：[docs/archive/](docs/archive/README.md)（仅供查阅历史脉络，不再约束当前实现）
