# 02 · 系统架构与代码复用蓝图

> 原则：**长期可演进、极简可理解、能直接复用成熟代码就不从零重写，同时避免层层套外部 CLI 桥接或维护双套重型前端。**  
> 底层踩坑与 78 份历史调研实测反例收在 [empirical-evidence-digest.md](../research/empirical-evidence-digest.md)，编码遇到具体细节时按需查阅，不塞入主设计。

## 1. 总体 4 层彻底解耦架构（单向依赖，单机起步、平滑演进团队化）

```text
                    ┌──────────────────────────────────────────┐
                    │     L1 · AgentPlatform Go 核心服务        │
                    │  唯一事实源：Project / Task / 口径版本     │
                    │ 研发流程(L1) × 阶段SOP(L2) / 资产 / 验收  │
                    └────────────────────┬─────────────────────┘
                                         │ （单向依赖，核心不感知上层壳）
          ┌──────────────────────────────┼──────────────────────────────┐
          │                              │                              │
┌─────────▼──────────┐        ┌──────────▼──────────┐        ┌──────────▼──────────┐
│ L2 · 浏览器 Portal │        │ L3 · 可插拔执行宿主 │        │ L4 · 可选外部壳与   │
│ (web/, 必选主入口) │        │ (受控 Push 主干)    │        │ 开发工具(零侵入接入)│
│ 零安装澄清/观测/   │        │ LocalCLIBackend     │        │ Worktree + Git 快照 │
│ 纠偏/接手交还/验收 │        │ 轻量 runner/API/池  │        │ 人工接手辅助 MCP    │
│ 不重造重型 IDE     │        │ 按需外部宿主(可选)  │        │ 任务链接            │
└────────────────────┘        └─────────────────────┘        └─────────────────────┘
```

- **L1 · Go 核心服务（必选，唯一事实源）**：HTTP/SSE 服务 + CLI + 内置 Gate / Knowledge / Copilot MCP。需求、状态、研发流程（L1）、阶段 SOP（L2）、资产（知识库 / Agent 角色 / Skill）、交付回执、业务验收与用量统计全部收口在此，外部入口绝不持有第二份核心数据，**Go 核心领域严禁出现任何特定外部壳专有逻辑**。
- **数据存储**：核心数据存入 PostgreSQL，由 `internal/repo/postgres` 实现仓储接口。Multica 插件的独立 ledger 使用 SQLite。
- **L2 · 浏览器 Portal（`web/`，必选，全员统一零安装主入口）**：React + TypeScript + Vite，构建产物通过 `go:embed` 嵌入同一个 Go 二进制，开箱即用。覆盖需求方对话澄清、任务看板、实时过程观测、`implement` 中途纠偏、一等「我来接手 / 交还并重新送审」、平台配置/资产/统计管理与业务验收，不要求访问者本机安装 daemon。**明确不在 Web Portal 重造重型 IDE**（不造内嵌 PTY 终端、内嵌浏览器或手机模拟器）。
- **L3 · 可插拔执行宿主（受控 Push 主干，`AgentBackend`）**：所有执行阶段内部 AI 步骤（`agent` / `review`）统一经由 `internal/runtime/backend.go` 的极薄接口受控调度（平台统一组装 SOP、Skill/Rule、Gate 门禁与可观测轨迹）：
  - **单机起步（已落地）**：由自研轻量化 `LocalCLIBackend`（分层原生协议族：Stream-JSON / Codex App-Server / ACP v1）原生驱动本地多 CLI，零外部 runtime 模块依赖；
  - **成员执行机（已打通）**：使用同一二进制的 `agentplatform runner`。Client 主动长轮询中心 `runner.Hub`，领取调用并回传事件和结果；Hub 校验登录成员与 `RunnerToken` 归属，按 `callID` 原子接收一次最终结果；
  - **HTTP 模型（已支持）**：`HTTPLLMBackend`（`http-llm`）通过 Go 标准库 `net/http` 调用兼容 Chat Completions 的服务，工具调用在进程内复用 `GateMCPServer`；外部桌面壳宿主移出默认路线，仅在确有强痛点时按需平级扩展。
