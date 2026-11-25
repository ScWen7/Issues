import { FormEvent, KeyboardEvent, useEffect, useState } from 'react'
import type { Project, WorkflowTemplate } from '../types'
import { IconSend, IconSparkles } from './Icons'

type StartMode = 'product' | 'tech'

interface ComposeViewProps {
  project?: Project
  workflows: WorkflowTemplate[]
  activeKnowledgeCount: number
  submitting: boolean
  onOpenKnowledge: () => void
  onSubmit: (input: {
    businessSymptom: string
    clarifyModelAlias: string
    title?: string
    workflowTemplateId?: string
    workspacePath?: string
  }) => Promise<void>
}

const PRODUCT_EXAMPLES = [
  '运营人员查看月度报表列表时，经常遇到翻页报错或空白页；希望列表在无数据或异常时有清晰提示，不影响筛选和导出',
  '大报表导出耗时较长，业务同学点击后不知道是否在导出中，希望能看到进度提示且不阻塞继续看其他报表',
]

const TECH_EXAMPLES = [
  'reportHub-api 分页查询遇到上游 data 返回空数组时反序列化异常，需核对现有封装层并补充边界单测',
  'reporthub-table 新增空态组件并补齐 node --test 单测覆盖',
]

const START_MODE_STORAGE_KEY = 'agentplatform.compose.startMode'

