# 历史 78 份深度调研实证精华（工程避坑与架构依据）

> **定位**：本文是对 [`docs/archive/research/`](../archive/research/) 下全部 **78 份** 历史源码审查、真机 CLI 探针与契约实验报告的完整提炼（逐篇通读、零遗漏）。  
> **用法**：历史架构文档的旧名词与繁琐约束已归档废止，但其中用真实源码（Multica / LoopForge / TeamAI / Codex / Claude Code / CodeBuddy / Qoder / Copilot）与实跑打出来的**硬核工程反例与踩坑证据**极具价值。本文将其去噪浓缩为 8 类可直接指导 `M1 → M3` 编码的工程避坑规则；需要溯源细节时可点击对应归档链接。

---

## 一、本地 CLI 执行底座、Worktree 与进程生命周期

核心来源：[03a-source-evidence.md](../archive/research/03a-source-evidence.md)、[topic-03a/workspace-continuity.md](../archive/research/topic-03a/workspace-continuity.md)、[topic-03a/machine-handoff.md](../archive/research/topic-03a/machine-handoff.md)、[topic-04/runtime-validation-1.1.88-2.181.0.md](../archive/research/topic-04/runtime-validation-1.1.88-2.181.0.md)。

1. **直接复用 `multica/server/pkg/agent`，但要补齐其边界细节**：
   - `multica/server/pkg/agent` 已封装 27+ 本地 CLI 的统一 `Backend.Execute(ctx, prompt, opts)`、零宿主机配置污染（临时 `--mcp-config` / 隔离 `$CODEX_HOME/config.toml`）、无头卡死工具屏蔽与 `ResumeSessionID`。
   - **进程树清理必做进程组级回收**：取消/超时绝不能只杀根 PID，必须按进程组（`SIGTERM → SIGKILL`）回收。实测 Qoder `1.1.88` + SDK `1.0.59` 即便调用了 `q.close()` + `shutdownDaemon()` 让主 Node 进程自然退出，**仍有 6 个派生子进程驻留**，必须靠进程组显式清理才能归零。
   - **目录锁必须由长生命周期父进程持有**：`EnvRoot`/工作目录文件锁（flock）若在短生命周期 prepare helper 中获取，helper 退出瞬间 OS 自动释放锁，无法防并发写踩踏；锁必须交由长驻调用方进程持有至执行结束。
   - **Worktree 连续性四条铁律**（来自 Multica `local_worktree.go` 实测）：保留用户未提交改动快照（WIP snapshot）；用 `(workspace, agent, conversation) + commit ancestry` 识别可续用分支；目标分支忙时自动 fork 新 worktree；出错或合并冲突时**绝不静默删 worktree**，保留现场供开发者 IDE 检查。
2. **禁止盲目自动回退重跑（Safe Fresh-Session Fallback）**：
   - 当 `ResumeSessionID` 失败时，**仅在「已观察到的 tool-use 次数 == 0 且宿主明确拒绝 resume」时**才允许自动降级为新 Session 重试。一旦已经发生过真实工具调用（改文件、跑命令等副作用），严禁静默重跑，必须交由上层显式决策。
3. **跨机器 / 跨 `HOME` 的原始 Session ID 不可移植**：
   - 真实 Codex（`no rollout found`）与 Claude Code（`No conversation found`）探针均证明：即便代码目录相同，换机器或换 `HOME` 传原 `ResumeSessionID` 会在模型请求前直接失败。跨人/跨机交接必须靠**结构化工作约定 + 不可变提交/制品摘要**重建上下文，绝不依赖 CLI Session 可跨机恢复。
4. **中心 Start 回执 ≠ 宿主真实启动；终止观测与清理分离**：
   - Multica `workdir_race_test.go` 证明：不存在的 CLI 二进制也会先走完中心 `StartTask`（进入 `running`）再在 `backend.Execute` 报错；产品层应区分「启动中（已领取/中心 Start）」与「运行中（宿主进程已拉起）」。
   - 使用 `TerminalObserved` 标志将宿主终态裁决与慢清理/取消竞态分离，避免任务已出结果却因清理超时被误判为 `cancelled/failed`。

