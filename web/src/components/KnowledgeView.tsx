import type { KnowledgeItem } from '../types'

interface KnowledgeViewProps {
  items: KnowledgeItem[]
  projectName?: string
  onAdopt: (id: string) => Promise<void>
  onDismiss: (id: string) => Promise<void>
  onFlagOutdated: (id: string) => Promise<void>
}

function statusBadge(status: string): { label: string; tone: string } {
  switch (status) {
    case 'active':
      return { label: '生效中（按需触发）', tone: 'success' }
    case 'candidate':
      return { label: '待采纳候选', tone: 'warning' }
    case 'needs_review':
      return { label: '待复核（已暂停注入）', tone: 'warning' }
    case 'deprecated':
      return { label: '已停用', tone: 'neutral' }
    default:
      return { label: status, tone: 'neutral' }
  }
}

function kindLabel(kind: string): string {
  switch (kind) {
    case 'architecture':
      return '架构约定'
    case 'pitfall':
      return '历史避坑'
    case 'plan_template':
      return '方案模板'
    case 'prd_template':
      return 'PRD 模板'
    case 'redline_candidate':
      return '红线候选'
    default:
      return kind
  }
}

export function KnowledgeView({
  items,
  projectName,
  onAdopt,
  onDismiss,
  onFlagOutdated,
}: KnowledgeViewProps) {
  return (
    <div className="workspace-column">
      <div style={{ marginBottom: 18 }}>
        <h1 className="workspace-title" style={{ fontSize: 20 }}>
          {projectName ? `${projectName} · 团队知识库` : '团队知识库'}
        </h1>
        <p className="muted" style={{ marginTop: 4 }}>
          按任务需求词与改动路径精准触发（未命中时静音不浪费上下文，并支持 Agent 按需调用 read_knowledge 展开全文）；发现过时可一键标为待复核。
        </p>
      </div>

      <div className="timeline">
        {items.length === 0 ? (
          <div className="surface-card">
            <span className="muted">当前项目暂无知识条目。</span>
          </div>
        ) : (
          items.map((item) => {
            const st = statusBadge(item.status)
            return (
              <div key={item.id} className="surface-card">
                <div className="hero-header" style={{ marginBottom: 6 }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                    <strong>{item.title}</strong>
                    <span className="pill">{kindLabel(item.kind)}</span>
                    {item.repo && <span className="pill">{item.repo}</span>}
                  </div>
                  <span className={`pill ${st.tone}`}>{st.label}</span>
                </div>

                <p style={{ margin: '6px 0 10px', fontSize: 13.5 }}>{item.content}</p>

                <div className="row" style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
                  <span className="muted">
                    证据锚点：{item.evidenceAnchor || '无'} · 有效期：{item.ttlDays} 天 · v{item.version}
                  </span>

                  <div style={{ display: 'flex', gap: 8 }}>
                    {item.status === 'candidate' && (
                      <>
                        <button type="button" className="btn primary sm" onClick={() => onAdopt(item.id)}>
                          采纳入库
                        </button>
                        <button type="button" className="btn secondary sm" onClick={() => onDismiss(item.id)}>
                          丢弃
                        </button>
                      </>
                    )}
                    {item.status === 'active' && (
                      <button type="button" className="btn secondary sm" onClick={() => onFlagOutdated(item.id)}>
                        标为待复核
                      </button>
                    )}
                    {item.status === 'needs_review' && (
                      <button type="button" className="btn secondary sm" onClick={() => onAdopt(item.id)}>
                        恢复生效
                      </button>
                    )}
                  </div>
                </div>
              </div>
            )
          })
        )}
      </div>
    </div>
  )
}
