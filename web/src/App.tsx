import { FormEvent, useEffect, useRef, useState } from 'react'
import { api } from './api'
import type {
  AttemptEvent,
  HumanGate,
  KnowledgeItem,
  NodeAttempt,
  Project,
  RunDetailResponse,
  Task,
  WorkflowTemplate,
} from './types'

type ViewTab = 'tasks' | 'run' | 'accept'

function formatDuration(ms?: number): string {
  if (!ms || ms <= 0) return '计算中'
  if (ms < 1000) return `${ms}ms`
  return `${(ms / 1000).toFixed(1)}s`
}

function formatUsage(attempt: NodeAttempt): string {
  const entries = Object.entries(attempt.usage ?? {})
  if (entries.length === 0) {
    return '用量：未知 · 费用：未知（CLI 未上报）'
  }
  let input = 0
  let output = 0
  let cacheRead = 0
  let costTicks = 0
  for (const [, u] of entries) {
    input += u.inputTokens || 0
    output += u.outputTokens || 0
    cacheRead += u.cacheReadTokens || 0
    costTicks += u.costUsdTicks || 0
  }
  const tokenPart =
    input === 0 && output === 0
      ? 'Token：未知'
      : `Token：输入 ${input.toLocaleString()} / 输出 ${output.toLocaleString()}${cacheRead > 0 ? `（缓存命中 ${cacheRead.toLocaleString()}）` : ''}`
  const costPart =
    costTicks > 0
      ? `费用：$${(costTicks / 1e10).toFixed(4)}`
      : '费用：未知（CLI 未上报）'
  return `${tokenPart} · ${costPart}`
}

function matchesRecommended(opt: string, rec?: string): boolean {
  if (!rec) return false
  const r = rec.trim()
  if (!r) return false
  return opt === r || opt.startsWith(`${r}.`) || opt.startsWith(`${r} `) || opt.startsWith(`${r}、`) || opt.startsWith(`${r}:`) || opt.startsWith(`${r}：`)
}

function resolveRecommendedOption(options?: string[], rec?: string): string {
  if (!rec) return ''
  if (options && options.length > 0) {
    const matched = options.find((opt) => matchesRecommended(opt, rec))
    if (matched) return matched
  }
  return rec
}

function formatEventLine(ev: AttemptEvent): { label: string; text: string } | null {
  try {
    const p = JSON.parse(ev.payloadJson) as Record<string, unknown>
    switch (ev.type) {
      case 'thinking': {
        const text = String(p.content ?? '').trim()
        return text ? { label: '思考', text } : null
      }
      case 'stdout': {
        const text = String(p.content ?? '').trim()
        return text ? { label: '输出', text } : null
      }
      case 'tool_call': {
        const inputStr = p.input ? JSON.stringify(p.input).slice(0, 180) : ''
        return { label: '工具调用', text: `${String(p.tool ?? '')} ${inputStr}` }
      }
      case 'tool_result': {
        const out = String(p.output ?? '').slice(0, 200)
        return { label: '工具返回', text: `${String(p.tool ?? '')}: ${out}` }
      }
      case 'gate_retry':
        return {
          label: 'Gate 追讨续跑',
          text: `第 ${String(p.retry ?? 1)} 次同会话续跑（session=${String(p.sessionId ?? '')}）：${String(p.reason ?? '')}`,
        }
      case 'gate_submit':
        return {
          label: 'Gate 已提交',
          text: `tool=${String(p.tool ?? '')} verdict=${String(p.verdict ?? '')} (续跑次数=${String(p.retryCount ?? 0)})`,
        }
      case 'stderr':
        return { label: '错误', text: String(p.content ?? ev.payloadJson) }
      default: {
        const msg = String(p.message ?? p.content ?? '').trim()
        if (!msg) return null
        return { label: '系统', text: msg }
      }
    }
  } catch {
    return { label: ev.type, text: ev.payloadJson }
  }
}