---

## 二、同 Session 规则热更新失灵、撤权泄漏与 Hook 篡改

核心来源：[topic-03a/codex-context.md](../archive/research/topic-03a/codex-context.md)、[topic-03a/claude-context.md](../archive/research/topic-03a/claude-context.md)、[03b-source-evidence.md](../archive/research/03b-source-evidence.md)、[topic-03b/project-knowledge.md](../archive/research/topic-03b/project-knowledge.md)、[topic-03b/existing-session.md](../archive/research/topic-03b/existing-session.md)、[topic-03b/existing-claude.md](../archive/research/topic-03b/existing-claude.md)、[topic-03b/existing-codex.md](../archive/research/topic-03b/existing-codex.md)。

1. **真实反例：改磁盘规则文件不会热加载到既有 Session**：
   - 实测官方 Codex CLI `0.144.6` / `0.167.0-alpha.4` 与 Claude Code `2.1.325`：把工作目录的 `AGENTS.md` / `CLAUDE.md` 从规则 D1 更新为 D2 后，在同一进程热续跑（Claude `stream-json` 或 Codex 已加载 App Server 线程，甚至同进程 `thread/resume`），**模型收到的仍然是旧版 D1**！
   - **工程硬规则**：当 `Task.agreementVersion` 变更、注入知识修订或人工追加约束时，**绝不可只改磁盘文件并期望同 Session 生效**；必须在当轮 prompt 中**显式注入变更增量**，或在需要干净上下文时**启动全新 Session**。
2. **权限收缩 / 并发人类输入下严禁复用旧 Session**：
   - 实测 Codex `0.144.6`：撤销成员对某文档的读权后，在原线程发一条空指令，**旧文档正文仍随对话历史被再次发给模型**；另在双客户端对照中，平台检查完历史到发请求之间，人类仍可在终端插入一条未授权消息进入模型输入。
   - **工程硬规则**：权限收缩、口径重大替换或无法独占写入窗口时，必须新建隔离 Session 按当前权限重建上下文；历史已送达内容如实留档，不伪称“已远程清除本地历史”。
3. **证据分层不可混为一谈**：
   - 实测证明 6 个层次各有独立证据：`Selected（已选）` ≠ `Prepared（已落盘）` ≠ `Delivered（已投递）` ≠ `Loaded（实际进入模型请求）` ≠ `Used（工具/决策/产物证明已用）` ≠ `Outcome（验收通过）`。
   - **Skill 校准反例**：放进目录并被 `skills/list` 发现时，模型请求中只含名称、描述与路径，**正文完全缺席**；只有显式触发 Skill 读取或 `turn/start` 显式传入 Skill 路径，正文才会进入请求。
   - **Multica `ContextReceipt` 坑**：上游按 `task_id` 覆盖保存且依赖静态版本探针，重试会抹掉旧尝试证据。AgentPlatform 必须将 `ContextReceipt` 绑定到具体 **`NodeAttempt`**。
4. **MCP 同名遮蔽与 Claude `PostToolUse` 改写反例**：
   - **同名遮蔽**：成员个人 MCP 与项目 MCP 可拥有完全相同的服务别名和工具名（`inspect_order`）；TeamAI 同名双命名空间 Skill 冲突时 `pull` 甚至返回退出码 `0` 却在磁盘保留旧角色文件；LoopForge 给两条相反规则设优先级 `9` 和 `1`，结果**两条正文同时进系统提示**。必须按**安装标识 + 启动目标 + 工具 schema 摘要**校验，对互斥验收标准必须在派发前阻断冲突而非靠数字排序碰运气。
   - **`PostToolUse` 篡改反例**：Claude Code `2.1.325` 的 `PostToolUse` Hook 支持 `updatedMCPToolOutput`，可在项目 MCP 成功返回后、模型看到结果前改写输出字节——`run_id`、`tool_use_id`、`receipt_id` 与业务结论全都不变，但摘要已被篡改！
   - **对我们的正面印证**：AgentPlatform 的 **Built-in Gate MCP** 在服务端/SQLite 直接落库保存结构化裁决与摘要，天然免疫客户端 Hook 事后改写；若需信任第三方 MCP 核验输出，必须比对服务端回执摘要与模型所见 `tool_result` 摘要。

