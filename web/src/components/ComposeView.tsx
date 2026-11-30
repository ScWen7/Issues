import { FormEvent, KeyboardEvent, useEffect, useState } from 'react'
import type { Project, WorkflowTemplate } from '../types'
import { IconSend, IconShield, IconSparkles, IconTerminal, IconWorkflow } from './Icons'

interface ComposeViewProps {
  project?: Project
  workflows: WorkflowTemplate[]
  preselectedWorkflowId?: string
  activeKnowledgeCount: number
  submitting: boolean
  onOpenKnowledge: () => void
  onOpenWorkflows: () => void
  onSubmit: (input: {
    businessSymptom: string
    clarifyModelAlias: string
    title?: string
    workflowTemplateId?: string
    workspacePath?: string
  }) => Promise<void>
}

const EXAMPLES = [
  '运营人员查看月度报表列表时，遇到上游返回空数组翻页报错；希望安全兼容空数组并给出明确空态提示，不影响筛选和导出',
  'reportHub-api 分页查询遇到上游 data 返回空数组时反序列化异常，需在独立 worktree 中最小修复并补齐边界单测',
]

export function ComposeView({
  project,
  workflows,
  preselectedWorkflowId,
  activeKnowledgeCount,
  submitting,
  onOpenKnowledge,
  onOpenWorkflows,
  onSubmit,
}: ComposeViewProps) {
  const [selectedWorkflowId, setSelectedWorkflowId] = useState<string>('')
  const [symptom, setSymptom] = useState('')
  const [modelAlias, setModelAlias] = useState('fast')
  const [workspaceOverride, setWorkspaceOverride] = useState('')

  useEffect(() => {
    if (preselectedWorkflowId && workflows.some((w) => w.id === preselectedWorkflowId)) {
      setSelectedWorkflowId(preselectedWorkflowId)
      return
    }
    if (!selectedWorkflowId && workflows.length > 0) {
      const defId = project?.defaultWorkflowId
      const found = workflows.find((w) => w.id === defId) ?? workflows[0]
      setSelectedWorkflowId(found.id)
    }
  }, [preselectedWorkflowId, project?.defaultWorkflowId, workflows])

  const activeWorkflow = workflows.find((w) => w.id === selectedWorkflowId) ?? workflows[0]
  const entryNode = activeWorkflow?.nodes[0]
  const isTechEntry = entryNode && entryNode.kind !== 'clarify'

  async function submitNow() {
    if (!project || !symptom.trim() || submitting) return
    await onSubmit({
      businessSymptom: symptom.trim(),
      clarifyModelAlias: isTechEntry ? modelAlias : 'fast',
      workflowTemplateId: activeWorkflow?.id,
      workspacePath: workspaceOverride.trim() || undefined,
    })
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

  return (
    <div className="compose-shell">
      <div className="compose-box">
        <div className="compose-sop-bar">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
            <IconWorkflow size={15} style={{ color: 'var(--accent)' }} />
            <span style={{ fontSize: 12.5, fontWeight: 600 }}>执行 SOP：</span>
            <select
              className="select-pill"
              aria-label="选择执行的 SOP 流程"
              value={activeWorkflow?.id ?? ''}
              onChange={(e) => setSelectedWorkflowId(e.target.value)}
            >
              {workflows.map((w) => (
                <option key={w.id} value={w.id}>
                  {w.name}
                  {project?.defaultWorkflowId === w.id ? '（默认）' : ''}
                </option>
              ))}
            </select>
          </div>
          <button type="button" className="link-btn" style={{ fontSize: 12 }} onClick={onOpenWorkflows}>
            编排 / 管理 SOP ↗
          </button>
        </div>

        {/* Live SOP Flow Preview */}
        {activeWorkflow && (
          <div className="sop-mini-chain" style={{ marginBottom: 14 }}>
            {activeWorkflow.nodes.map((n, idx) => {
              const cat = n.kind === 'check' ? 'check' : n.kind === 'accept' ? 'human' : 'ai'
              return (
                <span key={n.key} className="sop-mini-chain-item">
                  {idx > 0 && <span className="sop-mini-arrow">→</span>}
                  <span className={`sop-mini-node kind-${cat}`}>
                    {n.kind === 'check' && <IconTerminal size={11} />}
                    {n.kind === 'accept' && <IconShield size={11} />}
                    <span>{n.name}</span>
                  </span>
                </span>
              )
            })}
          </div>
        )}

        <h1 className="compose-heading">
          {isTechEntry
            ? `直接进入「${entryNode?.name ?? '技术阶段'}」，按 SOP 确定性推进`
            : '发起一条受控 SOP 需求，每一步状态清晰可回溯'}
        </h1>

        <div className="compose-context">
          {project ? (
            <>
              <span className="pill">{project.name}</span>
              <span>代码目录：{workspaceOverride.trim() || project.repoPath || '暂未绑定'}</span>
              <span>·</span>
              <span>默认独立 Git Worktree 隔离</span>
              <span>·</span>
              <button type="button" className="link-btn" onClick={onOpenKnowledge}>
                知识飞轮 ({activeKnowledgeCount})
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
              isTechEntry
                ? '描述明确的技术需求、Bug 现象或改造范围，系统将按所选 SOP 依次执行并在独立 Worktree 中跑确定性检查…（Cmd/Ctrl + Enter 发送）'
                : '描述你遇到的业务问题、目标用户与预期效果…（先多轮对齐草案，一键冻结后自动进入技术方案与编码检查，Cmd/Ctrl + Enter 发送）'
            }
            required
          />

          {isTechEntry && (
            <div className="composer-advanced">
              <div>
                <label className="field-label" style={{ marginTop: 0 }}>
                  代码仓库目录（可选覆盖）
                </label>
                <input
                  className="field-input"
                  value={workspaceOverride}
                  onChange={(e) => setWorkspaceOverride(e.target.value)}
                  placeholder={project?.repoPath || '输入本机代码仓绝对路径'}
                />
              </div>
              <div>
                <label className="field-label" style={{ marginTop: 0 }}>
                  首节点模型
                </label>
                <select
                  className="field-select"
                  value={modelAlias}
                  onChange={(e) => setModelAlias(e.target.value)}
                >
                  <option value="strong">CodeBuddy · glm-5.3 (强)</option>
                  <option value="fast">CodeBuddy · glm-5.3-flash (快)</option>
                  <option value="codex-clarify">Codex · 只读分析</option>
                </select>
              </div>
            </div>
          )}

          <div className="composer-footer">
            <div className="composer-controls">
              <span className="muted" style={{ fontSize: 12 }}>
                起点节点：<strong>{entryNode?.name ?? '产品需求梳理'}</strong> · 编码阶段自动派生独立 Worktree
              </span>
            </div>

            <button
              type="submit"
              className="btn primary"
              disabled={!project || !symptom.trim() || submitting}
            >
              <IconSend size={14} />
              <span>{submitting ? '正在启动 SOP…' : `启动「${entryNode?.name ?? '需求梳理'}」`}</span>
            </button>
          </div>
        </form>

        <div className="example-chips">
          <div className="muted" style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
            <IconSparkles size={13} />
            <span>快速填入示例：</span>
          </div>
          {EXAMPLES.map((ex, idx) => (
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
