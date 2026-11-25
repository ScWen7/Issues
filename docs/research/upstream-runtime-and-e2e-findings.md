# 上游底座实测与端到端实践吸收（2026-11-25）

- 记录日期：2026-11-25
- 服务设计：[01 产品定位与工程不变量](../architecture/01-product-and-invariants.md) · [02 系统架构与模块蓝图](../architecture/02-system-architecture.md) · [03 里程碑路线与当前 M1 目标](../architecture/03-roadmap.md)
- 说明：汇总 2026-11-23 至 2026-11-25 对 LoopForge 本机直跑闭环（S1 真机验证）、TeamAI、Multica 源码实测，以及外部端到端 AI 研发实战案例（OK 平台九阶段与知识飞轮）的关键结论，作为 AgentPlatform 确立“自主可演进 Go + SQLite/PG + React/TS 内核、去 Multica CLI 长期强耦合、不以全量 LoopForge 作总底座”的决策证据。

---

## 1. LoopForge 本机直跑实测结论：什么值得吸收，为什么不当总底座

在独立分支上完成 LoopForge 本机直跑闭环（零平台 API Key、零 Docker 沙箱容器、CodeBuddy 实现 + Codex 审查 + 人工验收，真机跑通 8 节点与 10 节点完整交付 SOP）后，源码与真机体验清晰划出其“真资产”与“结构性包袱”：

### 1.1 实测证明可靠的单节点执行原语（值得吸收）

1. **内置 Gate MCP + 同 Session 续跑追讨**：以确定性 MCP 工具提交结构化裁决（`pass / rework / fail`），当模型漏调 Gate 时平台在原 CLI Session 上自动续跑追讨，可靠性显著高于纯 Prompt 要求输出 JSON。
2. **本机 CLI 零污染适配与流式观测**：
   - CodeBuddy / Codex 均可在不改写宿主机 `~/.codebuddy/settings.json` 与 `~/.codex/config.toml` 的前提下隔离注入运行配置；
   - Codex `0.170.0` 在 `codex exec --sandbox workspace-write`（`approval_policy=never`）下会拦截 MCP 工具调用，需显式传入 `-c mcp_servers.<id>.default_tools_approval_mode="approve"` 放行内置 Gate；
   - 实时流式事件与持久化 `waiting_approval` 挂起恢复让每个节点的过程可看可控。

### 1.2 不适合作为 AgentPlatform 总底座的 5 处结构性冲突

1. **云端多租户基因过重**：强绑定 MySQL（含存储生成列迁移）、多租户账号/权限、Docker 沙箱与远程 Runner 注册协议；本机直跑需持续打补丁兼容云端假设。
2. **工作区隔离克隆与本地开发体验冲突**：默认在隐藏运行目录下自动 `git clone` 仓库，开发者想在本机 IDE 直接介入修改缺少自然入口，“执行机 / 工作区 / 沙箱”概念挡在开工之前。
3. **自由工作模式与 SOP 模式割裂**：会话区（`chatbot/`）与 SOP 流水线是两套平行轨道和两套隔离工作区；从会话转 SOP 会重新开 Run、重克隆目录、断开既有上下文，造成“不知该在哪里开工”的心智分裂。
4. **原 `SOPPlaybook` 为半成品且已被前端移除**：后端 `IssueSOPBinding` 按 `workflowId` 去重（同 SOP 不能针对多仓实例化）、`DependsOn` 无硬阻塞、`Handoff` 仅拼接自然语言提示词、`requirementLifecycle` 仅投影第一条主泳道；前端「需求套餐」页面已被上游删除。
5. **SOP 图调度器能力偏原始（3 项硬伤）**：
   - **无法动态扇出**：仅支持画布静态并行边，无运行期按列表动态 Fan-out / Fan-in，且单 Run 共享工作区无法支撑多路并行改码；
   - **没有条件分支**：`WorkflowEdge.When` 仅有 `"success"`，且 `allSucceeded` 硬要求全图节点均为 `succeeded`，不支持条件路由与 `skipped` 终态收敛；
   - **重试僵硬**：重试任意节点必级联清空全部下游（`descendants`），且 `r.HasActiveNode()` 时拒绝重试，无法像 TeamAI 那样单节点独立重试或临时换模型/改参重跑。

