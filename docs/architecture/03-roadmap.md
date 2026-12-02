# 03 · 实现计划（从你能实际体验的进度出发）

> **推进原则**：不叠晦涩的阶段代号，也不“一口气框框干完最后发现不好用大返工”。每一步都对应一个**你能马上打开、亲手操作、真实看到效果**的体验节点，跑顺一步再走下一步。

---

## 已完成 · 准备、单二进制内核、PostgreSQL、L1×L2 与 R1–R3 动态编排底座

- **试点与调研摸底**：完成 **ReportHub**（`/Users/scwen/ReportExcel`）121 条历史提交的返工根因与红线缺口盘点（[s0-channel-and-pilot-baseline.md](../research/s0-channel-and-pilot-baseline.md)）、上游工具实测（[upstream-runtime-and-e2e-findings.md](../research/upstream-runtime-and-e2e-findings.md)）与 78 份历史调研避坑浓缩（[empirical-evidence-digest.md](../research/empirical-evidence-digest.md)）。
- **单二进制内核与存储升级已落地**：Go + PostgreSQL（`internal/repo/postgres` + `migrate-from-sqlite`）+ 自研原生本地多 CLI 引擎 `LocalCLIBackend`（Stream-JSON / Codex App-Server / ACP v1）+ 内置 `gate-mcp` / `copilot-mcp` + 知识库自主按需检索/回执/健康度/验收后蒸馏 + Harness 规范体系 + 用量统计分析页均已跑通并通过全量测试。
- **R1–R3 四阶段强约束与多开发模板动态编排已落地**：
  - **R1**：强制新 Run 走通 `clarify → plan → implement → accept` 四阶段并禁用跳过，封堵绕过 `plan` 或方案审查的路径，支持工作包内 AI `review` 阻塞在确定性检查绿灯且无漂移前提下带理由人工放行（`waive`）；
  - **R2**：`stage_sops` 升级为 `(project_id, stage_key, sop_key)` 多开发模板目录与 `_final_gate`，落地 `ExecutionPlan` 静态准入校验、`stage_plan_nodes` 持久化、`DAGStageExecutor`（支持 `needs` / `checkpoint` / `when` / `continueOnFailure` / `forEach` / 有界 `loop`）、工作包与步骤级隔离重试及前端 `PlanNodeTrack`；
  - **R3**：落地多仓 `RepoWorkspaces` 与 per-repo `git worktree` 跨仓并发调度（同仓严格互斥串行）、根 Context 取消排空、多仓 Diff 查看器及 `RepoSnapshots` 联合防漂移。
- **单机「人在环中」与开放只读上下文 MCP（L4 契约 2）已落地**：
  - **`implement` 一等「我来接手 / 交还并重审 / 交还让 AI 继续」与中途纠偏（Steer）**：`runs.human_takeover_json` 持久化状态与全量防并发门禁，支持运行中安全停机接手、跨仓改动精准识别（仅重跑改动的仓库包校验及下游）、原地纠偏与时间线留痕；
  - **本机一键打开工作区 & 只读 `agentplatform context-mcp`**：支持 loopback+同源校验一键在 VS Code / Cursor / Finder / Terminal 打开 worktree，支持签发 8 小时可撤销 Run 级只读 Bearer Token（验收或删除任务自动撤销），暴露 `get_task_context` / `get_latest_feedback` / `search_knowledge` / `read_knowledge` 四个只读工具供外部工具辅助接手。

---

## 当前重点 · 真机需求闭环验证 → 内网团队双机验收

1. **真机连续跑通 Step 2 → Step 3 → Step 4 闭环**：在 ReportHub 连续吃 3–5 条不同规模真需求，完整验证澄清拍板、实施/人工接手交还重审、交付验收、防漂移、`distill` 沉淀到下一单 MCP 检索起效的正反馈，按真实体感卡点收敛打磨。
2. **Step 5a 双机真机验收**：`agentplatform runner`、中心 `runner.Hub`、`workflow` 远端调度/检查/验收与 Web 工作台成员登录/执行机令牌界面均已打通并通过核心闭环测试，可立即拉起两台真实机器完成一次从登录到验收的真实交付。
3. **R4（明确延后）· 同仓多工作包并行写入与自动合并冲突解决**：待跨仓并行与多子 SOP 编排稳定运行后再视真实需求评估。

---

## Step 1 · 打开 Web 页面，跑顺「极简发起 → 多轮 AI 澄清 → 人工拍板」

