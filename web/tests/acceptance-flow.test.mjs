import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'

const webDir = resolve(dirname(fileURLToPath(import.meta.url)), '..')
let server
let AlignmentStageView

before(async () => {
  server = await createServer({
    root: webDir,
    server: { middlewareMode: true, hmr: false },
    appType: 'custom',
  })
  const component = await server.ssrLoadModule('/src/components/AlignmentStageView.tsx')
  AlignmentStageView = component.AlignmentStageView
})

after(async () => {
  await server?.close()
})

function renderPlan({
  fallback = true, questions = [], stage = 'plan',
  repos,
  nodes = [{ id: 'impl-default', title: '实现' }],
  templates = [],
  markdown = '# 实现方案\n\n根据确认的需求实现功能，并通过检查后交付。',
} = {}) {
  const draft = {
    questions, draft_markdown: markdown, restatement: markdown,
    fallback_parsed: fallback,
    plan_markdown: markdown,
    execution_plan: { nodes },
  }
  return renderToStaticMarkup(createElement(AlignmentStageView, {
    stage,
    users: [],
    task: { id: 'task', businessSymptom: '实现功能', agreement: { specMarkdown: '确认需求' } },
    run: { id: 'run', workspacePath: '/workspace', workspaceMode: 'local' },
    project: {
      id: 'project', repoPath: '/workspace',
      repos: repos ?? [{ name: 'secondary' }, { name: 'main', primary: true }],
    },
    implementTemplates: templates,
    attempts: [{
      id: 'attempt', activationId: 'activation', stageKey: stage,
      nodeKey: stage, status: 'waiting_human', gatePayloadJson: JSON.stringify(draft),
    }],
    liveEvents: [], elapsedSec: 0, isRunning: false, readOnly: false,
    onSendReply: async () => {}, onConfirmDraft: async () => {},
    onAdvanceToPlan: async () => {}, onBindProjectRepo: async () => {},
    onOpenRetry: () => {},
  }))
}

test('plan Markdown preserves inline identifiers and unlabelled single-line code blocks', () => {
  const line = 'x'.repeat(160)
  const markdown = ['字段 `permission_mappings`', '```', line, '```'].join('\n')
  const html = renderPlan({ fallback: false, markdown })
  assert.match(html, /<code class="md-inline-code">permission_mappings<\/code>/)
  assert.match(html, new RegExp(`<pre><code[^>]*>${line}\\n</code></pre>`))
})

test('multi-repo text fallback displays a visible single-package warning', () => {
  const html = renderPlan()
  assert.match(html, /class="callout warning" role="alert"/)
  assert.match(html, /纯文本兜底解析/)
  assert.match(html, /实际只会执行所选的单一仓库/)
  assert.match(html, /调整工作包及仓库/)
})

test('structured, single-repo, and expanded plans omit the fallback warning', () => {
  for (const options of [
    { fallback: false },
    { repos: [{ name: 'main', primary: true }] },
    { nodes: [{ id: 'frontend' }, { id: 'backend' }] },
  ]) {
    assert.doesNotMatch(renderPlan(options), /class="callout warning" role="alert"/)
  }
})

test('single package in a multi-repo project exposes the actual default repository', () => {
  assert.match(renderPlan(), /<option value="" selected="">默认主仓库: main<\/option>/)
  assert.match(renderPlan({ repos: [{ name: 'first' }, { name: 'second' }] }),
    /<option value="" selected="">默认主仓库: first<\/option>/)
})

test('SOP target repository overrides the primary repository for empty selections', () => {
  const html = renderPlan({ templates: [{ sopKey: 'default', targetRepo: 'secondary', name: '默认' }] })
  assert.match(html, /<option value="" selected="">模板默认仓库: secondary<\/option>/)
})

test('explicit secondary repository stays selected', () => {
  const html = renderPlan({ nodes: [{ id: 'impl-default', repoKey: 'secondary' }] })
  assert.match(html, /<option value="secondary" selected="">仓库: secondary<\/option>/)
  assert.doesNotMatch(html, /<option value="" selected="">/)
})

async function renderReceipt(acItem, workspaceState, decisions = []) {
  const { AcceptanceReceiptCard } = await server.ssrLoadModule('/src/components/AcceptanceReceiptCard.tsx')
  return renderToStaticMarkup(createElement(AcceptanceReceiptCard, {
    task: { agreementVersion: 1 }, run: { workspacePath: '/workspace' },
    receipt: {
      id: 'receipt', agreementVersion: 1, checkerPassed: true,
      experienceEntry: 'https://example.org/preview', acCoverage: [acItem],
    },
    workspaceState, decisions,
  }))
}

