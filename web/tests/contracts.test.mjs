import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'

let server
let api
let RunnerMachineRow
let resolveSteerTargetStep
let splitRulePreviewBytes
let computePlanDagLayout
let workflows

before(async () => {
  server = await createServer({
    root: fileURLToPath(new URL('../', import.meta.url)),
    server: { middlewareMode: true, hmr: false, ws: false },
    appType: 'custom',
    optimizeDeps: { noDiscovery: true },
  })
  api = (await server.ssrLoadModule('/src/api.ts')).api
  RunnerMachineRow = (await server.ssrLoadModule('/src/components/MyRunnersPanel.tsx')).RunnerMachineRow
  resolveSteerTargetStep = (await server.ssrLoadModule('/src/utils.ts')).resolveSteerTargetStep
  splitRulePreviewBytes = (await server.ssrLoadModule('/src/components/HarnessView.tsx')).splitRulePreviewBytes
  computePlanDagLayout = (await server.ssrLoadModule('/src/components/PlanNodeTrack.tsx')).computePlanDagLayout
  workflows = await server.ssrLoadModule('/src/components/workflows/types.ts')
})

after(async () => {
  await server?.close()
})

test('runner requests use expected HTTP routes, JSON bodies and handle 204 responses', async (t) => {
  const tokenInfo = {
    tokenPrefix: 'aprun_1234',
    userId: 'u-1',
    label: 'laptop',
    createdAt: '2026-01-02T03:04:05Z',
  }
  const created = {
    token: 'aprun_1234_secret',
    tokenPrefix: 'aprun_1234',
    label: 'laptop',
    serverUrl: 'http://127.0.0.1:8080',
    command: 'agentplatform runner --server http://127.0.0.1:8080 --token aprun_1234_secret',
  }
  const cases = [
    [api.listRunnerTokens, 'GET', '/api/me/runner-tokens', undefined, { tokens: [tokenInfo] }],
    [() => api.createRunnerToken('laptop'), 'POST', '/api/me/runner-tokens', { label: 'laptop' }, created],
    [() => api.createRunnerToken(), 'POST', '/api/me/runner-tokens', {}, { ...created, label: '' }],
    [() => api.revokeRunnerToken('a/b'), 'DELETE', '/api/me/runner-tokens/a%2Fb', undefined, undefined],
    [api.listRunners, 'GET', '/api/runners', undefined, { runners: [] }],
  ]
  const fetchMock = t.mock.method(globalThis, 'fetch')
  for (const [call, method, url, body, response] of cases) {
    fetchMock.mock.mockImplementationOnce(() =>
      response === undefined
        ? new Response(null, { status: 204 })
        : Response.json(response, { status: response.token ? 201 : 200 }),
    )
    assert.deepEqual(await call(), response)
    const [path, init] = fetchMock.mock.calls.at(-1).arguments
    assert.equal(path, url)
    assert.equal(init.method ?? 'GET', method)
    assert.deepEqual(init.body === undefined ? undefined : JSON.parse(init.body), body)
  }
})

test('getAnalytics preserves existing query and appends positive days window', async (t) => {
  const fetchMock = t.mock.method(globalThis, 'fetch', () => Response.json({}))
  await api.getAnalytics()
  await api.getAnalytics('p/q', 'week')
  await api.getAnalytics('p/q', 'week', 7)
  await api.getAnalytics(undefined, undefined, 0)
  await api.getAnalytics(undefined, undefined, -1)
  assert.deepEqual(
    fetchMock.mock.calls.map((call) => call.arguments[0]),
    [
      '/api/analytics?grain=all',
      '/api/analytics?projectId=p%2Fq&grain=week',
      '/api/analytics?projectId=p%2Fq&grain=week&days=7',
      '/api/analytics?grain=all',
      '/api/analytics?grain=all',
    ],
  )
})

test('RunnerMachineRow hides local paths for colleague machines even if repos contains values', () => {
  const runner = {
    runnerId: 'run-1',
    memberId: 'u-colleague',
    memberName: 'Bob',
    hostname: 'bob-mbp',
    providers: ['codex'],
    repos: { 'p-1:api': '/Users/bob/secret/api' },
    shareNoCode: false,
    online: true,
    lastSeen: new Date().toISOString(),
    activeCalls: 1,
  }
  const colleagueHtml = renderToStaticMarkup(createElement(RunnerMachineRow, {
    runner,
    ownerName: 'Bob',
    isMine: false,
    showOwnerMeta: true,
  }))
  assert.match(colleagueHtml, /bob-mbp/)
  assert.match(colleagueHtml, /Bob/)
  assert.match(colleagueHtml, /p-1:api/)
  assert.match(colleagueHtml, /同事本机路径已隐藏/)
  assert.doesNotMatch(colleagueHtml, /\/Users\/bob\/secret\/api/)

  const mineHtml = renderToStaticMarkup(createElement(RunnerMachineRow, {
    runner: { ...runner, memberId: 'u-me' },
    isMine: true,
    showOwnerMeta: true,
  }))
  assert.match(mineHtml, />我</)
  assert.match(mineHtml, /\/Users\/bob\/secret\/api/)
})

