# 03 · 里程碑路线与当前 M1 目标

全仓库统一采用单一里程碑编号 **`M0 → M1 → M2 → M3`**（废止历史文档中并存的 `P0–P5 / S0–S2 / E0–E4 / VS0–VS5` 多套代号）。

---

## M0 · 调研收敛与试点基线（已完成）

- 完成试点项目 **ReportHub**（`/Users/scwen/ReportExcel`）121 条提交的只读返工根因、CI 缺口与后端 9 条红线自动化可行性盘点（[s0-channel-and-pilot-baseline.md](../research/s0-channel-and-pilot-baseline.md)）。
- 完成 LoopForge 本机直跑、Multica、TeamAI 源码实测与端到端实践（OK 平台）吸收，确立自主可演进的 Go + SQLite/PG + React/TS 架构基线（[upstream-runtime-and-e2e-findings.md](../research/upstream-runtime-and-e2e-findings.md)）。

---

## M1 · 本地端到端可观测内核 + ReportHub 真实测验（当前阶段）

**目标**：基于 [02-system-architecture.md](02-system-architecture.md) 的长期代码骨架，跑通首个真正可看、可控、可单步重试的本地端到端闭环（CLI + 本地单页 Web UI），并在 ReportHub 上完成真实测验。

### M1 内置 5 步标准交付流程模板（支持按需跳过前置步骤）

1. **`clarify`（需求访谈与知识前置强注入）**
   - 自动强注入项目已知架构与避坑知识，记录 `ContextReceipt`；
   - AI 先复述核心理解，再通过 Built-in Gate MCP 提交三段式草稿（原文依据 AC / 显式标注“推断待确认” / 待确认问题选择题与开放题）及简要可行性评估；
   - 存在未决项时暂停在 **HumanGate**，人在 Web 卡片逐题拍板后冻结 Work Agreement。
2. **`plan`（施工图方案与对抗自审）**
   - 注入方案硬纪律：依赖图自底向上排序、垂直切片、单步 ≤5 文件、每 2–3 步插入验证检查点、输出前执行“假设作者过度自信”的对抗自审；
   - 技术 trade-off 汇总为选择题卡供人确认，确认后才动代码。
3. **`implement`（手术刀式编码与分仓确定性自检）**
   - 直接在本机目录或新建 `git worktree` 调用本机 CLI 编码（简单优先 / 范围纪律「发现但不碰」/ 关键路径先测后写）；
   - 自动运行目标仓库 Checker Profile（编译、单测、Lint、增量 diff 静态红线），失败自动回灌同节点自修。
4. **`review`（异构模型交叉审查与结构化交付回执）**
   - 默认调用与编码异构的模型别名（如 `reviewer` → Codex），按「改善即批准 + 6 条安全红线 + 对照 AC」审查真实 `git diff`；
   - 自动汇总**意图级 Review 摘要**与 **DeliveryReceipt**（AC 覆盖、改动范围、“发现但不碰”清单、Checker 原始结论、人工需确认项）。
5. **`distill`（交付后轻量知识蒸馏）**
   - 基于本次 Review 批注、返工原因或 `knowledge_feedback` 提炼 0–2 条带证据锚点的知识/红线候选；
   - 人在 Web 一键确认入库，下一条任务启动 `clarify` 时立即自动前置强注入。

### M1 本地单页 Web UI（严格收敛为 3 个核心视图）

1. **任务列表与创建**：创建任务（直接输入需求，或可选通过插件拉取外部 Issue）+ 绑定本机已有仓库目录（可选建 `git worktree`）+ 选择流程模板与模型别名档。
2. **实时节点流与单步控制**：5 步状态条 + 实时流式输出与工具调用轨迹 + Built-in Gate 裁决详情 + Checker 原始报告 + **单节点独立重试**（支持临时换模型/补充人工说明，可选“仅重跑本节点”或“从本节点级联重跑”）。
3. **人机决策与交付收口面板**：
   - 待确认问题表单（选择题 + 开放题），提交即唤醒继续；
   - 意图级 Review 与 DeliveryReceipt 预览（可选一键回写外部工单）；
   - 知识候选一键采纳 / 丢弃与过期知识复核提醒。

### M1 验收标准（基于 ReportHub 真实测验）

1. 在 ReportHub 仓库上完整跑通 1 条测验任务的 5 步闭环，Web 页面全程实时可见运行节点、流式工具轨迹、Gate 裁决与 Checker 报告；
2. 首批接入 ReportHub 确定性 Checker（增量红线 R1 Service 禁抛 `RuntimeException` / R8 Mapper XML 禁 `${}` / R9 明文密钥与敏感日志 + R4 DDL / R7 Controller 契约人工提醒 + 后端 Maven 与 `reporthub-table` 现成单测/`oxlint`/`tsc -b`）；
3. 首批前置强注入 ReportHub 已知避坑知识（CORS 归属、WASM MIME、老构建节点与 Vite 7.x 兼容、上游响应样例先行）；
4. 实测验证至少 1 次**单节点独立重试（含临时换模型或加提示）**、1 次 **Built-in Gate 漏交同 Session 自动续跑**、以及第 1 次测验 `distill` 入库的知识在第 2 次测验启动 `clarify` 时被真实前置注入。

---

## M2 · 多需求吃狗粮、条件分支与多 Worktree 动态扇出

在用 M1 连续跑完 **3–5 条不同规模的 ReportHub 真实需求**（小 Bug、纯后端、前后端协同）后，基于真实断点推进：

- 启用 **条件分支与 `skipped` 终态收敛**（例如可行性评估低分走人工澄清分支、纯后端任务自动跳过前端节点）；
- 启用 **多 worktree 动态扇出 / 汇聚**（方案拆解出多仓库或多模块后，按 `branchKey` 为每路派生独立 worktree 并行编码与检查，全部通过后汇合审查）；
- 开放 **可编辑轻量流程模板**（步骤可增删改，每步可配置交接对象 `human / agent / sop / parallel` 与前进/打回目标）；
- 开展知识飞轮二次复用效果校准与老化退场验证。

---

## M3 · 团队化协作与标准 API 集成

- 启用 `internal/repo/postgres` 仓储实现，支持团队共享部署与成员权限控制；
- 用标准 HTTP / Webhook 适配器接入 GitLab/GitHub MR、飞书文档与外部工单系统，**完全移除 M1 阶段临时可选的本地 CLI 桥接**；
- 引入团队级度量与 Harness 对照回归（Benchmark），闭环组织级双飞轮。