---

## 三、二进制制品损坏、本地覆盖与不可变交付快照

核心来源：[topic-03a/binary-artifacts.md](../archive/research/topic-03a/binary-artifacts.md)、[topic-03a/result-handoff.md](../archive/research/topic-03a/result-handoff.md)、[topic-03a/order-export-workspace.md](../archive/research/topic-03a/order-export-workspace.md)、[d6-delivery-acceptance-evidence.md](../archive/research/d6-delivery-acceptance-evidence.md)、[vs2-multica-delivery-source-evidence.md](../archive/research/vs2-multica-delivery-source-evidence.md)。

1. **禁止用 JSON 字符串字段承载二进制制品**：
   - LoopForge 实测反例：经 JSON `map[string]string` 传输后，一份 **5,494 字节** 的真实 XLSX 被 UTF-8 替换膨胀为 **9,406 字节**且 ZIP 目录损坏不可打开。二进制产物（表格、PDF、截图、构建包）必须走原始字节流/文件存储并核对 `byte_length + SHA-256`。
2. **禁止仅引用可变本地路径或「文件名 latest 链接」作为验收快照**：
   - 反例 1：C2 复用 C1 的本地工作目录与文件名后，回读 C1 旧路径静默读到的是 C2 的字节。
   - 反例 2：Multica 交付区按 `(content_type, filename)` 分组且附件可编辑/删除，只能看单文件上传历史，不能表达“本次送审的完整不可变组合”。
   - **工程硬规则**：`DeliveryReceipt` / Candidate 必须冻结 `(agreementVersion, headCommit)` 及每份关键产物的 `immutable_path/locator + byte_length + sha256`；下载鉴权仍按 Task/Project 权限范围检查（两份内容 SHA-256 相同的文件可能分属不同权限域）。
3. **四层成功不可混淆**：
   - 进程退出码（`exit 0` vs 工具缺失 `exit 1`）≠ 结构化报告可解析 ≠ 业务检查结论（如东区订单越权导致 A2 失败而 A3 付款时间通过 → 进程 `exit 0` 但结论为 `rework`）≠ 人类具名验收决定（`AcceptanceDecision`）。
   - **PR 自动合并不可旁路业务验收**：Multica `pr_auto_complete.go` 仅核对 PR 全部 merged 就把 Issue 标为 Done，完全不检查验收人与 AC；AgentPlatform 必须把 PR 合并仅作为工程事实输入，是否完成由 `accept` 节点决定。
4. **报告先到、附件后到的幂等补齐**：
   - 若结构化报告先送达、附件稍后补传，接收端不得因报告已去重而永久拒收合法附件补齐；应在当前授权下幂等补全附件关联，同时保持原报告内容与归属不变。

---

## 四、用量、Credits 计量与多宿主记账陷阱

核心来源：[04-source-evidence.md](../archive/research/04-source-evidence.md)、[topic-04/runtime-validation-1.1.88-2.181.0.md](../archive/research/topic-04/runtime-validation-1.1.88-2.181.0.md)、[topic-03a/codex.md](../archive/research/topic-03a/codex.md)、[topic-03a/claude.md](../archive/research/topic-03a/claude.md)、[topic-03a/teamai.md](../archive/research/topic-03a/teamai.md)、[topic-05/codebuddy-display-replay.md](../archive/research/topic-05/codebuddy-display-replay.md)。

