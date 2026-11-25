import { FormEvent, KeyboardEvent, useState } from 'react'
import type { Project, WorkflowTemplate } from '../types'
import { IconSend, IconSliders, IconSparkles } from './Icons'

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

const EXAMPLE_SYMPTOMS = [
  '上游风火轮分页接口偶发返回 data 为空数组或不同封套结构，导致报表列表翻页异常，希望先澄清边界、异常策略和需核对的上游样例',
  '大报表导出偶发超时且浏览器报跨域错误，需核对网关配置职责与异步导出交互边界',
]

export function ComposeView({
  project,
  workflows,
  activeKnowledgeCount,
  submitting,
  onOpenKnowledge,
  onSubmit,
}: ComposeViewProps) {
  const [symptom, setSymptom] = useState('')
  const [modelAlias, setModelAlias] = useState('fast')
  const [showAdvanced, setShowAdvanced] = useState(false)
  const [title, setTitle] = useState('')
  const [workflowId, setWorkflowId] = useState('')
  const [workspaceOverride, setWorkspaceOverride] = useState('')

  async function submitNow() {
    if (!project || !symptom.trim() || submitting) return
    await onSubmit({
      businessSymptom: symptom.trim(),
      clarifyModelAlias: modelAlias,
      title: title.trim() || undefined,
      workflowTemplateId: workflowId || undefined,
      workspacePath: workspaceOverride.trim() || undefined,
    })
    setSymptom('')
    setTitle('')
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

  return (
    <div className="compose-shell">
      <div className="compose-box">
        <h1 className="compose-heading">描述业务现象或需求，直接启动 AI 澄清</h1>
        <div className="compose-context">
          {project ? (
            <>
              <span className="pill">{project.name}</span>
              <span>只读分析目录：{project.repoPath}</span>
              <span>·</span>
              <button type="button" className="link-btn" onClick={onOpenKnowledge}>
                按需知识库已就绪（{activeKnowledgeCount} 条，仅命中时注入）
              </button>
            </>
          ) : (
            <span>请先在左侧注册一个本地项目</span>
          )}
        </div>

        <form className="composer-card" onSubmit={handleFormSubmit}>
          <textarea
            className="composer-textarea"
            value={symptom}
            onChange={(e) => setSymptom(e.target.value)}
            onKeyDown={handleKeyDown}
            placeholder="例如：上游接口返回 data 为空数组或不同结构时页面翻页报错…（无需填写仓库与技术参数，Cmd/Ctrl + Enter 发送）"
            required
          />

          {showAdvanced && (
            <div className="composer-advanced">
              <div>
                <label className="field-label" style={{ marginTop: 0 }}>自定义任务标题（可选）</label>
                <input
                  className="field-input"
                  value={title}
                  onChange={(e) => setTitle(e.target.value)}
                  placeholder="留空自动从首句提取"
                />
              </div>
              <div>
                <label className="field-label" style={{ marginTop: 0 }}>流程模板</label>
                <select
                  className="field-select"
                  value={workflowId}
                  onChange={(e) => setWorkflowId(e.target.value)}
                >
                  <option value="">继承项目默认</option>
                  {workflows.map((w) => (
                    <option key={w.id} value={w.id}>{w.name}</option>
                  ))}
                </select>
              </div>
              <div>
                <label className="field-label" style={{ marginTop: 0 }}>自定义仓库目录（可选）</label>
                <input
                  className="field-input"
                  value={workspaceOverride}
                  onChange={(e) => setWorkspaceOverride(e.target.value)}
                  placeholder="留空继承项目目录"
                />
              </div>
            </div>
          )}

          <div className="composer-footer">
            <div className="composer-controls">
              <select
                className="select-pill"
                aria-label="选择澄清模型"
                value={modelAlias}
                onChange={(e) => setModelAlias(e.target.value)}
              >
                <option value="fast">CodeBuddy · glm-5.3-flash (快)</option>
                <option value="strong">CodeBuddy · glm-5.3 (强)</option>
                <option value="codex-clarify">Codex · 只读沙箱</option>
              </select>

              <button
                type="button"
                className="btn ghost sm"
                onClick={() => setShowAdvanced((v) => !v)}
              >
                <IconSliders size={14} />
                <span>{showAdvanced ? '收起高级选项' : '高级选项'}</span>
              </button>
            </div>

            <button
              type="submit"
              className="btn primary"
              disabled={!project || !symptom.trim() || submitting}
            >
              <IconSend size={14} />
              <span>{submitting ? '正在启动…' : '开始澄清'}</span>
            </button>
          </div>
        </form>

        <div className="example-chips">
          <div className="muted" style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
            <IconSparkles size={13} />
            <span>点击示例快速填入（只读分析 ReportHub，绝不修改任何代码文件）：</span>
          </div>
          {EXAMPLE_SYMPTOMS.map((ex, idx) => (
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
