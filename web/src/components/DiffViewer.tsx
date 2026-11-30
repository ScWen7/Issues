import { useMemo, useState } from 'react'
import { Check, Copy, FileDiff, FileMinus, FilePlus, FileText, Search } from 'lucide-react'

export interface DiffFileEntry {
  path: string
  status: 'added' | 'modified' | 'deleted' | 'renamed' | string
  additions: number
  deletions: number
  patch: string
  truncated?: boolean
}

interface DiffViewerProps {
  files: DiffFileEntry[]
  baseCommit?: string
  headCommit?: string
  loading?: boolean
  error?: string
  emptyText?: string
  onRefresh?: () => void
}

interface ParsedDiffLine {
  kind: 'hunk' | 'add' | 'del' | 'ctx' | 'meta'
  oldNum?: number
  newNum?: number
  text: string
}

function parseUnifiedPatch(patch: string): ParsedDiffLine[] {
  if (!patch) return []
  const lines = patch.split('\n')
  const out: ParsedDiffLine[] = []
  let oldLine = 0
  let newLine = 0
  const hunkRe = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/

  for (const raw of lines) {
    if (
      raw.startsWith('diff --git ') ||
      raw.startsWith('index ') ||
      raw.startsWith('--- ') ||
      raw.startsWith('+++ ') ||
      raw.startsWith('new file mode') ||
      raw.startsWith('deleted file mode')
    ) {
      continue
    }
    const m = hunkRe.exec(raw)
    if (m) {
      oldLine = Number(m[1])
      newLine = Number(m[2])
      out.push({ kind: 'hunk', text: raw })
      continue
    }
    if (raw.startsWith('+')) {
      out.push({ kind: 'add', newNum: newLine++, text: raw.slice(1) })
    } else if (raw.startsWith('-')) {
      out.push({ kind: 'del', oldNum: oldLine++, text: raw.slice(1) })
    } else if (raw.startsWith('\\')) {
      out.push({ kind: 'meta', text: raw })
    } else {
      const content = raw.startsWith(' ') ? raw.slice(1) : raw
      out.push({ kind: 'ctx', oldNum: oldLine++, newNum: newLine++, text: content })
    }
  }
  return out
}

function statusMeta(status: string) {
  switch (status) {
    case 'added':
      return { tag: 'A', cls: 'diff-st-add', Icon: FilePlus }
    case 'deleted':
      return { tag: 'D', cls: 'diff-st-del', Icon: FileMinus }
    default:
      return { tag: 'M', cls: 'diff-st-mod', Icon: FileDiff }
  }
}

