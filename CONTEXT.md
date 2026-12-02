# 核心术语（CONTEXT）

本文件仅维护会直接映射到代码结构、数据库表与 API 的核心领域术语。

- **Project（项目）**：绑定默认本机仓库路径（或 Git 远端）、默认研发流程（`DefaultWorkflowID`）、各阶段自定义 SOP 覆写、默认模型别名配置与项目知识目录的顶层单元，使需求方发起任务时无需填写技术参数。
- **Task（任务 / 需求）**：一项研发工作的唯一业务归属，承载标题、业务现象/需求描述、带自增版本号（`agreementVersion`）的冻结工作约定（Work Agreement / AC）、外部来源引用（可选）、交付回执、验收决定，以及轻量的提出/可验/验收时刻与断点记录（提出、可验、验收三个时刻用于计算两段耗时；断点记录用于统计返工、审查放行和人工接手等事件）。
- **User / RunnerToken / Runner（成员与执行机）**：平台账号（`User`）采用用户名/PBKDF2 密码与 14 天 HttpOnly 会话（`UserSession`）；已登录成员可在个人设置页签发或撤销属于自己的 `RunnerToken`，并通过同二进制 `agentplatform runner` 将本机仓库映射与 CLI 能力长轮询注册到中心 `runner.Hub`（`Run.runnerId` 指明远端执行机，空值表示使用中心本机工作区）。
- **DeliveryFlow（研发流程，L1）**：平台级强制四阶段宏观交付链（`clarify（需求澄清）→ plan（技术方案）→ implement（开发实现）→ accept（人工验收）`，外加「验收后蒸馏」开关）；所有新交付 Run 必须依次走完四阶段，**需求澄清与技术方案均不可跳过**；只管宏观阶段顺序、人工拍板契约、交付回执与跨阶段打回，不承载阶段内部 Prompt、模型或检查命令。（上线前遗留的旧流程历史 Run 保持只读可读与按冻结快照优雅收尾；存储与兼容层仍通过 `WorkflowTemplate` 兼容映射）
- **StageSOP / 开发模板（阶段内部 SOP，L2）**：绑定在 `(projectId, stageKey, sopKey)` 上的阶段作业规范（`projectId == ""` 为平台默认，项目可按需覆写；`accept` 人工验收阶段不允许配置 SOP）。其中 `implement`（开发实现）支持配置多个**开发模板**（如 `default`、前端模板、后端模板等，可声明 `whenToUse` 适用场景与默认 `targetRepo` 目标仓库）以及可选的项目级终检门禁（`_final_gate`）。每个模板由若干 `StepSpec`（`agent` / `check` / `review`）组成。
- **ExecutionPlan / 分工计划（L2 动态编排计划）**：`plan`（技术方案）阶段 Agent 只读源码并参考项目「开发模板目录」后产出的声明式 JSON DAG 计划（可经人工确认前轻调并原子冻结），决定 `implement` 阶段拆分为哪些**工作包（PlanNode）**以及执行拓扑。支持单工作包或高级编排原语：`needs`（显式依赖）、`checkpoint`（人工检查点）、`when`（条件触发表达式）、`continueOnFailure`（失败不阻塞下游）、`forEach`（列表展开与子依赖 DAG）、有界 `loop`（可控上限返工循环）以及项目终检门禁 `_final_gate`。
- **PlanNode / 工作包（执行明细）**：`ExecutionPlan` 实例化在某次 `implement` `StageActivation` 下的一个具体执行单元（落于 `stage_plan_nodes` 表），承载独立的 `nodeKey`、`sopKey`、`repoKey`、`objective`、关联 `acIds`、依赖条件、循环轮次与结构化输出；同一任务下不同工作包共享同名步骤（如 `check`）时按 `(activationId, planNodeId, stepKey)` 严格隔离，互不串台。
- **Run（执行实例，L1）**：某条 Task 针对特定研发流程的一次受管执行记录，冻结本次使用的研发流程快照、各仓库独立工作目录（本机目录或 per-repo `git worktree` 清单 `RepoWorkspaces`）与模型覆写配置，并按两层状态聚合返回结构化进度（`RunProgress`）。
- **StageActivation（阶段激活，L1）**：流程进入或跨阶段返工某个宏观阶段的一轮激活，**在每次阶段激活（或批准 `plan` 转入 `implement`）时冻结本轮命中的 `StageSOP` / `ExecutionPlan` 与多开发模板快照**，确保不因后续修改项目配置而静默篡改执行口径。跨阶段返工开启新轮（`round+1`），同轮内单工作包或单步重试不升轮次。（物理复用 `NodeActivation` 表）
- **StepAttempt（步骤尝试，L2）**：某次阶段激活下（若有工作包则进一步归属于具体 `planNodeId`）某一个 SOP 步骤的一次具体执行记录，固定 `(stageKey, planNodeId, stepKey, stepKind)` 与 `(agreementVersion, headCommit)`、模型别名/具体模型、Prompt/参数覆盖、CLI Session ID、流式日志、产物、Gate 裁决与状态（`pending / running / waiting_human / blocked / succeeded / failed / skipped`）。支持单工作包/单步独立重试或下游级联标灰（`stale`），保留无关兄弟工作包成果。
- **Worktree / Workspace（工作目录）**：Task 或并行分支实际读写代码的本机目录——直接绑定用户本机已有代码目录或由其派生的 `git worktree`，开发者随时可用本地 IDE 打开检查与手改。
- **AgentBackend（可插拔执行宿主）**：底层统一受控执行契约，由 `LocalCLIBackend`（Stream-JSON / Codex App-Server / ACP v1）驱动本机 CLI，或由 `HTTPLLMBackend`（`http-llm`）调用兼容 Chat Completions 的服务；远端经由 `agentplatform runner` 长轮询调度。
- **ModelAlias（模型别名）**：类似 `aliases.yaml` 的模型抽象层（如 `strong`、`fast`、`reviewer`），映射到具体 CLI Provider（如 `codebuddy` / `codex` / `claude` / `qoder` / `cursor` / `http-llm` 等）与模型名，支持项目默认与节点级临时覆盖。
- **Gate（内置门禁 / Built-in Gate MCP）**：由内核内嵌的 MCP 校验工具，要求 Agent 提交结构化裁决（如 `pass / rework / fail`、待确认问题 JSON、Review 阻塞项清单）；若模型漏调 Gate，内核在原 CLI Session 自动续跑追讨。本机 CLI 通过内置 MCP 提交，`http-llm` 在进程内调用同一个 `GateMCPServer`，同一内置 MCP 同时提供知识自主检索、展开和标记工具（`search_knowledge` / `read_knowledge` / `flag_knowledge`）。
- **CheckerReport（检查回执）**：记录 SOP 检查命令的退出码、输出和工作区变更；仅采集快照时没有命令结果，历史回执里的 `profileId`、`diffFindings` 和人工确认项继续只读可读。
- **HumanGate / DecisionCard（人工决策卡）**：节点暂停等待人拍板的结构化交互（选择题 + 开放题），人提交决定后立即唤醒流程并固化到 Task 工作约定（变更口径时递增 `agreementVersion`）。
- **DeliveryReceipt（结构化交付回执）**：绑定具体 `(agreementVersion, headCommit)` 与可验版本/体验入口的不可变交付摘要，在开发实现阶段的 SOP 全部必需步骤完成后由 L1 统一汇总并发布（含真实变更范围、阶段内检查/审查结果与逐条 AC 覆盖）；工作约定升级或参与仓库的文件内容树变化时，旧回执标记为 `stale`。原样提交已验证的内容可沿用普通检查证据，显式绑定提交号的检查（`bindToCommit`）须在新提交上重跑。
- **AcceptanceDecision（业务验收决定）**：验收人对照可体验版本与当前 `agreementVersion` 的 AC 列表，在同一 Task 上作出的明确「通过」或「带理由退回」决定；退回理由自动带入返工。
- **KnowledgeItem（知识条目）** 保存团队共享或项目专属的经验，分为产品知识、解决方案、技术相关、工程约定、踩坑经验和参考资料。条目记录来源证据、版本和有效期，状态为待采纳、生效中、待复核、已停用或已拒绝。生效条目可由人显式提升为 Harness Rule 草稿。
- **ContextReceipt（知识使用回执）** 按步骤尝试记录 Agent 通过 MCP 发起的检索词与命中数、展开的条目与版本、标记待复核的条目与原因。历史回执保留旧版注入记录。
- **Adapter（外部适配器）**：隔离外部系统对接的可插拔接口（`TrackerAdapter` 对接 GitHub / GitLab 工单与 Webhook 回执；`DocSourceAdapter` 对接本地 Markdown 文档；以及仅作人工接手辅助的只读上下文 MCP `context-mcp`），严禁外部 CLI 细节或外部桌面壳逻辑渗入核心领域，也不替代平台主 Workflow 编排。
