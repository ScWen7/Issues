# 02 · 系统架构与代码复用蓝图

> 原则：**长期可演进、极简可理解、能直接复用成熟代码就不从零重写，同时避免层层套外部 CLI 桥接。**  
> 底层踩坑与 78 份历史调研实测反例收在 [empirical-evidence-digest.md](../research/empirical-evidence-digest.md)，编码遇到具体细节时按需查阅，不塞入主设计。

## 1. 总体技术栈（单机起步，同一套代码平滑团队化）

- **单二进制后端与内核**：Go（本地 HTTP/SSE 服务 + CLI + 内置 Gate MCP）。
- **数据存储**：仓储接口抽象（`internal/repo`），单机阶段用纯 Go SQLite（单文件零运维），团队共享阶段直接切 PostgreSQL 实现，核心业务层不改写。
- **前端工作台**：React + TypeScript + Vite（`web/`），构建产物通过 `go:embed` 嵌入同一个 Go 可执行文件，开箱即用。

## 2. 代码与机制复用策略（不从零造轮子，也不堆桥接层）

| 能力模块 | 策略 | 具体做法与依据 |
|---|---|---|
| **多宿主本地 CLI 执行层** | **直接复用 Go 代码** | 直接 `import github.com/multica-ai/multica/server/pkg/agent`（实测零数据库/HTTP 脏依赖，仅多 1 个 `go-shellwords` 间接依赖），开箱获得 27+ 本地 CLI（`codebuddy`、`codex`、`claude`、`qoder`、`cursor` 等）、零宿主机配置污染、临时 MCP 注入、流式事件、进程组清理与 `ResumeSessionID`。内部仅留不到百行的薄接口隔离（注：遵循 Multica License，限组织内部自用）。 |
| **Git Worktree 与工作目录** | **复用成熟模式/代码** | 直接操作开发者本机目录或 `git worktree`；复用/借鉴 `multica`（`local_worktree.go` 冲突留现场、未提交改动保护）与 `LoopForge`（`internal/gitwork`）的成熟逻辑，不从零踩 Git 边缘坑。 |
| **确定性编译/测试/Lint** | **直接复用各仓既有检查** | Checker 直接执行目标仓库已有的命令（如后端 Maven、前端 `node --test` / `oxlint` / `tsc -b`），只额外补齐各仓缺失的「增量 `git diff` 静态红线扫描」，不重复造构建与测试框架。 |
| **内置 Gate MCP** | **吸收实测最稳原语** | 吸收 LoopForge 实测验证可靠的「内置 stdio MCP + 漏调同 Session 续跑追讨」机制，作为同二进制子命令随 `ExecOptions.McpConfig` 注入，替代不稳定的纯 Prompt JSON 协议。 |
| **任务 / 流程 / 知识核心域** | **轻量化自主拥有** | 仅自研极薄的核心领域与编排内核（`domain / repo / workflow / knowledge`），解决单节点独立重试、口径版本防漂移（`stale`）、人工拍板与验收收口、知识前置强注入——不把核心状态绑死在外部工具私有表结构上。 |
| **外部系统对接（Multica / 飞书 / Git）** | **可插拔标准接口，不长期套 CLI 桥接** | 核心系统可完全独立运行。外部工单与文档通过 `internal/adapter/` 隔离：过渡期按需提供极薄可选同步，长期直接对接标准 HTTP API / Webhook（GitLab/GitHub MR、飞书文档），**严禁把外部 CLI 协议渗入核心领域**。 |

## 3. 代码目录结构（与当前骨架一致）

