import { useState } from 'react'
import { Check, Copy } from 'lucide-react'
import type { CheckerCommandResult, CheckerReport } from '../types'
import { extractFailureExcerpt, formatDuration, formatSnapshotShort } from '../utils'
import { IconAlert, IconCheckCircle, IconChevronDown, IconChevronRight } from './Icons'

interface CheckerReportPanelProps {
  report: CheckerReport
  defaultExpanded?: boolean
  compactSummary?: boolean
}

const RAW_TAIL_LIMIT = 20000

export function CheckerReportPanel({
  report,
  defaultExpanded = false,
  compactSummary = false,
}: CheckerReportPanelProps) {
  const [expanded, setExpanded] = useState(defaultExpanded || !report.passed)
  const [showPassedCmds, setShowPassedCmds] = useState(false)
  const [rawOpenMap, setRawOpenMap] = useState<Record<string, boolean>>({})
  const [rawStreamMap, setRawStreamMap] = useState<Record<string, 'stdout' | 'stderr'>>({})
  const [copiedCmdKey, setCopiedCmdKey] = useState('')

  const cmds = report.commandResults ?? []
  const failedCmdList = cmds.filter((c) => !c.passed)
  const passedCmdList = cmds.filter((c) => c.passed)
  const passedCmds = passedCmdList.length
  const failedCmds = failedCmdList.length
  const skipped = report.skippedChecks ?? []
  const findings = report.diffFindings ?? []
  const blockingFindings = findings.filter((f) => f.severity === 'block')
  const changedFiles = report.changedFiles ?? []

  const isSnapshotOnly =
    (report.profileId === 'workspace-snapshot' || report.profileId === 'workspace-diff') &&
    cmds.length === 0 &&
    findings.length === 0

  const summaryParts = isSnapshotOnly
    ? [`工作区变更 ${changedFiles.length} 个文件`]
    : [
        cmds.length > 0 ? `${passedCmds}/${cmds.length} 命令通过` : '未配置检查命令',
        ...(skipped.length > 0 ? [`${skipped.length} 跳过`] : []),
        ...(blockingFindings.length > 0 ? [`${blockingFindings.length} 阻断项`] : []),
        `改 ${changedFiles.length} 个文件`,
      ]
  if ((report.fixRound ?? 0) > 0) {
    summaryParts.push(`自动修复第 ${report.fixRound} 轮`)
  }

  function cmdKey(c: CheckerCommandResult, idx: number): string {
    return `${c.id || idx}:${c.command}`
  }

  async function copyExcerpt(key: string, text: string) {
    try {
      await navigator.clipboard.writeText(text)
      setCopiedCmdKey(key)
      window.setTimeout(() => setCopiedCmdKey((cur) => (cur === key ? '' : cur)), 1500)
    } catch {
      // Ignore clipboard failure
    }
  }

  function renderCommandItem(c: CheckerCommandResult, idx: number) {
    const k = cmdKey(c, idx)
    const excerpt = !c.passed
      ? (c.excerpt || extractFailureExcerpt(c.stdout, c.stderr, 40)).trim()
      : ''
    const hasStdout = Boolean(c.stdout?.trim())
    const hasStderr = Boolean(c.stderr?.trim())
    const hasRaw = !c.passed && (hasStdout || hasStderr)
    const rawOpen = Boolean(rawOpenMap[k])
    const activeStream: 'stdout' | 'stderr' =
      rawStreamMap[k] ?? (hasStdout ? 'stdout' : 'stderr')
    const rawContent = activeStream === 'stdout' ? c.stdout || '' : c.stderr || ''
    const displayRaw =
      rawContent.length > RAW_TAIL_LIMIT
        ? `… [仅展示末尾 ${RAW_TAIL_LIMIT} 字符] …\n${rawContent.slice(-RAW_TAIL_LIMIT)}`
        : rawContent
    const textToCopy = rawOpen ? rawContent : excerpt || rawContent

    return (
      <div key={k} className="checker-item">
        <div className="checker-item-head">
          <span className="checker-item-title">
            <span className={`pill ${c.passed ? 'success' : 'danger'}`} style={{ marginRight: 6 }}>
              {c.passed ? 'PASS' : `FAIL (${c.exitCode})`}
            </span>
            <strong>{c.name}</strong>{' '}
            <code className="muted">{c.command}</code>
          </span>
          <div className="checker-cmd-actions">
            <span className="muted tabular-nums">{formatDuration(c.durationMs)}</span>
            {!c.passed && textToCopy && (
              <button
                type="button"
                className="btn ghost xs"
                onClick={() => void copyExcerpt(k, textToCopy)}
                title="复制失败输出"
              >
                {copiedCmdKey === k ? <Check size={11} /> : <Copy size={11} />}
                <span>{copiedCmdKey === k ? '已复制' : '复制'}</span>
              </button>
            )}
            {hasRaw && (
              <button
                type="button"
                className="btn ghost xs"
                onClick={() => setRawOpenMap((m) => ({ ...m, [k]: !m[k] }))}
              >
                <span>{rawOpen ? '收起完整输出' : '完整输出'}</span>
              </button>
            )}
          </div>
        </div>

        {!c.passed && !rawOpen && excerpt && (
          <pre className="code-block" style={{ marginTop: 6, maxHeight: 320 }}>
            {excerpt}
          </pre>
        )}

        {!c.passed && rawOpen && (
          <div style={{ marginTop: 6 }}>
            <div className="seg-tabs" style={{ marginBottom: 6 }}>
              <button
                type="button"
                className={`seg-tab ${activeStream === 'stdout' ? 'active' : ''}`}
                disabled={!hasStdout}
                onClick={() => setRawStreamMap((m) => ({ ...m, [k]: 'stdout' }))}
              >
                stdout
              </button>
              <button
                type="button"
                className={`seg-tab ${activeStream === 'stderr' ? 'active' : ''}`}
                disabled={!hasStderr}
                onClick={() => setRawStreamMap((m) => ({ ...m, [k]: 'stderr' }))}
              >
                stderr
              </button>
            </div>
            <pre className="code-block" style={{ maxHeight: 320 }}>
              {displayRaw || '（该流无输出）'}
            </pre>
          </div>
        )}
      </div>
    )
  }

  return (
    <div className={`checker-box ${report.passed ? 'passed' : 'failed'}`}>
      <button
        type="button"
        className="checker-summary-btn"
        onClick={() => setExpanded((v) => !v)}
      >
        <div className="checker-summary-left">
          {report.passed ? (
            <IconCheckCircle size={15} style={{ color: 'var(--success)', flexShrink: 0 }} />
          ) : (
            <IconAlert size={15} style={{ color: 'var(--danger)', flexShrink: 0 }} />
          )}
          <span style={{ fontWeight: 550 }}>
            {isSnapshotOnly
              ? '代码快照：'
              : compactSummary
                ? '检查证据：'
                : report.passed
                  ? '项目检查通过：'
                  : '项目检查未通过：'}
          </span>
          <span className="muted">{summaryParts.join(' · ')}</span>
        </div>
        <div className="trace-header-right">
          <span>{expanded ? '收起明细' : '查看明细'}</span>
          {expanded ? <IconChevronDown size={13} /> : <IconChevronRight size={13} />}
        </div>
      </button>

      {expanded && (
        <div className="checker-body">
          {failedCmdList.length > 0 && (
            <div>
              <div className="section-title" style={{ marginTop: 0 }}>
                失败命令 ({failedCmdList.length})
              </div>
              <div className="checker-list">
                {failedCmdList.map((c, idx) => renderCommandItem(c, idx))}
              </div>
            </div>
          )}

          {passedCmdList.length > 0 && (
            <div style={{ marginTop: failedCmdList.length > 0 ? 10 : 0 }}>
              {failedCmdList.length > 0 ? (
                <>
                  <button
                    type="button"
                    className="checker-passed-summary"
                    onClick={() => setShowPassedCmds((v) => !v)}
                  >
                    {showPassedCmds ? <IconChevronDown size={12} /> : <IconChevronRight size={12} />}
                    <span>另有 {passedCmdList.length} 条检查命令已通过</span>
                  </button>
                  {showPassedCmds && (
                    <div className="checker-list" style={{ marginTop: 6 }}>
                      {passedCmdList.map((c, idx) => renderCommandItem(c, idx))}
                    </div>
                  )}
                </>
              ) : (
                <>
                  <div className="section-title" style={{ marginTop: 0 }}>
                    已执行命令 ({passedCmds}/{cmds.length} 通过)
                  </div>
                  <div className="checker-list">
                    {passedCmdList.map((c, idx) => renderCommandItem(c, idx))}
                  </div>
                </>
              )}
            </div>
          )}

          {findings.length > 0 && (
            <div style={{ marginTop: 10 }}>
              <div className="section-title">增量 Diff 红线命中 ({findings.length})</div>
              <div className="checker-list">
                {findings.map((f, idx) => (
                  <div key={`${f.ruleId}-${f.file}-${f.line ?? idx}`} className="checker-item">
                    <span className={`pill ${f.severity === 'block' ? 'danger' : 'warning'}`} style={{ marginRight: 6 }}>
                      {f.ruleId} · {f.severity === 'block' ? '阻断' : '需人工核对'}
                    </span>
                    <strong>{f.ruleName}</strong>{' '}
                    <code className="muted">
                      {f.file}
                      {f.line ? `:${f.line}` : ''}
                    </code>
                    {f.snippet && <div className="code-inline-snippet">{f.snippet}</div>}
                  </div>
                ))}
              </div>
            </div>
          )}

          {skipped.length > 0 && (
            <div style={{ marginTop: 10 }}>
              <div className="section-title">未执行 / 跳过项 ({skipped.length})</div>
              <ul className="compact-ul">
                {skipped.map((s, idx) => (
                  <li key={idx}>{s}</li>
                ))}
              </ul>
            </div>
          )}

          {changedFiles.length > 0 && (
            <div style={{ marginTop: 10 }}>
              <div className="section-title">实际变更文件 ({changedFiles.length})</div>
              <div className="file-chip-list">
                {changedFiles.map((f) => (
                  <code key={f} className="file-chip">
                    {f}
                  </code>
                ))}
              </div>
            </div>
          )}

          {failedCmds === 0 && blockingFindings.length === 0 && cmds.length === 0 && changedFiles.length === 0 && (
            <div className="muted" style={{ marginTop: 8 }}>
              当前区间未检测到新增代码改动或命令失败项。
            </div>
          )}

          <div className="checker-meta-row">
            <span>Profile：<code>{report.profileId}</code></span>
            {(report.baseCommit || report.headCommit) && (
              <span>
                检查区间：<code>{formatSnapshotShort(report.baseCommit)}</code> →{' '}
                <code>{formatSnapshotShort(report.headCommit)}</code>
              </span>
            )}
            <span>增量变更快照：{report.diffScanned ? '已完成' : '未完成'}</span>
          </div>
        </div>
      )}
    </div>
  )
}
