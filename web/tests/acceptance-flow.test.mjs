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

function renderPlan({ fallback = true, repos, nodes = [{ id: 'impl-default', title: '实现' }], templates = [] } = {}) {
  const draft = {
    fallback_parsed: fallback,
    plan_markdown: '# 实现方案\n\n根据确认的需求实现功能，并通过检查后交付。',
    execution_plan: { nodes },
  }
  return renderToStaticMarkup(createElement(AlignmentStageView, {
    stage: 'plan',
    task: { id: 'task', businessSymptom: '实现功能', agreement: { specMarkdown: '确认需求' } },
    run: { id: 'run', workspacePath: '/workspace', workspaceMode: 'local' },
    project: {
      id: 'project', repoPath: '/workspace',
      repos: repos ?? [{ name: 'secondary' }, { name: 'main', primary: true }],
    },
    implementTemplates: templates,
    attempts: [{
      id: 'attempt', activationId: 'activation', stageKey: 'plan',
      nodeKey: 'plan', status: 'waiting_human', gatePayloadJson: JSON.stringify(draft),
    }],
    liveEvents: [], elapsedSec: 0, isRunning: false, readOnly: false,
    onSendReply: async () => {}, onConfirmDraft: async () => {},
    onAdvanceToPlan: async () => {}, onBindProjectRepo: async () => {},
    onOpenRetry: () => {},
  }))
}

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

async function renderReceipt(acItem, workspaceState) {
  const { AcceptanceReceiptCard } = await server.ssrLoadModule('/src/components/AcceptanceReceiptCard.tsx')
  return renderToStaticMarkup(createElement(AcceptanceReceiptCard, {
    task: { agreementVersion: 1 }, run: { workspacePath: '/workspace' },
    receipt: {
      id: 'receipt', agreementVersion: 1, checkerPassed: true,
      experienceEntry: 'https://example.org/preview', acCoverage: [acItem],
    },
    workspaceState,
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
