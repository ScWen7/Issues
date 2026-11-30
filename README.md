# AgentPlatform · 团队 AI 研发能力平台

AgentPlatform 是一个面向研发团队的 **本地优先、可平滑演进为团队协作平台** 的 AI 研发交付与知识沉淀系统。

核心目标：**以任务为主线，把团队知识、确定性工程门禁（Harness）和多宿主本地 Agent 执行串成闭环**——过程中让 Agent 自主按需检索团队经验并留痕，流式可见且单步可控，交付前由机器检查和异构审查锁住下限，终点落到验收人针对可体验版本的「通过 / 退回」，并把每次踩坑反哺给下一轮研发。

## 技术栈与复用原则

- **单二进制内核**：Go（唯一核心事实源：HTTP/SSE 服务 + CLI + 内置 Gate/Knowledge/Copilot MCP）+ React / TypeScript / Vite 浏览器工作台（`go:embed` 嵌入，全员统一零安装主入口）。
- 核心数据存储在 PostgreSQL。默认连接本机的 `agentplatform` 库，可用 `AGENTPLATFORM_DATABASE_URL` 或 `--dsn` 指定连接。首次启动会创建缺失的数据库、安装 `pg_trgm` 并建表。Multica 插件的独立 ledger 继续使用 SQLite。
- 导入现有数据可执行 `agentplatform migrate-from-sqlite --sqlite .tmp/agentplatform-native.db`。建议首次启动新版服务前完成导入。
- 运行 `go test ./...` 需要本地 PostgreSQL。默认测试库为 `agentplatform_test`，可通过 `AGENTPLATFORM_TEST_DATABASE_URL` 指定。每个测试使用独立 schema。
- **可插拔与极简复用原则**：
  - 执行宿主统一抽象为 `AgentBackend`：当前由自研 `LocalCLIBackend`（Stream-JSON / Codex App-Server / ACP v1）原生驱动 20+ 本地 CLI（零外部 runtime 模块依赖）；团队期优先平级扩展同二进制极轻 `agentplatform runner`（内网零公共 API Key 预算起步）与 `HTTP LLM API Backend` / Docker 执行池；外部开发工具与桌面壳仅通过开放契约零侵入接入；
  - 检查步骤收口为项目 SOP 中的可选配置节点，不强加独立 `checker.yaml` 或内置硬编码规则；
  - 外部工单/文档通过可插拔适配器隔离，核心系统可完全独立运行，长期不依赖外部 CLI 桥接。

## 生效设计文档（仅 3 份核心基线）

1. [01 · 北极星：产品目标、双飞轮与工程底线](docs/architecture/01-product-and-invariants.md)
2. [02 · 系统架构与代码复用蓝图](docs/architecture/02-system-architecture.md)
3. [03 · 实现计划（从可实际体验的进度出发）](docs/architecture/03-roadmap.md)

辅助参考：
- [核心术语表](CONTEXT.md) · [开发规范](AGENTS.md)
- 实证与避坑：[试点项目盘点（ReportHub）](docs/research/s0-channel-and-pilot-baseline.md) · [上游底座实测与实践吸收](docs/research/upstream-runtime-and-e2e-findings.md) · [78 份历史调研实证精华（编码按需查）](docs/research/empirical-evidence-digest.md)
- 历史归档：[docs/archive/](docs/archive/README.md)（仅供查阅历史脉络，不再约束当前实现）
