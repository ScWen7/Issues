# S0 · 现有底座通道核验与试点项目只读基线盘点

- 核验日期：2026-11-19
- 对应主线：[03 里程碑路线与当前 M1 目标](../architecture/03-roadmap.md)（历史归档切片见 [mvp-vertical-slice.md](../archive/architecture/mvp-vertical-slice.md)）
- 核验边界：全程只读探查，不修改外部服务端状态、不改动试点项目任何文件；敏感凭据、账号与主机地址均已脱敏。

---

## 1. S0 核验结论摘要

1. **Multica CLI 读写底座能力已就绪，但存在 3 处开箱接入断点**  
   本机自建 Multica 服务端与 `Multica.app` 内置 CLI（`0.8.1`）已实测打通只读链路（`workspace list`、`project list`、`agent list`、`issue list`、`issue get`、`issue comment list`），且返回完整 `revision`、`metadata`、`parent_id`、`resolved_at` 字段。但 CLI 默认不在 `PATH`、登录态存放在 Desktop 命名 Profile、且 `--workspace-id` 必须传 36 位完整 UUID——**不封装直接交给成员使用，会复现高学习成本问题**。
2. **飞书只读通道（`lark-cli`）已安装但存在 2 小时过期隐患**  
   `lark-cli 1.0.100` 的 Bot 身份就绪，但个人 `user_access_token` 仅 2 小时即过期且无 refresh token（应用后台尚未启用刷新权限并发布新版本）。S1 试跑前必须二选一解决：确认 Bot 对 PRD 文档空间的只读授权，或在飞书应用后台启用 `Refresh user_access_token`。
3. **试点项目（ReportHub）真实返工主因不是“缺单测注解”，而是三类结构性缺口**  
   盘点 2026-10-15 至 2026-11-19 共 121 个非合并提交，真正造成多轮返工与回退的前三大原因是：
   - **上游接口/数据形态与预期不符**（即便写了 36 个单测仍连发 6 轮修补）；
   - **跨服务/环境/构建节点隐性约束未在开工前召回**（如 CORS 职责归属先加后回退、WASM MIME 连修两次、老构建节点 CPU 指令集兼容性连修两次）；
   - **多仓 CI/红线覆盖盲区与跨仓手工验收脱节**（4 个后端业务仓其实都已有 CI `maven-test`，真正漏掉 CI 的是已有 18 个单测的 `reporthub-table`、`reporthub-ui` 和 `reportHub-base`；9 条后端质量红线目前均无代码仓级静态检查；doc 仓验收表与代码仓测试结果割裂导致大量 AC 停在“待执行”）。

---

## 2. S0-A · 现有底座与外部来源通道核验

### 2.1 Multica 底座 CLI 通道（实测版本 `0.8.1`）

| 核验项 | 实测方式与结果 | 状态 |
|---|---|---|
| CLI 二进制位置与版本 | `/Applications/Multica.app/Contents/Resources/app.asar.unpacked/resources/bin/multica`，版本 `multica 0.8.1 (commit: b1ea927de)` | 已验证（默认不在 `PATH`） |
| 复用 Desktop 登录态 | 直接运行 `multica auth status` 报 `No server configured`；改用 `--profile desktop-<self-hosted-host>` 直接复用 `~/.multica/profiles/` 中的既有登录态，**免额外登录** | 已验证（需指定 `--profile`） |
| Workspace 与资源枚举 | `workspace list --output json` 返回完整 36 位 UUID；`project list`、`agent list`、`issue list --limit 5` 均正常返回 | 已验证（8 位前缀会报 `invalid workspace_id`） |
| Issue 详情读取 | `issue get <KEY> --output json` 成功，返回 28 个字段（含 `identifier`、`title`、`description`、`status`、`stage`、`revision`、`metadata`、`properties`、`parent_issue_id`、`assignee_id`、`updated_at`） | 已验证 |
| 评论列表读取 | `issue comment list <KEY> --output json` 成功，返回 16 个字段（含 `id`、`parent_id`、`author_id`、`author_type`、`content`、`attachments`、`resolved_at`、`revision`、`source_task_id`） | 已验证 |
| 写回评论 / 改状态 / `@mention` 通知 | 本次严格只读，未执行写操作 | **未知（待人工在测试 Issue 上实测）** |