export function DiffViewer({
  files,
  baseCommit,
  headCommit,
  loading,
  error,
  emptyText = '当前工作区相对基线暂无代码改动',
  onRefresh,
}: DiffViewerProps) {
  const [selectedPath, setSelectedPath] = useState<string>('')
  const [filter, setFilter] = useState('')
  const [copiedPath, setCopiedPath] = useState(false)

  const filteredFiles = useMemo(() => {
    const q = filter.trim().toLowerCase()
    if (!q) return files
    return files.filter((f) => f.path.toLowerCase().includes(q))
  }, [files, filter])

  const activeFile = useMemo(() => {
    if (filteredFiles.length === 0) return null
    return filteredFiles.find((f) => f.path === selectedPath) ?? filteredFiles[0]
  }, [filteredFiles, selectedPath])

  const parsedLines = useMemo(
    () => (activeFile ? parseUnifiedPatch(activeFile.patch) : []),
    [activeFile],
  )

  const totalAdd = useMemo(() => files.reduce((s, f) => s + f.additions, 0), [files])
  const totalDel = useMemo(() => files.reduce((s, f) => s + f.deletions, 0), [files])

  async function copyFilePath(p: string) {
    try {
      await navigator.clipboard.writeText(p)
      setCopiedPath(true)
      setTimeout(() => setCopiedPath(false), 1500)
    } catch {
      // Ignore clipboard failure.
    }
  }

  if (loading) {
    return (
      <div className="diff-empty-state">
        <span className="status-dot inline running" />
        <span>正在读取工作区增量 Git Diff…</span>
      </div>
    )
  }

  if (error) {
    return (
      <div className="callout danger" style={{ margin: 0 }}>
        <strong>读取代码变更失败：</strong> {error}
      </div>
    )
  }

  if (files.length === 0) {
    return (
      <div className="diff-empty-state">
        <FileText size={20} style={{ color: 'var(--text-muted)' }} />
        <span>{emptyText}</span>
        {onRefresh && (
          <button type="button" className="btn secondary sm" onClick={onRefresh}>
            刷新 Diff
          </button>
        )}
      </div>
    )
  }

  return (
    <div className="diff-workbench">
      <div className="diff-summary-bar">
        <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
          <span style={{ fontWeight: 600 }}>变更文件 ({files.length})</span>
          <span className="diff-stat-add">+{totalAdd}</span>
          <span className="diff-stat-del">-{totalDel}</span>
          {baseCommit && headCommit && (
            <span className="muted" style={{ fontFamily: 'var(--font-mono)', fontSize: 11.5 }}>
              {baseCommit.slice(0, 8)} → {headCommit.slice(0, 8)}
            </span>
          )}
        </div>
        {onRefresh && (
          <button type="button" className="btn ghost sm" onClick={onRefresh}>
            刷新变更
          </button>
        )}
      </div>

      <div className="diff-split">
        {/* Left file tree */}
        <aside className="diff-file-list">
          <div className="diff-file-search">
            <Search size={13} style={{ color: 'var(--text-muted)', flexShrink: 0 }} />
            <input
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
              placeholder="过滤文件路径…"
            />
          </div>
          <div className="diff-file-items">
            {filteredFiles.map((f) => {
              const st = statusMeta(f.status)
              const active = activeFile?.path === f.path
              const parts = f.path.split('/')
              const baseName = parts.pop() || f.path
              const dirName = parts.join('/')
              return (
                <button
                  key={f.path}
                  type="button"
                  className={`diff-file-item ${active ? 'active' : ''}`}
                  onClick={() => setSelectedPath(f.path)}
                >
                  <span className={`diff-status-badge ${st.cls}`}>{st.tag}</span>
                  <div className="diff-file-meta">
                    <div className="diff-file-name" title={f.path}>
                      {baseName}
                    </div>
                    {dirName && <div className="diff-file-dir">{dirName}</div>}
                  </div>
                  <span className="diff-file-counts">
                    {f.additions > 0 && <span className="diff-stat-add">+{f.additions}</span>}
                    {f.deletions > 0 && <span className="diff-stat-del">-{f.deletions}</span>}
                  </span>
                </button>
              )
            })}
          </div>
        </aside>

        {/* Right unified patch pane */}
        <div className="diff-patch-pane">
          {activeFile && (
            <>
              <div className="diff-patch-header">
                <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
                  <code className="diff-patch-path">{activeFile.path}</code>
                  <span className="diff-stat-add">+{activeFile.additions}</span>
                  <span className="diff-stat-del">-{activeFile.deletions}</span>
                  {activeFile.truncated && <span className="pill warning">大文件已截断预览</span>}
                </div>
                <button
                  type="button"
                  className="btn ghost sm"
                  onClick={() => void copyFilePath(activeFile.path)}
                >
                  {copiedPath ? <Check size={12} /> : <Copy size={12} />}
                  <span>{copiedPath ? '已复制' : '复制路径'}</span>
                </button>
              </div>

              <div className="diff-code-table-wrap">
                {parsedLines.length === 0 ? (
                  <div className="muted" style={{ padding: 20 }}>
                    无文本差异内容（可能为二进制文件或仅权限变更）
                  </div>
                ) : (
                  <table className="diff-code-table">
                    <tbody>
                      {parsedLines.map((line, i) => (
                        <tr key={i} className={`diff-row diff-row-${line.kind}`}>
                          <td className="diff-ln">{line.oldNum ?? ''}</td>
                          <td className="diff-ln">{line.newNum ?? ''}</td>
                          <td className="diff-sign">
                            {line.kind === 'add' ? '+' : line.kind === 'del' ? '-' : ''}
                          </td>
                          <td className="diff-text">{line.text || ' '}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                )}
              </div>
            </>
          )}
        </div>
      </div>
    </div>
  )
}