test('failed cross-repository AC displays both original conclusions and blocks acceptance', async () => {
  const html = await renderReceipt({
    acId: 'AC-1', text: '提交订单', status: 'failed',
    packageResults: [
      { planNodeTitle: '下单页面', repoKey: 'web', status: 'verified', evidence: '页面测试通过' },
      { planNodeTitle: '下单接口', repoKey: 'api', status: 'failed', evidence: '接口测试失败' },
    ],
  })
  for (const label of ['下单页面 / web', '页面测试通过', '下单接口 / api', '接口测试失败']) {
    assert.ok(html.includes(label), label)
  }
  assert.match(html, /<button[^>]+class="btn primary"[^>]+disabled=""/)
  assert.match(html, /href="https:\/\/example.org\/preview"/)
})

test('legacy receipt renders its evidence and identifies an unavailable verified workspace', async () => {
  const html = await renderReceipt(
    { acId: 'AC-1', status: 'pending_verification', evidence: '原始回执证据' },
    { isGitRepo: false, matchesLatestReceipt: false, driftReason: '工作区不可用' },
  )
  assert.ok(html.includes('原始回执证据'))
  assert.ok(html.includes('工作区不可用'))
})

async function renderFailedPackageStep({ kind = 'check', running = true, eligible = true, attemptStatus = 'failed', latest = ['mvn -B -U clean test-compile'], previous = ['mvn -U clean package'], frozen = ['mvn -U clean package'] } = {}) {
  const { StepDetailCard } = await server.ssrLoadModule('/src/components/StepDetailCard.tsx')
  const agent = { key: 'implement', kind: 'agent', name: '后端编码实现', status: 'succeeded', attemptCount: 1 }
  const step = { key: kind, kind, name: kind === 'check' ? '后端构建校验' : '后端代码独立审查', status: attemptStatus, attemptCount: 1 }
  const attempt = {
    id: 'failed-step', status: attemptStatus, attemptNumber: 1,
    artifactsJson: kind === 'check' ? JSON.stringify({ profileId: 'check', passed: false, commandResults: previous.map((command) => ({ command, passed: false, exitCode: 1 })) }) : undefined,
  }
  return renderToStaticMarkup(createElement(StepDetailCard, {
    stage: { key: 'implement', status: 'running', activationId: 'activation', steps: [agent, step], activeStepKey: 'review' },
    step, attempt, attemptsForStep: [attempt], selectedAttemptId: null,
    planNode: { id: 'api', nodeKey: 'api', kind: 'sub_sop', status: 'failed' },
    canRetryWhileRunning: eligible, frozenCheckCommands: frozen, latestCheckCommands: latest,
    onSelectAttempt: () => {}, timelineSteps: [], timelineRunning: false,
    precedingAgentStep: agent, downstreamStepNames: kind === 'check' ? ['后端代码独立审查'] : [],
    aliases: [], isRunRunning: running, elapsedSec: 0, changedFileCount: 0,
    onOpenDiff: () => {}, onRetryStep: async () => {},
  }))
}

test('failed independent package exposes retry actions while a sibling runs', async () => {
  const html = await renderFailedPackageStep()
  for (const label of ['重新检查', '带报告修复「后端编码实现」', '按最新命令重新检查', 'mvn -U clean package', 'mvn -B -U clean test-compile']) {
    assert.ok(html.includes(label), label)
  }
  assert.ok(!html.includes('自定义重跑…'))
  assert.ok(!html.includes('人工裁决…'))
  const review = await renderFailedPackageStep({ kind: 'review' })
  assert.ok(review.includes('按审查意见修复「后端编码实现」'))
  assert.ok(review.includes('重新审查'))
})

test('parallel retries stay hidden for ineligible or already running package steps', async () => {
  for (const props of [{ eligible: false }, { attemptStatus: 'running' }]) {
    const html = await renderFailedPackageStep(props)
    assert.ok(!html.includes('按最新命令重新检查'))
    assert.ok(!html.includes('带报告修复「后端编码实现」'))
  }
})