**S0 暴露的成员接入断点（S1 必须消除）**：
1. `multica` 未加入 `PATH`；
2. Desktop Profile 与默认 `~/.multica/config.json` 分离；
3. Desktop Profile 未写入默认 `workspace_id`，且 `--workspace-id` 不兼容展示用的 8 位短前缀。

> **结论**：首期无需自研 MCP Server；只需在平台侧提供一份极薄的封装脚本 + Issue 协作 Skill（自动定位 `Multica.app` 内置 CLI、自动解析 Desktop Profile 与完整 `workspace_id`），即可让成员零重复登录地在 `qoder / codebuddy / agy / codex` 中读写 Issue。

### 2.2 外部需求来源通道（`lark-cli`）

| 核验项 | 实测结果 | 状态 |
|---|---|---|
| 二进制与版本 | `lark-cli version 1.0.100` | 已验证 |
| Bot 身份 | `status: ready`，`available: true` | 已验证 |
| User 身份 | `status: missing`（2 小时后 `user_access_token` 过期且无 `refresh_token`；工具明确提示应用后台未启用 `"Refresh user_access_token"` 并发布新版本） | **存在日常使用阻塞** |
| 读取一篇真实业务 PRD | 本次未指定目标文档链接，未执行读取 | **未知（待人工指定一篇 PRD 实测 Bot / User 可读性）** |

### 2.3 既有团队工程基线（`teamai` + `ai-dev-baseline`）

- 本机已安装 `teamai 0.30.0`，基线仓当前提交 `f445585`，已有 `teamwiki/`、`skills/common/ph/`、`skills/common/mr-check/`、`gate/checks/{pre-commit.sh,pre-push.sh}`、`scorers/`、`eval/`、`collector/`。
- `gate/defaults.conf` 默认 `PUSH_CHECK_CMD=""`；公共门禁已覆盖保护分支、分支命名、冲突标记、敏感路径与大文件，但各业务仓项目检查需通过 `.teamai-gate.conf` 自行补充。

---

## 3. S0-B · 试点项目（ReportHub）只读基线盘点

盘点范围：`/Users/scwen/ReportExcel` 下 8 个独立 Git 仓库（含 `reportHub-manage` 内嵌的 `reporthub-table`、`reporthub-ui` 两个前端工程），提交统计窗口为 `2026-10-15` 至 `2026-11-19`。

### 3.1 近期提交与真实返工根因分类

窗口内非合并提交分布：`reportHub-api` 31 条、`reportHub-manage` 42 条、`reporthub-authwdgj` 13 条、`reportHub-base` 3 条、`reportHub-app` 1 条、`reportHub-build` 1 条、`reportHub-doc` 30 条（其余仓少量同期运维提交）。

按真实返工与事后修补特征归为四类：

