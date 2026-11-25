# 02 · 系统架构与长期模块蓝图

本架构面向长期演进设计：**M1 以单进程单二进制在开发者本机零负担跑通，M2 扩展条件分支与多 worktree 并行扇出，M3 平滑升级为 PostgreSQL 多人协作服务**——全程保持同一套 Go 核心领域与前后端代码结构，避免“首期写一次性玩具、后期推翻重写”。

## 1. 总体技术栈与分层

- **语言与交付形态**：Go（核心服务端 + CLI + 内置 Gate MCP + 流式 SSE/WebSocket）+ React / TypeScript / Vite（`web/`，构建产物经 `go:embed` 嵌入单个可执行文件）。
- **持久化策略**：`internal/repo` 面向接口编程，M1 默认使用 SQLite（单文件零运维，支持 WAL 并发），M3 通过新增 PostgreSQL 仓储实现平滑切换，不改核心业务层。
- **本地执行层**：`internal/runtime` 通过极薄的 `AgentBackend` 接口**直接复用 `multica/server/pkg/agent`**（已支持 `claude`、`codebuddy`、`codex`、`qoder`、`cursor`、`copilot`、`opencode`、`antigravity`、`traecli` 等 27+ 本地 CLI，天然具备零宿主机配置污染、临时 MCP 注入、流式消息、优雅停机、Token 用量与 `ResumeSessionID` 续跑；注意 Multica License 仅限组织内部自用，不对外售卖托管 SaaS）。

## 2. 目标代码目录结构

```text
AgentPlatform/
├── cmd/
│   └── agentplatform/        # 单二进制入口：serve（本地服务+Web）、run（CLI 启动）、gate-mcp（内置门禁 MCP 子命令）
├── internal/
│   ├── domain/               # 纯领域模型：Project, Task, WorkflowTemplate, Run, NodeActivation, NodeAttempt, KnowledgeItem, CheckerProfile
│   ├── repo/                 # 仓储接口 + sqlite 实现（预留 postgres 实现目录）
│   ├── workflow/             # 核心编排引擎：DAG 调度、单节点灵活重试、条件分支（含 skipped 收敛）、动态扇出接口、HumanGate 挂起唤醒
│   ├── runtime/              # 本地执行原语：ModelAlias 解析、薄包装复用 multica/server/pkg/agent（27+ CLI）、Built-in Gate MCP 托管、流式事件采集、worktree 管理
│   ├── checker/              # 分仓确定性检查执行器（编译/单测/Lint/增量 diff 红线）与结构化 DeliveryReceipt 汇总
│   ├── knowledge/            # 知识飞轮：前置强注入检索、ContextReceipt、交付后轻量蒸馏、TTL 与 knowledge_feedback 衰减
│   ├── adapter/              # 可插拔外部适配器（tracker/multica_cli 仅作 M1 可选桥接；后续可扩展标准 HTTP/Webhook/Git/飞书）
│   └── httpapi/              # REST API + SSE 流式推送 + 嵌入前端静态资源服务
├── web/                      # React + TypeScript + Vite 前端工作台
└── docs/
    ├── architecture/         # 3 份生效设计基线
    ├── research/             # 当前在用的实证基线
    └── archive/              # 历史设计与调研归档（不约束实现）
```

## 3. 核心编排引擎设计（从第一天规避 LoopForge / TeamAI 短板）

### 3.1 数据模型原生支持「灵活重试 + 条件分支 + 未来扇出」

不采用“每节点一个平铺覆盖状态”的僵硬模型，从 M1 起按三层建模：

