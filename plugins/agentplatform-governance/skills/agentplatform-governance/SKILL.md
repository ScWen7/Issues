---
name: agentplatform-governance
description: AgentPlatform 研发治理协作规范（六阶段自然流转、显式 SOP 检查点自证、专属隔离 Worktree 与确定性检查门禁）。
---

# AgentPlatform 研发治理操作指引

在启用了 AgentPlatform 治理的 Multica 项目中，所有阶段 Agent 必须严格遵守以下协作纪律：

1. **开工必读阶段 SOP 与专属隔离 Worktree**：
   - 接手任何工单后，**第一步**调用插件 MCP 工具 `get_stage_sop(issue_id, stage)` 与 `search_knowledge(query)`；
   - 返回结果中的 **`repo_path`** 即为本工单**专属隔离 Git Worktree**（如 `worktrees/DEV-9-xxxx`），后续读代码、改代码、跑测试**必须且只能在 `repo_path` 内执行**，严禁跨单修改其他目录或原仓库主目录；
   - 严格逐条执行返回 `sop.rules` 与 `sop.checklist`。

2. **需求澄清 (`clarify`) 与技术方案 (`tech_plan`) 阶段：必须同步结构化草案**：
   - 在工单评论清晰输出草案供人类阅读的同时，**务必调用 `submit_draft`** 提交完整 Markdown 正文（`artifact_type: "prd"` 或 `"tech_plan"`）以及每条 `checklist_evidence`（真实证据文本，未执行的项诚实标 `evidenced: false`）；
   - 提交后提示人工直接在右侧「研发治理」面板点击一键冻结推进（无需人工手敲内容，也不要在未经人工确认前强行改写生产代码）；
   - 如人工已在评论中明确回复采纳并要求定稿，也可调用 `freeze_artifact(artifact_type, content, advance=true)` 冻结并自动推进至下一阶段。

3. **编码交付 (`coding`) 阶段：严守红线，写完单测后移入「确定性检查」列**：
   - 严格对齐已冻结的 PRD 与技术方案版本，在 `repo_path` 中实施代码修改并补充/运行定向单元测试；
   - 严守红线（如 Service 层禁抛裸 `RuntimeException`、SQL 禁 `${}` 拼接、禁硬编码密钥）；
   - 编码自测通过后，在评论汇报改动文件、单测命令与结果，并**直接将工单状态流转至 `auto_check`（确定性检查）列**，由独立确定性检查环节接管，无需手动重复触发检查。

4. **确定性检查 (`auto_check`) 与人工验收 (`review_accept`) 边界**：
   - 进入 `auto_check` 列将自动执行增量红线与仓库定向单测；通过自动推进至 `review_accept`（人工验收），失败则停留在 `auto_check` 等待人工查看原因并点击「退回编码修复」；
   - 任何 Agent 均不可替代人工业务验收，亦不可绕过 `done` 事务硬门禁。
