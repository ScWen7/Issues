# GEMINI.md · AgentPlatform 仓库多模型协作基调

本文件位于仓库根目录，由 Antigravity 自动识别并在全仓范围内生效，用于规范本项目的跨模型协作与分工纪律。

## 1. 复杂决策与架构交叉评审

遇到复杂架构决策、关键模块边界取舍或核心方案评审时，必须并行拉起 **Codex 6.2 Astra** 与 **Devin CLI Opus 5.5** 进行异构交叉评审：

- **Codex 6.2 Astra**：通过 T3 `delegate_task` 拉起：
  - `providerInstanceId`: `"codex"`
  - `model`: `"gpt-6.2-astra"`
  - `options`: `{"reasoningEffort": "high"}`（按需选用 `medium` / `high` / `xhigh`）
- **Devin CLI Opus 5.5**：**直接通过本机 `devin` CLI 命令拉起，禁止在 T3 中为 Devin 开子 Thread**：
  - 只读评审推荐命令：
    ```bash
    devin --model claude-opus-5-5-high --permission-mode auto --respect-workspace-trust false --prompt-file <prompt_file>
    ```
  - 短提示可使用 `-p "<prompt>"`；`--permission-mode auto` 仅自动放行只读工具，安全可靠；可用档位包括 `claude-opus-5-5-medium` / `claude-opus-5-5-high` / `claude-opus-5-5-xhigh`。

## 2. Codex 6.2 Astra 能力画像与防偏约束

- **优势**：极佳的 Reviewer，Debug 排错能力强，后端核心逻辑编写与边界条件核查能力强。
- **短板与约束**：
  - 容易**过度防御、过度工程化**——采纳其方案或代码时，主控必须主动做减法，剔除不必要的抽象层、冗余校验与仪式感代码；
  - **容易测试碎片化与过度防御测试**——严禁让 Codex 自由扩写测试或新建 `*_test.go`；后端变更仅允许在既有测试文件中补充 1–2 条聚焦核心不变量的用例，禁止为了单个边角条件铺排重型 `pgtest` 端到端夹具或写锁死 Prompt/中文 UI 文案的脆弱断言，合入前必须通过 `./scripts/check-test-hygiene.sh`（含单包文件数与全仓 Go 测试行数 `≤ 6,500` 行红线）；
  - **前端设计与视觉审美非常糟糕**——严禁让 Codex 6.2 Astra 主导前端视觉设计、交互布局或组件审美决策。

## 3. 日常开发与评审分工

- **后端逻辑编写与排错**：涉及核心后端逻辑编写、状态机/存储/并发 Debug 或代码审查时，可拉起 **Codex 6.2 Astra** 协助编写或 Review（落地前注意收敛其过度工程化倾向，并严守 `AGENTS.md` 极简测试红线）。
- **前端关键交互与体验评审**：涉及前端关键交互流程、信息层级、产品体验设计时，直接通过本机 **Devin CLI Opus 5.5** 拉起评审，再结合结论落地。