- **L4 · 可选外部壳与开发工具（零侵入，仅经 3 个开放契约接入）**：
  - **契约 1 · Worktree + Git 快照**：任何个人习惯的外部工具（IDE / Cursor / T3 Code / Paseo / 终端）均可直接在平台管理的同一 worktree 目录中修改代码，交还后由 Go 统一扫描含未提交改动并触发 `stale` 防漂移；
  - **契约 2 · 只读任务上下文 MCP（严格定位为人工接手辅助）**：研发接手后，外部工具可用 Run 专属可撤销 `context-mcp` 凭据查阅冻结 AC、方案、反馈与自主检索知识，**绝不以纯 Pull MCP 替代平台主 Workflow 编排与门禁**；
  - **契约 3 · 任务链接与本地工具快捷打开**：在任务步骤旁提供 worktree 路径、任务回跳链接与一键打开本地工具入口。

## 2. 代码与机制复用策略（不从零造轮子，也不做过重抽象）

| 能力模块 | 策略 | 具体做法与依据 |
|---|---|---|
| **可插拔执行宿主层** | **薄接口 + 分层原生协议族** | 以极薄 `AgentBackend` 隔离执行宿主：当前由自研 `LocalCLIBackend` 采用三层分层原生协议族（Codex / Claude Code 保留官方原生 `app-server` / 双向 `stream-json`；CodeBuddy / Antigravity / Devin / OpenCode / Qoder 等提供官方原生 ACP 的 CLI 收口到共享 `ACP v1` 驱动；无官方 ACP 的 CLI 保留薄 `stream-json` 适配）直接驱动本地 CLI（零宿主机配置污染、临时 MCP 注入、流式事件与 `ResumeSessionID`，零外部 Go 模块依赖）；团队期优先复用同二进制 `agentplatform runner`、`HTTP LLM API Backend` 与 Docker 池，外部宿主仅按真实卡点按需扩展。 |
| **Git Worktree 与工作目录** | **复用成熟保护模式** | 直接操作开发者本机目录或 `git worktree`，复用成熟保护逻辑（冲突留现场、含未提交改动快照与漂移检测），支持人工随时切到任意本地工具接手修改再交还重查，不从零踩 Git 边缘坑。 |
| **项目检查与多子 SOP 编排（收口进阶段 SOP）** | **按 `(projectId, stageKey, sopKey)` 分层管理与声明式 DAG** | **取消独立的 `CheckerProfile` / `.agentplatform/checker.yaml` 与硬编码正则**：`checker.Run` 按 `checker.Spec` 执行 SOP 检查命令并记录退出码，`checker.CollectDiff` 仅采集变更快照，`agentplatform check --cmd ...` 可手动运行（历史回执继续只读展示）。`implement` 阶段支持维护多个「开发模板（子 SOP）」与 `_final_gate`，由 `DAGStageExecutor` 按工作包调度隔离执行。 |
| **内置 Gate MCP** | **吸收实测最稳原语 + 方案实时准入** | 沿用「内置 stdio MCP + 漏调同 Session 续跑追讨」机制；`submit_plan_result` 支持加载 `--plan-catalog` 校验工作包、仓库、依赖和循环，`http-llm` 在进程内直接复用 `GateMCPServer` 逻辑，并同步承载自主知识检索工具。 |
| **任务 / 流程 / 知识核心域** | **轻量化自主拥有** | 自研极薄的核心领域与编排内核（`domain / repo / workflow / knowledge`），解决单节点独立重试、口径版本防漂移（`stale`）、人工拍板与验收收口、Agent 自主渐进知识检索与消费留痕——不把核心状态绑死在外部工具私有表结构上。 |
| **外部系统对接（飞书 / Git 等）** | **`internal/adapter/{github,gitlab,markdown,webhook}`** | 核心系统可完全独立运行。GitHub/GitLab 适配工单、Markdown 读取本地文档、Webhook 推送签名回执（4 组适配器骨架已实现；已移除旧 `adapter/multica` 占位实现），严禁把外部 CLI 协议渗入核心领域。 |

## 3. 代码目录结构（与当前骨架一致）