| 返工类别 | 真实提交证据（摘录） | 真实根因 | 对应四柱闭环解法 |
|---|---|---|---|
| **A. 上游接口/数据形态与预期不符** | `v0.0.24` 主实现 `7072184`（10-30）合入后，5 天内连续修补：`316f8a5`（分页默认回退）、`201edc7`（多路径前缀）、`7a334de`（风火轮响应封套判空）、`5a414b5`（`data` 数组形态兼容）、`12fe658`（未知形态严格中断）、`ec28734`（统一 `traceId`） | 已有 36 个单测仍连修 6 轮；根因是**开工前缺少上游真实请求/响应样本与异常边界拍板** | **柱子 1（Work）+ 柱子 3（输入门禁）**：三段式草稿强制列出“未确认的数据形态/上游样例/边界假设”，未确认前不靠脑补写死 |
| **B. 跨服务架构/环境/构建节点隐性约束** | `api` 先加 `CorsConfig`（`27d523f`）次日即回退（`ab58ca3`）改由 nginx 统一处理（`ac8c36e`）；nginx WASM MIME 连修两轮（`33406a3`、`d3d837f`）；`reporthub-table` 因老构建节点 CPU 不支持 Rolldown 原生 binding 触发 SIGILL 连修两轮并回退 Vite 7.x（`7e8c1e6`、`54c6f16`）；`api` CI 路径/Maven 源与 logback 硬编码修复（`75932e0`、`9867663`）；库名命名事后统一（`1edafda`） | 既有架构约定、部署环境约束与踩坑教训**未在开工前自动召回**，成员反复重踩 | **柱子 2（Knowledge In）+ 柱子 4（Feedback Out）**：在返工/回退后顺手沉淀带适用范围的避坑条目，并在开工按项目/模块自动带出 |
| **C. CI 与本地门禁覆盖盲区** | `reporthub-table` 已有 18 个测试文件与 `oxlint`，但 `reportHub-manage/.gitlab-ci.yml` 未执行前端检查；`reporthub-ui` 无测试脚本；`reportHub-base` 无 `.gitlab-ci.yml`；各 Java 仓本地 `PUSH_CHECK_CMD` 均为 `-DskipTests compile` | 确定性检查仅部分接入后端 CI，前端与公共基础库存在盲区 | **柱子 3（分仓库自闭环 Checker Profile）**：各代码仓独立声明本地/CI 确定性检查，避免跨仓耦合 |
| **D. 质量红线与验收证据脱节** | `v0.0.24` 交付说明记录 36 个单测通过，但同迭代 `验收用例.md` 17 行执行记录全为“待执行”，且遗留风险仍出现 `app-secret` 默认值入 Git 历史；`v0.0.26` 30 行待执行；`v0.0.27` 为无表格格式的前端手工验收清单 | 文档仓与代码仓独立，手工回填 Markdown 表格成本高；9 条后端红线全停留在提示词文档中 | **柱子 3（自动生成结构化交付回执 + 增量红线检查）**：由检查输出自动生成回执写回 Issue，取消人工重复填表 |

### 3.2 各仓库本地门禁、CI 与测试现状矩阵

| 仓库 / 子工程 | 本地 `.teamai-gate.conf` | 服务端 `.gitlab-ci.yml` | 现有测试文件数 | 核心缺口 |
|---|---|---|---|---|
| `reportHub-api` | `mvn -q -DskipTests compile` | `branch-protection` + `maven-compile` + `maven-test`（MR & master） | 16（含已修复可离线运行的 `contextLoads`） | 本地不跑测试；无红线静态检查；无结构化交付回执 |
| `reportHub-manage`（Java 后端） | `mvn -q -DskipTests compile` | `branch-protection` + `maven-compile` + `maven-test`（MR & master） | 13 | 本地不跑测试；未覆盖同仓下两个前端工程 |
| `reportHub-manage/reporthub-table` | 无独立配置 | **未接入 CI** | **18（`node --test`）+ `oxlint` + `tsc -b`** | **已有现成单测与 Lint 却完全未进 CI**（投入产出比最高的缺口） |
| `reportHub-manage/reporthub-ui` | 无独立配置 | **未接入 CI** | 0（仅 `vite build`） | 无构建/Lint CI 校验，无自动化测试 |
| `reportHub-base` | `mvn -q -DskipTests compile` | **无 CI** | 2 | 公共基础库改动影响下游四服务，却缺少服务端 CI |
| `reporthub-authsqjygj` | `compile` + 指针化检查 | `branch-protection` + `maven-compile` + `maven-test` | 1 | 无红线静态检查 |
| `reporthub-authwdgj` | `compile` + 指针化检查 | `branch-protection` + `maven-compile` + `maven-test` | 0 | 测试覆盖为空 |
| `reportHub-app` | 无门禁配置 | 无 CI | 未统计（移动端 SDK） | 暂不纳入 S1 首条试点范围 |
| `reportHub-doc` | `validate-iteration.sh` + `validate-prd.sh` + `validate-links.sh` | `validate-docs`（MR & master） | 文档校验脚本 | 独立仓库不可跨仓扫代码测试；验收表靠手工回填 |

### 3.3 后端 9 条质量红线的自动化可行性盘点

对照 `reportHub-doc/基本法/后端/交付与质量红线.md`（R1–R9），当前**在代码仓 CI 与本地脚本中均为 0 项专项拦截**，按“增量 diff 静态检查可行性”分级如下：

