import { useState } from 'react'
import type { CheckerReport } from '../types'
import { formatDuration, formatSnapshotShort } from '../utils'
import { IconAlert, IconCheckCircle, IconChevronDown, IconChevronRight } from './Icons'

interface CheckerReportPanelProps {
  report: CheckerReport
  defaultExpanded?: boolean
  compactSummary?: boolean
}

export function CheckerReportPanel({
  report,
  defaultExpanded = false,
  compactSummary = false,
}: CheckerReportPanelProps) {
  const [expanded, setExpanded] = useState(defaultExpanded || !report.passed)

  const cmds = report.commandResults ?? []
  const passedCmds = cmds.filter((c) => c.passed).length
  const failedCmds = cmds.length - passedCmds
  const skipped = report.skippedChecks ?? []
  const findings = report.diffFindings ?? []
  const blockingFindings = findings.filter((f) => f.severity === 'block')
  const changedFiles = report.changedFiles ?? []

  const summaryParts = [
    cmds.length > 0 ? `${passedCmds}/${cmds.length} 命令通过` : '0 命令配置',
    `${skipped.length} 跳过`,
    `${blockingFindings.length} 阻断红线`,
    `改 ${changedFiles.length} 个文件`,
  ]
  if ((report.fixRound ?? 0) > 0) {
    summaryParts.push(`自动修复第 ${report.fixRound} 轮`)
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
            {compactSummary ? '机器证据：' : report.passed ? '确定性自检通过：' : '确定性自检未通过：'}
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
          <div className="checker-meta-row">
            <span>Profile：<code>{report.profileId}</code></span>
            {(report.baseCommit || report.headCommit) && (
              <span>
                检查区间：<code>{formatSnapshotShort(report.baseCommit)}</code> →{' '}
                <code>{formatSnapshotShort(report.headCommit)}</code>
              </span>
            )}
            <span>增量红线扫描：{report.diffScanned ? '已完成' : '未完成'}</span>
          </div>

          {report.diffError && (
            <div className="callout danger" style={{ marginTop: 8 }}>
              <strong>增量扫描异常：</strong>
              {report.diffError}
            </div>
          )}

          {cmds.length > 0 && (
            <div style={{ marginTop: 10 }}>
              <div className="section-title">已执行命令 ({passedCmds}/{cmds.length} 通过)</div>
              <div className="checker-list">
                {cmds.map((c) => (
                  <div key={c.id + c.command} className="checker-item">
                    <div style={{ display: 'flex', justifyContent: 'space-between', gap: 8, flexWrap: 'wrap' }}>
                      <span>
                        <span className={`pill ${c.passed ? 'success' : 'danger'}`} style={{ marginRight: 6 }}>
                          {c.passed ? 'PASS' : `FAIL (${c.exitCode})`}
                        </span>
                        <strong>{c.name}</strong>{' '}
                        <code className="muted">{c.command}</code>
                      </span>
                      <span className="muted">{formatDuration(c.durationMs)}</span>
                    </div>
                    {!c.passed && (c.stderr || c.stdout) && (
                      <pre className="code-block" style={{ marginTop: 6, maxHeight: 160 }}>
                        {(c.stderr || c.stdout || '').slice(0, 1500)}
                      </pre>
                    )}
                  </div>
                ))}
              </div>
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
        </div>
      )}
    </div>
  )
}