- **`Run`**：绑定一条 `Task`、冻结的 `WorkflowTemplate` 快照、主工作目录及运行状态。Task 默认继承 `Project` 配置的默认仓库、流程模板与模型别名，使非研发角色仅凭「项目 + 业务现象」即可直接发起，技术覆盖项按需展开；同时在 Task 上记录 `created_at / ready_for_accept_at / accepted_at` 与轻量等待/搬运/返工断点事件。
- **`NodeActivation`**：某节点每次被激活（含上游打回或动态扇出的单个分支实例 `branchKey`）产生一条独立激活记录，天然兼容动态扇出多实例与并发分支。
- **`NodeAttempt`**：某次激活下的单次实际执行，记录本次绑定的 `(agreementVersion, headCommit)`、模型别名/具体模型、临时覆盖的指令或输入、CLI `session_id`、流式日志、产物、Built-in Gate 裁决 JSON 与退出状态。

由此直接获得四项关键能力：

1. **单节点灵活重试 + 证据版本一致性（M1 即支持）**：
   - `retry_single`：仅重跑目标节点（可临时更换模型别名/具体模型、追加人工提示或修改输入），**保留其他并行与下游节点历史**，不强制停止整条 Run；
   - `replay_from`：显式选择从该节点起级联重跑受影响下游；
   - **防旧证据撑新口径**：工作约定变更（如新增 AC 或改拍板结论）会递增 `Task.agreementVersion`，代码改动会更新 `headCommit`。任何早于当前 `(agreementVersion, headCommit)` 的下游节点结果与 `DeliveryReceipt` 保留可读历史但自动标记为 **`stale（基于旧口径/旧提交）`**，新增或变更的 AC 显式标为“待验证”；只有补齐最新口径与代码版本的证据后，才允许通过最终业务验收。
2. **显式业务验收收口（M1 即支持）**：
   - `review` 产出绑定 `(agreementVersion, headCommit)` 的 `DeliveryReceipt` 并附带可验版本（分支/提交）与体验入口（如本地预览地址或测试环境链接），推动 Task 进入 **`accept`（待验收）** 状态并记录 `ready_for_accept_at`；
   - 验收人在同一 Task 对照最新 AC 体验后点击「通过」（记录 `accepted_at` 并触发非阻塞 `distill`）或「带理由退回」（退回理由直接带入目标节点返工）。
3. **条件分支与 `skipped` 终态收敛（模型 M1 就位，M2 全面启用）**：
   - 边支持结构化条件表达式（基于上游 Gate JSON 字段或 Checker 结果求值，如 `feasibility.score >= 60`、`scope.needs_frontend == true`）；
   - 未命中的下游分支标记为 `skipped`，汇合判定接受 `succeeded || skipped`，不再强制全图 `succeeded`。
4. **多 worktree 动态扇出（模型 M1 预留 `branchKey` 与独立 `workspacePath`，M2 启用）**：
   - 上游方案节点产出多模块/多仓库拆解列表后，协调层为每个分支创建独立 `git worktree` 与独立 `NodeActivation(branchKey)` 并行执行，各分支互不踩文件，全部汇聚后再进入联合验收。

### 3.2 模型别名层（`aliases.yaml` 风格）

在项目与全局支持简洁的模型别名配置（如 `strong`、`fast`、`implementer`、`reviewer`），解析优先级为：

`单次重试临时覆盖 > 节点显式配置 > 项目别名配置 > 全局默认别名配置`

让强模型（方案设计 / 异构交叉 Review）与快模型（需求访谈 / 知识蒸馏 / 常规实现）随时可一键切换与对照，不把具体模型名硬编码在流程定义里。

## 4. 底层单节点执行原语（复用 `multica/pkg/agent` + 内置 Gate MCP）

1. **多宿主本地执行后端（直接复用 `multica/server/pkg/agent`，不重复造轮子）**：
   - `internal/runtime` 定义极薄的内部 `AgentBackend` 接口，底层直接复用/封装 `multica/server/pkg/agent` 提供的统一 `Backend.Execute(ctx, prompt, opts) (*Session, error)`；
   - 直接继承其已验证的 27+ 本地 CLI 适配能力（`claude`、`codebuddy`、`codex`、`qoder`、`cursor`、`antigravity`、`traecli` 等）、零宿主机配置污染（临时 `--mcp-config` / 隔离 `$CODEX_HOME/config.toml`）、无头卡死工具屏蔽、进程组优雅停机、流式事件与原生用量统计；
   - 不在 `AgentPlatform` 内重复手写各家 CLI 的协议解析代码。