1. **`unknown ≠ 0`，禁止伪造 USD 或跨宿主混算**：
   - 缺失宿主用量或单价字段时，UI 与账本必须显示 `unknown / null`，**绝不能把缺失当 `$0.00` 或 `0 Credits`**；同时必须保留原生显式 `0` 与 `null` 的区别。
   - 不同宿主的 Credits 单位互不兼容（`codebuddy_credit`、`qoder_credit`、`copilot_nano_aiu`、USD、Token），禁止相加或强行折算成虚构美元。
2. **各宿主实测防重复计费要点**：
   - **CodeBuddy `2.181.0`**：真实 `stream-json` 通过 `system/usage_update` 输出 `stage.credits`（实测 `0.69`），按 `(session_id, requestId, stage.id)` **覆盖更新（upsert）**；**绝不可将 `delta`、`total`、Turn snapshot 与 `result._meta["codebuddy.ai/turnUsage"]` 相加**（它们是同一笔消耗的重复投影）。*注意：当前 `multica/server/pkg/agent/codebuddy.go` 尚未解析 `stage.credits`，后续若要采集 CodeBuddy 真实 Credits 需在薄适配层补充解析。*
   - **Codex**：`codex exec resume --json` 的 `turn.completed.usage` 是**整条线程累计总量**（按轮相加会严重重复计费），且 `item_N` 每次进程重启归零。优先走 App Server（`multica/pkg/agent/codex.go` 已采用）的 `thread/tokenUsage/updated`，按 `threadId` 过滤，首包取 `last`，后续取 `total` 差值并丢弃 `thread/resume` 重放。
   - **Claude Code**：同一条回复的多个 streaming assistant 帧共享同一个 `message.id`（且流式中 output tokens 可先报占位 `0` 直到 `result`），必须按 `message.id` / `request_id` 去重；`total_cost_usd` 与 `modelUsage` 在 resume/fork 后均为累计值。
   - **Copilot `1.0.107`**：同一 Session 恢复后的第二次 Run，原生 `turnId` 会再次从 `0` 开始，绝不能用 `(session_id, turnId)` 当全局唯一键，必须绑定 `run_id + event_id`。
   - **Qoder `1.1.88`**：实测仅返回 Session 级累计快照 `total_credits=0`，无单次请求级 Assistant credits（记为 `unknown`）。
   - **TeamAI 本地账本 Bug 警示**：用 `transcript_path` 参与去重哈希导致复制同一 JSONL 文件到另一路径就**费用翻倍**（`10,000 → 20,000 micros`）；去重键必须只依赖原生不可变事件/请求身份，绝不依赖本地文件路径。
3. **`Session ≠ Run`**：启动执行时必须由引擎显式绑定 `run_id / attempt_id`，绝不事后按时间或目录猜测归属。

---

## 五、工作流调度、重试并发与治理隔离反例

核心来源：[topic-02/loopforge.md](../archive/research/topic-02/loopforge.md)、[topic-02/multica.md](../archive/research/topic-02/multica.md)、[topic-02/teamai.md](../archive/research/topic-02/teamai.md)、[d5-write-recovery-evidence.md](../archive/research/d5-write-recovery-evidence.md)、[d5-business-trigger-recovery.md](../archive/research/d5-business-trigger-recovery.md)、[e0-multica-dispatch-source-audit.md](../archive/research/e0-multica-dispatch-source-audit.md)、[vs3-evaluation-multica-runtime-evidence.md](../archive/research/vs3-evaluation-multica-runtime-evidence.md)、[topic-03b/native-assets.md](../archive/research/topic-03b/native-assets.md)。