```text
AgentPlatform/
├── cmd/agentplatform/        # 单二进制入口：serve、runner、run、gate-mcp、copilot-mcp、context-mcp、check、migrate-from-sqlite
├── internal/
│   ├── domain/               # 核心模型：User, RunnerToken, Project, Task, DeliveryFlow, StageSOP, Run, StageActivation, StepAttempt, DeliveryReceipt
│   ├── repo/                 # 仓储接口与 PostgreSQL 实现（postgres/）
│   ├── workflow/             # 两层编排引擎：L1 阶段推进/HumanGate/回执 + StageExecutor 契约 + L2 StageSOP 步骤循环/单步重试
│   ├── runtime/              # 模型别名解析、本机 CLI（LocalCLIBackend）与 HTTP LLM Backend、内置 MCP、worktree 与沙箱管理
│   ├── runner/               # 中心 Hub、长轮询 Client、RoutingExecutor 和本机 / 远端 Workspace 接口
│   ├── checker/              # 阶段 SOP 内 `check` 步骤的命令执行器与增量 git diff 快照采集
│   ├── knowledge/            # Agent 自主渐进检索服务、知识消费回执（ContextReceipt）、交付后轻量蒸馏、TTL 与过期反馈
│   ├── chat/                 # 平台 Copilot 对话服务与流式事件总线
│   ├── adapter/              # 可选外部系统适配器与人工接手辅助契约（不渗入核心模型）
│   └── httpapi/              # REST API + SSE 实时流 + go:embed 前端服务
├── web/                      # React + TypeScript + Vite 浏览器工作台（全员统一零安装主入口）
└── docs/
    ├── architecture/         # 仅 3 份核心设计基线（北极星 / 架构复用 / 实现计划）
    ├── research/             # 试点盘点、上游实测、78 份历史调研避坑精华
    └── archive/              # 历史归档（仅供查阅，不约束当前实现）
```

## 4. 核心设计边界（保持极简、不钻过度细节）

### 4.1 两层架构与动态工作包 DAG 编排模型（L1 强制四阶段 × L2 多子 SOP 分工计划）

从架构层严格拆分 **L1（强制四阶段研发流程）** 与 **L2（阶段内部 SOP × `ExecutionPlan` 工作包编排）**：

```text
Task（唯一业务主线）
 └── Run（L1：冻结四阶段 DeliveryFlow + 拥有 Per-Repo 工作目录/worktree 清单）
      └── StageActivation（L1：进入/返工某宏观阶段的一轮激活，冻结 StageSOP / ExecutionPlan / SubSOPSnapshots）
           ├── StagePlanNode（L2 编排层：工作包 / 检查点 / forEach 展开项 / 终检门禁）
           │    └── StepAttempt（L2 执行层：按 (activationId, planNodeId, stepKey) 隔离的具体步骤尝试）
           └── (非 implement 阶段直接挂载 StepAttempt)
```

1. **L1 · 强制四阶段研发流程（`DeliveryFlow`）**：
   - **强制主干与准入守卫**：所有新 Run 一律走 `clarify → plan → implement → accept` 四阶段全必经链（`CanSkip` 恒为 `false`，禁用跳过）；L1 对所有推进/直接执行/重试/返工/HumanGate 入口执行统一前置准入核验（未冻结口径不得进 `plan`，未跑通 `plan` 审查且未获人工批准不得进 `implement`）。历史遗留旧模板 Run 保持可读并按其冻结快照优雅收尾。
   - **L1/L2 后端逻辑保留与前端收敛**：后端保留 `/api/flows` 与四阶段校验逻辑；前端配置页隐藏 L1 流程编辑器，直接以 4 个固定阶段 Tab 呈现核心 SOP 与蒸馏配置。