2. **内置 Gate MCP（`agentplatform gate-mcp`）**：
   - 作为同二进制子命令，通过 `ExecOptions.McpConfig` 注入到 Agent 节点运行环境中，暴露强 Schema 工具（如 `submit_clarify_result`、`submit_plan_result`、`submit_review_result`、`submit_distill_result`）；
   - 节点退出时若未收到结构化 Gate 提交，引擎直接复用 `ExecOptions.ResumeSessionID` 发起同会话续跑追讨，避免纯 Prompt JSON 截断/漂移导致的流程失败。
3. **本机目录、Worktree 与会话边界**：
   - 支持直接作用于本机已有目录，或自动基于当前分支创建轻量 `git worktree`；前端直接显示绝对目录路径与分支名，开发者随时可在 IDE 中打开手改，改动自动被后续节点与 Checker 感知；
   - 口径（`agreementVersion`）或注入知识更新时，在当轮指令中显式带入变更或新开会话，不依赖旧会话自动重载磁盘文件；缺失的用量如实记为未知，不伪造为 `$0`（更多底层运行时与计量避坑见 [empirical-evidence-digest.md](../research/empirical-evidence-digest.md)，编码按需查阅）。

## 5. 确定性 Checker 与知识飞轮模块

### 5.1 分仓自闭环 Checker（`internal/checker`）

每个仓库可通过轻量配置文件（如 `.agentplatform/checker.yaml` 或项目级配置）声明确定性检查项：

- **命令类检查**：编译、单元测试、Lint、类型检查（如后端 Maven、前端 `node --test` / `oxlint` / `tsc -b`）；
- **增量 Diff 静态红线检查**：只扫描当前分支相对基线的 `git diff` 新增行（不误伤存量历史代码），并支持将需要人工确认的高风险变更（如 `.sql` DDL、Controller 签名变化）自动提炼为人工核对提醒；
- **自闭环修复**：`implement` 阶段检查失败时，将精确失败项与输出摘要回灌同一节点，在预算内自动修复重验。

### 5.2 知识飞轮（`internal/knowledge`）

- **前置强注入**：`clarify` 与 `plan` 节点启动前，按 `project_id + repo + tags` 强制打包注入高相关 `KnowledgeItem`（架构事实、历史避坑、方案模板），按每次节点尝试写入 `ContextReceipt` 并在 Web 端明确展示本次注入了哪几条知识；原始 PRD/文档可直接引用，不强迫先转为知识条目；
- **交付后轻量蒸馏**：`distill` 节点在独立会话中基于本次 Review 批注、返工原因与拍板口径提炼 0–2 条带证据来源的候选条目，人工一键确认入库（不污染编码会话）；
- **三道老化防线**：每条知识用显式状态（有效 / 待复核 / 过期）与 `ttl_days` 管理，不靠模糊打分；Agent 在执行中发现注入知识过时或与代码冲突时通过 Gate 上报 `knowledge_feedback`，自动标记待复核。

## 6. 外部系统适配器边界（去 Multica CLI 强绑定）

- **核心原则**：AgentPlatform 自身完整拥有 `Task`、`WorkflowTemplate`、`Run` 与 `KnowledgeItem` 的持久化事实，**独立运行不依赖任何外部工具**。
- **可插拔 `TrackerAdapter`**：
  - M1 阶段仅提供一个**可选的** `multica_cli` 桥接适配器（按需从本机 Multica 拉取 Issue 内容、将最终 `DeliveryReceipt` 写回评论），用于团队过渡期快速验证，**不作为核心控制面，也不写入核心领域结构**；
  - M2/M3 阶段平滑演进为标准 API / Webhook 适配器（对接 GitLab/GitHub Issue & MR、飞书文档或外部看板 API），彻底淘汰本地 CLI 桥接依赖。
