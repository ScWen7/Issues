import { useEffect, useMemo, useState } from 'react'
import { Check, ChevronDown, ChevronRight, Copy, FileText, Play, Sparkles, Upload, X } from 'lucide-react'
import { api } from '../api'
import type { DeliveryFlow, Project, ProjectStageSOPItem, StageOwners, User, WorkflowTemplate, WorkspaceMode } from '../types'
import { MemberSelect, ownerStages } from './MemberSelect'
import { PopoverSelect, type PopoverOption } from './PopoverSelect'
import { WorkspaceModePicker } from './WorkspaceModePicker'

interface Props {
  open: boolean
  project: Project | null
  users: User[]
  flows: DeliveryFlow[]
  stageSops: ProjectStageSOPItem[]
  workflows?: WorkflowTemplate[]
  onClose: () => void
  onCreated: (taskId: string) => Promise<void>
  onNotify: (msg: string, isErr?: boolean) => void
}

const EXTERNAL_AGENT_TEMPLATE = `# 需求标题（一句话说清核心目标）

## 背景与目标
- 当前业务痛点 / 为什么做：
- 预期达成的业务效果：

## 功能边界
- **本期要做**：...
- **明确不做**：...

## 关键规则与细节（按需补充表格、状态流转或样例）
- ...

## 验收场景
- [ ] 当 <业务场景> 时，用户应看到 / 能够 <预期效果>
- [ ] 当 <异常或边界场景> 时，系统应 <兜底表现>

## 待确认点（可选）
- 如有尚未拍板的边界问题可列在此处`

