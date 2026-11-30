import { useEffect, useMemo, useState } from 'react'
import { Check, GitBranch, Terminal, X } from 'lucide-react'
import { api } from '../api'
import type { Project, ProjectGitInfo, RuntimeProvidersResponse, WorkflowTemplate } from '../types'
import { PopoverSelect, type PopoverOption } from './PopoverSelect'

interface Props {
  open: boolean
  mode: 'edit' | 'create'
  project: Project | null
  workflows: WorkflowTemplate[]
  runtimeProviders: RuntimeProvidersResponse | null
  onClose: () => void
  onSaved: (projectId?: string) => Promise<void>
  onNotify: (msg: string, isErr?: boolean) => void
}

export function ProjectSettingsModal({
  open,
  mode,
  project,
  workflows,
  runtimeProviders,
  onClose,
  onSaved,
  onNotify,
}: Props) {
  const [name, setName] = useState('')
  const [repoPath, setRepoPath] = useState('')
  const [description, setDescription] = useState('')
  const [defaultWfId, setDefaultWfId] = useState('')
  const [gitInfo, setGitInfo] = useState<ProjectGitInfo | null>(null)
  const [saving, setSaving] = useState(false)

  useEffect(() => {
    if (!open) return
    if (mode === 'create') {
      setName('')
      setRepoPath('')
      setDescription('')
      setDefaultWfId(workflows[0]?.id || 'standard-delivery')
      setGitInfo(null)
      return
    }
    if (project) {
      setName(project.name)
      setRepoPath(project.repoPath)
      setDescription(project.description || '')
      setDefaultWfId(project.defaultWorkflowId)
      api
        .getProjectGit(project.id)
        .then(setGitInfo)
        .catch(() => setGitInfo(null))
    }
  }, [open, mode, project?.id])

  const wfOptions = useMemo<PopoverOption[]>(
    () =>
      workflows.map((w) => ({
        value: w.id,
        label: w.name,
        meta: `${w.nodes.length} 步`,
        group: w.projectId ? '项目专属 SOP' : '全局 SOP',
      })),
    [workflows],
  )

  if (!open) return null

  async function handleSave() {
    if (!name.trim() || !repoPath.trim()) {
      onNotify('请填写项目名称和本机仓库路径', true)
      return
    }
    setSaving(true)
    try {
      if (mode === 'create') {
        const created = await api.createProject({
          name: name.trim(),
          repoPath: repoPath.trim(),
          description: description.trim(),
          defaultWorkflowId: defaultWfId || undefined,
        })
        onNotify(`已注册新项目「${created.name}」`)
        await onSaved(created.id)
      } else if (project) {
        await api.updateProject(project.id, {
          name: name.trim(),
          repoPath: repoPath.trim(),
          description: description.trim(),
          defaultWorkflowId: defaultWfId || undefined,
        })
        onNotify('已保存项目设置')
        await onSaved(project.id)
      }
      onClose()
    } catch (err) {
      onNotify(String(err), true)
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="backdrop center" onClick={onClose}>
      <div className="modal-card" onClick={(e) => e.stopPropagation()}>
        <div className="drawer-head">
          <h2>{mode === 'create' ? '注册新研发项目' : `项目与环境设置 · ${project?.name || ''}`}</h2>
          <button type="button" className="icon-btn" onClick={onClose}>
            <X size={15} />
          </button>
        </div>

        <div className="drawer-body">
          <div className="field-group">
            <label className="field-label">项目名称</label>
            <input className="input" value={name} onChange={(e) => setName(e.target.value)} placeholder="例如 ReportHub" />
          </div>

          <div className="field-group">
            <label className="field-label">本机仓库绝对路径</label>
            <input
              className="input mono"
              value={repoPath}
              onChange={(e) => setRepoPath(e.target.value)}
              placeholder="/Users/.../your-repo"
            />
          </div>

          <div className="field-group">
            <label className="field-label">默认 SOP 流程</label>
            <PopoverSelect value={defaultWfId} options={wfOptions} onChange={setDefaultWfId} />
          </div>

          <div className="field-group">
            <label className="field-label">项目说明</label>
            <input
              className="input"
              value={description}
              onChange={(e) => setDescription(e.target.value)}
              placeholder="可选，帮助研发助手更好理解项目上下文"
            />
          </div>

          {mode === 'edit' && gitInfo && (
            <div className="surface-card" style={{ marginBottom: 14 }}>
              <div className="section-heading" style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                <GitBranch size={12} />
                <span>仓库状态</span>
              </div>
              <div className="context-kv">
                <span className="muted">Git 分支</span>
                <span className="mono">{gitInfo.isGitRepo ? `${gitInfo.branch || 'HEAD'} ${gitInfo.dirty ? '(有未提交改动)' : '(干净)'}` : '非 Git 仓库'}</span>
              </div>
            </div>
          )}

          {runtimeProviders && (
            <div className="surface-card">
              <div className="section-heading" style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                <Terminal size={12} />
                <span>本机 Coding CLI 健康探测</span>
              </div>
              <div style={{ display: 'flex', flexWrap: 'wrap', gap: 8 }}>
                {runtimeProviders.providers.map((p) => (
                  <div
                    key={p.provider}
                    className="tag"
                    style={{ height: 26, padding: '0 9px', opacity: p.available ? 1 : 0.45 }}
                    title={p.binaryPath || '未检测到可执行文件'}
                  >
                    <span className={`status-dot ${p.available ? 'ok' : ''}`} />
                    <span>{p.label}</span>
                  </div>
                ))}
              </div>
            </div>
          )}
        </div>

        <div className="drawer-foot">
          <button type="button" className="btn ghost" onClick={onClose}>
            取消
          </button>
          <button type="button" className="btn primary" disabled={saving} onClick={() => void handleSave()}>
            <Check size={14} />
            <span>{saving ? '保存中…' : mode === 'create' ? '注册项目' : '保存设置'}</span>
          </button>
        </div>
      </div>
    </div>
  )
}