| 级别 | 红线项 | 自动化可行性与当前发现 | 建议首期处理 |
|---|---|---|---|
| **可直接低成本静态化（增量 diff）** | **R1** Service 禁抛 `RuntimeException` | 实测 `reportHub-manage` 存量仍有 1 处（`SysFileServiceImpl.java`）；对新增/修改行用正则检查零误报 | 纳入 S1 代码仓增量静态检查 |
| **可直接低成本静态化（增量 diff）** | **R8** Mapper XML 禁 `${}` | 实测 `reportHub-manage` 存量已有历史文件含 `${}`（如系统基础表 Mapper）；仅拦本次变更 diff 新增行，不误伤存量 | 纳入 S1 代码仓增量静态检查 |
| **可直接低成本静态化（增量 diff）** | **R9** 禁明文密钥/敏感信息入库与日志 | `v0.0.24` 交付说明曾暴露 `app-secret` 默认值入 Git；可结合关键字/高熵模式 + 日志敏感字段正则做增量扫描 | 纳入 S1 代码仓增量静态检查（高优先级） |
| **中等成本可半自动检查** | **R2** 非持久字段 `@Transient`、**R3** Controller 返回 `AjaxResult`、**R6** `base` 依赖版本一致性 | 规则清晰，可通过轻脚本检查变更文件（例如检查 `pom.xml` 硬编码/不一致版本、Controller 公共方法返回类型） | S1 先做告警级检查，观察误报率 |
| **须保留人工评审/确认** | **R4** DDL 人工确认、**R5** 关键路径日志充分性、**R7** 接口契约同步 | 涉及语义判断与人工授权；可在脚本里做“触发提示”（如检测到 `.sql` 或 Controller 签名变化时在回执中强制标红提醒评审人确认） | 写入自动交付回执的“需人工核对项” |

---

## 4. 由 S0 直接导出的 S1 最小实施清单

S0 核验已足以启动 S1，不再做更多纸面推演。进入 S1 前仅需补齐两项人工确认，并同步落地四项平台通用最小产物：

### 4.1 S1 启动前 2 项人工确认（约 15 分钟）

1. **飞书 PRD 读取方式确认**：提供一篇真实 PRD 链接，验证 `lark-cli` Bot 身份是否可读；若需个人身份，请在飞书应用后台启用 `Refresh user_access_token` 并发布版本，避免每 2 小时过期。
2. **Multica 写通道确认**：指定一条测试 Issue，授权验证 `issue comment add`、评论 `@mention` 通知与 `issue status` 更新。

### 4.2 S1 要交付的 4 项平台通用最小产物（跨项目、跨宿主复用）

1. **Issue 协作封装与 Skill（柱子 1）**：自动定位 `Multica.app` 内置 CLI、自动解析 Desktop Profile 与完整 `workspace_id`，封装“开工拉取 Issue 与评论 → 需求三段式草稿（原文依据 / 推断待确认 / 问题清单与真实样例核对）→ 遇疑在 Issue 提问 → 完工写回结构化回执”。
2. **开工最小上下文自动加载约定（柱子 2）**：复用 `ai-dev-baseline` 路由，把高频返工对应的架构与环境避坑（如网关职责、构建兼容性等）压缩为开工必带摘要，消除成员记忆 CLI 命令的负担。
3. **工具无关 Checker Profile 与自动交付回执生成器（柱子 3）**：
   - 各代码仓按自身技术栈声明独立检查项（试点项目优先补齐：增量红线静态检查 R1/R8/R9 + R4/R7 提示、前端 `reporthub-table` 的 `oxlint` / `node --test` / `build`、后端单测执行）；
   - 由脚本根据真实检查退出码与变更范围自动生成结构化交付回执（变更范围 / 自动化检查结果 / 未执行项与阻塞原因 / 人工验收清单），直接写回 Issue，**不跨仓扫描、不要求手工回填文档表格**。
4. **轻量候选提炼模板与 S1 断点观察表（柱子 4）**：在验收或返工后顺手产出 0–2 条带 Issue 链接的知识/规则候选（走 Git PR / MR 复核），并全程记录手工搬运、补问、拦截与耗时数据作为 S2 校准依据。