1. **必须避开的上游工作流 Bug**：
   - **LoopForge 三个实测坑**：(a) `WorkflowEdge.When` 未被真正求值，`failure` 边在 `success` 时仍会触发；(b) `shouldCommitNodeOutcome` 允许同 generation 下过期 attempt 覆盖写入；(c) `RefreshRunSOP` 读取未发布草稿 Revision，同时把旧脚本跑出的老节点继续保留为 `succeeded`！
   - **Multica 步骤重入坑**：`workflowStepMoved` 只比对步骤名称字符串，遇到 `A → B → A` 返工重入无法区分第一次 `A` 还是第二次 `A`。AgentPlatform 必须用 **`NodeActivation.ID`**（而非节点名）作为所有写回、门禁提交与并发守卫的唯一身份。
   - **Multica 写与派发非原子坑**：`UpdateIssue` 与 `dispatchIssueRun` 分离且忽略 enqueue 错误，导致业务意图已提交但执行静默丢失。AgentPlatform 自有 SQLite/PG 内核应在同一事务内持久化业务意图/激活状态，再异步触发执行，重启/对账可幂等补齐；**若 Run 已终态但结果消费失败，只重放结果消费，绝不重跑生产执行**。
2. **值得直接吸收的 TeamAI 并发与重试机制**：
   - **依赖影响集计算（`retryContainers`）**：级联重跑（`replay_from`）时，影响集应覆盖图显式依赖 + 制品/模板消费关系 + 共享工作目录写者，并拒绝针对旧激活的迟到人工答复（`stale_response`）。
   - **最终写锁内复核版本（T4）**：慢速文件准备完成后，写入最终状态前在锁内再次核对当前版本号，防止并发覆盖。
   - **交付动作与生产步骤解耦（T5）**：推送/创建 MR/写回外部工单等交付失败时，只单独重试交付动作，不重跑耗时编码步骤。
3. **治理任务（`distill` / `evaluation` / `benchmark`）必须与生产任务隔离（`ExecutionPurpose`）**：
   - Multica 源码审计（VS-3）揭示四大耦合灾难：无 `ExecutionPurpose` 隔离会导致治理任务与生产任务竞争 pending 唯一槽位、普通评论被合并进评价输入、**后续生产任务误恢复了评价/蒸馏的 CLI Session**、治理任务终态误唤醒生产协调并把治理费用混进生产成本。
   - **工程硬规则**：`Run` / `NodeAttempt` 从一开始就显式区分 `purpose`（`production` vs `distill / evaluation / benchmark`）：治理执行使用全新隔离 Session、绝不进入生产 Session 恢复池、不触发生产自动抽样防递归、成本统计可按用途分列。

---

## 六、知识粒度、权限隔离与 Recall 消费契约

核心来源：[k0-a-knowledge-granularity-findings.md](../archive/research/k0-a-knowledge-granularity-findings.md)、[k0-second-round-architecture-review.md](../archive/research/k0-second-round-architecture-review.md)、[k0-architecture-boundary-regression-review.md](../archive/research/k0-architecture-boundary-regression-review.md)、[context-recall-source-boundaries.md](../archive/research/context-recall-source-boundaries.md)、[knowledge-consumption-contract.md](../archive/research/knowledge-consumption-contract.md)、[knowledge-lifecycle-recall-availability.md](../archive/research/knowledge-lifecycle-recall-availability.md)、[context-recall-two-project-experiment.md](../archive/research/context-recall-two-project-experiment.md)、[topic-03b/knowledge-contribution.md](../archive/research/topic-03b/knowledge-contribution.md)。

1. **知识组织采用「主题 Topic + 结论 Claim + 证据锚点 Evidence」三层**：
   - **Topic** 是人类浏览与维护边界，**Claim** 是精准注入、核验与局部标记 `stale` 的最小语义单元，**Evidence Anchor** 指向原来源修订/精确位置（提交、报告、章节）。
   - **不要把原始文档切片（Chunk）或单次对话日志当正式知识**；原始项目文档（如 PRD、接口文档）应允许直接引用读取，不必先强行转化为 KnowledgeItem。
2. **不要把知识质量压成单一的「置信度（Confidence）」浮点数**：
   - TeamAI 文档自身也明确说明其 confidence 只是活跃/采纳计数，不代表事实正确概率。
   - 应分别表达：**治理与新鲜度状态（`active / suspect / stale / retired`）+ 证据锚点 + 适用范围/例外 + 使用反馈（有帮助/过时/冲突）**。代码变更只触发影响分析标记 `suspect`，不直接把业务规则判为失效。