---

## 2. Multica 与 TeamAI 的源码对照补充

结合实测与仓库源码核验，三家上游各自的优势与短板呈清晰分层：

1. **Multica（强在上层任务协作与可编辑流程模板）**
   - `IssueWorkflow` 只锁首尾锚点（`todo / done / cancelled`），中间列可自由增删改，每列显式指定交接给 `member / project_lead / creator / agent / squad`，带 `next_status_key / back_status_key` 与并发防踩踏锁（`workflowStepMoved`），心智极轻；
   - `Squad` 本质是 Leader Agent + 成员花名册（`role + skills`），靠 `@mention` 或子 Issue 动态分活，适合探索/拆解，但缺乏单端确定性门禁，依赖大段 Prompt 硬规则维持纪律。
2. **TeamAI（强在中层编排语义与模型配置）**
   - `aliases.yaml`（`strong / fast` 等别名）+ 多层级覆盖清晰优雅；支持单节点灵活重试、条件分支、清晰 YAML 接口与独立 git worktree；
   - 但实战中暴露执行层不可靠：依赖 Prompt 写 JSON 封套交接易被 Schema 裁剪、无头 CLI 黑盒难以观测过程、部分审批恢复路径存在断裂。

结论：**不把任何单一上游当作全能黑盒，也不把核心控制面长期绑定在外部 CLI 上**——借鉴 Multica 的轻量流程模板心智（Multica CLI 仅在 M1 作为可选外部桥接适配器，长期演进为自主原生 Task/Workflow 与标准 API/Webhook 集成）、借鉴 TeamAI 的编排语义与模型别名、吸收 LoopForge S1 实证的单节点确定性执行原语（Built-in Gate MCP + 本机 CLI 流式适配）。

---

## 3. 端到端研发实践（OK 平台案例）对 M1 的直接补强

2026 年公开的腾讯 OK 平台端到端研发实践（254 条需求中 172 条端到端自动完成、51% 在 2 小时内完成、547 条知识资产）从生产数据侧面印证了 AgentPlatform“双飞轮 + 门禁前置”的核心假设，并提供了可直接装入 S1 的 5 条实操纪律：

1. **需求侧是最大瓶颈**：采用访谈式先复述理解、逐层深挖、区分必需项与建议项，配合多维度可行性评估与四象限能力分流（简单单仓直接端到端、高风险/高复杂度人机协同、超范围人工主导）。
2. **方案是施工图而非提纲**：按依赖图自底向上排序、垂直切片优先、单步 ≤5 文件、每 2–3 步插检查点、输出前做“假设作者过度自信”的找茬自审；不确定决策汇总为结构化「待确认问题（选择题 + 开放题）」集中拍板。
3. **手术刀式编码三纪律**：简单优先（抵抗过度设计）、范围纪律（只碰方案文件，范围外问题记入“发现但不碰”）、关键路径先写失败测试再实现。
4. **改善即批准 + 6 条安全红线**：Review 严格区分阻塞性关键问题与非阻塞风格建议，减少无谓返工；同时对越权、鉴权中间件、SQL 参数化、敏感信息硬编码、边界入参校验、资源归属校验设零容忍红线；人工 Review 升级为意图级审查。
5. **知识飞轮的关键在于「前置强注入 + 老化退场」**：AI 不知道自己不知道什么，不能依赖被动召回，必须由平台在开工前按项目/仓库强制打包注入；同时通过交付后自动蒸馏、TTL 有效期、`knowledge_feedback` 降权与主干合入刷新防止过期知识污染上下文。

---

## 4. 下一步实证计划

基于以上全部证据，M1 在 `/Users/scwen/AgentPlatform` 按长期可演进的 Go + SQLite/PG + React/TS 架构落地本地端到端可观测内核，并以 `/Users/scwen/ReportExcel`（ReportHub）作为首次真实测验靶子，跑通 5 步闭环（`clarify → plan → implement → review → distill`）。具体架构与验收标准见 [02 系统架构与模块蓝图](../architecture/02-system-architecture.md) 与 [03 里程碑路线与当前 M1 目标](../architecture/03-roadmap.md)。
