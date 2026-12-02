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

## 当前可用能力与试点进度

- 项目在 SOP 的检查步骤里配置命令。手动运行 `agentplatform check --cmd 'go test ./...'` 可检查项目，省略 `--cmd` 时只采集工作区变更快照。旧回执仍可查看。
- 交付统计分别计算从提出到可验、从可验到验收的平均、P50、P95 耗时，按原因汇总断点，并统计审查放行和人工接手次数。
- 成员认证（`User` + PBKDF2 密码 + `UserSession`）、`RunnerToken` 签发/撤销、`agentplatform runner` 远端长轮询调度（`runs.runner_id`、`runner.Workspace`、离线拒签、`clarify`/`distill` 无代码执行机复用）与只读 `context-mcp` 均已接通。
- 本机 CLI 和 `http-llm`（`HTTPLLMBackend`）共用执行接口。GitHub、GitLab、Markdown、Webhook 适配器骨架及工作树、沙箱清理函数已有实现，团队外部系统对接按试点需求接入。

## 生效设计文档（仅 3 份核心基线）

1. [01 · 北极星：产品目标、双飞轮与工程底线](docs/architecture/01-product-and-invariants.md)
2. [02 · 系统架构与代码复用蓝图](docs/architecture/02-system-architecture.md)
3. [03 · 实现计划（从可实际体验的进度出发）](docs/architecture/03-roadmap.md)

辅助参考：
- [核心术语表](CONTEXT.md) · [开发规范](AGENTS.md)
- 实证与避坑：[试点项目盘点（ReportHub）](docs/research/s0-channel-and-pilot-baseline.md) · [上游底座实测与实践吸收](docs/research/upstream-runtime-and-e2e-findings.md) · [78 份历史调研实证精华（编码按需查）](docs/research/empirical-evidence-digest.md)
- 历史归档：[docs/archive/](docs/archive/README.md)（仅供查阅历史脉络，不再约束当前实现）

## Git 工作区与验收证据

交付回执按参与仓库记录 Git 提交号和已验证的文件内容树，包含未提交的修改与未忽略的新文件。将已验证的内容原样提交后，普通检查与审查证据可继续用于验收。文件内容变化时，回到相应仓库重新验证。历史回执中的纯提交号通过原仓库解析内容树。

如果检查命令会把 Git 提交号写入产物，或以提交号判断结果，在阶段 SOP 的检查步骤勾选「提交号变化时重新检查」（`bindToCommit`）。该检查只对执行时的提交号有效。

## 成员账号与任务交接

首次打开工作台时创建管理员账号。在侧边栏底部的账号菜单中可以修改密码、退出登录，管理员可从「成员管理」进入「成员与账号」增改或停用成员。团队成员均可在平台设置中查看名单。

在项目设置中保存四个阶段的默认负责人。新建需求时可调整初始处理人和方案负责人，需求定稿时可选定接手人并填写交接备注。接手人可点击通知铃铛直达任务，也可在「任务与执行」筛选「指派给我」。点击任务顶栏的处理人即可转交任务、调整阶段预设或查看交接记录。

### 成员认证、任务交接与通知 API

前端先请求 `GET /api/auth/status`，读取 `{setupRequired, authenticated, user}`。`setupRequired` 为真时通过 `/api/auth/setup` 创建首位管理员，已初始化且 `authenticated` 为假时进入登录页。登录态由浏览器的 `ap_session` Cookie 维持 14 天。零账号时原有业务 API 继续可用。

| 操作 | 接口与请求 | 成功响应 |
| --- | --- | --- |
| 首次初始化、登录 | `POST /api/auth/setup` 传 `username, displayName, password`。之后用 `POST /api/auth/login` 传 `username, password` | 初始化 `201`、登录 `200`，均返回 `{user}` 并设置 Cookie |
| 查询自己、改密、登出 | `GET /api/auth/me`。改密用 `POST /api/auth/password` 传 `currentPassword, newPassword`。登出用 `POST /api/auth/logout` | 查询返回 `{user}`，改密和登出返回 `{ok:true}` |
| 成员 | `GET /api/users`。管理员用 `POST /api/users` 创建，用 `PATCH /api/users/{id}` 修改 | 列表返回 `{users}`，创建和修改返回 `{user}`。派发选择器使用启用成员的 `id` 和 `displayName` |
| 项目及任务负责人 | `PATCH /api/projects/{id}` 传 `defaultStageOwners`。创建任务用 `POST /api/tasks`，可传 `stageOwners, assigneeId`。省略 `createdBy` 时取登录成员 | 项目返回 Project，创建任务返回 `{task, run}` |
| 查看任务 | `GET /api/tasks` 或 `GET /api/tasks/{id}` | 列表和详情的 Task 均含 `createdBy, currentAssigneeId, stageOwners, handoffNote`。详情另含 `assignmentEvents`，最新在前 |
| 手动转交 | `POST /api/tasks/{id}/assign` 可传 `assigneeId, stageKey, stageOwners, note, setAssignee` | `{task, assignmentEvents}` |
| 阶段确认、业务验收 | `POST /api/runs/{id}/nodes/{nodeKey}/confirm` 可传 `nextAssigneeId, handoffNote`。验收用 `POST /api/tasks/{id}/accept`，传 `deliveryReceiptId, outcome`，退回时传 `reason` 和可选的 `targetReworkNode` | 确认返回阶段结果，验收返回裁决。操作人取自登录会话。验收及接管省略 `decidedBy`、`takenOverBy` 时填入成员显示名 |
| 通知列表、已读 | `GET /api/notifications?unreadOnly=true&limit=30`。用 `POST /api/notifications/{id}/read` 标一条，用 `POST /api/notifications/read-all` 标全部 | 查询返回 `{notifications, unreadCount}`，已读操作返回 `{ok:true, unreadCount}`。计数为本人全部未读数 |
| 实时通知 | 在同源 `GET /api/events` 上监听 `notification.created` | `event.data` 为完整 Notification 的 JSON，按 `id` 去重。实体变更继续监听 `entity.changed` |

成员创建必填 `username, displayName, password`，可填 `email, title, role`。角色值为 `admin` 或 `member`。零账号模式也开放 `POST /api/users`，通过它建首个账号时须显式选择 `admin` 才能继续管理成员。用户名至少 2 个字符，可用英文字母、数字、下划线、点及短横线。密码至少 6 个字符。成员 PATCH 按需传入 `displayName, email, title, role, disabled, password`，其中 `password` 用于重置密码。

阶段键为 `clarify`、`plan`、`implement`、`accept`，值为成员 ID。项目 PATCH 提交整张默认负责人表，传 `{}` 可清空。任务派发中的 `stageOwners` 按键合并，单独提交时保留当前处理人和交接说明。只传非空 `note` 会修改现有说明。显式传 `{"assigneeId":""}` 或 `{"setAssignee":true}` 可清空处理人。派发时带 `stageKey` 会同步设置该阶段负责人。

通知的 `kind` 有 `task_assigned`、`stage_handoff`、`ready_for_accept`、`acceptance_rejected`。前端可用 `taskId` 跳转任务，按 `readAt` 判断已读，通过列表补取断线期间的通知。SSE 按建连时的登录成员订阅，切换账号时关闭原连接并重新订阅。验收通过后，任务的当前处理人和交接说明都返回空字符串。成员、交接历史和通知的完整字段见[协作对象定义](internal/domain/collaboration.go)。

接口错误统一返回 `{error}`。登录失效或密码错误返回 `401`，成员管理权限不足返回 `403`，重复初始化、用户名冲突、禁用或降级最后一位启用的管理员返回 `409`。