export function ComposeView({
  project,
  workflows,
  activeKnowledgeCount,
  submitting,
  onOpenKnowledge,
  onSubmit,
}: ComposeViewProps) {
  const [startMode, setStartMode] = useState<StartMode>(() => {
    try {
      return window.localStorage.getItem(START_MODE_STORAGE_KEY) === 'tech' ? 'tech' : 'product'
    } catch {
      return 'product'
    }
  })

  const [symptom, setSymptom] = useState('')
  const [modelAlias, setModelAlias] = useState('strong')
  const [techWorkflowId, setTechWorkflowId] = useState<'tech-plan' | 'quick-fix'>('tech-plan')
  const [workspaceOverride, setWorkspaceOverride] = useState('')

  useEffect(() => {
    try {
      window.localStorage.setItem(START_MODE_STORAGE_KEY, startMode)
    } catch {
      // Ignore storage failures.
    }
  }, [startMode])

  const techTemplates = workflows.filter((w) => w.id === 'tech-plan' || w.id === 'quick-fix')

  async function submitNow() {
    if (!project || !symptom.trim() || submitting) return
    if (startMode === 'product') {
      await onSubmit({
        businessSymptom: symptom.trim(),
        clarifyModelAlias: 'fast',
        workflowTemplateId: 'standard-delivery',
      })
    } else {
      await onSubmit({
        businessSymptom: symptom.trim(),
        clarifyModelAlias: modelAlias,
        workflowTemplateId: techWorkflowId,
        workspacePath: workspaceOverride.trim() || undefined,
      })
    }
    setSymptom('')
  }

  async function handleFormSubmit(e: FormEvent) {
    e.preventDefault()
    await submitNow()
  }

  function handleKeyDown(e: KeyboardEvent<HTMLTextAreaElement>) {
    if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
      e.preventDefault()
      void submitNow()
    }
  }

  const examples = startMode === 'product' ? PRODUCT_EXAMPLES : TECH_EXAMPLES
  const primaryBtnLabel = submitting
    ? '正在启动…'
    : startMode === 'product'
      ? '开始梳理需求'
      : techWorkflowId === 'quick-fix'
        ? '开始快速修复'
        : '读代码出方案'

  return (
    <div className="compose-shell">
      <div className="compose-box">
        {/* Two-segment entry switch (remembers last choice) */}
        <div className="mode-switch" role="tablist" aria-label="发起起点">
          <button
            type="button"
            role="tab"
            aria-selected={startMode === 'product'}
            className={`mode-switch-btn ${startMode === 'product' ? 'active' : ''}`}
            onClick={() => setStartMode('product')}
          >
            从需求聊起
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={startMode === 'tech'}
            className={`mode-switch-btn ${startMode === 'tech' ? 'active' : ''}`}
            onClick={() => setStartMode('tech')}
          >
            直接技术任务
          </button>
        </div>

        <h1 className="compose-heading">
          {startMode === 'product'
            ? '先聊清用户故事和功能边界，再进入技术实现'
            : '直接读源码分析技术边界，产出可执行方案'}
        </h1>

        <div className="compose-context">
          {project ? (
            <>
              <span className="pill">{project.name}</span>
              {startMode === 'product' ? (
                <span>纯业务多轮对齐（不涉及源码，随时可确认定稿）</span>
              ) : (
                <span>
                  代码目录：{workspaceOverride.trim() || project.repoPath || '尚未绑定，请在下方填写'}
                </span>
              )}
              <span>·</span>
              <button type="button" className="link-btn" onClick={onOpenKnowledge}>
                项目经验（{activeKnowledgeCount} 条）
              </button>
            </>
          ) : (
            <span>请先在左侧新建一个项目</span>
          )}
        </div>

        <form className="composer-card" onSubmit={handleFormSubmit}>
          <textarea
            className="composer-textarea"
            value={symptom}
            onChange={(e) => setSymptom(e.target.value)}
            onKeyDown={handleKeyDown}
            placeholder={
              startMode === 'product'
                ? '说说你遇到的业务问题、目标用户想达成什么效果…（支持多轮对话慢慢聊清，Cmd/Ctrl + Enter 发送）'
                : '描述明确的技术需求或 Bug 现场，AI 将直接读取仓库源码分析技术边界…（Cmd/Ctrl + Enter 发送）'
            }
            required
          />

          {startMode === 'tech' && (
            <div className="composer-advanced">
              <div>
                <label className="field-label" style={{ marginTop: 0 }}>任务起点</label>
                <select
                  className="field-select"
                  value={techWorkflowId}
                  onChange={(e) => setTechWorkflowId(e.target.value as 'tech-plan' | 'quick-fix')}
                >
                  {techTemplates.length > 0 ? (
                    techTemplates.map((w) => (
                      <option key={w.id} value={w.id}>
                        {w.name}
                      </option>
                    ))
                  ) : (
                    <>
                      <option value="tech-plan">读源码出技术方案 → 编码自检 → 审查验收</option>
                      <option value="quick-fix">轻量快速修复（直接编码自检 → 审查验收）</option>
                    </>
                  )}
                </select>
              </div>
              <div>
                <label className="field-label" style={{ marginTop: 0 }}>代码仓库目录</label>
                <input
                  className="field-input"
                  value={workspaceOverride}
                  onChange={(e) => setWorkspaceOverride(e.target.value)}
                  placeholder={project?.repoPath || '输入本机代码仓绝对路径'}
                />
              </div>
            </div>
          )}

          <div className="composer-footer">
            <div className="composer-controls">
              {startMode === 'tech' ? (
                <select
                  className="select-pill"
                  aria-label="选择技术模型"
                  value={modelAlias}
                  onChange={(e) => setModelAlias(e.target.value)}
                >
                  <option value="strong">CodeBuddy · glm-5.3 (强)</option>
                  <option value="fast">CodeBuddy · glm-5.3-flash (快)</option>
                  <option value="codex-clarify">Codex · 只读分析</option>
                </select>
              ) : (
                <span className="muted" style={{ fontSize: 12 }}>
                  像聊天一样来回聊清需求，右侧实时同步文档草案
                </span>
              )}
            </div>

            <button
              type="submit"
              className="btn primary"
              disabled={
                !project ||
                !symptom.trim() ||
                submitting ||
                (startMode === 'tech' && !(workspaceOverride.trim() || project.repoPath))
              }
            >
              <IconSend size={14} />
              <span>{primaryBtnLabel}</span>
            </button>
          </div>
        </form>

        <div className="example-chips">
          <div className="muted" style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
            <IconSparkles size={13} />
            <span>
              {startMode === 'product'
                ? '点击填入业务场景示例：'
                : '点击填入技术任务示例：'}
            </span>
          </div>
          {examples.map((ex, idx) => (
            <button
              key={idx}
              type="button"
              className="example-chip"
              onClick={() => setSymptom(ex)}
            >
              {ex}
            </button>
          ))}
        </div>
      </div>
    </div>
  )
}