2. **L2 · 多子 SOP 目录与 `ExecutionPlan` 声明式高级编排**：
   - **`implement` 多模板目录**：`stage_sops` 按 `(project_id, stage_key, sop_key)` 存储（`sop_key='default'` 为默认模板，`_final_gate` 为可选项目级只读/检查终检门禁），支持配置 `whenToUse` 与默认 `targetRepo`。
   - **不可绕过的 `plan` 产出冻结分工计划**：`plan` 阶段必须真实执行 `plan` SOP，不得由开发者直接提交或跳过；Agent 在感知开发模板目录与多仓列表后通过 `submit_plan_result` 提交 `execution_plan`（经过静态准入校验），人工批准时允许轻调并原子冻结 `ExecutionPlan + SubSOPSnapshots` 至 `implement` 激活记录。
   - **高级编排原语（纯 Go 声明式 DAG + 无副作用表达式求值器）**：
     - `needs`：显式节点依赖与上游产物摘要注入；
     - `checkpoint`：工作包间人工检查点暂停（`waiting_human`）与信号恢复；
     - `when` & `continueOnFailure`：条件路由与非阻塞节点失败控制；
     - `forEach`：基于静态列表（含可选 item 级 `id`/`after[]` 子 DAG）或上游表达式动态展开子工作包并汇总 `.results`；
     - 有界 `loop`：配 `backTo`、`while` 表达式与强制上限 `maxIterations`（1..10），禁止交叉嵌套重叠，每轮归档 `passes` 并在超限时明确报错 `loop_exhausted`。
   - **单二进制并发与 Worktree 演化边界**：
     - **同仓串行 vs 跨仓并发**：多工作包可按依赖批序运行；同仓多个写入工作包始终互斥串行在同一工作区，跨仓库（多 `Project.Repos`）工作包拥有各自的独立 per-repo `git worktree` 并按项目 `implementMaxParallel` 并发调度（支持 `StopRun` 统一根 Context 取消与子 worker 排空）。**同仓并行写入与自动合并冲突解决明确延后，不在当前范围。**
     - **多仓聚合回执与联合防漂移**：`implement` 全部节点及可选 `_final_gate` 完成后统一聚合生成单份 `DeliveryReceipt` 并记录 `RepoSnapshots`（每个触达仓库的实时 git 快照）；`accept` 验收与工作区巡检逐仓校验快照一致性，封堵副仓静默修改漏洞。
3. **两层之间的唯一薄契约（`StageExecutor`）与局部重试**：
   - **工作包与单步精准重试**：失败工作包或其内部某步（如某个子包的 `check`）支持原地重跑或从此节点重跑；系统按 DAG 计算传递下游并精准标 `stale`，上游已完成与无关兄弟工作包直接复用已有成功结果。
   - **防过度设计**：不引入外部脚本工作流运行时，不在 Web Portal 堆砌拖拽式节点连线画布，单工作包/单仓库任务界面完全隐藏多包与多仓控件。

### 4.2 模型别名、运行时与知识飞轮原则

- **模型别名 4 级解析**：`单次重试覆盖 > 节点配置 > 项目别名 > 全局默认`，支持按节点一键切换强/快/异构审查模型。
- **成员认证、执行机与工作区归属**：首次启动通过 `/api/auth/setup` 初始化管理员 `User` 账号（支持 PBKDF2 密码登录、`ap_session` HttpOnly Cookie 与多成员协同）；零账号初始化前允许本机 loopback 无认证操作。已登录成员在个人设置「我的执行机」签发/撤销 `RunnerToken`，并通过 `agentplatform runner` 接入执行机；`Project.WithRunnerPaths` 将仓库路径映射到成员执行机，带 `runnerId` 的 Run 通过 `runner.Workspace` 代理检查与 diff，仅执行机所属成员可远程打开本地工具目录（离线返回 503）。无代码 `clarify` / `distill` 支持按可用性借用在线共享执行机（`PreferRemoteNoCode`）。
- **会话与用量诚实边界**：口径或关键约束更新时，在当轮指令中显式带入变更或新开会话（不依赖旧会话热重载磁盘文件）；人工中途纠偏或跨工具接手不依赖脆弱的跨工具 CLI Session 续跑，统一以「同一 worktree + 结构化任务上下文」为交接单元；蒸馏在独立会话运行，不污染编码会话；缺失的 Token/Credits 如实显示「未知」，不伪造为 `$0`。
- **知识检索与回执**。知识零前置注入。Agent 完全通过内置 MCP 按需检索（`search_knowledge`）、展开全文（`read_knowledge`）和标记问题（`flag_knowledge`）。步骤尝试的 `ContextReceipt` 记录检索词与命中数、展开版本和标记原因。`knowledge_access_logs` 汇集工作流、对话助手和只读 `context-mcp` 的调用，供知识中心展示最近活动与零命中检索词。
- **知识与规范**。团队和项目的生效知识供 Agent 自主参考。交付蒸馏或对话产生的候选经采纳后生效。需要强制执行时，由人显式提升为 Harness Rule 草稿，再到「规范与技能」审查、绑定与发布（已移除冗余同步表 `harness_sync_files`）。原知识默认保持生效。
