import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'

let server, api, RunnerMachineRow

before(async () => {
  server = await createServer({
    root: fileURLToPath(new URL('../', import.meta.url)),
    server: { middlewareMode: true, hmr: false, ws: false },
    appType: 'custom',
    optimizeDeps: { noDiscovery: true },
  })
  api = (await server.ssrLoadModule('/src/api.ts')).api
  RunnerMachineRow = (await server.ssrLoadModule('/src/components/MyRunnersPanel.tsx')).RunnerMachineRow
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