```text
AgentPlatform/
├── cmd/agentplatform/        # 单二进制入口：serve（本地服务+Web）、run（CLI）、gate-mcp（内置门禁）
├── internal/
│   ├── domain/               # 核心模型：Project, Task, WorkflowTemplate, Run, NodeActivation, NodeAttempt, KnowledgeItem, DeliveryReceipt
│   ├── repo/                 # 仓储接口 + sqlite 实现（预留 postgres 目录）
│   ├── workflow/             # 编排引擎：顺序/条件推进、单节点重试、口径 stale 校验、HumanGate、SSE 事件
│   ├── runtime/              # 模型别名解析、直接复用 multica/pkg/agent、Built-in Gate MCP、worktree 管理
│   ├── checker/              # 分仓命令检查 + 增量 git diff 静态红线 + 交付回执汇总
│   ├── knowledge/            # 前置强注入检索、ContextReceipt、交付后轻量蒸馏、TTL 与过期反馈
│   ├── adapter/              # 可选外部系统适配器（不渗入核心模型）
│   └── httpapi/              # REST API + SSE 实时流 + go:embed 前端服务
├── web/                      # React + TypeScript + Vite 极简工作台（3 个核心视图）
└── docs/
    ├── architecture/         # 仅 3 份核心设计基线（北极星 / 架构复用 / 实现计划）
    ├── research/             # 试点盘点、上游实测、78 份历史调研避坑精华
    └── archive/              # 历史归档（仅供查阅，不约束当前实现）
```

## 4. 核心设计边界（保持极简、不钻过度细节）

### 4.1 三层执行模型（支撑单步重试 + 证据防漂移 + 后续并行）

- **`Run`**：绑定一条 `Task`、冻结的流程模板快照与目标工作目录。新建 Task 默认继承 `Project` 配置的仓库、模板与模型别名，非研发角色仅填「项目 + 业务现象」即可发起。
- **`NodeActivation`**：流程进入某节点的一次逻辑轮次（返工或后续并行分支各自产生独立记录，预留 `branchKey` 与独立目录路径）。
- **`NodeAttempt`**：单次实际执行，记录本次绑定的 `(agreementVersion, headCommit)`、实际模型、临时覆盖提示、CLI `session_id`、流式日志、Gate 裁决与状态。

由此自然具备四项核心能力：
1. **单节点灵活重试**：支持「只重跑本节点」或「从本节点级联重跑」，重试时可临时换模型或补充提示，完整保留历史。
2. **防旧证据撑新口径**：口径修改递增 `agreementVersion`，代码改动更新 `headCommit`；早于当前版本的旧检查与 `DeliveryReceipt` 保留可读但自动标为 `stale`，补齐最新证据后才放行验收。
3. **显式业务验收收口**：审查后产出附带**可验版本与体验入口**的交付回执，验收人在同一 Task 点「通过」（进入非阻塞知识蒸馏）或「带理由退回返工」。
4. **演进预留**：模型天然预留条件边（`skipped` 汇合）与多 worktree 并行扇出，等真实需求遇到瓶颈再打开，首期不做重型画布。

### 4.2 模型别名、运行时与知识飞轮原则

- **模型别名 4 级解析**：`单次重试覆盖 > 节点配置 > 项目别名 > 全局默认`，支持按节点一键切换强/快/异构审查模型。
- **会话与用量诚实边界**：口径或注入知识更新时，在当轮指令中显式带入变更或新开会话（不依赖旧会话热重载磁盘文件）；蒸馏在独立会话运行，不污染编码会话；缺失的 Token/Credits 如实显示「未知」，不伪造为 `$0`。
- **知识飞轮轻量化（触发式渐进披露，严禁开头全量盲灌）**：
  - 分两阶段按需触发：澄清/方案阶段按需求关键词与标签轻查，编码/审查阶段按实际改动文件路径与模块补查；默认只注入命中条目（≤ 3 条、预算约 500 tokens）的 1 行行动提示与来源并留存 `ContextReceipt`，未命中时静音留空，正文由 Agent 通过内置 MCP（`search_knowledge` / `read_knowledge`）按需展开；
  - 原始 PRD/文档直接引用，不强迫先转为知识条目；知识只维护清晰状态（有效 / 待复核 / 过期）与 `ttl_days`，执行中发现过时通过反馈自动退出默认提醒。