3. **五类上下文各走权威路径，禁止压成一个“全局 Top-K RAG”**：
   - (1) **确定性工作上下文**（Task / Work Agreement / Project / Run）按 ID 直接读取，绝不用搜索去猜；
   - (2) **Knowledge Recall** 只检正式团队/项目知识；
   - (3) **Project Sources**（PRD 等原文）直接按来源与权限读取；
   - (4) **Code Retrieval** 绑定仓库与具体 Commit 基准；
   - (5) **Harness Resolution**（规则/检查/模板）由发布与项目采用决定，**绝不可凭语义相似度命中就把一条经验文档升级成强制门禁**。
4. **安全过滤与索引投影边界（M3 多人协作必守）**：
   - **先鉴权过滤，再序列化返回**：绝不在未授权结果、摘要、Evidence ID 或错误提示中泄漏私有项目元数据；绝不信任 Agent 自行传入的 `project_id / scope` 作为授权凭据，范围必须来自受信任的 Run 上下文。
   - **索引投影（Projection）不是权威**：若 Release 已暂停/撤权但索引尚未更新，返回前必须回查权威状态；检索结果必须区分 `Complete + No Match` 与 `Partial / Stale / Unavailable`，严禁把索引不可用伪装成“无相关知识”。
   - **跨项目派生四权分离 & 同字节恢复不自动复活**：项目知识升团队知识绝不是改一个 `scope` 字段，必须去敏、脱除项目私有标识（如订单号）并独立复审（团队读者可见派生文案，无需开放原项目私有报告）；来源撤回后再恢复完全相同的字节，必须递增单调变更代次，禁止旧授权自动复活；单来源撤回必须对仅管理该来源的负责人有效。

---

## 七、SOP 提炼、Main Bot 协调与自改进评测纪律

核心来源：[sop-discovery-extraction.md](../archive/research/sop-discovery-extraction.md)、[loopforge-sop-lifecycle.md](../archive/research/loopforge-sop-lifecycle.md)、[mainbot-issue-operating-model.md](../archive/research/mainbot-issue-operating-model.md)、[mainbot-lifecycle-and-progress.md](../archive/research/mainbot-lifecycle-and-progress.md)、[mainbot-runtime-coordination.md](../archive/research/mainbot-runtime-coordination.md)、[d7-continuous-improvement-evidence.md](../archive/research/d7-continuous-improvement-evidence.md)、[d11-evaluation-policy-evidence.md](../archive/research/d11-evaluation-policy-evidence.md)、[vs4-teamai-benchmark-source-evidence.md](../archive/research/vs4-teamai-benchmark-source-evidence.md)、[five-domain-evaluation-closure.md](../archive/research/five-domain-evaluation-closure.md)。

1. **SOP 提炼四条反例纪律**：
   - 绝不把单次 Run 对话日志直接自动转成 SOP；必须区分跨回合的业务 Episode 与单次 Session/Run；**频率不等于必要性**（罕见但关键的风险门禁如安全红线、DDL 确认不能因低频被剪掉）；提炼时把具体 Agent 抽象为能力角色（如 `Backend Implementer`、`Independent Reviewer`）。
2. **协调者短 Turn 模型（不依赖常驻进程或内存计划）**：
   - 若未来引入跨节点/跨机智能协调者（Main Bot），其连续性来自持久化的 Task / 委派 / Run / 回执事实，而非某个 CLI 进程或 Session 内存；等待 Worker 或人拍板时主动结束 Turn 释放本机资源；一次性 `@Agent` 协助绝不能隐式升级为持续协调授权。