test('latest-command retry remains available when the previous latest-command attempt failed', async () => {
  const html = await renderFailedPackageStep({ running: false, previous: ['mvn -B -U clean test-compile'] })
  assert.ok(html.includes('本阶段命令（重新检查）'))
  assert.ok(html.includes('mvn -U clean package'))
  assert.ok(html.includes('按最新命令重新检查'))
})

test('matching frozen and latest check commands omit the update action', async () => {
  const html = await renderFailedPackageStep({ frozen: ['mvn -B -U clean test-compile'] })
  assert.ok(html.includes('重新检查'))
  assert.ok(!html.includes('按最新命令重新检查'))
})

test('a running check attempt replaces the previous failed report immediately', async () => {
  const { StepDetailCard } = await server.ssrLoadModule('/src/components/StepDetailCard.tsx')
  const oldAttempt = {
    id: 'old-check', status: 'failed', attemptNumber: 1,
    artifactsJson: JSON.stringify({ checkerReport: {
      passed: false,
      commandResults: [{ command: 'previous-failed-command', passed: false, exitCode: 1 }],
    } }),
  }
  const currentAttempt = { id: 'running-check', status: 'running', attemptNumber: 2 }
  const step = {
    key: 'check', kind: 'check', name: '后端构建校验', status: 'running',
    latestAttemptId: currentAttempt.id, attemptCount: 2,
  }
  for (const elapsedSec of [3, 8]) {
    const html = renderToStaticMarkup(createElement(StepDetailCard, {
      stage: { key: 'implement', activationId: 'activation', status: 'running', steps: [step], activeStepKey: 'check' },
      step, attempt: currentAttempt, attemptsForStep: [oldAttempt, currentAttempt], selectedAttemptId: null,
      planNode: { id: 'api', nodeKey: 'api', kind: 'sub_sop', status: 'running' },
      onSelectAttempt: () => {}, timelineSteps: [], timelineRunning: true,
      downstreamStepNames: [], aliases: [], isRunRunning: true, elapsedSec,
      changedFileCount: 0, onOpenDiff: () => {}, onRetryStep: async () => {},
    }))
    assert.ok(html.includes('step-check-running-card'))
    assert.ok(html.includes('正在工作区内顺序执行项目检查命令并扫描 Diff…'))
    assert.ok(html.includes(`${elapsedSec}.0s`))
    assert.ok(!html.includes('previous-failed-command'))
    assert.ok(!html.includes('重新检查'))
  }
})

test('required draft decisions block both approvals, optional questions stay open', () => {
  const q = { id: 'q', prompt: '选择规则', kind: 'choice', options: ['A', 'B'] }
  for (const stage of ['clarify', 'plan']) {
    for (const partial of [false, true]) {
      const other = partial ? [{ ...q, id: 'done', answer: 'A' }] : []
      for (const required of [true, false]) {
        const html = renderPlan({ stage, fallback: false, questions: [...other, { ...q, required }] })
        const button = [...html.matchAll(/<button\b([^>]*)>([\s\S]*?)<\/button>/g)]
          .find(([, , body]) => /附带决策定稿并交接|确认需求定稿|直接批准当前方案|确认冻结并进入/.test(body))
        assert.ok(button, stage)
        assert.equal(button[1].includes('disabled'), required)
        if (required) {
          assert.match(html, />必答</)
          assert.match(html, /还有 1 项必答决策待回答/)
        }
      }
    }
  }
})

test('acceptance keeps development evidence visible and records the selected manual items', async () => {
  const { receiptConfirmations } = await server.ssrLoadModule('/src/components/AcceptanceReceiptCard.tsx')
  const ac = { acId: 'AC-1', status: 'pending_verification', evidence: '研发自检记录' }
  const confirmations = receiptConfirmations([ac], ['核对导出'], { 'AC-1': true }, { 0: true })
  assert.deepEqual(confirmations, { confirmedAcIds: ['AC-1'], confirmedManualItems: ['核对导出'], confirmAllAcs: true, confirmAllManualItems: true })
  const html = await renderReceipt(ac, undefined, [{ id: 'decision', outcome: 'accepted', deliveryReceiptId: 'receipt', decidedBy: '验收成员', createdAt: new Date().toISOString(), ...confirmations }])
  for (const label of ['研发原始验证状态', '研发待验证', '研发自检记录', '验收人 · 验收成员', '人工确认的 AC · AC-1', '人工确认的核对项 · 核对导出']) assert.ok(html.includes(label), label)
})