export function NewTaskDrawer({
  open,
  project,
  users,
  flows,
  stageSops,
  workflows = [],
  onClose,
  onCreated,
  onNotify,
}: Props) {
  const [mode, setMode] = useState<'new' | 'import'>('new')
  const [title, setTitle] = useState('')
  const [symptom, setSymptom] = useState('')
  const [specMarkdown, setSpecMarkdown] = useState('')
  const [sourceUrl, setSourceUrl] = useState('')
  const [importBehavior, setImportBehavior] = useState<'seed_draft' | 'cleanse_now'>('seed_draft')
  const [templateOpen, setTemplateOpen] = useState(false)
  const [copiedTemplate, setCopiedTemplate] = useState(false)
  const [workflowId, setWorkflowId] = useState('')
  const [workspacePath, setWorkspacePath] = useState('')
  const [workspaceMode, setWorkspaceMode] = useState<WorkspaceMode>('local')
  const [existingWorktreePath, setExistingWorktreePath] = useState('')
  const [autoStart, setAutoStart] = useState(true)
  const [submitting, setSubmitting] = useState(false)
  const [ownerOverrides, setOwnerOverrides] = useState<StageOwners>({})
  useEffect(() => { setOwnerOverrides({}) }, [open, project?.id])
  const owners: StageOwners = {}
  for (const stage of ownerStages) {
    const id = ownerOverrides[stage] ?? project?.defaultStageOwners?.[stage]
    if (id !== undefined) owners[stage] = users.some((u) => u.id === id && u.disabled) ? '' : id
  }

  useEffect(() => {
    if (open) {
      const defId = project?.defaultWorkflowId
      const validDefault = flows.find((f) => f.id === defId && f.stages.length === 4)?.id
      setWorkflowId(validDefault || flows[0]?.id || 'standard-delivery')
      setWorkspaceMode('local')
      setExistingWorktreePath('')
      const repoCount = project?.repos?.length ?? 0
      if (repoCount > 1) {
        setWorkspacePath('')
      } else {
        const single = project?.repos?.[0]
        setWorkspacePath(single?.path || project?.repoPath || '')
      }
    }
  }, [open, project?.id, project?.defaultWorkflowId, project?.repoPath, project?.repos, flows, workflows])

  const repoCount = project?.repos?.length ?? 0
  const repoOptions = useMemo<PopoverOption[]>(() => {
    const items = (project?.repos ?? []).map((r) => ({
      value: r.path,
      label: r.name,
      meta: r.primary ? '主仓' : r.role || undefined,
      description: r.path,
    }))
    if (items.length <= 1) {
      return items
    }
    return [
      {
        value: '',
        label: '自动（由技术方案按需分配涉及仓库）',
        meta: '推荐 · 多仓',
        description: '技术方案阶段可跨仓探索全部仓库，开发实现时按所选工作目录模式在涉及仓库中执行',
      },
      ...items,
    ]
  }, [project?.repos])

  const selectedFlow = flows.find((f) => f.id === workflowId) ?? flows[0]
  const selectedWf = workflows.find((w) => w.id === workflowId)
  const startsWithClarify = selectedFlow
    ? selectedFlow.stages[0]?.key === 'clarify'
    : selectedWf?.nodes?.[0]?.kind === 'clarify'

  const sopPreviewLine = useMemo(() => {
    if (!selectedFlow) return ''
    const customSummaries = selectedFlow.stages
      .filter((st) => st.key !== 'accept')
      .map((st) => {
        const item = stageSops.find((s) => s.stageKey === st.key)
        if (!item) return null
        if (!item.isOverride && item.sop.steps.length <= 1) return null
        const stepNames = item.sop.steps.map((step) => step.name).join(' → ')
        return `${st.name}：${stepNames}${item.isOverride ? '（项目定制）' : ''}`
      })
      .filter((x): x is string => Boolean(x))
    return customSummaries.length > 0
      ? customSummaries.join(' · ')
      : '各阶段沿用平台默认 SOP 步骤'
  }, [selectedFlow, stageSops])

  if (!open) return null

  async function handleCopyTemplate() {
    try {
      await navigator.clipboard.writeText(EXTERNAL_AGENT_TEMPLATE)
      setCopiedTemplate(true)
      onNotify('已复制推荐 Markdown 模板，可直接发给外部 Agent 生成需求文档')
      setTimeout(() => setCopiedTemplate(false), 1800)
    } catch {
      onNotify('复制失败，请手动选中复制', true)
    }
  }

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    if (!project) return
    if (workspaceMode === 'existing_worktree' && !existingWorktreePath.trim()) {
      onNotify('请选择一个已有的 worktree 目录', true)
      return
    }
    const effectiveWorkspacePath =
      workspaceMode === 'existing_worktree'
        ? existingWorktreePath.trim()
        : workspacePath || undefined

    if (mode === 'new') {
      if (!title.trim() && !symptom.trim()) {
        onNotify('请填写需求标题或背景描述', true)
        return
      }
      setSubmitting(true)
      try {
        const res = await api.createTask({
          projectId: project.id,
          assigneeId: owners.clarify || undefined,
          stageOwners: owners,
          title: title.trim() || undefined,
          businessSymptom: symptom.trim() || title.trim(),
          workflowTemplateId: workflowId || undefined,
          workspaceMode,
          workspacePath: effectiveWorkspacePath,
          autoStart,
        })
        setTitle('')
        setSymptom('')
        onClose()
        onNotify(`已创建需求「${res.task.title}」`)
        await onCreated(res.task.id)
      } catch (err) {
        onNotify(String(err), true)
      } finally {
        setSubmitting(false)
      }
      return
    }

    // External Markdown / PRD import mode
    const cleanMd = specMarkdown.trim()
    if (!cleanMd) {
      onNotify('请贴入外部需求的 Markdown / PRD 正文', true)
      return
    }
    const seedAsDraft = importBehavior === 'seed_draft'
    const shouldAutoStart = importBehavior === 'cleanse_now'
    setSubmitting(true)
    try {
      const cleanUrl = sourceUrl.trim()
      const res = await api.createTask({
        projectId: project.id,
        assigneeId: owners.clarify || undefined,
        stageOwners: owners,
        title: title.trim() || undefined,
        businessSymptom: '',
        specMarkdown: cleanMd,
        seedAsDraft,
        externalRef: cleanUrl
          ? { adapter: 'markdown_import', url: cleanUrl }
          : { adapter: 'markdown_import' },
        workflowTemplateId: workflowId || undefined,
        workspaceMode,
        workspacePath: effectiveWorkspacePath,
        autoStart: shouldAutoStart,
      })
      setTitle('')
      setSpecMarkdown('')
      setSourceUrl('')
      setMode('new')
      onClose()
      onNotify(
        seedAsDraft
          ? `已导入外部需求「${res.task.title}」，可直接冻结或发起 AI 清洗`
          : `已导入「${res.task.title}」并启动 AI 清洗梳理`,
      )
      await onCreated(res.task.id)
    } catch (err) {
      onNotify(String(err), true)
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <div className="backdrop" onClick={onClose}>
      <form className="drawer" onClick={(e) => e.stopPropagation()} onSubmit={handleSubmit}>
        <div className="drawer-head">
          <h2>{mode === 'import' ? '导入外部需求' : '新建需求'}</h2>
          <button type="button" className="icon-btn" onClick={onClose}>
            <X size={15} />
          </button>
        </div>

        <div className="drawer-body">
          {/* Mode Switcher: New Requirement vs External Markdown / PRD Import */}
          <div className="drawer-mode-tabs" role="tablist">
            <button
              type="button"
              role="tab"
              aria-selected={mode === 'new'}
              className={`drawer-mode-tab ${mode === 'new' ? 'active' : ''}`}
              onClick={() => setMode('new')}
            >
              <Sparkles size={13} />
              <span>新建需求（AI 梳理）</span>
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={mode === 'import'}
              className={`drawer-mode-tab ${mode === 'import' ? 'active' : ''}`}
              onClick={() => setMode('import')}
            >
              <Upload size={13} />
              <span>导入外部需求（Markdown）</span>
            </button>
          </div>

          <div className="field-group">
            <label className="field-label">所属项目</label>
            <div className="surface-card" style={{ padding: '9px 12px' }}>
              <div style={{ fontWeight: 600, fontSize: 13 }}>{project?.name || '未选择'}</div>
              <div className="mono muted-3" style={{ fontSize: 11.5 }}>{project?.repoPath}</div>
            </div>
          </div>

          {repoCount > 1 && (
            <div className="field-group">
              <label className="field-label">涉及仓库范围（可选，默认由技术方案自动分配）</label>
              <PopoverSelect
                value={workspacePath}
                options={repoOptions}
                onChange={(val) => {
                  setWorkspacePath(val)
                  if (workspaceMode === 'existing_worktree') {
                    setExistingWorktreePath('')
                  }
                }}
                placeholder="自动（由技术方案按需分配涉及仓库）"
              />
            </div>
          )}

          <div className="field-group">
            <label className="field-label">工作目录（默认直接使用项目目录，并行任务时再按需开 worktree）</label>
            <WorkspaceModePicker
              projectId={project?.id}
              repoPath={workspacePath || project?.repos?.[0]?.path || project?.repoPath || ''}
              mode={workspaceMode}
              worktreePath={existingWorktreePath}
              onChange={({ mode: nextMode, worktreePath: nextWt }) => {
                setWorkspaceMode(nextMode)
                setExistingWorktreePath(nextWt)
              }}
            />
          </div>

          {mode === 'new' ? (
            <>
              <div className="field-group">
                <label className="field-label">需求标题</label>
                <input
                  className="input"
                  autoFocus
                  value={title}
                  onChange={(e) => setTitle(e.target.value)}
                  placeholder="简明描述要解决的问题或新增功能"
                />
              </div>

              <div className="field-group">
                <label className="field-label">背景、现象与目标</label>
                <textarea
                  className="textarea"
                  rows={6}
                  value={symptom}
                  onChange={(e) => setSymptom(e.target.value)}
                  placeholder="贴入报错堆栈、业务预期、影响范围或上游样例，帮助 SOP 节点精准落地…"
                />
              </div>
            </>
          ) : (
            <>
              <div className="field-group">
                <div className="field-label-row">
                  <label className="field-label" style={{ margin: 0 }}>
                    外部需求正文（任意 Markdown / PRD）
                  </label>
                  <button
                    type="button"
                    className="link-btn"
                    onClick={() => setTemplateOpen((v) => !v)}
                  >
                    {templateOpen ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
                    <span>外部 Agent 推荐模板</span>
                  </button>
                </div>

                {templateOpen && (
                  <div className="import-template-box">
                    <div className="import-template-head">
                      <span>软模板参考（不强制格式，含「验收场景」或 - [ ] 清单可自动提取）</span>
                      <button
                        type="button"
                        className="btn ghost xs"
                        onClick={() => void handleCopyTemplate()}
                      >
                        {copiedTemplate ? <Check size={11} /> : <Copy size={11} />}
                        <span>{copiedTemplate ? '已复制' : '复制模板'}</span>
                      </button>
                    </div>
                    <pre className="import-template-pre">{EXTERNAL_AGENT_TEMPLATE}</pre>
                  </div>
                )}

                <textarea
                  className="textarea import-md-textarea"
                  autoFocus
                  rows={10}
                  value={specMarkdown}
                  onChange={(e) => setSpecMarkdown(e.target.value)}
                  placeholder="直接粘贴外部 Agent、飞书文档、PRD 或工单的 Markdown 原文…&#10;支持任意格式与表格，绝不拒收；若含「验收标准」小节或 - [ ] 复选框，将自动提取为可勾选验收场景。"
                />
              </div>

              <div className="field-group">
                <label className="field-label">需求标题（可选，留空自动从 Markdown 首行提取）</label>
                <input
                  className="input"
                  value={title}
                  onChange={(e) => setTitle(e.target.value)}
                  placeholder="留空自动提取首行标题"
                />
              </div>

              <div className="field-group">
                <label className="field-label">来源文档链接（可选）</label>
                <input
                  className="input"
                  value={sourceUrl}
                  onChange={(e) => setSourceUrl(e.target.value)}
                  placeholder="https://...（飞书文档 / Jira / GitHub Issue）"
                />
              </div>

              <div className="field-group">
                <label className="field-label">导入后处理方式</label>
                <div className="import-mode-options">
                  <button
                    type="button"
                    className={`import-mode-card ${importBehavior === 'seed_draft' ? 'selected' : ''}`}
                    onClick={() => setImportBehavior('seed_draft')}
                  >
                    <span className={`decision-radio ${importBehavior === 'seed_draft' ? 'checked' : ''}`}>
                      {importBehavior === 'seed_draft' && <Check size={10} strokeWidth={3} />}
                    </span>
                    <div className="import-mode-copy">
                      <div className="import-mode-title">
                        <span>作为初始草案导入</span>
                        <span className="decision-rec-tag">推荐</span>
                      </div>
                      <div className="import-mode-desc">
                        {startsWithClarify
                          ? '原文直接进入会话草案并自动提取验收场景：满意可直接冻结，不放心可一键「AI 清洗一轮」'
                          : '保留完整 Markdown 正文与提取的验收场景，直接就绪等待推进'}
                      </div>
                    </div>
                  </button>

                  <button
                    type="button"
                    className={`import-mode-card ${importBehavior === 'cleanse_now' ? 'selected' : ''}`}
                    onClick={() => setImportBehavior('cleanse_now')}
                  >
                    <span className={`decision-radio ${importBehavior === 'cleanse_now' ? 'checked' : ''}`}>
                      {importBehavior === 'cleanse_now' && <Check size={10} strokeWidth={3} />}
                    </span>
                    <div className="import-mode-copy">
                      <div className="import-mode-title">
                        <span>导入并立即由 AI 清洗梳理</span>
                      </div>
                      <div className="import-mode-desc">
                        自动启动首节点，在保留原文细节和表格的基础上，整理清晰边界并补齐验收场景
                      </div>
                    </div>
                  </button>
                </div>
              </div>
            </>
          )}

          <div className="field-group">
            <label className="field-label">研发阶段主干（必经四阶段）</label>
            <div className="surface-card" style={{ padding: '9px 12px' }}>
              <div style={{ fontWeight: 600, fontSize: 13 }}>
                需求澄清 → 技术方案 → 开发实现 → 人工验收
              </div>
              <div className="muted-3" style={{ fontSize: 11.5, marginTop: 4 }}>
                {sopPreviewLine || '全必经阶段保障：先对齐口径与技术方案，批准后再开发交付'}
              </div>
            </div>
          </div>

          {users.some((u) => !u.disabled) && (
            <div className="new-task-owners">
              <span>需求澄清</span><MemberSelect users={users} label="初始处理人" value={owners.clarify || ''} emptyLabel="由创建人处理"
                onChange={(id) => setOwnerOverrides((prev) => ({ ...prev, clarify: id }))} />
              <span>研发交接</span><MemberSelect users={users} label="方案负责人" value={owners.plan || ''}
                onChange={(id) => setOwnerOverrides((prev) => ({ ...prev, plan: id }))} />
            </div>
          )}
          {mode === 'new' && (
            <label style={{ display: 'flex', alignItems: 'center', gap: 8, fontSize: 13, cursor: 'pointer' }}>
              <input
                type="checkbox"
                checked={autoStart}
                onChange={(e) => setAutoStart(e.target.checked)}
              />
              <span>创建后立即自动启动「{selectedFlow?.stages[0]?.name || '首阶段'}」</span>
            </label>
          )}
        </div>

        <div className="drawer-foot">
          <button type="button" className="btn ghost" onClick={onClose}>
            取消
          </button>
          <button type="submit" className="btn primary" disabled={submitting}>
            {mode === 'import' ? <FileText size={13} /> : <Play size={13} />}
            <span>
              {submitting
                ? '提交中…'
                : mode === 'import'
                  ? importBehavior === 'seed_draft'
                    ? '导入为草案'
                    : '导入并 AI 清洗'
                  : autoStart
                    ? '创建并启动'
                    : '创建草稿'}
            </span>
          </button>
        </div>
      </form>
    </div>
  )
}