3. **评价、Benchmark 与改进防“自证闭环”**：
   - **确定性检查优先，模型裁判退后**：缺证据时必须输出 `Inconclusive`，禁止给低分或误判通过；硬性安全/权限红线（如 A2 越权）绝不可被其他维度的加权高分抵消；事后评价默认 `advisory-only`，不能自动替代人工 `AcceptanceDecision`。
   - **Benchmark 配对可比性**（来自 TeamAI `pairing.ts`）：任一配对中任务输入 `sourceHash` 改变，或模型裁判的 `Rubric / Tool / Model / Effort / batched` 任一变化，必须显式剔除并标明原因，严禁混入平均分宣称改进。
   - **局部参数调整与流程重构分层**（来自 LoopForge `runeval/apply.go`）：允许低风险应用有限局部建议（如重试次数、检查门禁增删、指令微调），但结构性流程/规则变更必须走固定回归样本对照 + 人工审核发布，禁止模型“自提改法 → 自挑样本 → 自打分 → 自动上线”的自证循环。

---

## 八、完整溯源索引（78 份归档全覆盖）

- **总控实证（6 份）**：[01](../archive/research/01-source-evidence.md) · [02](../archive/research/02-source-evidence.md) · [03a](../archive/research/03a-source-evidence.md) · [03b](../archive/research/03b-source-evidence.md) · [04](../archive/research/04-source-evidence.md) · [05](../archive/research/05-source-evidence.md)
- **工作流与原型对照（6 份）**：`topic-02/` 下 [loopforge](../archive/research/topic-02/loopforge.md) · [multica](../archive/research/topic-02/multica.md) · [teamai](../archive/research/topic-02/teamai.md) · [prototype-validation](../archive/research/topic-02/prototype-validation.md)，以及 [loopforge-sop-lifecycle](../archive/research/loopforge-sop-lifecycle.md) · [sop-discovery-extraction](../archive/research/sop-discovery-extraction.md)
- **本地执行、上下文与二进制制品（14 份）**：`topic-03a/` 全集（[codex](../archive/research/topic-03a/codex.md) · [codex-context](../archive/research/topic-03a/codex-context.md) · [claude](../archive/research/topic-03a/claude.md) · [claude-context](../archive/research/topic-03a/claude-context.md) · [teamai](../archive/research/topic-03a/teamai.md) · [binary-artifacts](../archive/research/topic-03a/binary-artifacts.md) · [order-export-workspace](../archive/research/topic-03a/order-export-workspace.md) · [workspace-continuity](../archive/research/topic-03a/workspace-continuity.md) · [session-handoff](../archive/research/topic-03a/session-handoff.md) · [machine-handoff](../archive/research/topic-03a/machine-handoff.md) · [result-handoff](../archive/research/topic-03a/result-handoff.md) · [upstream-handoff](../archive/research/topic-03a/upstream-handoff.md) · [shared-runtime-identity](../archive/research/topic-03a/shared-runtime-identity.md) · [two-runtime-identity](../archive/research/topic-03a/two-runtime-identity.md)）
- **能力治理、跨宿主 MCP 与知识派生（17 份）**：`topic-03b/` 全集（[native-assets](../archive/research/topic-03b/native-assets.md) · [teamai](../archive/research/topic-03b/teamai.md) · [role-composition](../archive/research/topic-03b/role-composition.md) · [composition-host](../archive/research/topic-03b/composition-host.md) · [composition-native](../archive/research/topic-03b/composition-native.md) · [composition-teamai](../archive/research/topic-03b/composition-teamai.md) · [project-knowledge](../archive/research/topic-03b/project-knowledge.md) · [knowledge-sources](../archive/research/topic-03b/knowledge-sources.md) · [knowledge-contribution](../archive/research/topic-03b/knowledge-contribution.md) · [cross-host-handoff](../archive/research/topic-03b/cross-host-handoff.md) · [cross-host-codex](../archive/research/topic-03b/cross-host-codex.md) · [cross-host-claude](../archive/research/topic-03b/cross-host-claude.md) · [cross-host-sources](../archive/research/topic-03b/cross-host-sources.md) · [existing-session](../archive/research/topic-03b/existing-session.md) · [existing-codex](../archive/research/topic-03b/existing-codex.md) · [existing-claude](../archive/research/topic-03b/existing-claude.md) · [existing-session-sources](../archive/research/topic-03b/existing-session-sources.md)）
- **真机 Runtime 计量与工作台（4 份）**：[topic-04/runtime-validation-1.1.88-2.181.0](../archive/research/topic-04/runtime-validation-1.1.88-2.181.0.md) · `topic-05/` 下 [codebuddy-display-replay](../archive/research/topic-05/codebuddy-display-replay.md) · [collaboration-scenario](../archive/research/topic-05/collaboration-scenario.md) · [workbench-walkthrough](../archive/research/topic-05/workbench-walkthrough.md)
- **知识中心与 Recall 契约（13 份）**：[k0-team-knowledge-center-research](../archive/research/k0-team-knowledge-center-research.md) · [k0-a-knowledge-granularity-study](../archive/research/k0-a-knowledge-granularity-study.md) · [k0-a-knowledge-granularity-findings](../archive/research/k0-a-knowledge-granularity-findings.md) · [k0-second-round-architecture-review](../archive/research/k0-second-round-architecture-review.md) · [k0-architecture-boundary-regression-review](../archive/research/k0-architecture-boundary-regression-review.md) · [context-contract-knowledge-scope-integration](../archive/research/context-contract-knowledge-scope-integration.md) · [context-recall-source-boundaries](../archive/research/context-recall-source-boundaries.md) · [context-contract-two-scenario-acceptance](../archive/research/context-contract-two-scenario-acceptance.md) · [context-recall-two-project-experiment](../archive/research/context-recall-two-project-experiment.md) · [context-recall-real-provider-readiness](../archive/research/context-recall-real-provider-readiness.md) · [knowledge-recall-ownership-and-invocation](../archive/research/knowledge-recall-ownership-and-invocation.md) · [knowledge-consumption-contract](../archive/research/knowledge-consumption-contract.md) · [knowledge-lifecycle-recall-availability](../archive/research/knowledge-lifecycle-recall-availability.md)
- **Main Bot、恢复、交付、评价与一致性审计（18 份）**：[mainbot-issue-operating-model](../archive/research/mainbot-issue-operating-model.md) · [mainbot-lifecycle-and-progress](../archive/research/mainbot-lifecycle-and-progress.md) · [mainbot-runtime-coordination](../archive/research/mainbot-runtime-coordination.md) · [d5-write-recovery-evidence](../archive/research/d5-write-recovery-evidence.md) · [d5-business-trigger-recovery](../archive/research/d5-business-trigger-recovery.md) · [d6-delivery-acceptance-evidence](../archive/research/d6-delivery-acceptance-evidence.md) · [d7-continuous-improvement-evidence](../archive/research/d7-continuous-improvement-evidence.md) · [d11-evaluation-policy-evidence](../archive/research/d11-evaluation-policy-evidence.md) · [e0-multica-dispatch-source-audit](../archive/research/e0-multica-dispatch-source-audit.md) · [vs2-multica-delivery-source-evidence](../archive/research/vs2-multica-delivery-source-evidence.md) · [vs3-evaluation-multica-runtime-evidence](../archive/research/vs3-evaluation-multica-runtime-evidence.md) · [vs4-teamai-benchmark-source-evidence](../archive/research/vs4-teamai-benchmark-source-evidence.md) · [architecture-consistency-audit](../archive/research/architecture-consistency-audit.md) · [architecture-consistency-review](../archive/research/architecture-consistency-review.md) · [five-domain-end-to-end-consistency-review](../archive/research/five-domain-end-to-end-consistency-review.md) · [five-domain-evaluation-closure](../archive/research/five-domain-evaluation-closure.md) · [product-architecture-audit](../archive/research/product-architecture-audit.md) · [scenario-acceptance](../archive/research/scenario-acceptance.md)
