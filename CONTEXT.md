# 核心术语（CONTEXT）

本文件仅维护会直接映射到代码结构、数据库表与 API 的核心领域术语。

- **Project（项目）**：绑定默认本机仓库路径（或 Git 远端）、默认流程模板、默认模型别名配置、Checker Profile 与项目知识目录的顶层单元，使需求方发起任务时无需填写技术参数。
- **Task（任务 / 需求）**：一项研发工作的唯一业务归属，承载标题、业务现象/需求描述、带自增版本号（`agreementVersion`）的冻结工作约定（Work Agreement / AC）、外部来源引用（可选）、交付回执、验收决定，以及轻量的提出/可验/验收时刻与断点记录。
- **WorkflowTemplate（流程模板）**：可编辑的轻量阶段定义（支持默认标准交付模板、轻量 2 步修复模板或自定义步骤），声明步骤顺序、条件分支、交接对象（`human` / `agent` / `sop` / `parallel`）及前进/打回目标。
- **Run（执行实例）**：某条 Task 针对特定流程模板的一次受管执行记录，冻结本次使用的流程定义、目标工作目录（本机目录或 `git worktree`）、模型配置与执行用途（`purpose`：`production` / `distill` / `evaluation` / `benchmark`，防止治理任务串入生产会话或成本统计）。
- **NodeActivation（节点激活）**：流程进入某个节点的一次逻辑轮次。返工或替换上游输入时产生新激活；同一次激活内允许多次技术尝试。
- **NodeAttempt（节点尝试）**：某次节点激活下的一次具体执行记录，固定本次使用的 `(agreementVersion, headCommit)`、模型别名/具体模型、Prompt/参数覆盖、CLI Session ID、流式日志、产物、Gate 裁决与状态（`pending / running / waiting_human / succeeded / failed / skipped`）。支持单节点独立重试（保留历史；当口径或代码版本前进时，旧结果自动标记为 `stale`）。
- **Worktree / Workspace（工作目录）**：Task 或并行分支实际读写代码的本机目录——直接绑定用户本机已有代码目录或由其派生的 `git worktree`，开发者随时可用本地 IDE 打开检查与手改。
- **ModelAlias（模型别名）**：类似 `aliases.yaml` 的模型抽象层（如 `strong`、`fast`、`reviewer`），映射到具体 CLI Provider（`codebuddy` / `codex`）与模型名，支持项目默认与节点级临时覆盖。
- **Gate（内置门禁 / Built-in Gate MCP）**：由内核内嵌的 MCP 校验工具，要求 Agent 提交结构化裁决（如 `pass / rework / fail`、待确认问题 JSON、Review 阻塞项清单）；若模型漏调 Gate，内核在原 CLI Session 自动续跑追讨。
- **HumanGate / DecisionCard（人工决策卡）**：节点暂停等待人拍板的结构化交互（选择题 + 开放题），人提交决定后立即唤醒流程并固化到 Task 工作约定（变更口径时递增 `agreementVersion`）。
- **CheckerProfile（确定性检查配置）**：每个代码仓自闭环声明的机器检查集合（编译、单测、Lint、增量 diff 静态红线），由引擎自动执行并采集真实退出码与报告。
- **DeliveryReceipt（结构化交付回执）**：绑定具体 `(agreementVersion, headCommit)` 与可验版本/体验入口的不可变交付摘要，汇总真实检查结果、变更范围、安全红线核对、逐条 AC 覆盖与“发现但不碰”清单；若工作约定或代码版本更新，旧回执仍可查阅但标记为 `stale`，不得替代最新验收依据。
- **AcceptanceDecision（业务验收决定）**：验收人对照可体验版本与当前 `agreementVersion` 的 AC 列表，在同一 Task 上作出的明确「通过」或「带理由退回」决定；退回理由自动带入返工。
- **KnowledgeItem（知识条目）**：按「主题 Topic（人工维护边界）+ 结论 Claim（强注入与局部失效边界）+ 证据锚点 Evidence（原 Task/Run/提交/文档修订）」组织的可复用团队知识，携带适用范围（项目/仓库/标签）、显式治理状态（`active / suspect / stale / retired`，不用单一置信度浮点数掩盖事实维度）与 TTL 有效期；原始项目文档（如 PRD）可直接引用，不强制转化为 KnowledgeItem。
- **ContextReceipt（上下文注入回执）**：按具体 **`NodeAttempt`** 记录节点执行前内核**前置强注入**了哪些 KnowledgeItem 版本与修订（重试不覆盖历史尝试记录），供追溯与 `knowledge_feedback`（过期/冲突降权）使用。
- **Adapter（外部适配器）**：隔离外部系统对接的可插拔接口（`TrackerAdapter` 对接 Multica / GitLab / GitHub；`DocSourceAdapter` 对接飞书 / 本地 Markdown），严禁外部 CLI 细节渗入核心领域。
