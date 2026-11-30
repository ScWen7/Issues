import { useEffect, useMemo, useRef, useState } from 'react'
import type { CheckerReport, KnowledgeItem } from '../types'
import { CheckerReportPanel } from './CheckerReportPanel'

interface StageSOP {
  id: string
  stage: string
  name: string
  summary: string
  rules: string[]
  checklist: string[]
  recommended?: boolean
}

interface GovernedIssue {
  issueId: string
  identifier: string
  title: string
  workspaceId: string
  projectId: string
  multicaStatus: string
  repoPath: string
  baseRef?: string
  prdVersion: number
  techPlanVersion: number
  stageSops: Record<string, string>
  activeRunId?: string
  updatedAt: string
}

interface ArtifactVersion {
  id: string
  issueId: string
  artifactType: 'prd' | 'tech_plan'
  version: number
  summary: string
  content: string
  contentHash: string
  frozenBy?: string
  stale: boolean
  staleReason?: string
  boundPrdVersion?: number
  createdAt: string
}

interface VerificationRun {
  id: string
  issueId: string
  status: string
  trigger: string
  prdVersion: number
  techPlanVersion: number
  repoPath: string
  baseRef?: string
  headCommit?: string
  checkerPassed: boolean
  checkerReport?: CheckerReport
  reviewMode: string
  reviewVerdict: string
  reviewSummary?: string
  reviewBlockers?: string[]
  errorMessage?: string
  startedAt: string
  finishedAt?: string
}

interface DeliveryReceipt {
  id: string
  issueId: string
  runId: string
  prdVersion: number
  techPlanVersion: number
  commitSha: string
  verdict: string
  accepted: boolean
  acceptedBy?: string
  acceptedAt?: string
  rejectReason?: string
  stale: boolean
  staleReason?: string
  summary: string
  checkerReport?: CheckerReport
  reviewSummary?: string
  createdAt: string
}

interface GateState {
  status: 'unverified' | 'verifying' | 'needs_fix' | 'awaiting_acceptance' | 'ready_to_close'
  statusLabel: string
  stale: boolean
  staleReason?: string
  canClose: boolean
  blockReasons: string[]
  nextAction: string
  nextActionLabel: string
  prdVersion: number
  techPlanVersion: number
  currentCommit?: string
  currentCommitShort?: string
  latestReceiptId?: string
  latestReceiptCommit?: string
  activeRunId?: string
  multicaIssueUrl?: string
  workbenchUrl?: string
}

interface IssueGovernanceSnapshot {
  issue: GovernedIssue
  gate: GateState
  prdVersions: ArtifactVersion[]
  techPlanVersions: ArtifactVersion[]
  runs: VerificationRun[]
  receipts: DeliveryReceipt[]
  availableSops: Record<string, StageSOP[]>
  matchedKnowledge: KnowledgeItem[]
}

async function reqJSON<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, {
    headers: { 'Content-Type': 'application/json', ...(init?.headers ?? {}) },
    ...init,
  })
  const data = await res.json().catch(() => ({}))
  if (!res.ok) {
    throw new Error((data as { error?: string }).error || `HTTP ${res.status}`)
  }
  return data as T
}

function stageName(k: string): string {
  switch (k) {
    case 'clarify': return '需求澄清'
    case 'tech_plan': return '技术方案'
    case 'coding': return '编码交付'
    case 'review_accept': return '审查验收'
    case 'done': return '已完成'
    default: return k || '未分类'
  }
}

function gatePillStyle(gate: GateState): { bg: string; color: string; border: string; icon: string } {
  if (gate.stale) {
    return { bg: 'var(--warning-soft)', color: 'var(--warning)', border: 'var(--warning-border)', icon: '⚠' }
  }
  switch (gate.status) {
    case 'ready_to_close':
      return { bg: 'var(--success)', color: 'var(--ok-contrast)', border: 'transparent', icon: '✓' }
    case 'awaiting_acceptance':
      return { bg: 'var(--success-soft)', color: 'var(--success)', border: 'var(--success-border)', icon: '◎' }
    case 'needs_fix':
      return { bg: 'var(--danger-soft)', color: 'var(--danger)', border: 'var(--danger-border)', icon: '✕' }
    case 'verifying':
      return { bg: 'var(--surface-subtle)', color: 'var(--text)', border: 'var(--border-strong)', icon: '●' }
    default:
      return { bg: 'var(--surface-subtle)', color: 'var(--text-muted)', border: 'var(--border)', icon: '○' }
  }
}

function computeLineDiff(oldText: string, newText: string): Array<{ kind: 'add' | 'del' | 'ctx'; line: string }> {
  const a = (oldText || '').split('\n')
  const b = (newText || '').split('\n')
  const aSet = new Set(a)
  const bSet = new Set(b)
  const out: Array<{ kind: 'add' | 'del' | 'ctx'; line: string }> = []
  for (const l of a) {
    if (!bSet.has(l) && l.trim() !== '') out.push({ kind: 'del', line: '- ' + l })
  }
  for (const l of b) {
    if (!aSet.has(l) && l.trim() !== '') out.push({ kind: 'add', line: '+ ' + l })
    else if (l.trim() !== '') out.push({ kind: 'ctx', line: '  ' + l })
  }
  return out
}

