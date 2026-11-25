# 核心术语（CONTEXT）

本文件仅维护会直接映射到代码结构、数据库表与 API 的核心领域术语。

- **Project（项目）**：绑定一个或多个本机仓库路径（或 Git 远端）、默认模型别名配置、Checker Profile 与项目知识目录的顶层单元。
- **Task（任务 / 需求）**：一项研发工作的唯一业务归属，承载标题、需求描述、冻结的工作约定（Work Agreement / AC）、外部来源引用（可选）、当前阶段、交付回执与验收结论。
- **WorkflowTemplate（流程模板）**：可编辑的轻量阶段定义（支持默认 5 步标准交付模板、轻量 2 步修复模板或自定义步骤），声明步骤顺序、条件分支、交接对象（`human` / `agent` / `sop` / `parallel`）及前进/打回目标。
- **Run（执行实例）**：某条 Task 针对特定流程模板的一次受管执行记录，冻结本次使用的流程定义、目标工作目录（本机目录或 `git worktree`）与模型配置。
- **NodeActivation（节点激活）**：流程进入某个节点的一次逻辑轮次。返工或替换上游输入时产生新激活；同一次激活内允许多次技术尝试。
- **NodeAttempt（节点尝试）**：某次节点激活下的一次具体执行记录，固定本次使用的模型别名/具体模型、Prompt/参数覆盖、CLI Session ID、流式日志、产物、Gate 裁决与状态（`pending / running / waiting_human / succeeded / failed / skipped`）。支持单节点独立重试（不强制清空下游）。
- **Worktree / Workspace（工作目录）**：Task 或并行分支实际读写代码的本机目录——直接绑定用户本机已有代码目录或由其派生的 `git worktree`，开发者随时可用本地 IDE 打开检查与手改。
- **ModelAlias（模型别名）**：类似 `aliases.yaml` 的模型抽象层（如 `strong`、`fast`、`reviewer`），映射到具体 CLI Provider（`codebuddy` / `codex`）与模型名，支持项目默认与节点级临时覆盖。
- **Gate（内置门禁 / Built-in Gate MCP）**：由内核内嵌的 MCP 校验工具，要求 Agent 提交结构化裁决（如 `pass / rework / fail`、待确认问题 JSON、Review 阻塞项清单）；若模型漏调 Gate，内核在原 CLI Session 自动续跑追讨。
- **HumanGate / DecisionCard（人工决策卡）**：节点暂停等待人拍板的结构化交互（选择题 + 开放题），人提交决定后立即唤醒流程并固化到 Task 工作约定。
- **CheckerProfile（确定性检查配置）**：每个代码仓自闭环声明的机器检查集合（编译、单测、Lint、增量 diff 静态红线），由引擎自动执行并采集真实退出码与报告。
- **DeliveryReceipt（结构化交付回执）**：由真实检查结果、变更范围、安全红线核对、AC 覆盖与“发现但不碰”清单自动汇总的不可变交付摘要，供人做意图级 Review 与验收。
- **KnowledgeItem（知识条目）**：带适用范围（项目/仓库/标签）、证据锚点（原 Task/Run/提交）、置信度与 TTL 有效期的可复用团队知识（架构约束、避坑记录、方案模板、PRD 模板）。
- **ContextReceipt（上下文注入回执）**：记录某次节点执行前由内核**前置强注入**了哪些 KnowledgeItem 版本，供追溯与 `knowledge_feedback`（过期/冲突降权）使用。
- **Adapter（外部适配器）**：隔离外部系统对接的可插拔接口（`TrackerAdapter` 对接 Multica / GitLab / GitHub；`DocSourceAdapter` 对接飞书 / 本地 Markdown），严禁外部 CLI 细节渗入核心领域。