export function App() {
  const [tab, setTab] = useState<ViewTab>('tasks')
  const [projects, setProjects] = useState<Project[]>([])
  const [workflows, setWorkflows] = useState<WorkflowTemplate[]>([])
  const [tasks, setTasks] = useState<Task[]>([])
  const [knowledgeItems, setKnowledgeItems] = useState<KnowledgeItem[]>([])
  const [activeRunId, setActiveRunId] = useState<string>('')
  const [runDetail, setRunDetail] = useState<RunDetailResponse | null>(null)
  const [liveEvents, setLiveEvents] = useState<AttemptEvent[]>([])
  const [selectedNodeKey, setSelectedNodeKey] = useState<string>('clarify')
  const [error, setError] = useState<string>('')
  const [submitting, setSubmitting] = useState(false)
  const [elapsedSec, setElapsedSec] = useState(0)
  const logBottomRef = useRef<HTMLDivElement | null>(null)

  // Minimalist Task creation (inherits Project defaults)
  const [projectId, setProjectId] = useState('')
  const [title, setTitle] = useState('')
  const [symptom, setSymptom] = useState('')
  const [clarifyAlias, setClarifyAlias] = useState('fast')
  const [showAdvanced, setShowAdvanced] = useState(false)
  const [workflowOverride, setWorkflowOverride] = useState('')
  const [workspaceOverride, setWorkspaceOverride] = useState('')

  // Quick Project registration
  const [showProjectForm, setShowProjectForm] = useState(false)
  const [projName, setProjName] = useState('')
  const [projRepoPath, setProjRepoPath] = useState('')

  // Single-node retry controls
  const [retryModelAlias, setRetryModelAlias] = useState('')
  const [retryPrompt, setRetryPrompt] = useState('')

  // Human gate & acceptance inputs
  const [gateAnswers, setGateAnswers] = useState<Record<string, string>>({})
  const [extraACText, setExtraACText] = useState('')
  const [rejectReason, setRejectReason] = useState('')

  async function refreshBase() {
    try {
      const [pRes, wRes, tRes, kRes] = await Promise.all([
        api.listProjects(),
        api.listWorkflows(),
        api.listTasks(),
        api.listKnowledge(),
      ])
      setProjects(pRes.projects)
      setWorkflows(wRes.workflows)
      setTasks(tRes.tasks)
      setKnowledgeItems(kRes.items)
      if (!projectId && pRes.projects.length > 0) {
        const rh = pRes.projects.find((p) => p.id === 'reporthub') ?? pRes.projects[0]
        setProjectId(rh.id)
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }

  async function refreshRun(id: string) {
    if (!id) return
    try {
      const detail = await api.getRun(id)
      setRunDetail(detail)
      setLiveEvents(detail.events)
      if (detail.run.templateSnapshot.nodes.length > 0 && !selectedNodeKey) {
        setSelectedNodeKey(detail.run.templateSnapshot.nodes[0].key)
      }
      // Pre-fill recommended answers for newly appeared pending HumanGate
      const pending = detail.humanGates.find((g) => g.status === 'pending')
      if (pending) {
        setGateAnswers((prev) => {
          const next = { ...prev }
          for (const q of pending.questions) {
            if (!next[q.id] && q.recommended) {
              next[q.id] = resolveRecommendedOption(q.options, q.recommended)
            }
          }
          return next
        })
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }

  useEffect(() => {
    refreshBase()
  }, [])

  useEffect(() => {
    if (!activeRunId) return
    refreshRun(activeRunId)
    const es = new EventSource(`/api/runs/${encodeURIComponent(activeRunId)}/events`)
    es.addEventListener('attempt_event', (evt) => {
      const parsed = JSON.parse((evt as MessageEvent).data) as AttemptEvent
      setLiveEvents((prev) => (prev.some((x) => x.id === parsed.id) ? prev : [...prev, parsed]))
      if (parsed.type === 'system' || parsed.type === 'gate_submit') {
        refreshRun(activeRunId)
        refreshBase()
      }
    })
    return () => es.close()
  }, [activeRunId])

  useEffect(() => {
    logBottomRef.current?.scrollIntoView({ behavior: 'smooth' })
  }, [liveEvents.length])

  // Live elapsed timer while run is executing
  const isRunning = runDetail?.run.status === 'running'
  useEffect(() => {
    if (!isRunning) {
      setElapsedSec(0)
      return
    }
    const latestRunning = [...(runDetail?.attempts ?? [])].reverse().find((a) => a.status === 'running')
    const startMs = latestRunning ? new Date(latestRunning.startedAt).getTime() : Date.now()
    const tick = () => setElapsedSec(Math.max(0, Math.floor((Date.now() - startMs) / 1000)))
    tick()
    const timer = window.setInterval(tick, 1000)
    return () => window.clearInterval(timer)
  }, [isRunning, runDetail?.attempts.length])

  async function onCreateProject(e: FormEvent) {
    e.preventDefault()
    setError('')
    try {
      const p = await api.createProject({ name: projName, repoPath: projRepoPath })
      setProjName('')
      setProjRepoPath('')
      setShowProjectForm(false)
      setProjectId(p.id)
      await refreshBase()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  async function onCreateTask(e: FormEvent) {
    e.preventDefault()
    setError('')
    setSubmitting(true)
    try {
      const res = await api.createTask({
        projectId,
        title: title.trim() || undefined,
        businessSymptom: symptom.trim(),
        clarifyModelAlias: clarifyAlias || undefined,
        workflowTemplateId: workflowOverride || undefined,
        workspacePath: workspaceOverride || undefined,
        autoStart: true,
      })
      setTitle('')
      setSymptom('')
      setGateAnswers({})
      setSelectedNodeKey('clarify')
      setActiveRunId(res.run.id)
      await refreshBase()
      setTab('run')
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSubmitting(false)
    }
  }

  async function onSelectTask(task: Task) {
    setError('')
    try {
      const detail = await api.getTask(task.id)
      if (detail.runs.length > 0) {
        setGateAnswers({})
        setActiveRunId(detail.runs[0].id)
        setTab('run')
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  async function onRetry(mode: 'retry_single' | 'replay_from') {
    if (!runDetail || !selectedNodeKey) return
    setError('')
    try {
      await api.retryNode(runDetail.run.id, selectedNodeKey, {
        mode,
        modelAlias: retryModelAlias || undefined,
        promptOverride: retryPrompt.trim() || undefined,
        async: true,
      })
      setRetryPrompt('')
      setTimeout(() => refreshRun(runDetail.run.id), 300)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  async function onResolveGate(gate: HumanGate) {
    setError('')
    try {
      const addAcs = extraACText.trim()
        ? [{ text: extraACText.trim(), source: 'decision', confirmed: true }]
        : undefined
      await api.resolveHumanGate(gate.id, gateAnswers, addAcs)
      setExtraACText('')
      if (activeRunId) await refreshRun(activeRunId)
      await refreshBase()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  async function onAccept(receiptId: string, outcome: 'accepted' | 'rejected') {
    if (!runDetail) return
    setError('')
    try {
      await api.decideAcceptance(runDetail.task.id, {
        deliveryReceiptId: receiptId,
        outcome,
        reason: outcome === 'rejected' ? rejectReason : undefined,
      })
      setRejectReason('')
      await refreshRun(runDetail.run.id)
      await refreshBase()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  const selectedProject = projects.find((p) => p.id === projectId)
  const activeProjectKnowledge = knowledgeItems.filter(
    (k) => k.projectId === projectId && k.status === 'active',
  )
  const pendingGate = runDetail?.humanGates.find((g) => g.status === 'pending')
  const latestReceipt = runDetail?.deliveryReceipts[0]

  function renderDecisionCard(gate: HumanGate) {
    return (
      <div key={gate.id} className="card highlight">
        <div className="row" style={{ marginBottom: 8 }}>
          <h3 style={{ margin: 0 }}>人工拍板决策卡 · {gate.title}</h3>
          <span className="badge stale">等待拍板 (waiting_human)</span>
        </div>
        {gate.summary && (
          <div className="info-box">
            <strong>AI 复述理解：</strong>
            {gate.summary}
          </div>
        )}

        {runDetail && (runDetail.task.agreement.acs?.length ?? 0) > 0 && (
          <div style={{ marginBottom: 12 }}>
            <div className="muted" style={{ marginBottom: 4 }}>初步拆解 AC 草稿：</div>
            {runDetail.task.agreement.acs!.map((ac) => (
              <div key={ac.id} className="row" style={{ marginBottom: 4, fontSize: 13 }}>
                <span>[{ac.id}] {ac.text}</span>
                <span className={`badge ${ac.source === 'inferred' ? 'stale' : 'ok'}`}>
                  {ac.source === 'inferred' ? '推断待确认' : ac.source === 'decision' ? '拍板补充' : '原文依据'}
                </span>
              </div>
            ))}
          </div>
        )}

        {runDetail && (runDetail.task.agreement.upstreamSamples?.length ?? 0) > 0 && (
          <div style={{ marginBottom: 12 }}>
            <div className="muted">建议补充的上游真实样例：</div>
            <ul style={{ margin: '4px 0 0 18px', fontSize: 13 }}>
              {runDetail.task.agreement.upstreamSamples!.map((s, idx) => (
                <li key={idx}>{s}</li>
              ))}
            </ul>
          </div>
        )}

        {gate.questions.map((q, idx) => (
          <div key={q.id} style={{ marginBottom: 14 }}>
            <label style={{ color: 'var(--text)', fontSize: 13 }}>
              {idx + 1}. {q.prompt}
              {q.required ? ' *' : ''}
            </label>
            {q.kind === 'choice' && q.options && q.options.length > 0 ? (
              <div className="choice-group">
                {q.options.map((opt) => {
                  const checked = gateAnswers[q.id] === opt
                  return (
                    <label
                      key={opt}
                      className={`choice-option ${checked ? 'selected' : ''}`}
                      style={{ margin: 0, color: 'var(--text)' }}
                    >
                      <input
                        type="radio"
                        name={`gate-${gate.id}-${q.id}`}
                        checked={checked}
                        onChange={() => setGateAnswers({ ...gateAnswers, [q.id]: opt })}
                      />
                      <span>{opt}</span>
                      {matchesRecommended(opt, q.recommended) && <span className="badge ok">推荐</span>}
                    </label>
                  )
                })}
              </div>
            ) : (
              <input
                value={gateAnswers[q.id] ?? ''}
                onChange={(e) => setGateAnswers({ ...gateAnswers, [q.id]: e.target.value })}
                placeholder="请输入你的决定或上游真实样例说明..."
              />
            )}
          </div>
        ))}

        <label>顺手补充一条新 AC（可选，提交后一并冻结进新版本口径）</label>
        <input
          value={extraACText}
          onChange={(e) => setExtraACText(e.target.value)}
          placeholder="例如：未知响应形态必须记录 traceId 并明确报错，不得静默返回空列表"
        />

        <div className="row" style={{ marginTop: 14 }}>
          <button className="primary" onClick={() => onResolveGate(gate)}>
            提交拍板并冻结口径（递增 agreementVersion）
          </button>
        </div>
      </div>
    )
  }

  return (
    <div className="layout">
      <header className="topbar">
        <div className="brand">
          AgentPlatform
          <span>Step 1 · 极简发起 → 真实 AI 只读澄清 → 人工拍板</span>
        </div>
        <nav className="tabs">
          <button className={`tab ${tab === 'tasks' ? 'active' : ''}`} onClick={() => setTab('tasks')}>
            1. 极简发起与任务列表
          </button>
          <button className={`tab ${tab === 'run' ? 'active' : ''}`} onClick={() => setTab('run')}>
            2. 实时澄清流与单步控制
          </button>
          <button className={`tab ${tab === 'accept' ? 'active' : ''}`} onClick={() => setTab('accept')}>
            3. 决策归档与知识库
          </button>
        </nav>
      </header>

      {error && <div className="alert">{error}</div>}

      {tab === 'tasks' && (
        <div className="grid-2">
          <div>
            <div className="card">
              <div className="row">
                <h2>业务极简发起（直接启动真实 AI 澄清）</h2>
                <button className="secondary" type="button" onClick={() => setShowProjectForm((v) => !v)}>
                  {showProjectForm ? '取消' : '+ 新建项目'}
                </button>
              </div>

              {showProjectForm && (
                <form onSubmit={onCreateProject} style={{ marginBottom: 14 }}>
                  <label>项目名称</label>
                  <input value={projName} onChange={(e) => setProjName(e.target.value)} placeholder="例如 ReportHub" required />
                  <label>本机仓库绝对路径</label>
                  <input
                    value={projRepoPath}
                    onChange={(e) => setProjRepoPath(e.target.value)}
                    placeholder="/Users/scwen/ReportExcel"
                    required
                  />
                  <div style={{ marginTop: 10 }}>
                    <button className="primary" type="submit">保存项目</button>
                  </div>
                </form>
              )}

              <form onSubmit={onCreateTask}>
                <label>所属项目</label>
                <select value={projectId} onChange={(e) => setProjectId(e.target.value)} required>
                  <option value="">请选择项目...</option>
                  {projects.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.name} ({p.repoPath})
                    </option>
                  ))}
                </select>

                {selectedProject && (
                  <div className="info-box" style={{ marginTop: 10 }}>
                    <div><strong>自动继承目录：</strong>{selectedProject.repoPath}（澄清阶段严格只读）</div>
                    <div><strong>前置强注入知识：</strong>{activeProjectKnowledge.length} 条已激活项目避坑知识</div>
                  </div>
                )}

                <label>业务现象 / 需求描述（填一句话即可直接启动）</label>
                <textarea
                  value={symptom}
                  onChange={(e) => setSymptom(e.target.value)}
                  placeholder="例如：上游接口返回 data 为空数组或不同封套结构时，报表列表翻页偶发报错，希望先澄清边界和异常策略"
                  required
                />

                <label>澄清模型档位（可随时单节点切换重跑）</label>
                <select value={clarifyAlias} onChange={(e) => setClarifyAlias(e.target.value)}>
                  <option value="fast">fast · 本机 CodeBuddy (glm-5.3-flash，快)</option>
                  <option value="strong">strong · 本机 CodeBuddy (glm-5.3，强)</option>
                  <option value="codex-clarify">codex-clarify · 本机 Codex (只读沙箱)</option>
                </select>

                <div style={{ marginTop: 10 }}>
                  <button
                    type="button"
                    className="secondary"
                    onClick={() => setShowAdvanced((v) => !v)}
                  >
                    {showAdvanced ? '收起高级研发覆盖项' : '展开高级研发覆盖项（标题 / 模板 / 目录）'}
                  </button>
                </div>

                {showAdvanced && (
                  <div style={{ marginTop: 8 }}>
                    <label>自定义任务标题（留空则自动从业务现象提取）</label>
                    <input value={title} onChange={(e) => setTitle(e.target.value)} placeholder="留空自动生成" />
                    <label>覆盖流程模板</label>
                    <select value={workflowOverride} onChange={(e) => setWorkflowOverride(e.target.value)}>
                      <option value="">继承项目默认</option>
                      {workflows.map((w) => (
                        <option key={w.id} value={w.id}>{w.name}</option>
                      ))}
                    </select>
                    <label>覆盖本机工作目录</label>
                    <input
                      value={workspaceOverride}
                      onChange={(e) => setWorkspaceOverride(e.target.value)}
                      placeholder="留空则继承项目仓库路径"
                    />
                  </div>
                )}

                <div style={{ marginTop: 14 }}>
                  <button className="primary" type="submit" disabled={!projectId || submitting}>
                    {submitting ? '正在启动澄清...' : '发起真实 AI 澄清'}
                  </button>
                </div>
              </form>
            </div>
          </div>

          <div className="card">
            <h2>任务列表 ({tasks.length})</h2>
            {tasks.length === 0 ? (
              <p className="muted">尚无任务。直接用左侧已预置的 ReportHub 项目输入一句业务现象即可体验。</p>
            ) : (
              tasks.map((t) => (
                <div key={t.id} className="list-item" onClick={() => onSelectTask(t)}>
                  <div className="row">
                    <strong>{t.title}</strong>
                    <div>
                      <span className="badge">口径 v{t.agreementVersion}</span>{' '}
                      <span className={`badge ${t.status === 'waiting_human' ? 'stale' : t.status === 'accepted' || t.status === 'planning' ? 'ok' : ''}`}>
                        {t.status}
                      </span>
                    </div>
                  </div>
                  <p className="muted" style={{ margin: '6px 0 4px' }}>{t.businessSymptom}</p>
                  <div className="muted">
                    提出：{new Date(t.createdAt).toLocaleString()}
                    {t.readyForAcceptAt && ` · 可验：${new Date(t.readyForAcceptAt).toLocaleString()}`}
                    {t.acceptedAt && ` · 验收：${new Date(t.acceptedAt).toLocaleString()}`}
                  </div>
                </div>
              ))
            )}
          </div>
        </div>
      )}

      {tab === 'run' && (
        <div>
          {!runDetail ? (
            <div className="card">
              <p className="muted">请先在「极简发起与任务列表」中发起或选择一个任务。</p>
            </div>
          ) : (
            <>
              <div className="card">
                <div className="row">
                  <div>
                    <h2 style={{ marginBottom: 4 }}>{runDetail.task.title}</h2>
                    <div className="muted">
                      目录：{runDetail.run.workspacePath}（clarify 只读） · 当前口径 v{runDetail.task.agreementVersion}
                      {isRunning && ` · 已运行 ${elapsedSec}s`}
                    </div>
                  </div>
                  <div>
                    <span className={`badge ${isRunning ? 'running' : runDetail.run.status === 'waiting_human' ? 'stale' : runDetail.run.status === 'failed' ? 'err' : 'ok'}`}>
                      {runDetail.run.status}
                    </span>
                  </div>
                </div>

                <div className="stage-strip" style={{ marginTop: 14 }}>
                  {runDetail.run.templateSnapshot.nodes.map((node) => {
                    const nodeAttempts = runDetail.attempts.filter((a) => a.nodeKey === node.key)
                    const latest = nodeAttempts[nodeAttempts.length - 1]
                    const isStale = latest?.stale ?? false
                    return (
                      <div
                        key={node.key}
                        className={`stage-pill ${isStale ? 'stale' : ''} ${selectedNodeKey === node.key ? 'selected' : ''}`}
                        onClick={() => setSelectedNodeKey(node.key)}
                      >
                        <div><strong>{node.name}</strong> ({node.key})</div>
                        <div className="muted">
                          {latest ? `${latest.status} · v${latest.agreementVersion}` : 'pending'}
                          {isStale && <span className="badge stale" style={{ marginLeft: 6 }}>stale</span>}
                        </div>
                      </div>
                    )
                  })}
                </div>
              </div>

              {pendingGate && renderDecisionCard(pendingGate)}

              <div className="grid-2">
                <div>
                  <div className="card">
                    <h3>前置强注入知识回执（ContextReceipt）</h3>
                    {runDetail.contextReceipts.length === 0 ? (
                      <p className="muted">尚未产生知识注入记录。</p>
                    ) : (
                      runDetail.contextReceipts.map((cr) => (
                        <div key={cr.id} style={{ marginBottom: 10 }}>
                          <div className="muted" style={{ marginBottom: 6 }}>
                            节点 <strong>{cr.nodeKey}</strong> 开工前已强注入 {cr.injectedItems.length} 条：
                          </div>
                          {cr.injectedItems.map((it) => (
                            <div key={it.knowledgeItemId} className="knowledge-pill">
                              <span className="badge">{it.kind}</span> <strong>{it.title}</strong>{' '}
                              <span className="muted">v{it.version}</span>
                            </div>
                          ))}
                        </div>
                      ))
                    )}
                  </div>

                  <div className="card">
                    <h3>当前冻结工作约定（口径 v{runDetail.task.agreementVersion}）</h3>
                    {runDetail.task.agreement.summary && (
                      <p style={{ fontSize: 13, marginTop: 0 }}>{runDetail.task.agreement.summary}</p>
                    )}
                    {(runDetail.task.agreement.acs?.length ?? 0) > 0 && (
                      <div style={{ marginBottom: 10 }}>
                        <div className="muted" style={{ marginBottom: 4 }}>AC 列表：</div>
                        {runDetail.task.agreement.acs!.map((ac) => (
                          <div key={ac.id} className="row" style={{ marginBottom: 4, fontSize: 12 }}>
                            <span>[{ac.id}] {ac.text}</span>
                            <span className={`badge ${ac.confirmed ? 'ok' : 'stale'}`}>
                              {ac.confirmed ? `已确认 v${ac.updatedInVersion}` : '待确认'}
                            </span>
                          </div>
                        ))}
                      </div>
                    )}
                    {(runDetail.task.agreement.decisions?.length ?? 0) > 0 && (
                      <div>
                        <div className="muted" style={{ marginBottom: 4 }}>已拍板决定：</div>
                        {runDetail.task.agreement.decisions!.map((d, idx) => (
                          <div key={idx} className="knowledge-pill">
                            <div>{d.prompt}</div>
                            <div style={{ color: 'var(--success)', marginTop: 2 }}>→ {d.answer}</div>
                          </div>
                        ))}
                      </div>
                    )}
                  </div>

                  <div className="card">
                    <h3>单节点独立重试（{selectedNodeKey || 'clarify'}）</h3>
                    <label>临时切换模型别名</label>
                    <select value={retryModelAlias} onChange={(e) => setRetryModelAlias(e.target.value)}>
                      <option value="">沿用默认别名</option>
                      <option value="fast">fast · CodeBuddy (glm-5.3-flash)</option>
                      <option value="strong">strong · CodeBuddy (glm-5.3)</option>
                      <option value="codex-clarify">codex-clarify · Codex (只读沙箱)</option>
                    </select>
                    <label>追加一句话提示 / 变更说明（显式带入新一轮会话）</label>
                    <textarea
                      value={retryPrompt}
                      onChange={(e) => setRetryPrompt(e.target.value)}
                      placeholder="例如：只关注 reportHub-api 的分页兼容，顺便核对 traceId 要求"
                    />
                    <div className="row" style={{ marginTop: 12 }}>
                      <button className="primary" disabled={isRunning} onClick={() => onRetry('retry_single')}>
                        {isRunning ? '执行中...' : '仅重跑本节点 (retry_single)'}
                      </button>
                      <button className="secondary" disabled={isRunning} onClick={() => onRetry('replay_from')}>
                        级联重跑下游
                      </button>
                    </div>
                  </div>
                </div>

                <div>
                  <div className="card">
                    <div className="row" style={{ marginBottom: 8 }}>
                      <h3 style={{ margin: 0 }}>实时流式执行轨迹（SSE）</h3>
                      <span className="muted">共 {liveEvents.length} 条事件</span>
                    </div>
                    <div className="log-stream">
                      {liveEvents.length === 0 ? (
                        <div className="muted">等待本机 CLI 实时输出...</div>
                      ) : (
                        liveEvents.map((ev) => {
                          const f = formatEventLine(ev)
                          if (!f) return null
                          return (
                            <div key={ev.id} className={`log-line ${ev.type}`}>
                              <strong>[{f.label}]</strong> {f.text}
                            </div>
                          )
                        })
                      )}
                      <div ref={logBottomRef} />
                    </div>
                  </div>

                  <div className="card">
                    <h3>节点执行历史（保留全部尝试与 stale 标记）</h3>
                    {runDetail.attempts.length === 0 ? (
                      <p className="muted">暂无执行尝试。</p>
                    ) : (
                      [...runDetail.attempts].reverse().map((a) => (
                        <div key={a.id} className={`card ${a.stale ? 'stale' : ''}`} style={{ padding: 12 }}>
                          <div className="row">
                            <strong>{a.nodeKey} 第 {a.attemptNumber} 次尝试</strong>
                            <div>
                              <span className="badge">{a.resolvedProvider}/{a.resolvedModel || 'CLI默认'}</span>{' '}
                              <span className="badge">口径 v{a.agreementVersion}</span>{' '}
                              <span className={`badge ${a.status === 'running' ? 'running' : a.status === 'failed' ? 'err' : a.status === 'waiting_human' ? 'stale' : 'ok'}`}>
                                {a.status}
                              </span>{' '}
                              {a.stale && <span className="badge stale">stale · {a.staleReason}</span>}
                            </div>
                          </div>
                          <div className="muted" style={{ marginTop: 6 }}>
                            耗时：{formatDuration(a.durationMs)} · Gate 裁决：{a.gateVerdict || '无'}
                            {a.gateRetryCount > 0 && ` · 同会话 Gate 追讨 ${a.gateRetryCount} 次`}
                          </div>
                          <div className="muted" style={{ marginTop: 2 }}>{formatUsage(a)}</div>
                          {a.promptOverride && (
                            <div className="muted" style={{ marginTop: 4 }}>人工追加提示：{a.promptOverride}</div>
                          )}
                          {a.errorMessage && (
                            <div style={{ color: 'var(--danger)', fontSize: 12, marginTop: 4 }}>错误：{a.errorMessage}</div>
                          )}
                        </div>
                      ))
                    )}
                  </div>
                </div>
              </div>
            </>
          )}
        </div>
      )}

      {tab === 'accept' && (
        <div className="grid-2">
          <div>
            <div className="card">
              <h2>知识库与避坑条目 ({knowledgeItems.length})</h2>
              {knowledgeItems.length === 0 ? (
                <p className="muted">暂无知识条目。</p>
              ) : (
                knowledgeItems.map((k) => (
                  <div key={k.id} className="list-item" style={{ cursor: 'default' }}>
                    <div className="row">
                      <strong>{k.title}</strong>
                      <div>
                        <span className="badge">{k.kind}</span>{' '}
                        <span className={`badge ${k.status === 'needs_review' ? 'stale' : k.status === 'active' ? 'ok' : ''}`}>
                          {k.status}
                        </span>
                      </div>
                    </div>
                    <p className="muted" style={{ margin: '6px 0' }}>{k.content}</p>
                    <div className="muted" style={{ marginBottom: 6 }}>证据：{k.evidenceAnchor} · TTL {k.ttlDays} 天</div>
                    <div className="row">
                      {k.status === 'candidate' && (
                        <>
                          <button className="primary" onClick={() => api.adoptKnowledge(k.id).then(refreshBase)}>
                            采纳入库
                          </button>
                          <button className="secondary" onClick={() => api.dismissKnowledge(k.id).then(refreshBase)}>
                            丢弃
                          </button>
                        </>
                      )}
                      {k.status === 'active' && (
                        <button
                          className="secondary"
                          onClick={() => api.flagKnowledgeFeedback(k.id, 'outdated', '人工标记待复核').then(refreshBase)}
                        >
                          标为待复核
                        </button>
                      )}
                    </div>
                  </div>
                ))
              )}
            </div>
          </div>

          <div>
            {pendingGate && renderDecisionCard(pendingGate)}

            <div className={`card ${latestReceipt?.stale ? 'stale' : ''}`}>
              <h2>可体验业务验收与交付回执（Step 2 启用）</h2>
              {!latestReceipt ? (
                <p className="muted">当前任务尚在 Step 1 需求澄清与拍板阶段，尚未进入交付验收。</p>
              ) : (
                <>
                  <div className="row" style={{ marginBottom: 10 }}>
                    <div>
                      <span className="badge">绑定口径 v{latestReceipt.agreementVersion}</span>{' '}
                      {latestReceipt.headCommit && <span className="badge">{latestReceipt.headCommit.slice(0, 8)}</span>}
                    </div>
                    {latestReceipt.stale ? (
                      <span className="badge stale">stale · {latestReceipt.staleReason}</span>
                    ) : (
                      <span className="badge ok">证据有效</span>
                    )}
                  </div>
                  <p><strong>可验版本：</strong>{latestReceipt.verifiableVersion || '未填写'}</p>
                  <p><strong>意图级 Review 摘要：</strong>{latestReceipt.reviewSummary}</p>
                  <label>退回理由</label>
                  <textarea value={rejectReason} onChange={(e) => setRejectReason(e.target.value)} />
                  <div className="row" style={{ marginTop: 12 }}>
                    <button className="primary" disabled={latestReceipt.stale} onClick={() => onAccept(latestReceipt.id, 'accepted')}>
                      验收通过
                    </button>
                    <button className="danger" disabled={!rejectReason.trim()} onClick={() => onAccept(latestReceipt.id, 'rejected')}>
                      带理由退回返工
                    </button>
                  </div>
                </>
              )}
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