export function GovernanceWorkbench() {
  const params = useMemo(() => new URLSearchParams(window.location.search), [])
  const initialIssueId = params.get('issue_id') || ''
  const focusParam = params.get('focus') || ''

  const [tab, setTab] = useState<'issues' | 'knowledge'>('issues')
  const [filter, setFilter] = useState<'all' | 'needs_fix' | 'stale' | 'awaiting_acceptance' | 'ready_to_close'>('all')
  const [issues, setIssues] = useState<IssueGovernanceSnapshot[]>([])
  const [selectedId, setSelectedId] = useState<string>(initialIssueId)
  const [active, setActive] = useState<IssueGovernanceSnapshot | null>(null)
  const [knowledgeItems, setKnowledgeItems] = useState<KnowledgeItem[]>([])

  const [busy, setBusy] = useState(false)
  const [toast, setToast] = useState<{ text: string; tone: 'ok' | 'err'; undoId?: string } | null>(null)
  const [rejectReason, setRejectReason] = useState('')
  const [reviewMode, setReviewMode] = useState<'checker_only' | 'codex'>('codex')

  // Freeze artifact 2-step form
  const [artType, setArtType] = useState<'prd' | 'tech_plan'>('prd')
  const [artSummary, setArtSummary] = useState('')
  const [artContent, setArtContent] = useState('')
  const [freezeConfirming, setFreezeConfirming] = useState(false)

  // Repo config editor
  const [repoPathDraft, setRepoPathDraft] = useState('')
  const [baseRefDraft, setBaseRefDraft] = useState('')

  // New knowledge quick form
  const [newKnowTitle, setNewKnowTitle] = useState('')
  const [newKnowContent, setNewKnowContent] = useState('')
  const [newKnowTags, setNewKnowTags] = useState('')

  const blockersRef = useRef<HTMLDivElement | null>(null)

  async function refreshAll(targetId?: string) {
    try {
      const [issRes, knowRes] = await Promise.all([
        reqJSON<{ issues: IssueGovernanceSnapshot[] }>('/api/governance/issues'),
        reqJSON<{ items: KnowledgeItem[] }>('/api/knowledge'),
      ])
      setIssues(issRes.issues)
      setKnowledgeItems(knowRes.items)

      const idToLoad = targetId ?? selectedId ?? issRes.issues[0]?.issue.issueId ?? ''
      if (idToLoad) {
        setSelectedId(idToLoad)
        const detail = await reqJSON<IssueGovernanceSnapshot>(`/api/governance/issues/${encodeURIComponent(idToLoad)}`)
        setActive(detail)
        setRepoPathDraft(detail.issue.repoPath || '')
        setBaseRefDraft(detail.issue.baseRef || '')
      } else {
        setActive(null)
      }
    } catch (err) {
      setToast({ text: err instanceof Error ? err.message : String(err), tone: 'err' })
    }
  }

  useEffect(() => {
    void refreshAll(initialIssueId || undefined)
  }, [])

  // Auto-scroll to blockers anchor when linked with ?focus=blockers
  useEffect(() => {
    if (focusParam === 'blockers' && active && blockersRef.current) {
      blockersRef.current.scrollIntoView({ behavior: 'smooth', block: 'center' })
    }
  }, [focusParam, active?.issue.issueId])

  // Auto-poll while background verification is running
  useEffect(() => {
    if (!active || active.gate.status !== 'verifying') return
    const timer = window.setInterval(() => {
      void refreshAll(active.issue.issueId)
    }, 2000)
    return () => window.clearInterval(timer)
  }, [active?.issue.issueId, active?.gate.status])

  const filteredIssues = useMemo(() => {
    return issues.filter((item) => {
      if (filter === 'all') return true
      if (filter === 'stale') return item.gate.stale
      return item.gate.status === filter
    })
  }, [issues, filter])

  const pendingCandidateCount = useMemo(
    () => knowledgeItems.filter((k) => k.status === 'candidate').length,
    [knowledgeItems],
  )

  async function runAction(fn: () => Promise<void>) {
    setBusy(true)
    setToast(null)
    try {
      await fn()
    } catch (err) {
      setToast({ text: err instanceof Error ? err.message : String(err), tone: 'err' })
    } finally {
      setBusy(false)
    }
  }

  async function handleVerify() {
    if (!active) return
    await runAction(async () => {
      const r = await reqJSON<{ runId: string; alreadyRunning: boolean }>(
        `/api/governance/issues/${encodeURIComponent(active.issue.issueId)}/verify`,
        { method: 'POST', body: JSON.stringify({ review_mode: reviewMode }) },
      )
      setToast({ text: r.alreadyRunning ? `校验轮次 ${r.runId} 正在后台执行中` : `已启动异步校验（${r.runId}），完成后自动回写 Multica`, tone: 'ok' })
      await refreshAll(active.issue.issueId)
    })
  }

  async function handleAccept(outcome: 'accepted' | 'rejected') {
    if (!active) return
    if (outcome === 'rejected' && !rejectReason.trim()) {
      setToast({ text: '退回返工必须填写具体理由', tone: 'err' })
      return
    }
    await runAction(async () => {
      await reqJSON(`/api/governance/issues/${encodeURIComponent(active.issue.issueId)}/accept`, {
        method: 'POST',
        body: JSON.stringify({ outcome, reason: rejectReason.trim(), decided_by: 'workbench' }),
      })
      setRejectReason('')
      setToast({
        text: outcome === 'accepted'
          ? '业务验收通过！Multica done 硬门禁已解锁，现可在 Multica 将工单改为「已完成」。'
          : '已退回返工，并自动向知识中心沉淀 1 条待审核经验候选。',
        tone: 'ok',
      })
      await refreshAll(active.issue.issueId)
    })
  }

  async function handleFreezeConfirm() {
    if (!active) return
    if (!artSummary.trim() && !artContent.trim()) {
      setToast({ text: '请先填写版本摘要或详细内容', tone: 'err' })
      return
    }
    await runAction(async () => {
      const res = await reqJSON<{ artifact: ArtifactVersion; staleReceipts: number; staleTechPlans: number }>(
        `/api/governance/issues/${encodeURIComponent(active.issue.issueId)}/freeze`,
        {
          method: 'POST',
          body: JSON.stringify({
            artifact_type: artType,
            summary: artSummary.trim(),
            content: (artContent.trim() || artSummary.trim()),
            frozen_by: 'workbench',
          }),
        },
      )
      setArtSummary('')
      setArtContent('')
      setFreezeConfirming(false)
      setToast({
        text: `已冻结 ${artType === 'prd' ? 'PRD' : '技术方案'} v${res.artifact.version}（已作废 ${res.staleReceipts} 份回执、${res.staleTechPlans} 份旧方案）`,
        tone: 'ok',
      })
      await refreshAll(active.issue.issueId)
    })
  }

  async function handleSopChange(stage: string, sopId: string) {
    if (!active) return
    await runAction(async () => {
      await reqJSON(`/api/governance/issues/${encodeURIComponent(active.issue.issueId)}/sop`, {
        method: 'POST',
        body: JSON.stringify({ stage, sopId }),
      })
      setToast({ text: `已切换 ${stageName(stage)} 阶段 SOP`, tone: 'ok' })
      await refreshAll(active.issue.issueId)
    })
  }

  async function handleSaveConfig() {
    if (!active) return
    await runAction(async () => {
      await reqJSON(`/api/governance/issues/${encodeURIComponent(active.issue.issueId)}/config`, {
        method: 'PATCH',
        body: JSON.stringify({ repoPath: repoPathDraft.trim(), baseRef: baseRefDraft.trim() }),
      })
      setToast({ text: '已更新仓库路径与 diff 基准配置', tone: 'ok' })
      await refreshAll(active.issue.issueId)
    })
  }

  async function handleAdoptKnowledge(id: string) {
    await runAction(async () => {
      await reqJSON(`/api/knowledge/${encodeURIComponent(id)}/adopt`, { method: 'POST' })
      setToast({ text: '知识条目已采纳，可供 Agent 按需检索', tone: 'ok' })
      await refreshAll(active?.issue.issueId)
    })
  }

  async function handleDismissKnowledge(id: string) {
    await runAction(async () => {
      await reqJSON(`/api/knowledge/${encodeURIComponent(id)}/dismiss`, { method: 'POST' })
      setToast({ text: '已丢弃候选知识（可点击撤销恢复）', tone: 'ok', undoId: id })
      await refreshAll(active?.issue.issueId)
    })
  }

  async function handleFlagOutdated(id: string) {
    await runAction(async () => {
      await reqJSON(`/api/knowledge/${encodeURIComponent(id)}/feedback`, {
        method: 'POST',
        body: JSON.stringify({ reason: 'outdated', detail: '工作台人工标为待复核' }),
      })
      setToast({ text: '已标为待复核', tone: 'ok' })
      await refreshAll(active?.issue.issueId)
    })
  }

  async function handleCreateKnowledge() {
    if (!newKnowTitle.trim() || !newKnowContent.trim()) return
    await runAction(async () => {
      await reqJSON('/api/knowledge', {
        method: 'POST',
        body: JSON.stringify({
          title: newKnowTitle.trim(),
          content: newKnowContent.trim(),
          tags: newKnowTags.split(/[,，\s]+/).filter(Boolean),
          kind: 'pitfall',
          evidenceAnchor: active ? `Multica ${active.issue.identifier}` : '人工录入',
          status: 'active',
        }),
      })
      setNewKnowTitle('')
      setNewKnowContent('')
      setNewKnowTags('')
      setToast({ text: '新知识条目已生效入库', tone: 'ok' })
      await refreshAll(active?.issue.issueId)
    })
  }

  const prdDiff = useMemo(() => {
    if (!active || active.prdVersions.length < 2) return []
    return computeLineDiff(active.prdVersions[1].content, active.prdVersions[0].content)
  }, [active])

  const planDiff = useMemo(() => {
    if (!active || active.techPlanVersions.length < 2) return []
    return computeLineDiff(active.techPlanVersions[1].content, active.techPlanVersions[0].content)
  }, [active])

  const activeReceiptCount = active ? active.receipts.filter((r) => !r.stale).length : 0

  return (
    <div className="app-shell">
      <aside className="sidebar" style={{ width: 296 }}>
        <div style={{ padding: '14px 14px 10px', borderBottom: '1px solid var(--border)' }}>
          <div style={{ fontWeight: 700, fontSize: 15, letterSpacing: '-0.01em' }}>
            AgentPlatform · 研发治理工作台
          </div>
          <div className="muted" style={{ fontSize: 11.5, marginTop: 2 }}>
            Multica 官方治理插件配套宽屏控制台
          </div>
          <div style={{ display: 'flex', gap: 6, marginTop: 10 }}>
            <button
              type="button"
              className={`btn sm ${tab === 'issues' ? 'primary' : 'secondary'}`}
              style={{ flex: 1 }}
              onClick={() => setTab('issues')}
            >
              治理工单 ({issues.length})
            </button>
            <button
              type="button"
              className={`btn sm ${tab === 'knowledge' ? 'primary' : 'secondary'}`}
              style={{ flex: 1 }}
              onClick={() => setTab('knowledge')}
            >
              知识中心{pendingCandidateCount > 0 ? ` (${pendingCandidateCount})` : ''}
            </button>
          </div>
        </div>

        {tab === 'issues' && (
          <>
            <div style={{ padding: '8px 12px', display: 'flex', gap: 4, flexWrap: 'wrap', borderBottom: '1px solid var(--border)' }}>
              {([
                ['all', '全部'],
                ['needs_fix', '待修复'],
                ['stale', '已过期'],
                ['awaiting_acceptance', '待验收'],
                ['ready_to_close', '可关单'],
              ] as const).map(([k, lbl]) => (
                <button
                  key={k}
                  type="button"
                  onClick={() => setFilter(k)}
                  style={{
                    fontSize: 11.5,
                    padding: '3px 8px',
                    borderRadius: 999,
                    border: '1px solid var(--border)',
                    cursor: 'pointer',
                    background: filter === k ? 'var(--accent-soft)' : 'transparent',
                    color: filter === k ? 'var(--accent)' : 'var(--text-secondary)',
                    fontWeight: filter === k ? 600 : 400,
                  }}
                >
                  {lbl}
                </button>
              ))}
            </div>

            <div style={{ flex: 1, overflowY: 'auto', padding: 8, display: 'flex', flexDirection: 'column', gap: 6 }}>
              {filteredIssues.length === 0 ? (
                <div className="muted" style={{ padding: 12, fontSize: 12 }}>
                  暂无匹配的受管工单。在 Multica 打开工单并加载右侧插件面板后会自动同步到这里。
                </div>
              ) : (
                filteredIssues.map((item) => {
                  const isSel = active?.issue.issueId === item.issue.issueId
                  const pill = gatePillStyle(item.gate)
                  return (
                    <button
                      key={item.issue.issueId}
                      type="button"
                      onClick={() => {
                        setSelectedId(item.issue.issueId)
                        void refreshAll(item.issue.issueId)
                      }}
                      style={{
                        textAlign: 'left',
                        width: '100%',
                        padding: '10px 11px',
                        borderRadius: 8,
                        cursor: 'pointer',
                        border: isSel ? '1px solid var(--accent-border)' : '1px solid var(--border)',
                        background: isSel ? 'var(--surface)' : 'transparent',
                        color: 'var(--text)',
                      }}
                    >
                      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 6 }}>
                        <code style={{ fontSize: 11.5, fontWeight: 600, color: 'var(--text-secondary)' }}>
                          {item.issue.identifier || item.issue.issueId.slice(0, 8)}
                        </code>
                        <span
                          style={{
                            fontSize: 11,
                            fontWeight: 600,
                            padding: '1px 7px',
                            borderRadius: 999,
                            background: pill.bg,
                            color: pill.color,
                            border: `1px solid ${pill.border}`,
                          }}
                        >
                          {pill.icon} {item.gate.stale ? '已过期' : item.gate.statusLabel}
                        </span>
                      </div>
                      <div style={{ fontWeight: 550, fontSize: 13, marginTop: 4, lineHeight: 1.35 }}>
                        {item.issue.title || '未命名工单'}
                      </div>
                      <div className="muted" style={{ fontSize: 11, marginTop: 4 }}>
                        {stageName(item.issue.multicaStatus)} · PRD v{item.gate.prdVersion} · 方案 v{item.gate.techPlanVersion}
                      </div>
                    </button>
                  )
                })
              )}
            </div>
          </>
        )}
      </aside>

      <main className="main-pane" style={{ padding: '20px 28px' }}>
        {toast && (
          <div
            style={{
              marginBottom: 14,
              padding: '9px 14px',
              borderRadius: 8,
              display: 'flex',
              justifyContent: 'space-between',
              alignItems: 'center',
              gap: 10,
              background: toast.tone === 'err' ? 'var(--danger-soft)' : 'var(--success-soft)',
              border: `1px solid ${toast.tone === 'err' ? 'var(--danger-border)' : 'var(--success-border)'}`,
              color: toast.tone === 'err' ? 'var(--danger)' : 'var(--success)',
              fontWeight: 500,
            }}
          >
            <span>{toast.text}</span>
            <div style={{ display: 'flex', gap: 8 }}>
              {toast.undoId && (
                <button
                  type="button"
                  className="btn sm secondary"
                  onClick={() => void handleAdoptKnowledge(toast.undoId!)}
                >
                  撤销恢复
                </button>
              )}
              <button type="button" className="btn sm secondary" onClick={() => setToast(null)}>
                关闭
              </button>
            </div>
          </div>
        )}

        {tab === 'knowledge' ? (
          <div style={{ maxWidth: 960, display: 'flex', flexDirection: 'column', gap: 18 }}>
            <h2>团队知识</h2>
            <div className="list-table">
              {knowledgeItems.length === 0 && <p className="empty-state">暂无知识条目</p>}
              {knowledgeItems.map((item) => (
                <div key={item.id} className="list-row knowledge-row">
                  <div className="list-row-main">
                    <strong>{item.title}</strong>
                    <p className="knowledge-content">{item.content}</p>
                    <span className="knowledge-meta">
                      {item.evidenceAnchor} · v{item.version} · 有效期 {item.ttlDays} 天
                    </span>
                  </div>
                  {item.status === 'candidate' && (
                    <div className="knowledge-actions">
                      <button className="btn secondary sm" disabled={busy} onClick={() => void handleAdoptKnowledge(item.id)}>采纳</button>
                      <button className="btn ghost sm" disabled={busy} onClick={() => void handleDismissKnowledge(item.id)}>忽略</button>
                    </div>
                  )}
                  {item.status === 'active' && (
                    <button className="btn ghost sm" disabled={busy} onClick={() => void handleFlagOutdated(item.id)}>标为待复核</button>
                  )}
                </div>
              ))}
            </div>
            <div className="surface-card" style={{ padding: 16 }}>
              <h3 style={{ margin: '0 0 10px', fontSize: 14 }}>手动新增团队知识 / 避坑规则</h3>
              <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                <input
                  className="input"
                  placeholder="标题（例如：分页接口空数组兜底规范）"
                  value={newKnowTitle}
                  onChange={(e) => setNewKnowTitle(e.target.value)}
                />
                <input
                  className="input"
                  placeholder="触发标签（逗号分隔，例如：paging, upstream, 分页）"
                  value={newKnowTags}
                  onChange={(e) => setNewKnowTags(e.target.value)}
                />
                <textarea
                  className="input"
                  rows={3}
                  placeholder="具体约束、避坑细节与验证方式…"
                  value={newKnowContent}
                  onChange={(e) => setNewKnowContent(e.target.value)}
                />
                <div>
                  <button type="button" className="btn primary sm" disabled={busy} onClick={() => void handleCreateKnowledge()}>
                    直接入库生效
                  </button>
                </div>
              </div>
            </div>
          </div>
        ) : !active ? (
          <div className="surface-card" style={{ maxWidth: 720, padding: 24 }}>
            <h2 style={{ margin: '0 0 8px', fontSize: 18 }}>欢迎使用 AgentPlatform 研发治理工作台</h2>
            <p className="muted">
              请选择左侧的 Multica 受管工单，或在 Multica 工单右侧的「研发治理门禁」面板中点击「发送工作台直达链接到评论」打开对应工单视图。
            </p>
          </div>
        ) : (
          <div style={{ maxWidth: 980, display: 'flex', flexDirection: 'column', gap: 16 }}>
            {/* 1. Sticky Back-to-Multica Header */}
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', gap: 12, flexWrap: 'wrap' }}>
              <div>
                <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                  <code className="pill">{active.issue.identifier || active.issue.issueId.slice(0, 8)}</code>
                  <span className="pill">{stageName(active.issue.multicaStatus)}</span>
                  <span className="pill">PRD v{active.gate.prdVersion}</span>
                  <span className="pill">方案 v{active.gate.techPlanVersion}</span>
                  {active.gate.currentCommitShort && <code className="pill">代码 {active.gate.currentCommitShort}</code>}
                </div>
                <h1 style={{ margin: '8px 0 0', fontSize: 20, fontWeight: 700 }}>
                  {active.issue.title || active.issue.issueId}
                </h1>
              </div>
              <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
                {active.gate.multicaIssueUrl && (
                  <a
                    href={active.gate.multicaIssueUrl}
                    target="_blank"
                    rel="noreferrer"
                    className="btn secondary sm"
                    style={{ textDecoration: 'none' }}
                  >
                    ← 回到 Multica Issue
                  </a>
                )}
                <button type="button" className="btn secondary sm" disabled={busy} onClick={() => void refreshAll(active.issue.issueId)}>
                  刷新状态
                </button>
              </div>
            </div>

            {/* 2. GateState Conclusion Card & Acceptance Action */}
            {(() => {
              const pill = gatePillStyle(active.gate)
              return (
                <div className="surface-card" style={{ padding: 16 }}>
                  <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 12, flexWrap: 'wrap' }}>
                    <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
                      <span
                        style={{
                          fontSize: 13,
                          fontWeight: 700,
                          padding: '4px 12px',
                          borderRadius: 999,
                          background: pill.bg,
                          color: pill.color,
                          border: `1px solid ${pill.border}`,
                        }}
                      >
                        {pill.icon} {active.gate.statusLabel}
                      </span>
                      {active.gate.stale && (
                        <span className="pill warning">⚠ 已过期：{active.gate.staleReason}</span>
                      )}
                      {active.gate.latestReceiptId && (
                        <span className="muted" style={{ fontSize: 12 }}>
                          最新回执 <code>{active.gate.latestReceiptId}</code>（PRD v{active.receipts[0]?.prdVersion} · 方案 v{active.receipts[0]?.techPlanVersion}）
                        </span>
                      )}
                    </div>

                    <div style={{ display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }}>
                      <select
                        className="input"
                        style={{ width: 'auto', padding: '5px 8px', fontSize: 12 }}
                        value={reviewMode}
                        onChange={(e) => setReviewMode(e.target.value as 'checker_only' | 'codex')}
                      >
                        <option value="codex">确定性检查 + Codex 异构 Review</option>
                        <option value="checker_only">仅确定性红线与命令检查（极速）</option>
                      </select>
                      <button
                        type="button"
                        className="btn primary sm"
                        disabled={busy || active.gate.status === 'verifying'}
                        onClick={() => void handleVerify()}
                      >
                        {active.gate.status === 'verifying' ? '后台校验中…' : '运行确定性检查与审查'}
                      </button>
                    </div>
                  </div>

                  {/* Blockers anchor */}
                  {active.gate.blockReasons.length > 0 && (
                    <div
                      id="blockers"
                      ref={blockersRef}
                      style={{
                        marginTop: 12,
                        padding: '10px 12px',
                        borderRadius: 8,
                        background: active.gate.stale ? 'var(--warning-soft)' : 'var(--danger-soft)',
                        border: `1px solid ${active.gate.stale ? 'var(--warning-border)' : 'var(--danger-border)'}`,
                      }}
                    >
                      <div style={{ fontWeight: 650, fontSize: 12.5, color: active.gate.stale ? 'var(--warning)' : 'var(--danger)', marginBottom: 4 }}>
                        当前关单门禁阻断原因（Multica done 硬门禁生效中）
                      </div>
                      <ul style={{ margin: 0, paddingLeft: 18, fontSize: 12.5 }}>
                        {active.gate.blockReasons.map((r, i) => (
                          <li key={i}>{r}</li>
                        ))}
                      </ul>
                    </div>
                  )}

                  {/* Explicit Human Business Acceptance Bar */}
                  {active.gate.status === 'awaiting_acceptance' && !active.gate.stale && (
                    <div style={{ marginTop: 12, paddingTop: 12, borderTop: '1px solid var(--border)', display: 'flex', flexDirection: 'column', gap: 10 }}>
                      <div style={{ fontWeight: 600, fontSize: 13 }}>
                        业务验收拍板（AI 检查全绿仅进入「待验收」，验收人确认后解锁 Multica 关单门禁）
                      </div>
                      <div style={{ display: 'flex', gap: 10, alignItems: 'center', flexWrap: 'wrap' }}>
                        <button
                          type="button"
                          className="btn primary sm"
                          style={{ background: 'var(--success)', borderColor: 'transparent' }}
                          disabled={busy}
                          onClick={() => void handleAccept('accepted')}
                        >
                          ✓ 业务验收通过（解锁 Multica done 门禁）
                        </button>
                        <input
                          className="input"
                          style={{ flex: 1, minWidth: 240 }}
                          placeholder="如体验不符预期，填写退回返工理由（将自动沉淀知识候选）…"
                          value={rejectReason}
                          onChange={(e) => setRejectReason(e.target.value)}
                        />
                        <button
                          type="button"
                          className="btn secondary sm"
                          style={{ color: 'var(--danger)' }}
                          disabled={busy}
                          onClick={() => void handleAccept('rejected')}
                        >
                          退回返工
                        </button>
                      </div>
                    </div>
                  )}

                  {active.gate.canClose && (
                    <div
                      style={{
                        marginTop: 12,
                        padding: '9px 12px',
                        borderRadius: 8,
                        background: 'var(--success-soft)',
                        border: '1px solid var(--success-border)',
                        color: 'var(--success)',
                        fontWeight: 600,
                        fontSize: 12.5,
                      }}
                    >
                      ✓ 已通过确定性检查与业务验收，Multica 硬门禁已放行！现在可以回到 Multica 将本工单移入「已完成」。
                    </div>
                  )}
                </div>
              )
            })()}

            {/* 3. Checker & Heterogeneous Review Evidence */}
            <div className="surface-card" style={{ padding: 16 }}>
              <h2 style={{ margin: '0 0 10px', fontSize: 15 }}>确定性检查与异构 Review 证据</h2>
              {active.runs.length === 0 ? (
                <div className="muted">尚未执行校验。点击上方「运行确定性检查与审查」即可扫描目标仓库的增量红线与命令。</div>
              ) : (
                <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
                  {active.runs[0].checkerReport && (
                    <CheckerReportPanel report={active.runs[0].checkerReport} defaultExpanded />
                  )}
                  <div style={{ padding: '10px 12px', borderRadius: 8, border: '1px solid var(--border)', background: 'var(--surface-subtle)' }}>
                    <div style={{ fontWeight: 600, fontSize: 12.5 }}>
                      审查结论（模式：{active.runs[0].reviewMode} · 裁决：{active.runs[0].reviewVerdict}）
                    </div>
                    <div style={{ marginTop: 4, fontSize: 12.5 }}>{active.runs[0].reviewSummary || '无'}</div>
                    {(active.runs[0].reviewBlockers ?? []).length > 0 && (
                      <ul style={{ margin: '6px 0 0', paddingLeft: 18, color: 'var(--danger)' }}>
                        {active.runs[0].reviewBlockers!.map((b, i) => <li key={i}>{b}</li>)}
                      </ul>
                    )}
                  </div>
                </div>
              )}
            </div>

            {/* 4. Multi-SOP Assembly & Target Repo Config */}
            <div className="surface-card" style={{ padding: 16 }}>
              <h2 style={{ margin: '0 0 10px', fontSize: 15 }}>同阶段多 SOP 动态装配与目标仓库</h2>
              <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(210px, 1fr))', gap: 10 }}>
                {(['clarify', 'tech_plan', 'coding', 'review_accept'] as const).map((st) => {
                  const list = active.availableSops[st] ?? []
                  const curId = active.issue.stageSops?.[st] || list[0]?.id || ''
                  const cur = list.find((x) => x.id === curId) ?? list[0]
                  return (
                    <div key={st} style={{ border: '1px solid var(--border)', borderRadius: 8, padding: 10 }}>
                      <div style={{ fontWeight: 650, fontSize: 12, marginBottom: 6 }}>{stageName(st)}</div>
                      <select
                        className="input"
                        style={{ width: '100%', fontSize: 12, padding: '5px 7px' }}
                        value={curId}
                        disabled={busy}
                        onChange={(e) => void handleSopChange(st, e.target.value)}
                      >
                        {list.map((s) => (
                          <option key={s.id} value={s.id}>{s.name}</option>
                        ))}
                      </select>
                      {cur && (
                        <ul style={{ margin: '8px 0 0', paddingLeft: 16, fontSize: 11.5, color: 'var(--text-secondary)' }}>
                          {cur.rules.slice(0, 2).map((r, idx) => <li key={idx}>{r}</li>)}
                        </ul>
                      )}
                    </div>
                  )
                })}
              </div>

              <div style={{ marginTop: 12, paddingTop: 12, borderTop: '1px solid var(--border)', display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }}>
                <span className="muted" style={{ fontSize: 12 }}>目标仓库目录：</span>
                <input
                  className="input"
                  style={{ flex: 2, minWidth: 260, fontFamily: 'var(--font-mono)', fontSize: 12 }}
                  value={repoPathDraft}
                  onChange={(e) => setRepoPathDraft(e.target.value)}
                />
                <input
                  className="input"
                  style={{ flex: 1, minWidth: 140, fontFamily: 'var(--font-mono)', fontSize: 12 }}
                  placeholder="基准 Ref（可选，默认自动）"
                  value={baseRefDraft}
                  onChange={(e) => setBaseRefDraft(e.target.value)}
                />
                <button type="button" className="btn secondary sm" disabled={busy} onClick={() => void handleSaveConfig()}>
                  保存仓库配置
                </button>
              </div>
            </div>

            {/* 5. PRD / TechPlan Version Ledger, Diff & Two-step Freeze */}
            <div className="surface-card" style={{ padding: 16 }}>
              <h2 style={{ margin: '0 0 12px', fontSize: 15 }}>PRD / 技术方案版本账本与 Diff</h2>
              <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(340px, 1fr))', gap: 14 }}>
                <div>
                  <div style={{ fontWeight: 650, fontSize: 13, marginBottom: 6 }}>PRD 版本历史（当前 v{active.gate.prdVersion}）</div>
                  {active.prdVersions.length === 0 ? (
                    <div className="muted">尚未冻结 PRD 版本</div>
                  ) : (
                    active.prdVersions.map((v) => (
                      <div key={v.id} style={{ padding: '7px 0', borderBottom: '1px solid var(--border)', fontSize: 12.5 }}>
                        <strong>PRD v{v.version}</strong> <code className="muted">{v.contentHash}</code> — {v.summary}
                      </div>
                    ))
                  )}
                  {prdDiff.length > 0 && (
                    <pre className="code-block" style={{ marginTop: 8, fontSize: 11.5 }}>
                      {prdDiff.map((d, i) => (
                        <div key={i} style={{ color: d.kind === 'add' ? 'var(--success)' : d.kind === 'del' ? 'var(--danger)' : undefined }}>
                          {d.line}
                        </div>
                      ))}
                    </pre>
                  )}
                </div>

                <div>
                  <div style={{ fontWeight: 650, fontSize: 13, marginBottom: 6 }}>技术方案历史（当前 v{active.gate.techPlanVersion}）</div>
                  {active.techPlanVersions.length === 0 ? (
                    <div className="muted">尚未冻结技术方案</div>
                  ) : (
                    active.techPlanVersions.map((v) => (
                      <div key={v.id} style={{ padding: '7px 0', borderBottom: '1px solid var(--border)', fontSize: 12.5 }}>
                        <strong>方案 v{v.version}</strong> (绑 PRD v{v.boundPrdVersion}){' '}
                        {v.stale && <span className="pill warning">已过期</span>} — {v.summary}
                      </div>
                    ))
                  )}
                  {planDiff.length > 0 && (
                    <pre className="code-block" style={{ marginTop: 8, fontSize: 11.5 }}>
                      {planDiff.map((d, i) => (
                        <div key={i} style={{ color: d.kind === 'add' ? 'var(--success)' : d.kind === 'del' ? 'var(--danger)' : undefined }}>
                          {d.line}
                        </div>
                      ))}
                    </pre>
                  )}
                </div>
              </div>

              {/* Two-step confirmed freeze */}
              <div style={{ marginTop: 14, paddingTop: 12, borderTop: '1px solid var(--border)', display: 'flex', flexDirection: 'column', gap: 8 }}>
                <div style={{ fontWeight: 650, fontSize: 13 }}>冻结新版本（自动触发下游 stale 级联作废）</div>
                <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
                  <select className="input" style={{ width: 160 }} value={artType} onChange={(e) => setArtType(e.target.value as 'prd' | 'tech_plan')}>
                    <option value="prd">PRD 口径</option>
                    <option value="tech_plan">技术方案</option>
                  </select>
                  <input
                    className="input"
                    style={{ flex: 1, minWidth: 240 }}
                    placeholder="一句话版本摘要（例如：AC2 新增分页上限 100 校验）"
                    value={artSummary}
                    onChange={(e) => setArtSummary(e.target.value)}
                  />
                </div>
                <textarea
                  className="input"
                  rows={3}
                  placeholder="完整 PRD 或技术方案 Markdown 正文（用于版本间 Diff 对比）…"
                  value={artContent}
                  onChange={(e) => setArtContent(e.target.value)}
                />
                {freezeConfirming ? (
                  <div style={{ padding: '10px 12px', borderRadius: 8, background: 'var(--warning-soft)', border: '1px solid var(--warning-border)', display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
                    <span style={{ color: 'var(--warning)', fontWeight: 550, fontSize: 12.5 }}>
                      ⚠ 确认冻结新 {artType === 'prd' ? 'PRD' : '技术方案'} 版本？
                      {activeReceiptCount > 0 ? ` 将使当前 ${activeReceiptCount} 份有效回执标为「已过期」并重新锁定 Multica 关单门禁。` : ''}
                    </span>
                    <div style={{ display: 'flex', gap: 8 }}>
                      <button type="button" className="btn primary sm" disabled={busy} onClick={() => void handleFreezeConfirm()}>
                        确认冻结
                      </button>
                      <button type="button" className="btn secondary sm" onClick={() => setFreezeConfirming(false)}>
                        取消
                      </button>
                    </div>
                  </div>
                ) : (
                  <div>
                    <button
                      type="button"
                      className="btn secondary sm"
                      disabled={busy || (!artSummary.trim() && !artContent.trim())}
                      onClick={() => setFreezeConfirming(true)}
                    >
                      下一步：预览影响并冻结版本
                    </button>
                  </div>
                )}
              </div>
            </div>
          </div>
        )}
      </main>
    </div>
  )
}