test('resolveSteerTargetStep redirects check/review to nearest preceding coding agent step', () => {
  const multiAgentSteps = [
    { key: 'design', kind: 'agent', name: '模块设计', status: 'succeeded', attemptCount: 1 },
    { key: 'code', kind: 'agent', name: '后端编码实现', status: 'succeeded', attemptCount: 1 },
    { key: 'check', kind: 'check', name: '后端构建校验', status: 'succeeded', attemptCount: 1 },
    { key: 'review', kind: 'review', name: '后端代码独立审查', status: 'running', attemptCount: 1 },
  ]
  assert.equal(resolveSteerTargetStep(multiAgentSteps, 'review')?.key, 'code')
  assert.equal(resolveSteerTargetStep(multiAgentSteps, 'check')?.key, 'code')
  assert.equal(resolveSteerTargetStep(multiAgentSteps, 'design')?.key, 'design')
  assert.equal(resolveSteerTargetStep(multiAgentSteps, undefined)?.key, 'design')

  const finalGateSteps = [
    { key: 'check', kind: 'check', name: '集成校验', status: 'succeeded', attemptCount: 1 },
    { key: 'review', kind: 'review', name: '终审', status: 'running', attemptCount: 1 },
  ]
  assert.equal(resolveSteerTargetStep(finalGateSteps, 'review'), undefined)
})

function buildSampleDagNodes() {
  return [
    {
      id: 'n-api',
      nodeKey: 'api',
      title: 'api: 权限规则读取',
      kind: 'sub_sop',
      repoKey: 'reportHub-api',
      batchIndex: 0,
      status: 'succeeded',
      passCount: 1,
      steps: [
        { key: 'impl', kind: 'agent', name: '编码', status: 'succeeded', attemptCount: 1 },
        { key: 'review', kind: 'review', name: '审查', status: 'succeeded', attemptCount: 1 },
      ],
    },
    {
      id: 'n-manage',
      nodeKey: 'manage',
      title: 'manage: 保存必填校验',
      kind: 'sub_sop',
      repoKey: 'reportHub-manage',
      batchIndex: 0,
      status: 'running',
      passCount: 1,
      steps: [
        { key: 'impl', kind: 'agent', name: '编码', status: 'running', attemptCount: 1 },
      ],
    },
    {
      id: 'n-doc',
      nodeKey: 'doc',
      title: '文档: 迭代材料回写',
      kind: 'sub_sop',
      repoKey: 'reportHub-doc',
      needs: ['api', 'manage'],
      batchIndex: 1,
      status: 'pending',
      passCount: 0,
      steps: [
        { key: 'impl', kind: 'agent', name: '更新文档', status: 'pending', attemptCount: 0 },
      ],
    },
    {
      id: 'n-fg',
      nodeKey: '_final_gate',
      title: '集成终审',
      kind: 'sub_sop',
      isFinalGate: true,
      batchIndex: 2,
      status: 'pending',
      passCount: 0,
      steps: [
        { key: 'review', kind: 'review', name: '终审', status: 'pending', attemptCount: 0 },
      ],
    },
  ]
}

test('splitRulePreviewBytes counts each UTF-8 body and ignores headings in fenced examples', () => {
  const mandatory = '必须复核🔍\n```md\n## 参考说明\n```'
  const reference = '示例📚\n~~~md\n## 强制条款\n~~~\n示例结束'
  const rule = `## 强制条款\n\n${mandatory}\n\n## 参考说明\n\n${reference}\n`
  assert.deepEqual(splitRulePreviewBytes(rule), {
    hasSplit: true, mandatoryBytes: Buffer.byteLength(mandatory), refBytes: Buffer.byteLength(reference),
  })
  const unsplit = `## 强制条款\n\n${mandatory}\n旧版正文\n`
  assert.deepEqual(splitRulePreviewBytes(unsplit), {
    hasSplit: false, mandatoryBytes: Buffer.byteLength(unsplit), refBytes: 0,
  })
})

test('computePlanDagLayout stacks parallel nodes vertically and emits exact + leaf-only final gate edges', () => {
  const layout = computePlanDagLayout(buildSampleDagNodes())
  const byKey = new Map(layout.nodes.map((n) => [n.key, n]))
  const api = byKey.get('api')
  const manage = byKey.get('manage')
  const doc = byKey.get('doc')
  const fg = byKey.get('_final_gate')

  assert.ok(api && manage && doc && fg)
  assert.equal(api.x, manage.x, 'same-wave parallel nodes share column X')
  assert.notEqual(api.y, manage.y, 'same-wave parallel nodes stack at distinct Y')
  assert.ok(doc.x > api.x, 'downstream serial wave moves right on X axis')
  assert.equal(doc.y, Math.floor((api.y + manage.y) / 2), 'single node in W2 vertically centers relative to W1')
  assert.ok(fg.x > doc.x, 'final gate sits in rightmost column')

  const edgeIds = new Set(layout.edges.map((e) => e.id))
  assert.ok(edgeIds.has('api->doc'))
  assert.ok(edgeIds.has('manage->doc'))
  assert.ok(edgeIds.has('doc->_final_gate'))
  assert.ok(!edgeIds.has('api->_final_gate'), 'non-leaf api should not connect directly to final gate')
  assert.ok(!edgeIds.has('manage->_final_gate'), 'non-leaf manage should not connect directly to final gate')
})

test('check step keeps its commit binding when saved and clears it on conversion to an agent', () => {
  const spec = { key: 'build', name: '版本构建', kind: 'check', commands: ['make build'], bindToCommit: true }
  const [draft] = workflows.toDraftSteps([spec])
  assert.deepEqual(workflows.sanitizeStepsForSave([draft]), [spec])
  const agent = workflows.convertStepKind(draft, 'agent', 'implement')
  assert.equal(workflows.sanitizeStepsForSave([agent])[0].bindToCommit, undefined)
})