**这一步你能亲自体验到什么：**
1. 本地一条命令启动 `agentplatform serve`，浏览器打开工作台（无需填复杂环境参数，项目默认仓库、模型别名与知识检索能力已就绪）。
2. 输入一条业务现象/小需求，点击启动，**真实调起本机已配置的 CLI**（无代码沙箱隔离，Agent 可通过内置 MCP 按需自主检索项目经验，未命中静音不浪费上下文）。
3. 页面上实时滚动看到 AI 的思考/工具调用过程，以及它通过内置 Gate 交出的结构化「口径草案（核心理解 + 区分原文/推断的 AC + 必要的业务取舍或材料诉求）」——描述充分时允许零追问，不强凑选择题。
4. 你在页面上多轮对话修订、逐条勾选确认 AC 并冻结口径，且可随时点**单节点重试（临时换模型或补一句话再跑一次）**。

---

## Step 2 · 在 ReportHub 跑通一条低风险真需求的完整交付与验收

**这一步你能亲自体验到什么：**
1. 选 ReportHub 一条低风险真实小需求，从 Step 1 拍板冻结的 AC 自动往下走：
   - **`plan`**：只读看源码，产出简明施工方案与技术取舍卡片，你确认后再动代码；
   - **`implement`**：在本机仓库目录或自动派生的 `git worktree` 中改代码，过程中可中途补充纠偏，也可点「我来接手」切到本地工具微调后「交还并重新送审」；
   - **项目自配检查 / 审查节点（按需）**：如果项目 SOP 配置了 `check` 节点（如 `mvn test` / `oxlint` / `tsc -b`）或 `review` 节点，按配置顺序执行；未通过则停留在检查节点由你决定「退回编码修复」或「重新检查」；
   - **`accept`（业务验收）**：系统自动生成绑定 `(agreementVersion, headCommit)` 的交付回执（含真实变更文件与逐条 AC 覆盖），你打开可验版本体验，在同一页面点「通过」或「带理由退回」让它带着意见自动返工。
2. **顺手实测防漂移防线**：在 worktree 里手改文件或新增一条 AC，确认旧回执自动标为 `stale`、阻止拿旧证据直接通过。

**这一步的验收标准：**
一条真需求从业务现象走到可体验验收，全程页面可看、可插手、返工不乱套。

---

## Step 3 · 让知识飞轮真实转一圈（第 1 次沉淀 → 第 2 次真起效）

**这一步你能亲自体验到什么：**
1. Step 2 验收通过后，后台在**独立会话**跑一次非阻塞 `distill`（不阻塞你验收、也不污染编码会话），页面弹出 0–2 条带原任务证据的避坑/架构知识候选，你点一下「采纳入库」。
2. 紧接着在 ReportHub 启动第 2 条关联需求：Agent 在澄清/方案/编码中通过内置 MCP 自主检索并展开刚入库的经验，页面明确可观测**本轮实际检索词与命中展开的知识条目**，并且 AI 在提问或出方案时真的用上了它，避免了重复踩坑。
3. 顺手体验把一条过时知识标为待复核/过期，确认下次检索不再被旧知识误导。

**这一步的验收标准：**
你亲眼看到“上一单踩过的坑 → 一键入库 → 下一单按需检索到并起效”，知识飞轮在真实仓库里跑出正反馈。

---

## Step 4 · 连续吃 3–5 条不同规模真需求，按真实卡点决定做什么

交付统计已分别计算「提出 → 可验」和「可验 → 验收」的平均、P50、P95 耗时，按类型汇总断点，并单列审查放行与人工接手次数（支持按最近 `days` 天窗口过滤）。

试点待验收的是连续 3–5 条不同规模的 ReportHub 需求。用任务明细对照统计，找出时间花在实施、等待验收，还是反复接手或返工，再决定优先改哪一步。

---

## Step 5a · 成员在内网中心协作，在自己的机器执行

- **已实现并接通全链路**：包括 `User` + PBKDF2 会话与任务交接通知、`RunnerToken` 签发与撤销、在线执行机面板与同事路径脱敏、只读 `context-mcp`、同二进制 `agentplatform runner` 长轮询、中心 `workflow` 经 `runner.Workspace` 远端创建 worktree / 执行检查 / 交付回执、离线拒签门禁与无代码 `clarify` / `distill` 借用。
- **待双机真机验收**：一台机器启动中心服务（`agentplatform serve --addr 0.0.0.0:8080 --public-url ...`），另一台通过个人设置的 `RunnerToken` 接入执行机，在成员真实仓库完成一次从登录到交付验收及离线检查的真实体验。

## Step 5b · 按试点需要接入模型和外部系统

`HTTPLLMBackend` 已支持 `http-llm` 模型。GitHub、GitLab 工单、Markdown 文档和 Webhook 回执已有适配器骨架，工作树和过期沙箱有清理函数。实际外部系统对接、公共模型预算和共享 Docker 执行池按试点需求安排。
