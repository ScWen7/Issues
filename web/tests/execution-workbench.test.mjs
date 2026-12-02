import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { createServer } from 'vite'
import { Children, createElement, isValidElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'

const webDir = resolve(dirname(fileURLToPath(import.meta.url)), '..')
let server
let resolveSteerTargetStep
let formatEventLine
let buildTimelineFromAttemptEvents
let buildPromptBreakdownChips
let AgentActivityTimeline
let splitRulePreviewBytes
let buildRuleSplitScaffold
let workflows
let computePlanDagLayout
let PlanNodeTrack
let StepDetailCard

before(async () => {
  server = await createServer({
    root: webDir,
    server: { middlewareMode: true, hmr: false },
    appType: 'custom',
  })
  const utilsMod = await server.ssrLoadModule('/src/utils.ts')
  resolveSteerTargetStep = utilsMod.resolveSteerTargetStep
  formatEventLine = utilsMod.formatEventLine
  buildTimelineFromAttemptEvents = utilsMod.buildTimelineFromAttemptEvents
  const timelineMod = await server.ssrLoadModule('/src/components/AgentActivityTimeline.tsx')
  buildPromptBreakdownChips = timelineMod.buildPromptBreakdownChips
  AgentActivityTimeline = timelineMod.AgentActivityTimeline
  const harnessMod = await server.ssrLoadModule('/src/components/HarnessView.tsx')
  splitRulePreviewBytes = harnessMod.splitRulePreviewBytes
  buildRuleSplitScaffold = harnessMod.buildRuleSplitScaffold
  workflows = await server.ssrLoadModule('/src/components/workflows/types.ts')
  const trackMod = await server.ssrLoadModule('/src/components/PlanNodeTrack.tsx')
  computePlanDagLayout = trackMod.computePlanDagLayout
  PlanNodeTrack = trackMod.PlanNodeTrack
  const cardMod = await server.ssrLoadModule('/src/components/StepDetailCard.tsx')
  StepDetailCard = cardMod.StepDetailCard
})

after(async () => {
  await server?.close()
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

test('computePlanDagLayout uses 52px standard nodes and 48px medium nodes', () => {
  const nodes = buildSampleDagNodes()
  const standard = computePlanDagLayout(nodes.slice(0, 3))
  const medium = computePlanDagLayout(nodes)
  assert.deepEqual([standard.tier, standard.nodeH], ['standard', 52])
  assert.deepEqual([medium.tier, medium.nodeH], ['medium', 48])
})

test('SOP timeout is optional for agents and reviews and omitted for checks', () => {
  const { sanitizeStepsForSave, normalizeStepForCompare, validateSOPDraft, convertStepKind } = workflows
  const opts = { creatingSubSOP: false, newSubSOPKey: '', isFinalGate: false }
  const agent = { _uid: 'a', key: 'impl', name: '编码', kind: 'agent' }
  const validate = (step) => validateSOPDraft({ steps: [step] }, opts)
  assert.equal(normalizeStepForCompare(agent).timeoutMinutes, 0)
  for (const kind of ['agent', 'review']) {
    const step = { ...agent, kind, timeoutMinutes: 240 }
    assert.equal(normalizeStepForCompare(step).timeoutMinutes, 240)
    assert.equal(sanitizeStepsForSave([step])[0].timeoutMinutes, 240)
    assert.equal(validate(step).valid, true)
    for (const timeoutMinutes of [undefined, 0]) {
      const optional = { ...step, timeoutMinutes }
      assert.equal(validate(optional).valid, true)
      assert.equal(Object.hasOwn(sanitizeStepsForSave([optional])[0], 'timeoutMinutes'), false)
    }
    for (const timeoutMinutes of [-1, 1.5, 241, Infinity]) {
      const invalid = { ...step, timeoutMinutes }
      assert.equal(validate(invalid).stepErrors[step._uid], '单次尝试超时上限须为 1–240 的整数分钟')
    }
  }
  const check = convertStepKind({ ...agent, timeoutMinutes: 45 }, 'check', 'implement')
  assert.equal(check.timeoutMinutes, undefined)
  const staleCheck = { ...check, timeoutMinutes: 241 }
  assert.equal(validate(staleCheck).valid, true)
  assert.equal(Object.hasOwn(sanitizeStepsForSave([staleCheck])[0], 'timeoutMinutes'), false)
})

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

test('splitRulePreviewBytes counts first-line code indentation in authored and scaffolded rules', () => {
  const code = '    fmt.Println("ok")'
  assert.deepEqual(splitRulePreviewBytes(`## 强制条款\n\n${code}\n\n## 参考说明\n\n    ref`), {
    hasSplit: true, mandatoryBytes: 21, refBytes: 7,
  })
  assert.deepEqual(splitRulePreviewBytes(`## 强制条款\n\u3000\n${code}\n\u3000\n## 参考说明\n\u3000\n    note()\n`), {
    hasSplit: true, mandatoryBytes: 21, refBytes: 10,
  })
  const preview = splitRulePreviewBytes(buildRuleSplitScaffold(code))
  assert.equal(preview.hasSplit, true)
  assert.equal(preview.mandatoryBytes, 21)
})

test('splitRulePreviewBytes recognizes headings only after zero to three spaces', () => {
  for (const indent of ['', ' ', '  ', '   ']) {
    const rule = `条款\n${indent}## 参考说明\n示例`
    assert.equal(splitRulePreviewBytes(rule).hasSplit, true, JSON.stringify(indent))
  }
  for (const indent of ['    ', '\t', ' \t', '  \t', '   \t', '\u00a0']) {
    const rule = `条款\n${indent}## 参考说明\n后续条款`
    assert.equal(splitRulePreviewBytes(rule).hasSplit, false, JSON.stringify(indent))
  }
})

test('splitRulePreviewBytes preserves indented fence markers without opening or closing a fence', () => {
  const mandatory = '条款\n    ~~~'
  const reference = '示例\n   ~~~md\n\t~~~\n## 强制条款\n  ~~~'
  const rule = `${mandatory}\n## 参考说明\n${reference}\n## 强制条款\n后续条款`
  assert.deepEqual(splitRulePreviewBytes(rule), {
    hasSplit: true, mandatoryBytes: Buffer.byteLength(mandatory + '\n后续条款'), refBytes: Buffer.byteLength(reference),
  })
})

test('buildRuleSplitScaffold wraps existing text once and preserves rules with a reference section', () => {
  const existing = '既有条款\n```md\n## 强制条款\n## 参考说明\n```\n保留末行'
  for (const body of [existing, `## 强制条款\n\n${existing}`]) {
    const scaffold = buildRuleSplitScaffold(body)
    assert.ok(scaffold.startsWith(`## 强制条款\n\n${existing}\n\n## 参考说明\n`))
    assert.equal(buildRuleSplitScaffold(scaffold), scaffold)
  }
  const authored = '原有正文\n## 参考说明\n自定义示例\n'
  assert.equal(buildRuleSplitScaffold(authored), authored)
})

test('buildRuleSplitScaffold strips blank lines and preserves first-line code indentation on repeated calls', () => {
  const code = '    code'
  const scaffold = buildRuleSplitScaffold(` \t\r\n${code}\r\n\t`)
  assert.ok(scaffold.startsWith(`## 强制条款\n\n${code}\n\n## 参考说明\n`))
  assert.equal(buildRuleSplitScaffold(scaffold), scaffold)
  assert.ok(buildRuleSplitScaffold(' \r\n\t').includes('- 在此填写 Agent 必须遵守的条款。'))
})

test('read_rule shows the rule slug in both stream and timeline for each namespace separator', () => {
  const slug = 'review-guidelines'
  for (const tool of ['read_rule', 'mcp__agentplatform-gate__read_rule', 'agentplatform-gate/read_rule', 'agentplatform-gate:read_rule']) {
    const event = { id: 'read', type: 'tool_call', payloadJson: JSON.stringify({ tool, input: { slug } }) }
    assert.deepEqual(formatEventLine(event), { label: '查阅平台规范参考', text: slug, kind: 'tool_call' }, tool)
    const [step] = buildTimelineFromAttemptEvents([event], false)
    assert.equal(step.title, '查阅平台规范参考', tool)
    assert.equal(step.target, slug, tool)
    assert.equal(step.category, 'knowledge', tool)
  }
})

function findContextToggle(element) {
  if (!isValidElement(element)) return
  if (element.type === 'button' && element.props.className?.includes('activity-ctx-row')) return element
  for (const child of Children.toArray(element.props.children)) {
    const toggle = findContextToggle(child)
    if (toggle) return toggle
  }
}

// Exercise the context row's own click handler during SSR so the next render shows the rule cards.
function ExpandedContextTimeline({ steps }) {
  const timeline = AgentActivityTimeline({ steps, running: false, forceOpen: true })
  const toggle = findContextToggle(timeline)
  assert.ok(toggle, 'timeline renders a context toggle')
  if (!toggle.props['aria-expanded']) toggle.props.onClick()
  return timeline
}

test('harness evidence retains per-layer granularity and renders rule badges as evidence arrives', () => {
  const evidence = (layer, granularity) => ({
    id: layer,
    type: 'system',
    payloadJson: JSON.stringify({
      event: 'harness_evidence', assetId: 'rule-1', kind: 'rule', slug: 'review-guidelines', layer, granularity,
    }),
  })
  const delivered = evidence('delivered', 'mandatory_body')
  const used = evidence('used', 'on_demand_rule_read')
  const render = (steps) => renderToStaticMarkup(createElement(ExpandedContextTimeline, { steps }))
  const beforeRead = render(buildTimelineFromAttemptEvents([delivered], false))
  assert.match(beforeRead, />首轮强制条款</)
  assert.doesNotMatch(beforeRead, /已查阅参考说明/)

  const steps = buildTimelineFromAttemptEvents([delivered, used], false)
  const items = steps[0].contextDetail.harnessItems
  assert.equal(items.length, 1)
  assert.equal(items[0].delivered.granularity, 'mandatory_body')
  assert.equal(items[0].used.granularity, 'on_demand_rule_read')
  const afterRead = render(steps)
  assert.match(afterRead, />首轮强制条款</)
  assert.match(afterRead, />已查阅参考说明</)
})

test('read_task_context shows the section and requested AC count in stream and timeline', () => {
  for (const [tool, input, target] of [
    ['mcp__agentplatform-gate__read_task_context', { section: 'acs', acIds: ['AC1', 'AC2'] }, '验收标准 · 2 条 AC'],
    ['read_task_context', { section: 'plan', acIds: [] }, '技术方案'],
    ['read_task_context', { section: 'custom' }, 'custom'],
    ['read_task_context', undefined, '任务上下文'],
  ]) {
    const event = { id: 'call', type: 'tool_call', payloadJson: JSON.stringify({ tool, input }) }
    assert.deepEqual(formatEventLine(event), { label: '查阅任务上下文', text: target, kind: 'tool_call' })
    const [step] = buildTimelineFromAttemptEvents([event], false)
    assert.equal(step.title, '查阅任务上下文')
    assert.equal(step.target, target)
    assert.equal(step.category, 'knowledge')
    assert.equal(step.inputDetail, JSON.stringify(input, null, 2))
  }
})

test('execution_context parses prompt counts and produces ordered nonzero breakdown chips', () => {
  const counts = {
    rulesChars: 10, pinnedSkillsChars: 20, skillCatalogChars: 30, taskContextChars: 40,
    agentPromptChars: 50, stageDisciplineChars: 60, reviewEvidenceChars: 70, totalChars: 280, totalBytes: 720,
  }
  const parse = (promptBreakdown) => buildTimelineFromAttemptEvents([{
    id: 'ctx',
    type: 'system',
    payloadJson: JSON.stringify({ event: 'execution_context', promptBreakdown }),
  }], false)[0].contextDetail.promptBreakdown
  const detail = parse({ ...counts, unknownChars: 1 })
  assert.deepEqual(detail, counts)
  assert.deepEqual(buildPromptBreakdownChips(detail), [
    { label: '规范', chars: 10 }, { label: '固定技能', chars: 20 }, { label: '技能目录', chars: 30 },
    { label: '任务上下文', chars: 40 }, { label: '角色设定', chars: 50 },
    { label: '阶段纪律', chars: 60 }, { label: '审查差异', chars: 70 },
  ])
  const totalsOnly = parse({ rulesChars: 0, agentPromptChars: -1, taskContextChars: '40', totalChars: 10 })
  assert.deepEqual(totalsOnly, { totalChars: 10 })
  assert.deepEqual(buildPromptBreakdownChips(totalsOnly), [])
  assert.deepEqual(buildPromptBreakdownChips(parse(undefined)), [])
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

test('PlanNodeTrack SSR renders SVG dependency graph when expanded and mini dot-graph when collapsed', () => {
  const nodes = buildSampleDagNodes()
  const expandedHtml = renderToStaticMarkup(
    createElement(PlanNodeTrack, {
      variant: 'band',
      collapsed: false,
      planNodes: nodes,
      selectedKey: 'manage',
      canRetry: false,
      retryingNodeKey: '',
      isRunRunning: true,
      onSelect: () => {},
    }),
  )
  assert.match(expandedHtml, /class="pkg-dag-svg"/)
  assert.match(expandedHtml, /<path class="pkg-dag-edge-path"/)
  assert.match(expandedHtml, /W1 ∥2/)
  assert.match(expandedHtml, /W2/)
  assert.match(expandedHtml, /终审/)
  assert.match(expandedHtml, /pkg-dag-collapse-float/)
  assert.doesNotMatch(expandedHtml, /class="pkg-dag-bar"/)
  assert.doesNotMatch(expandedHtml, /横向串行/)

  const collapsedHtml = renderToStaticMarkup(
    createElement(PlanNodeTrack, {
      variant: 'band',
      collapsed: true,
      planNodes: nodes,
      selectedKey: 'manage',
      canRetry: false,
      retryingNodeKey: '',
      isRunRunning: true,
      onSelect: () => {},
    }),
  )
  assert.match(collapsedHtml, /class="pkg-mini-dag"/)
  assert.match(collapsedHtml, /pkg-mini-dot/)
  assert.match(collapsedHtml, /展开拓扑/)
})

test('StepDetailCard respects compactHeader while keeping standalone default unchanged', () => {
  const step = {
    key: 'review',
    kind: 'review',
    name: '后端代码独立审查',
    status: 'running',
    resolvedProvider: 'codex',
    resolvedModel: 'gpt-6.2-sol',
    attemptCount: 1,
  }
  const attempt = { id: 'att-1', status: 'running', attemptNumber: 1 }
  const baseProps = {
    stage: {
      key: 'implement',
      activationId: 'act-1',
      status: 'running',
      steps: [step],
      activeStepKey: 'review',
    },
    step,
    attempt,
    attemptsForStep: [attempt],
    selectedAttemptId: null,
    onSelectAttempt: () => {},
    timelineSteps: [],
    timelineRunning: true,
    downstreamStepNames: [],
    aliases: [],
    isRunRunning: true,
    elapsedSec: 5,
    changedFileCount: 0,
    onOpenDiff: () => {},
    onRetryStep: async () => {},
  }

  const compactHtml = renderToStaticMarkup(
    createElement(StepDetailCard, { ...baseProps, compactHeader: true }),
  )
  assert.match(compactHtml, /class="step-compact-bar"/)
  assert.match(compactHtml, /正在执行「后端代码独立审查」…/)
  assert.match(compactHtml, />5s</)
  assert.match(compactHtml, /Codex/)
  assert.doesNotMatch(compactHtml, /class="step-detail-head"/)
  assert.doesNotMatch(compactHtml, /class="step-live-action-bar"/)

  const defaultHtml = renderToStaticMarkup(createElement(StepDetailCard, baseProps))
  assert.match(defaultHtml, /class="step-detail-head"/)
  assert.match(defaultHtml, /class="step-live-action-bar"/)
  assert.match(defaultHtml, /5\.0s/)
  assert.doesNotMatch(defaultHtml, /class="step-compact-bar"/)
})

test('check step keeps its commit binding when saved and clears it on conversion to an agent', () => {
  const spec = { key: 'build', name: '版本构建', kind: 'check', commands: ['make build'], bindToCommit: true }
  const [draft] = workflows.toDraftSteps([spec])
  assert.deepEqual(workflows.sanitizeStepsForSave([draft]), [spec])
  const agent = workflows.convertStepKind(draft, 'agent', 'implement')
  assert.equal(workflows.sanitizeStepsForSave([agent])[0].bindToCommit, undefined)
})
