import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  AlertTriangle,
  Archive,
  ArrowUpRight,
  Check,
  ChevronDown,
  Eye,
  FileCode2,
  FilePlus2,
  FileText,
  FolderOpen,
  FolderUp,
  Layers,
  Pencil,
  Plus,
  ScrollText,
  Search,
  Sparkles,
  Trash2,
  Upload,
  X,
} from 'lucide-react'
import { api } from '../api'
import type {
  BundleImportDecision,
  BundleImportPreviewItem,
  HarnessAsset,
  HarnessAssetDetailResponse,
  HarnessBinding,
  HarnessBindingMode,
  HarnessFile,
  HarnessKind,
  HarnessStepSnapshot,
  MarkdownImportDecision,
  MarkdownImportItem,
  MarkdownImportPreviewItem,
  Project,
  StageKey,
} from '../types'
import { MarkdownRenderer } from './MarkdownRenderer'
import { PopoverSelect } from './PopoverSelect'
import { usePopoverDismiss } from './usePopoverDismiss'

interface Props {
  initialAssetId?: string | null
  project: Project | null
  assets: HarnessAsset[]
  bindings: HarnessBinding[]
  scopeMode?: 'project' | 'platform'
  embedded?: boolean
  onOpenPlatformBaseline?: (assetId?: string) => void
  onRefresh: () => Promise<void>
  onNotify: (msg: string, isError?: boolean) => void
}

type ScopeView = 'effective' | 'project' | 'team'
type KindFilter = 'all' | HarnessKind
type DetailTab = 'content' | 'scope' | 'versions'
type ImportMode = 'markdown' | 'zip' | 'dir'

const MAX_RULE_BYTES = 256 * 1024
const MAX_BUNDLE_BYTES = 4 * 1024 * 1024

const STAGE_LABELS: Record<string, string> = {
  clarify: '需求澄清',
  plan: '技术方案',
  implement: '开发实现',
  accept: '人工验收',
}

const BIND_STAGE_OPTIONS: { value: '' | StageKey; label: string }[] = [
  { value: '', label: '全阶段通用（所有阶段生效）' },
  { value: 'clarify', label: '需求澄清 (clarify)' },
  { value: 'plan', label: '技术方案 (plan)' },
  { value: 'implement', label: '开发实现 (implement)' },
  { value: 'accept', label: '人工验收 (accept)' },
]

const RESOLVE_STAGE_OPTIONS: { value: '' | StageKey; label: string }[] = [
  { value: 'implement', label: '模拟阶段：开发实现 (implement)' },
  { value: 'clarify', label: '模拟阶段：需求澄清 (clarify)' },
  { value: 'plan', label: '模拟阶段：技术方案 (plan)' },
  { value: 'accept', label: '模拟阶段：人工验收 (accept)' },
  { value: '', label: '仅全局未限定阶段的规则' },
]

function primaryEntryPath(kind: HarnessKind): string {
  return kind === 'skill' ? 'SKILL.md' : 'RULE.md'
}

function normalizeClientRelPath(raw: string): string | null {
  if (!raw || raw.includes('\0')) return null
  const p = raw.trim().replace(/\\/g, '/')
  if (!p || p.startsWith('/') || /^[A-Za-z]:/.test(p)) return null
  const parts = p.split('/').filter((seg) => seg !== '' && seg !== '.')
  if (parts.length === 0 || parts.some((seg) => seg === '..')) return null
  return parts.join('/')
}

function sortBundleFiles(kind: HarnessKind, files: HarnessFile[]): HarnessFile[] {
  const entry = primaryEntryPath(kind)
  return [...files].sort((a, b) => {
    if (a.path === entry) return -1
    if (b.path === entry) return 1
    return a.path.localeCompare(b.path)
  })
}

function getPrimaryContent(bundle?: { files?: HarnessFile[] }): string {
  const files = bundle?.files ?? []
  if (files.length === 0) return ''
  const primary =
    files.find((f) => f.path === 'RULE.md' || f.path === 'SKILL.md') ?? files[0]
  return primary?.content ?? ''
}

function fileByteSize(f: HarnessFile): number {
  if (f.base64Content) {
    const clean = f.base64Content.replace(/\s+/g, '')
    const pad = clean.endsWith('==') ? 2 : clean.endsWith('=') ? 1 : 0
    return Math.max(0, Math.floor((clean.length * 3) / 4) - pad)
  }
  return utf8Bytes(f.content ?? '')
}

function bundleByteSize(files: HarnessFile[]): number {
  return files.reduce((sum, f) => sum + fileByteSize(f), 0)
}

function bundleSignature(files: HarnessFile[]): string {
  const normalized = [...files]
    .map((f) => ({
      path: f.path,
      content: f.base64Content ? '' : f.content ?? '',
      base64Content: (f.base64Content ?? '').trim(),
      executable: Boolean(f.executable),
    }))
    .sort((a, b) => a.path.localeCompare(b.path))
  return JSON.stringify(normalized)
}

function utf8Bytes(text: string): number {
  return new TextEncoder().encode(text).length
}

// Go's strings.TrimSpace uses the Unicode White_Space property.
function trimRuleSpace(text: string): string {
  return text.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '')
}

function trimRuleSectionBlankLines(text: string): string {
  const stripped = text
    .replace(/^(?:(?:(?![\r\n])\p{White_Space})*\r?\n)+|(?:\r?\n(?:(?![\r\n])\p{White_Space})*)+$/gu, '')
    .replace(/\r+$/, '')
  return trimRuleSpace(stripped) ? stripped : ''
}

function scanRuleSections(content: string) {
  let mandatory = ''
  let reference = ''
  let inReference = false
  let hasMandatoryHeading = false
  let hasReferenceHeading = false
  let fence = ''
  for (const line of content.split(/(?<=\n)/)) {
    if (/^(?: {4}| {0,3}\t)/.test(line)) {
      if (inReference) reference += line
      else mandatory += line
      continue
    }
    const text = line.replace(/^ +|\p{White_Space}+$/gu, '')
    if (fence) {
      if (text.startsWith(fence) && /^(`+|~+)$/.test(text)) fence = ''
    } else {
      const marker = /^(`{3,}|~{3,})/.exec(text)?.[0]
      if (marker) {
        if (marker[0] === '~' || !text.slice(marker.length).includes('`')) fence = marker
      } else if (/^##[ \t]/.test(text)) {
        const title = trimRuleSpace(text.slice(2))
        if (title === '强制条款' || title === '参考说明') {
          inReference = title === '参考说明'
          if (inReference) hasReferenceHeading = true
          else hasMandatoryHeading = true
          continue
        }
      }
    }
    if (inReference) reference += line
    else mandatory += line
  }
  return { mandatory: trimRuleSectionBlankLines(mandatory), reference: trimRuleSectionBlankLines(reference), hasMandatoryHeading, hasReferenceHeading }
}

export function splitRulePreviewBytes(content: string): { hasSplit: boolean; mandatoryBytes: number; refBytes: number } {
  if (content.includes('参考说明')) {
    const { mandatory, reference, hasReferenceHeading } = scanRuleSections(content)
    if (hasReferenceHeading && mandatory && reference) {
      return { hasSplit: true, mandatoryBytes: utf8Bytes(mandatory), refBytes: utf8Bytes(reference) }
    }
  }
  return { hasSplit: false, mandatoryBytes: utf8Bytes(content), refBytes: 0 }
}

export function buildRuleSplitScaffold(existing: string): string {
  const { hasMandatoryHeading, hasReferenceHeading } = scanRuleSections(existing)
  if (hasReferenceHeading) return existing
  const reference = '\n\n## 参考说明\n\n- 在此补充背景说明、示例或排查建议，Agent 可按需调用 read_rule 查阅。\n'
  if (hasMandatoryHeading) return existing + reference
  const mandatory = trimRuleSectionBlankLines(existing) || '- 在此填写 Agent 必须遵守的条款。'
  return `## 强制条款\n\n${mandatory}${reference}`
}

function formatByteSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`
}

function encodeBytesBase64(bytes: Uint8Array): string {
  let binary = ''
  const chunk = 0x8000
  for (let i = 0; i < bytes.length; i += chunk) {
    binary += String.fromCharCode(...bytes.subarray(i, i + chunk))
  }
  return btoa(binary)
}

async function readBrowserFileToHarnessFile(file: File, relPath: string): Promise<HarnessFile> {
  const buf = new Uint8Array(await file.arrayBuffer())
  const hasNul = buf.some((b) => b === 0)
  if (!hasNul) {
    try {
      const text = new TextDecoder('utf-8', { fatal: true }).decode(buf)
      return { path: relPath, content: text, executable: false }
    } catch {
      // Fall through to binary base64 storage.
    }
  }
  return {
    path: relPath,
    base64Content: encodeBytesBase64(buf),
    executable: false,
  }
}

function isMarkdownPath(p: string): boolean {
  const lower = p.toLowerCase()
  return lower.endsWith('.md') || lower.endsWith('.markdown')
}

function releaseStatusMeta(asset: HarnessAsset): { label: string; cls: string } {
  if (!asset.publishedVersionId || !asset.publishedVersionNo) {
    return { label: '草稿 · 尚未发布', cls: 'warn' }
  }
  if (asset.hasUnpublishedChanges) {
    return { label: `已发布 v${asset.publishedVersionNo} · 有草稿`, cls: 'accent' }
  }
  return { label: `已发布 v${asset.publishedVersionNo}`, cls: 'ok' }
}

function formatBindingLabel(b: HarnessBinding, projectName?: string): string {
  const parts: string[] = []
  if (!b.projectId) {
    parts.push('团队共享默认')
  } else {
    parts.push(projectName ? `项目：${projectName}` : `项目 (${b.projectId.slice(0, 8)})`)
  }
  if (b.repoKey) parts.push(`仓库：${b.repoKey}`)
  if (b.stageKey) parts.push(`阶段：${STAGE_LABELS[b.stageKey] ?? b.stageKey}`)
  else parts.push('全部阶段')
  if (b.sopKey) parts.push(`SOP：${b.sopKey}`)
  if (b.stepKey) parts.push(`步骤：${b.stepKey}`)
  if (b.mode === 'pinned') parts.push('Pinned 固定展开')
  return parts.join(' · ')
}

function summarizeBindings(bindings: HarnessBinding[]): string {
  if (bindings.length === 0) return '仅入库，未绑定自动投放'
  const teamDefault = bindings.some(
    (b) => !b.projectId && !b.stageKey && !b.repoKey && !b.sopKey && !b.stepKey,
  )
  const hasPinned = bindings.some((b) => b.mode === 'pinned')
  if (teamDefault && bindings.length === 1) {
    return hasPinned ? '团队全局默认生效 (Pinned)' : '团队全局默认生效'
  }
  const stages = Array.from(
    new Set(bindings.map((b) => (b.stageKey ? STAGE_LABELS[b.stageKey] ?? b.stageKey : '全阶段'))),
  )
  return `${bindings.length} 条适用规则（${stages.slice(0, 2).join('、')}${stages.length > 2 ? ' 等' : ''}）${hasPinned ? ' · 含 Pinned' : ''}`
}

interface DiffRow {
  kind: 'same' | 'add' | 'del'
  oldLn?: number
  newLn?: number
  text: string
}

function buildLineDiff(beforeText: string, afterText: string): DiffRow[] {
  const a = beforeText.split('\n')
  const b = afterText.split('\n')
  const maxLines = 240
  if (a.length > maxLines || b.length > maxLines) {
    return [
      ...a.slice(0, 60).map((t, i) => ({ kind: 'del' as const, oldLn: i + 1, text: t })),
      ...b.slice(0, 60).map((t, i) => ({ kind: 'add' as const, newLn: i + 1, text: t })),
    ]
  }
  const n = a.length
  const m = b.length
  const dp: number[][] = Array.from({ length: n + 1 }, () => Array(m + 1).fill(0))
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) {
      dp[i][j] = a[i] === b[j] ? 1 + dp[i + 1][j + 1] : Math.max(dp[i + 1][j], dp[i][j + 1])
    }
  }
  const rows: DiffRow[] = []
  let i = 0
  let j = 0
  while (i < n && j < m) {
    if (a[i] === b[j]) {
      rows.push({ kind: 'same', oldLn: i + 1, newLn: j + 1, text: a[i] })
      i++
      j++
    } else if (dp[i + 1][j] >= dp[i][j + 1]) {
      rows.push({ kind: 'del', oldLn: i + 1, text: a[i] })
      i++
    } else {
      rows.push({ kind: 'add', newLn: j + 1, text: b[j] })
      j++
    }
  }
  while (i < n) {
    rows.push({ kind: 'del', oldLn: i + 1, text: a[i] })
    i++
  }
  while (j < m) {
    rows.push({ kind: 'add', newLn: j + 1, text: b[j] })
    j++
  }
  return rows
}

interface BundleFileDiffItem {
  path: string
  change: 'added' | 'removed' | 'modified' | 'same'
  before?: HarnessFile
  after?: HarnessFile
}

function diffBundleFiles(beforeFiles: HarnessFile[], afterFiles: HarnessFile[]): BundleFileDiffItem[] {
  const beforeMap = new Map(beforeFiles.map((f) => [f.path, f]))
  const afterMap = new Map(afterFiles.map((f) => [f.path, f]))
  const allPaths = Array.from(new Set([...beforeMap.keys(), ...afterMap.keys()])).sort()
  return allPaths.map((p) => {
    const bf = beforeMap.get(p)
    const af = afterMap.get(p)
    if (!bf && af) return { path: p, change: 'added', after: af }
    if (bf && !af) return { path: p, change: 'removed', before: bf }
    const same =
      (bf?.content ?? '') === (af?.content ?? '') &&
      (bf?.base64Content ?? '') === (af?.base64Content ?? '') &&
      Boolean(bf?.executable) === Boolean(af?.executable)
    return { path: p, change: same ? 'same' : 'modified', before: bf, after: af }
  })
}

export function HarnessView({
  initialAssetId,
  project,
  assets,
  bindings,
  scopeMode = 'project',
  embedded = false,
  onOpenPlatformBaseline,
  onRefresh,
  onNotify,
}: Props) {
  const isPlatformMode = scopeMode === 'platform'
  const [scopeView, setScopeView] = useState<ScopeView>(() =>
    scopeMode === 'platform' ? 'team' : 'effective',
  )
  const [kindFilter, setKindFilter] = useState<KindFilter>('all')
  const [query, setQuery] = useState('')
  const [guideExpanded, setGuideExpanded] = useState<boolean | null>(null)
  const guideVisible = guideExpanded ?? assets.length === 0

  const [selectedAssetId, setSelectedAssetId] = useState<string | null>(initialAssetId ?? null)
  const [createMenuOpen, setCreateMenuOpen] = useState(false)
  const createMenuRoot = usePopoverDismiss(createMenuOpen, setCreateMenuOpen)
  const [createRuleOpen, setCreateRuleOpen] = useState(false)
  const [createSkillOpen, setCreateSkillOpen] = useState(false)
  const [importOpen, setImportOpen] = useState(false)

  useEffect(() => {
    if (initialAssetId) setSelectedAssetId(initialAssetId)
  }, [initialAssetId])

  const bindingsByAsset = useMemo(() => {
    const map = new Map<string, HarnessBinding[]>()
    for (const b of bindings) {
      const list = map.get(b.assetId) ?? []
      list.push(b)
      map.set(b.assetId, list)
    }
    return map
  }, [bindings])

  const effectiveAssets = useMemo(() => {
    const pid = project?.id ?? ''
    return assets.filter((a) => {
      if (a.projectId) return a.projectId === pid
      const ab = bindingsByAsset.get(a.id) ?? []
      return ab.some((b) => !b.projectId || (pid !== '' && b.projectId === pid))
    })
  }, [assets, bindingsByAsset, project?.id])

  const projectOwnAssets = useMemo(() => {
    const pid = project?.id ?? ''
    return pid ? assets.filter((a) => a.projectId === pid) : []
  }, [assets, project?.id])

  const teamAssets = useMemo(() => assets.filter((a) => !a.projectId), [assets])

  const activeScopeView: ScopeView = isPlatformMode ? 'team' : scopeView
  const scopedPool = useMemo(() => {
    if (activeScopeView === 'team') return teamAssets
    if (activeScopeView === 'project') return projectOwnAssets
    return effectiveAssets
  }, [activeScopeView, teamAssets, projectOwnAssets, effectiveAssets])

  const filteredAssets = useMemo(() => {
    const q = query.trim().toLowerCase()
    return scopedPool.filter((a) => {
      if (kindFilter !== 'all' && a.kind !== kindFilter) return false
      if (!q) return true
      return (
        a.name.toLowerCase().includes(q) ||
        a.slug.toLowerCase().includes(q) ||
        (a.description ?? '').toLowerCase().includes(q)
      )
    })
  }, [scopedPool, kindFilter, query])

  const ruleCount = useMemo(
    () => scopedPool.filter((a) => a.kind === 'rule').length,
    [scopedPool],
  )
  const skillCount = useMemo(
    () => scopedPool.filter((a) => a.kind === 'skill').length,
    [scopedPool],
  )

  const headerActions = (
    <>
      <button
        type="button"
        className="btn secondary"
        onClick={() => setImportOpen(true)}
      >
        <Upload size={14} />
        <span>批量导入</span>
      </button>
      <div className="collab-anchor" ref={createMenuRoot}>
        <button
          type="button"
          className="btn primary"
          aria-haspopup="menu"
          aria-expanded={createMenuOpen}
          onClick={() => setCreateMenuOpen((v) => !v)}
        >
          <Plus size={14} />
          <span>新建</span>
          <ChevronDown size={13} />
        </button>
        {createMenuOpen && (
          <div className="collab-popover harness-create-menu" role="menu" aria-label="新建规范或技能">
            <button
              type="button"
              role="menuitem"
              onClick={() => {
                setCreateMenuOpen(false)
                setCreateRuleOpen(true)
              }}
            >
              <ScrollText size={14} />
              <span>新建规范（Rule）</span>
            </button>
            <button
              type="button"
              role="menuitem"
              onClick={() => {
                setCreateMenuOpen(false)
                setCreateSkillOpen(true)
              }}
            >
              <Sparkles size={14} />
              <span>新建技能（Skill）</span>
            </button>
          </div>
        )}
      </div>
    </>
  )

  const mainBody = (
    <>
      {guideVisible && (
        <div id="harness-concept-guide" className="harness-guide-grid" role="note" aria-label="概念区分说明">
          <div className="harness-guide-card">
            <div className="harness-guide-title">
              <span>规范 Rule</span>
              <span className="harness-guide-aside">强制约束</span>
            </div>
            <div className="harness-guide-desc">做事必须遵守什么约定？例：公开接口变更须兼容已有调用方。</div>
          </div>
          <div className="harness-guide-card">
            <div className="harness-guide-title">
              <span>技能 Skill</span>
              <span className="harness-guide-aside">方法包</span>
            </div>
            <div className="harness-guide-desc">包含 SKILL.md 与配套脚本/参考资料，默认按需 read_skill，或设为 Pinned。</div>
          </div>
          <div className="harness-guide-card">
            <div className="harness-guide-title">
              <span>知识 Knowledge</span>
              <span className="harness-guide-aside">经验背景</span>
            </div>
            <div className="harness-guide-desc">业务为何这样设计、过去踩过什么坑？按需召回参考。</div>
          </div>
          <div className="harness-guide-card">
            <div className="harness-guide-title">步骤指令 SOP</div>
            <div className="harness-guide-desc">这一步具体完成什么、交出什么？在阶段 SOP 编辑器里维护。</div>
          </div>
        </div>
      )}

      <div className="filter-bar">
        <div className="seg-tabs" role="tablist" aria-label="类型筛选">
          <button
            type="button"
            role="tab"
            aria-selected={kindFilter === 'all'}
            className={`seg-tab ${kindFilter === 'all' ? 'active' : ''}`}
            onClick={() => setKindFilter('all')}
          >
            <span>全部</span>
            <span className="seg-tab-count tabular-nums">{ruleCount + skillCount}</span>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={kindFilter === 'rule'}
            className={`seg-tab ${kindFilter === 'rule' ? 'active' : ''}`}
            onClick={() => setKindFilter('rule')}
          >
            <span>规范 Rule</span>
            <span className="seg-tab-count tabular-nums">{ruleCount}</span>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={kindFilter === 'skill'}
            className={`seg-tab ${kindFilter === 'skill' ? 'active' : ''}`}
            onClick={() => setKindFilter('skill')}
          >
            <span>技能 Skill</span>
            <span className="seg-tab-count tabular-nums">{skillCount}</span>
          </button>
        </div>

        <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
          <div className="search-box">
            <Search size={13} />
            <input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="按名称、slug 或说明搜索…"
            />
          </div>
          <button
            type="button"
            className="btn ghost sm"
            aria-controls="harness-concept-guide"
            aria-expanded={guideVisible}
            onClick={() => setGuideExpanded(!guideVisible)}
          >
            {guideVisible ? '收起说明' : '概念说明'}
          </button>
        </div>
      </div>

      {filteredAssets.length === 0 ? (
        <div className="empty-state">
          <ScrollText size={26} />
          <h3>
            {query.trim()
              ? '没有匹配的规范或技能'
              : activeScopeView === 'team'
                ? isPlatformMode
                  ? '暂无团队基线规范或技能'
                  : '当前项目暂无生效的团队继承规范或技能'
                : activeScopeView === 'project'
                  ? '本项目暂无私有规范或技能'
                  : '当前项目暂无生效规范或技能'}
          </h3>
          <p>
            {isPlatformMode
              ? '可点击右上角「新建」或「批量导入」创建跨项目生效的团队基线资产或导入 Skill ZIP 包。'
              : activeScopeView === 'team'
                ? '此处只读展示来自平台团队基线的规范与技能，如需修改请前往「平台设置 → 团队基线」。'
                : '可点击右上角「新建」或「批量导入」为本项目添加私有规范或技能（支持 SKILL.md 或 .zip 压缩包）。'}
          </p>
        </div>
      ) : (
        <div className="list-table">
          {filteredAssets.map((a) => {
            const st = releaseStatusMeta(a)
            const assetBindings = bindingsByAsset.get(a.id) ?? []
            const files = a.draftBundle?.files ?? []
            const totalBytes = bundleByteSize(files)
            return (
              <div
                key={a.id}
                className="list-row"
                onClick={() => setSelectedAssetId(a.id)}
              >
                <div className="list-row-main">
                  <div style={{ display: 'flex', alignItems: 'center', gap: 7, flexWrap: 'wrap' }}>
                    <span className="list-row-title">{a.name}</span>
                    {a.name.trim().toLowerCase() !== a.slug.trim().toLowerCase() && (
                      <code className="harness-slug-inline">{a.slug}</code>
                    )}
                    <span className={`tag ${st.cls}`}>{st.label}</span>
                  </div>
                  <div className="list-row-sub" style={{ marginTop: 3 }}>
                    {a.kind === 'skill' ? '技能 Skill' : '规范 Rule'}
                    {a.kind === 'skill' && files.length > 0 && ` · ${files.length} 文件`}
                    {' · '}
                    {a.projectId
                      ? '项目私有'
                      : isPlatformMode
                        ? '平台团队基线'
                        : '继承自平台（只读）'}
                  </div>
                  <div className="list-row-sub">
                    {a.description ? `${a.description} · ` : ''}
                    {summarizeBindings(assetBindings)}
                  </div>
                </div>
                <div className="list-row-meta">
                  <span className="tabular-nums">{formatByteSize(totalBytes)}</span>
                </div>
              </div>
            )
          })}
        </div>
      )}
    </>
  )

  const lockedCreateScope: 'project' | 'team' = isPlatformMode ? 'team' : 'project'
  const modals = (
    <>
      {selectedAssetId && (
        <HarnessDetailDrawer
          assetId={selectedAssetId}
          project={project}
          scopeMode={scopeMode}
          onOpenPlatformBaseline={onOpenPlatformBaseline}
          onClose={() => setSelectedAssetId(null)}
          onChanged={async () => {
            await onRefresh()
          }}
          onNotify={onNotify}
        />
      )}

      {createRuleOpen && (
        <CreateRuleModal
          project={project}
          defaultScope={lockedCreateScope}
          lockedScope={lockedCreateScope}
          onClose={() => setCreateRuleOpen(false)}
          onCreated={async (created) => {
            setCreateRuleOpen(false)
            await onRefresh()
            setSelectedAssetId(created.id)
            onNotify(`已创建规范「${created.name}」草稿`)
          }}
          onNotify={onNotify}
        />
      )}

      {createSkillOpen && (
        <CreateSkillModal
          project={project}
          defaultScope={lockedCreateScope}
          lockedScope={lockedCreateScope}
          onClose={() => setCreateSkillOpen(false)}
          onCreated={async (createdAssets) => {
            setCreateSkillOpen(false)
            await onRefresh()
            if (createdAssets.length === 1) {
              setSelectedAssetId(createdAssets[0].id)
              onNotify(`已创建技能「${createdAssets[0].name}」草稿`)
            } else {
              onNotify(`已创建 ${createdAssets.length} 个技能草稿`)
            }
          }}
          onNotify={onNotify}
        />
      )}

      {importOpen && (
        <HarnessImportModal
          project={project}
          defaultScope={lockedCreateScope}
          lockedScope={lockedCreateScope}
          onClose={() => setImportOpen(false)}
          onImported={async (count) => {
            setImportOpen(false)
            await onRefresh()
            onNotify(`已导入 ${count} 项资产草稿`)
          }}
          onNotify={onNotify}
        />
      )}
    </>
  )

  if (embedded) {
    return (
      <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
        <div className="platform-baseline-toolbar">
          <div>
            <div className="section-heading" style={{ marginBottom: 2 }}>
              团队规范与技能基线（Rule / Skill）
            </div>
            <p className="muted" style={{ fontSize: 12.5, margin: 0 }}>
              面向所有研发项目共享生效或按条件自动投放，修改发布后将在后续阶段激活时冻结生效。
            </p>
          </div>
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexShrink: 0 }}>
            {headerActions}
          </div>
        </div>
        {mainBody}
        {modals}
      </div>
    )
  }

  return (
    <div className="page-shell">
      <header className="page-header">
        <div className="page-header-title">
          <h1>{isPlatformMode ? '团队规范与技能' : '规范与技能'}</h1>
          <span className="page-header-sub">
            {isPlatformMode
              ? '平台团队共享 Harness 资产基线（版本冻结、按需展开、跨项目生效）'
              : `${project ? `${project.name} · ` : ''}本项目规范与技能（继承平台团队基线只读可见，可新增项目私有规则）`}
          </span>
        </div>
        <div className="page-header-actions">{headerActions}</div>
      </header>

      {!isPlatformMode && (
        <div className="page-tabs-bar">
          <div className="underline-tabs" role="tablist" aria-label="资产作用域筛选">
            <button
              type="button"
              role="tab"
              aria-selected={scopeView === 'effective'}
              className={`underline-tab ${scopeView === 'effective' ? 'active' : ''}`}
              onClick={() => setScopeView('effective')}
            >
              <span>生效全集</span>
              <span className="seg-tab-count tabular-nums">{effectiveAssets.length}</span>
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={scopeView === 'project'}
              disabled={!project}
              className={`underline-tab ${scopeView === 'project' ? 'active' : ''}`}
              onClick={() => setScopeView('project')}
            >
              <span>本项目</span>
              <span className="seg-tab-count tabular-nums">{projectOwnAssets.length}</span>
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={scopeView === 'team'}
              className={`underline-tab ${scopeView === 'team' ? 'active' : ''}`}
              onClick={() => setScopeView('team')}
            >
              <span>继承自平台</span>
              <span className="seg-tab-count tabular-nums">{teamAssets.length}</span>
            </button>
          </div>
        </div>
      )}

      <div className="page-body">
        <div className="page-container">{mainBody}</div>
      </div>

      {modals}
    </div>
  )
}

function HarnessDetailDrawer({
  assetId,
  project,
  scopeMode = 'project',
  onOpenPlatformBaseline,
  onClose,
  onChanged,
  onNotify,
}: {
  assetId: string
  project: Project | null
  scopeMode?: 'project' | 'platform'
  onOpenPlatformBaseline?: (assetId?: string) => void
  onClose: () => void
  onChanged: () => Promise<void>
  onNotify: (msg: string, isError?: boolean) => void
}) {
  const attachInputRef = useRef<HTMLInputElement | null>(null)
  const [detail, setDetail] = useState<HarnessAssetDetailResponse | null>(null)
  const [loading, setLoading] = useState(true)
  const [tab, setTab] = useState<DetailTab>('content')

  const [name, setName] = useState('')
  const [slug, setSlug] = useState('')
  const [description, setDescription] = useState('')
  const [draftFiles, setDraftFiles] = useState<HarnessFile[]>([])
  const [selectedPath, setSelectedPath] = useState<string>('RULE.md')
  const [previewMode, setPreviewMode] = useState(false)
  const [newFileOpen, setNewFileOpen] = useState(false)
  const [newFilePath, setNewFilePath] = useState('references/')
  const [renamingPath, setRenamingPath] = useState<string | null>(null)
  const [renameDraft, setRenameDraft] = useState('')

  const [saving, setSaving] = useState(false)
  const [publishing, setPublishing] = useState(false)
  const [publishNote, setPublishNote] = useState('')
  const [publishOpen, setPublishOpen] = useState(false)
  const [confirmArchive, setConfirmArchive] = useState(false)

  const [bindTarget, setBindTarget] = useState<'team' | 'project'>('project')
  const [bindStage, setBindStage] = useState<'' | StageKey>('')
  const [bindMode, setBindMode] = useState<HarnessBindingMode>('default')
  const [bindingBusy, setBindingBusy] = useState(false)

  const [resolveStage, setResolveStage] = useState<'' | StageKey>('implement')
  const [resolveRes, setResolveRes] = useState<HarnessStepSnapshot | null>(null)
  const [resolving, setResolving] = useState(false)
  const [expandedVersionId, setExpandedVersionId] = useState<string | null>(null)
  const [selectedDiffPath, setSelectedDiffPath] = useState<string>('')

  const syncFromDetail = useCallback((d: HarnessAssetDetailResponse) => {
    setDetail(d)
    setName(d.asset.name)
    setSlug(d.asset.slug)
    setDescription(d.asset.description ?? '')
    const sorted = sortBundleFiles(d.asset.kind, d.asset.draftBundle?.files ?? [])
    setDraftFiles(sorted)
    const entry = primaryEntryPath(d.asset.kind)
    setSelectedPath((cur) =>
      sorted.some((f) => f.path === cur) ? cur : sorted[0]?.path || entry,
    )
    setBindTarget(d.asset.projectId ? 'project' : 'team')
    setBindMode('default')
    const firstStaged = d.bindings.find((b) => b.stageKey)?.stageKey
    if (firstStaged) setResolveStage(firstStaged)
  }, [])

  const loadDetail = useCallback(async () => {
    setLoading(true)
    try {
      const d = await api.getHarnessAsset(assetId)
      syncFromDetail(d)
    } catch (e) {
      onNotify(`加载资产详情失败：${e instanceof Error ? e.message : String(e)}`, true)
    } finally {
      setLoading(false)
    }
  }, [assetId, onNotify, syncFromDetail])

  useEffect(() => {
    void loadDetail()
  }, [loadDetail])

  const asset = detail?.asset
  const readOnly = scopeMode === 'project' && Boolean(asset && !asset.projectId)
  const isSkill = asset?.kind === 'skill'
  const activeFile = draftFiles.find((f) => f.path === selectedPath) ?? draftFiles[0]
  const activeEntry = asset ? primaryEntryPath(asset.kind) : 'RULE.md'

  const isDirty = Boolean(
    !readOnly &&
      asset &&
      (name !== asset.name ||
        slug !== asset.slug ||
        description !== (asset.description ?? '') ||
        bundleSignature(draftFiles) !== bundleSignature(asset.draftBundle?.files ?? [])),
  )

  const handleSaveDraft = useCallback(async (): Promise<HarnessAsset | null> => {
    if (!asset || readOnly) return null
    setSaving(true)
    try {
      const updated = await api.updateHarnessDraft(asset.id, {
        name: name.trim(),
        slug: slug.trim(),
        description: description.trim(),
        bundle: { files: draftFiles },
      })
      const refreshed = await api.getHarnessAsset(updated.id)
      syncFromDetail(refreshed)
      await onChanged()
      onNotify('已保存草稿')
      return updated
    } catch (e) {
      onNotify(`保存失败：${e instanceof Error ? e.message : String(e)}`, true)
      return null
    } finally {
      setSaving(false)
    }
  }, [asset, description, draftFiles, name, onChanged, onNotify, readOnly, slug, syncFromDetail])

  useEffect(() => {
    const onKeyDown = (ev: KeyboardEvent) => {
      if ((ev.metaKey || ev.ctrlKey) && ev.key.toLowerCase() === 's') {
        ev.preventDefault()
        if (isDirty && !saving) {
          void handleSaveDraft()
        }
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [handleSaveDraft, isDirty, saving])

  function updateActiveFileContent(nextContent: string) {
    if (!activeFile) return
    setDraftFiles((prev) =>
      prev.map((f) =>
        f.path === activeFile.path
          ? { ...f, content: nextContent, base64Content: undefined }
          : f,
      ),
    )
  }

  function toggleFileExecutable(filePath: string) {
    if (filePath === 'SKILL.md' || filePath === 'RULE.md') return
    setDraftFiles((prev) =>
      prev.map((f) => (f.path === filePath ? { ...f, executable: !f.executable } : f)),
    )
  }

  function handleAddEmptyFile() {
    const norm = normalizeClientRelPath(newFilePath)
    if (!norm) {
      onNotify('请输入合法的相对路径，如 references/guide.md 或 scripts/check.sh', true)
      return
    }
    if (draftFiles.some((f) => f.path === norm)) {
      onNotify(`已存在路径 ${norm}`, true)
      return
    }
    const exec = norm.startsWith('scripts/') && norm.endsWith('.sh')
    const nextFile: HarnessFile = { path: norm, content: '', executable: exec }
    setDraftFiles((prev) => sortBundleFiles('skill', [...prev, nextFile]))
    setSelectedPath(norm)
    setNewFileOpen(false)
    setNewFilePath('references/')
    setPreviewMode(false)
  }

  async function handleAttachFiles(fileList: FileList | null) {
    if (!fileList || fileList.length === 0) return
    const incoming: HarnessFile[] = []
    for (const file of Array.from(fileList)) {
      const folderPrefix =
        activeFile?.path.includes('/') ? activeFile.path.slice(0, activeFile.path.lastIndexOf('/') + 1) : 'references/'
      const defaultPath = file.name.toLowerCase() === 'skill.md' ? 'SKILL.md' : folderPrefix + file.name
      const norm = normalizeClientRelPath(defaultPath)
      if (!norm) continue
      incoming.push(await readBrowserFileToHarnessFile(file, norm))
    }
    if (incoming.length === 0) return
    setDraftFiles((prev) => {
      const nextMap = new Map(prev.map((f) => [f.path, f]))
      for (const nf of incoming) {
        nextMap.set(nf.path, nf)
      }
      return sortBundleFiles('skill', Array.from(nextMap.values()))
    })
    setSelectedPath(incoming[0].path)
    if (attachInputRef.current) attachInputRef.current.value = ''
    onNotify(`已加入 ${incoming.length} 个文件到草稿，请记得点击保存`)
  }

  function handleDeleteFile(filePath: string) {
    if (filePath === activeEntry) {
      onNotify(`入口文件 ${activeEntry} 不可删除`, true)
      return
    }
    setDraftFiles((prev) => {
      const next = prev.filter((f) => f.path !== filePath)
      if (selectedPath === filePath) {
        setSelectedPath(next[0]?.path ?? activeEntry)
      }
      return next
    })
  }

  function handleCommitRename(oldPath: string) {
    setRenamingPath(null)
    if (oldPath === activeEntry) return
    const norm = normalizeClientRelPath(renameDraft)
    if (!norm) {
      onNotify('文件名或相对路径不合法', true)
      return
    }
    if (norm === oldPath) return
    if (draftFiles.some((f) => f.path === norm)) {
      onNotify(`目标路径 ${norm} 已存在`, true)
      return
    }
    setDraftFiles((prev) =>
      sortBundleFiles(
        'skill',
        prev.map((f) => (f.path === oldPath ? { ...f, path: norm } : f)),
      ),
    )
    if (selectedPath === oldPath) setSelectedPath(norm)
  }

  async function handlePublish() {
    if (!asset) return
    setPublishing(true)
    try {
      if (isDirty) {
        const saved = await handleSaveDraft()
        if (!saved) return
      }
      const res = await api.publishHarnessAsset(asset.id, publishNote.trim())
      setPublishOpen(false)
      setPublishNote('')
      const refreshed = await api.getHarnessAsset(asset.id)
      syncFromDetail(refreshed)
      await onChanged()
      onNotify(
        res.createdVersion
          ? `已发布新版本 v${res.version.versionNo}`
          : `内容与当前已发布版本 v${res.version.versionNo} 一致，未重复生成版本`,
      )
    } catch (e) {
      onNotify(`发布失败：${e instanceof Error ? e.message : String(e)}`, true)
    } finally {
      setPublishing(false)
    }
  }

  async function handleArchive() {
    if (!asset) return
    try {
      await api.archiveHarnessAsset(asset.id)
      await onChanged()
      onNotify(`已归档「${asset.name}」`)
      onClose()
    } catch (e) {
      onNotify(`归档失败：${e instanceof Error ? e.message : String(e)}`, true)
    }
  }

  async function handleAddBinding() {
    if (!asset) return
    const targetPid = asset.projectId
      ? asset.projectId
      : bindTarget === 'project'
        ? project?.id || ''
        : ''
    if (bindTarget === 'project' && !targetPid) {
      onNotify('请先在左侧选择目标项目', true)
      return
    }
    setBindingBusy(true)
    try {
      await api.createHarnessBinding({
        projectId: targetPid,
        assetId: asset.id,
        stageKey: bindStage,
        mode: asset.kind === 'skill' ? bindMode : 'default',
      })
      const refreshed = await api.getHarnessAsset(asset.id)
      syncFromDetail(refreshed)
      await onChanged()
      onNotify('已添加适用范围绑定')
    } catch (e) {
      onNotify(`绑定失败：${e instanceof Error ? e.message : String(e)}`, true)
    } finally {
      setBindingBusy(false)
    }
  }

  async function handleDeleteBinding(bindingId: string) {
    if (!asset) return
    try {
      await api.deleteHarnessBinding(bindingId)
      const refreshed = await api.getHarnessAsset(asset.id)
      syncFromDetail(refreshed)
      await onChanged()
      onNotify('已移除绑定')
    } catch (e) {
      onNotify(`移除绑定失败：${e instanceof Error ? e.message : String(e)}`, true)
    }
  }

  async function handlePreviewResolve() {
    if (!project) {
      onNotify('请先在左侧选择一个项目以预览实际生效结果', true)
      return
    }
    setResolving(true)
    try {
      const snap = await api.resolveHarness({
        projectId: project.id,
        stageKey: resolveStage,
      })
      setResolveRes(snap)
    } catch (e) {
      onNotify(`解析生效结果失败：${e instanceof Error ? e.message : String(e)}`, true)
    } finally {
      setResolving(false)
    }
  }

  const totalBundleBytes = bundleByteSize(draftFiles)
  const activeBytes = activeFile ? fileByteSize(activeFile) : 0
  const ruleSplit = asset?.kind === 'rule' && activeFile ? splitRulePreviewBytes(activeFile.content ?? '') : null
  const hasReferenceHeading = ruleSplit?.hasSplit || (ruleSplit && activeFile?.content?.includes('参考说明') && scanRuleSections(activeFile.content).hasReferenceHeading)
  const overRuleBudget = asset?.kind === 'rule' && (ruleSplit?.hasSplit ? ruleSplit.mandatoryBytes : activeBytes) > MAX_RULE_BYTES
  const overSkillBudget = isSkill && totalBundleBytes > MAX_BUNDLE_BYTES
  const publishedVer = detail?.versions.find((v) => v.id === asset?.publishedVersionId) ?? detail?.versions[0]

  const changedBundleFiles = useMemo(() => {
    if (!asset?.hasUnpublishedChanges || !publishedVer) return []
    return diffBundleFiles(publishedVer.bundle?.files ?? [], draftFiles).filter((d) => d.change !== 'same')
  }, [asset?.hasUnpublishedChanges, draftFiles, publishedVer])

  const activeDiffItem =
    changedBundleFiles.find((d) => d.path === selectedDiffPath) ?? changedBundleFiles[0]
  const diffRows = useMemo(() => {
    if (!activeDiffItem) return []
    const isBin = Boolean(activeDiffItem.before?.base64Content || activeDiffItem.after?.base64Content)
    if (isBin) return []
    return buildLineDiff(activeDiffItem.before?.content ?? '', activeDiffItem.after?.content ?? '')
  }, [activeDiffItem])

  const status = asset ? releaseStatusMeta(asset) : null

  return (
    <div className="backdrop" onClick={onClose}>
      <aside className="drawer harness-drawer" onClick={(e) => e.stopPropagation()}>
        <div className="drawer-head">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
            <h2 style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
              {asset ? asset.name : '加载中…'}
            </h2>
            {asset && (
              <>
                <span className={`tag ${asset.kind === 'skill' ? 'accent' : ''}`}>
                  {asset.kind === 'skill' ? '技能 Skill' : '规范 Rule'}
                </span>
                <span className={`tag ${asset.projectId ? '' : 'info'}`}>
                  {asset.projectId ? '项目私有' : '团队共享'}
                </span>
                {status && <span className={`tag ${status.cls}`}>{status.label}</span>}
              </>
            )}
          </div>
          <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
            {asset && !readOnly && (
              <>
                <button
                  type="button"
                  className="btn sm secondary"
                  disabled={!isDirty || saving}
                  onClick={() => void handleSaveDraft()}
                  title="保存草稿 (⌘/Ctrl+S)"
                >
                  <span>{saving ? '保存中…' : isDirty ? '保存草稿 *' : '已保存'}</span>
                </button>
                <button
                  type="button"
                  className="btn sm primary"
                  disabled={publishing || (!asset.hasUnpublishedChanges && !isDirty && Boolean(asset.publishedVersionId))}
                  onClick={() => setPublishOpen((v) => !v)}
                >
                  <Check size={13} />
                  <span>发布版本</span>
                </button>
              </>
            )}
            <button type="button" className="icon-btn" onClick={onClose} title="关闭">
              <X size={15} />
            </button>
          </div>
        </div>

        <div className="harness-drawer-tabs">
          <div className="underline-tabs">
            <button
              type="button"
              className={`underline-tab ${tab === 'content' ? 'active' : ''}`}
              onClick={() => setTab('content')}
            >
              <FileText size={13} />
              <span>内容{isSkill ? ` (${draftFiles.length} 文件)` : ''}</span>
            </button>
            <button
              type="button"
              className={`underline-tab ${tab === 'scope' ? 'active' : ''}`}
              onClick={() => setTab('scope')}
            >
              <Layers size={13} />
              <span>适用范围 ({detail?.bindings.length ?? 0})</span>
            </button>
            <button
              type="button"
              className={`underline-tab ${tab === 'versions' ? 'active' : ''}`}
              onClick={() => setTab('versions')}
            >
              <Sparkles size={13} />
              <span>版本 ({detail?.versions.length ?? 0})</span>
            </button>
          </div>
        </div>

        <div className="drawer-body">
          {loading || !asset ? (
            <div className="sb-empty" style={{ padding: 24, textAlign: 'center' }}>
              正在读取资产详情…
            </div>
          ) : (
            <>
              {readOnly && (
                <div className="platform-readonly-banner">
                  <span>此资产继承自平台团队基线，项目视角仅支持只读查看。</span>
                  {onOpenPlatformBaseline && (
                    <button
                      type="button"
                      className="link-btn"
                      onClick={() => {
                        onClose()
                        onOpenPlatformBaseline(asset.id)
                      }}
                    >
                      <span>前往平台设置维护</span>
                      <ArrowUpRight size={12} />
                    </button>
                  )}
                </div>
              )}
              {!readOnly && !asset.projectId && (
                <div className="harness-impact-banner">
                  当前为<strong>团队基线资产</strong>：发布新版本后，已采用该规则/技能的所有项目将在后续阶段激活时冻结生效。
                </div>
              )}

              {publishOpen && (
                <div className="harness-section-card">
                  <div className="harness-section-title">
                    确认发布为不可变版本（将固化为 v{(asset.publishedVersionNo ?? 0) + 1}）
                  </div>
                  <div className="field-group" style={{ marginBottom: 10 }}>
                    <label className="field-label">变更说明（可选）</label>
                    <input
                      className="input"
                      value={publishNote}
                      onChange={(e) => setPublishNote(e.target.value)}
                      placeholder="例如：补充校验脚本与 references 文档"
                    />
                  </div>
                  <div style={{ display: 'flex', justifyContent: 'flex-end', gap: 8 }}>
                    <button
                      type="button"
                      className="btn sm ghost"
                      onClick={() => setPublishOpen(false)}
                    >
                      取消
                    </button>
                    <button
                      type="button"
                      className="btn sm primary"
                      disabled={publishing}
                      onClick={() => void handlePublish()}
                    >
                      {publishing ? '发布中…' : '确认发布'}
                    </button>
                  </div>
                </div>
              )}

              {tab === 'content' && (
                <div>
                  <div
                    style={{
                      display: 'grid',
                      gridTemplateColumns: '1fr 1fr',
                      gap: 10,
                      marginBottom: 12,
                    }}
                  >
                    <div>
                      <label className="field-label">资产名称</label>
                      <input
                        className="input"
                        value={name}
                        readOnly={readOnly}
                        onChange={(e) => setName(e.target.value)}
                      />
                    </div>
                    <div>
                      <label className="field-label">唯一标识 Slug</label>
                      <input
                        className="input mono"
                        value={slug}
                        readOnly={readOnly}
                        onChange={(e) => setSlug(e.target.value)}
                      />
                    </div>
                  </div>

                  <div className="field-group">
                    <label className="field-label">
                      简短说明（用于列表识别与按需技能摘要匹配）
                    </label>
                    <input
                      className="input"
                      value={description}
                      readOnly={readOnly}
                      onChange={(e) => setDescription(e.target.value)}
                      placeholder="一句话概括这条规范的约束边界或适用场景"
                    />
                  </div>

                  {!isSkill ? (
                    <div className="field-group">
                      <div className="harness-editor-bar">
                        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                          <label className="field-label" style={{ margin: 0 }}>
                            RULE.md 正文
                          </label>
                          <span
                            className={`tag mono ${overRuleBudget ? 'danger' : ''}`}
                            title="单轮规范投放上限 256 KB"
                          >
                            {ruleSplit?.hasSplit
                              ? `首轮强制 ${ruleSplit.mandatoryBytes.toLocaleString()} B · 参考按需 ${ruleSplit.refBytes.toLocaleString()} B`
                              : `${activeBytes.toLocaleString()} B / 262,144 B`}
                          </span>
                        </div>
                        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                          {!readOnly && !previewMode && !hasReferenceHeading && (
                            <button type="button" className="btn ghost sm" onClick={() => updateActiveFileContent(buildRuleSplitScaffold(activeFile?.content ?? ''))}>
                              插入分层模板
                            </button>
                          )}
                          <div className="seg-tabs">
                          <button
                            type="button"
                            className={`seg-tab ${!previewMode ? 'active' : ''}`}
                            onClick={() => setPreviewMode(false)}
                          >
                            <Pencil size={12} />
                            <span>{readOnly ? '源码' : '编辑'}</span>
                          </button>
                          <button
                            type="button"
                            className={`seg-tab ${previewMode ? 'active' : ''}`}
                            onClick={() => setPreviewMode(true)}
                          >
                            <Eye size={12} />
                            <span>预览</span>
                          </button>
                          </div>
                        </div>
                      </div>
                      {overRuleBudget && (
                        <div className="activity-harness-err" style={{ marginBottom: 6 }}>
                          当前规范字节数已超出单轮 256 KB 预算上限，投递前请适当精简或拆分为按需 Skill。
                        </div>
                      )}
                      {previewMode ? (
                        <div className="harness-preview-box">
                          <MarkdownRenderer content={(activeFile?.content ?? '') || '*（暂无正文内容）*'} />
                        </div>
                      ) : (
                        <textarea
                          className="textarea harness-code-textarea"
                          value={activeFile?.content ?? ''}
                          readOnly={readOnly}
                          onChange={(e) => updateActiveFileContent(e.target.value)}
                          placeholder="编写执行 Agent 必须严格遵守的项目或团队约定…"
                        />
                      )}
                    </div>
                  ) : (
                    <div className="field-group">
                      <div className="harness-editor-bar">
                        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                          <label className="field-label" style={{ margin: 0 }}>
                            技能包文件树
                          </label>
                          <span className={`tag mono ${overSkillBudget ? 'danger' : ''}`}>
                            {draftFiles.length} 文件 · {formatByteSize(totalBundleBytes)} / 4 MB
                          </span>
                        </div>
                        {activeFile && !activeFile.base64Content && isMarkdownPath(activeFile.path) && (
                          <div className="seg-tabs">
                            <button
                              type="button"
                              className={`seg-tab ${!previewMode ? 'active' : ''}`}
                              onClick={() => setPreviewMode(false)}
                            >
                              <Pencil size={12} />
                              <span>{readOnly ? '源码' : '编辑'}</span>
                            </button>
                            <button
                              type="button"
                              className={`seg-tab ${previewMode ? 'active' : ''}`}
                              onClick={() => setPreviewMode(true)}
                            >
                              <Eye size={12} />
                              <span>预览</span>
                            </button>
                          </div>
                        )}
                      </div>

                      <div className="harness-skill-split">
                        <div className="harness-file-tree">
                          <div className="harness-file-tree-head">
                            <span>包内文件</span>
                            <span className="mono">{draftFiles.length}/128</span>
                          </div>
                          <div className="harness-file-list">
                            {draftFiles.map((f) => {
                              const active = f.path === activeFile?.path
                              const isEntry = f.path === 'SKILL.md'
                              return (
                                <div
                                  key={f.path}
                                  className={`harness-file-item ${active ? 'active' : ''}`}
                                  onClick={() => setSelectedPath(f.path)}
                                >
                                  {renamingPath === f.path ? (
                                    <input
                                      className="input mono"
                                      style={{ height: 24, fontSize: 11.5 }}
                                      autoFocus
                                      value={renameDraft}
                                      onClick={(e) => e.stopPropagation()}
                                      onChange={(e) => setRenameDraft(e.target.value)}
                                      onBlur={() => handleCommitRename(f.path)}
                                      onKeyDown={(e) => {
                                        if (e.key === 'Enter') handleCommitRename(f.path)
                                        if (e.key === 'Escape') setRenamingPath(null)
                                      }}
                                    />
                                  ) : (
                                    <>
                                      <FileCode2 size={12} style={{ flexShrink: 0 }} />
                                      <span className="harness-file-path" title={f.path}>
                                        {f.path}
                                      </span>
                                      {f.executable && <span className="tag mono">+x</span>}
                                      {f.base64Content && <span className="tag mono">bin</span>}
                                      {!readOnly && !isEntry && (
                                        <span
                                          style={{ display: 'inline-flex', gap: 2 }}
                                          onClick={(e) => e.stopPropagation()}
                                        >
                                          <button
                                            type="button"
                                            className="icon-btn"
                                            style={{ width: 20, height: 20 }}
                                            title="重命名路径"
                                            onClick={() => {
                                              setRenamingPath(f.path)
                                              setRenameDraft(f.path)
                                            }}
                                          >
                                            <Pencil size={11} />
                                          </button>
                                          <button
                                            type="button"
                                            className="icon-btn danger"
                                            style={{ width: 20, height: 20 }}
                                            title="删除文件"
                                            onClick={() => handleDeleteFile(f.path)}
                                          >
                                            <Trash2 size={11} />
                                          </button>
                                        </span>
                                      )}
                                    </>
                                  )}
                                </div>
                              )
                            })}
                          </div>

                          {!readOnly && newFileOpen && (
                            <div style={{ padding: 8, borderTop: '1px solid var(--line)' }}>
                              <input
                                className="input mono"
                                style={{ height: 28, fontSize: 12, marginBottom: 6 }}
                                value={newFilePath}
                                onChange={(e) => setNewFilePath(e.target.value)}
                                placeholder="references/guide.md"
                                onKeyDown={(e) => {
                                  if (e.key === 'Enter') handleAddEmptyFile()
                                }}
                              />
                              <div style={{ display: 'flex', justifyContent: 'flex-end', gap: 4 }}>
                                <button
                                  type="button"
                                  className="btn xs ghost"
                                  onClick={() => setNewFileOpen(false)}
                                >
                                  取消
                                </button>
                                <button
                                  type="button"
                                  className="btn xs primary"
                                  onClick={handleAddEmptyFile}
                                >
                                  添加
                                </button>
                              </div>
                            </div>
                          )}

                          {!readOnly && (
                            <div className="harness-file-tree-foot">
                              <button
                                type="button"
                                className="btn xs secondary"
                                onClick={() => setNewFileOpen((v) => !v)}
                              >
                                <FilePlus2 size={12} />
                                <span>新建文件</span>
                              </button>
                              <input
                                ref={attachInputRef}
                                type="file"
                                multiple
                                style={{ display: 'none' }}
                                onChange={(e) => void handleAttachFiles(e.target.files)}
                              />
                              <button
                                type="button"
                                className="btn xs secondary"
                                onClick={() => attachInputRef.current?.click()}
                              >
                                <Upload size={12} />
                                <span>上传附件</span>
                              </button>
                            </div>
                          )}
                        </div>

                        <div>
                          {activeFile ? (
                            <>
                              <div className="harness-editor-bar">
                                <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
                                  <code className="tag mono">{activeFile.path}</code>
                                  <span className="tag mono">{formatByteSize(activeBytes)}</span>
                                </div>
                                {activeFile.path !== 'SKILL.md' && (
                                  <label
                                    style={{
                                      display: 'inline-flex',
                                      alignItems: 'center',
                                      gap: 5,
                                      fontSize: 12,
                                      color: 'var(--ink-2)',
                                      cursor: readOnly ? 'default' : 'pointer',
                                    }}
                                  >
                                    <input
                                      type="checkbox"
                                      disabled={readOnly}
                                      checked={Boolean(activeFile.executable)}
                                      onChange={() => toggleFileExecutable(activeFile.path)}
                                    />
                                    <span>可执行 (+x)</span>
                                  </label>
                                )}
                              </div>

                              {activeFile.base64Content ? (
                                <div className="harness-section-card" style={{ marginTop: 6 }}>
                                  <div className="harness-section-title">二进制附件</div>
                                  <div className="list-row-sub">
                                    文件 <code>{activeFile.path}</code> 为非 UTF-8 二进制资源（{formatByteSize(activeBytes)}），已安全存储 Base64 原始内容并在发布包校验 SHA-256。
                                  </div>
                                </div>
                              ) : previewMode && isMarkdownPath(activeFile.path) ? (
                                <div className="harness-preview-box">
                                  <MarkdownRenderer content={activeFile.content || '*（暂无正文内容）*'} />
                                </div>
                              ) : (
                                <textarea
                                  className="textarea harness-code-textarea"
                                  value={activeFile.content ?? ''}
                                  readOnly={readOnly}
                                  onChange={(e) => updateActiveFileContent(e.target.value)}
                                  placeholder={
                                    activeFile.path === 'SKILL.md'
                                      ? '编写 SKILL.md 方法步骤、适用条件与脚本调用指南…'
                                      : '编辑附件文本内容…'
                                  }
                                />
                              )}
                            </>
                          ) : null}
                        </div>
                      </div>
                    </div>
                  )}
                </div>
              )}

              {tab === 'scope' && (
                <div>
                  <div className="harness-section-card">
                    <div className="harness-section-title">当前适用范围绑定</div>
                    {detail.bindings.length === 0 ? (
                      <div className="list-row-sub">
                        暂未绑定。仅存入资产库不会在任务执行中投放，请在下方添加绑定范围。
                      </div>
                    ) : (
                      <div className="list-table" style={{ marginBottom: 12 }}>
                        {detail.bindings.map((b) => (
                          <div key={b.id} className="list-row" style={{ cursor: 'default' }}>
                            <div className="list-row-main">
                              <div className="list-row-title" style={{ fontSize: 13 }}>
                                {formatBindingLabel(
                                  b,
                                  b.projectId === project?.id ? project.name : undefined,
                                )}
                              </div>
                            </div>
                            {!readOnly && (
                              <button
                                type="button"
                                className="btn xs danger-outline"
                                onClick={() => void handleDeleteBinding(b.id)}
                              >
                                <Trash2 size={12} />
                                <span>移除</span>
                              </button>
                            )}
                          </div>
                        ))}
                      </div>
                    )}

                    {!readOnly && (
                      <>
                        <div className="harness-section-title" style={{ marginTop: 10 }}>
                          新增绑定范围
                        </div>
                        {!asset.projectId && (
                          <div className="radio-cards" style={{ marginBottom: 10 }}>
                            <button
                              type="button"
                              className={`radio-card ${bindTarget === 'team' ? 'active' : ''}`}
                              onClick={() => setBindTarget('team')}
                            >
                              <div className="radio-card-title">团队默认生效</div>
                              <div className="radio-card-desc">所有接入项目在匹配阶段自动携带</div>
                            </button>
                            <button
                              type="button"
                              className={`radio-card ${bindTarget === 'project' ? 'active' : ''}`}
                              onClick={() => setBindTarget('project')}
                            >
                              <div className="radio-card-title">仅绑定当前项目</div>
                              <div className="radio-card-desc">
                                {project ? project.name : '请先在左侧选择项目'}
                              </div>
                            </button>
                          </div>
                        )}

                        {isSkill && (
                          <div className="radio-cards" style={{ marginBottom: 10 }}>
                            <button
                              type="button"
                              className={`radio-card ${bindMode === 'default' ? 'active' : ''}`}
                              onClick={() => setBindMode('default')}
                            >
                              <div className="radio-card-title">按需读取 (Default)</div>
                              <div className="radio-card-desc">
                                首轮仅注入目录摘要，模型按需调用 list_skills / read_skill
                              </div>
                            </button>
                            <button
                              type="button"
                              className={`radio-card ${bindMode === 'pinned' ? 'active' : ''}`}
                              onClick={() => setBindMode('pinned')}
                            >
                              <div className="radio-card-title">固定展开 (Pinned)</div>
                              <div className="radio-card-desc">
                                首轮直接展开完整 SKILL.md 正文（固定技能合计上限 24 KB，建议仅用于高频短指令，长手册请用按需读取）
                              </div>
                            </button>
                          </div>
                        )}

                        <div style={{ display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }}>
                          <div style={{ flex: 1, minWidth: 200 }}>
                            <PopoverSelect
                              value={bindStage}
                              options={BIND_STAGE_OPTIONS}
                              onChange={(v) => setBindStage(v as '' | StageKey)}
                            />
                          </div>
                          <button
                            type="button"
                            className="btn primary"
                            disabled={bindingBusy}
                            onClick={() => void handleAddBinding()}
                          >
                            {bindingBusy ? '绑定中…' : '添加绑定'}
                          </button>
                        </div>
                      </>
                    )}
                  </div>

                  <div className="harness-section-card">
                    <div className="harness-section-title">查看实际生效（已发布版本解析预览）</div>
                    <div style={{ display: 'flex', gap: 8, alignItems: 'center', marginBottom: 10 }}>
                      <div style={{ flex: 1 }}>
                        <PopoverSelect
                          value={resolveStage}
                          options={RESOLVE_STAGE_OPTIONS}
                          onChange={(v) => setResolveStage(v as '' | StageKey)}
                        />
                      </div>
                      <button
                        type="button"
                        className="btn secondary"
                        disabled={resolving || !project}
                        onClick={() => void handlePreviewResolve()}
                      >
                        {resolving ? '解析中…' : '查看实际生效'}
                      </button>
                    </div>
                    {!project && (
                      <div className="list-row-sub">需在左侧选定项目才能预览生效结果。</div>
                    )}
                    {resolveRes && (
                      <div>
                        {(resolveRes.conflicts?.length ?? 0) > 0 && (
                          <div className="activity-harness-err" style={{ marginBottom: 8 }}>
                            <AlertTriangle size={13} style={{ verticalAlign: 'middle', marginRight: 4 }} />
                            发现同名冲突（Fail-Closed）：
                            {resolveRes.conflicts!.map((c) => `${c.slug}（${c.reason}）`).join('；')}
                          </div>
                        )}
                        {(resolveRes.items?.length ?? 0) === 0 ? (
                          <div className="list-row-sub">
                            当前条件未命中任何已发布且启用的规范/技能（注意：未发布草稿不会参与实际投放）。
                          </div>
                        ) : (
                          <div className="list-table">
                            {resolveRes.items!.map((it) => (
                              <div key={it.assetId} className="list-row" style={{ cursor: 'default' }}>
                                <div className="list-row-main">
                                  <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
                                    <span className="list-row-title">{it.name}</span>
                                    <code className="tag mono">{it.slug}</code>
                                    <span className="tag">{it.kind === 'skill' ? '技能' : '规范'}</span>
                                    {it.kind === 'skill' && (
                                      <span className={`tag ${it.mode === 'pinned' ? 'accent' : ''}`}>
                                        {it.mode === 'pinned' ? 'Pinned' : '按需读取'}
                                      </span>
                                    )}
                                    <span className="tag ok">v{it.versionNo}</span>
                                    <span className="tag">
                                      {it.scopeProjectId ? '项目私有' : '团队共享'}
                                    </span>
                                  </div>
                                  {it.sourceLabels && it.sourceLabels.length > 0 && (
                                    <div className="list-row-sub">
                                      命中来源：{it.sourceLabels.join('、')}
                                    </div>
                                  )}
                                </div>
                              </div>
                            ))}
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                </div>
              )}

              {tab === 'versions' && (
                <div>
                  {asset.hasUnpublishedChanges && publishedVer && changedBundleFiles.length > 0 && (
                    <div className="harness-section-card">
                      <div className="harness-section-title">
                        草稿与当前发布版 v{publishedVer.versionNo} 差异对比（{changedBundleFiles.length} 个变更文件）
                      </div>
                      <div className="harness-diff-file-tabs">
                        {changedBundleFiles.map((df) => (
                          <button
                            key={df.path}
                            type="button"
                            className={`btn xs ${activeDiffItem?.path === df.path ? 'primary' : 'secondary'}`}
                            onClick={() => setSelectedDiffPath(df.path)}
                          >
                            <span className="mono">{df.path}</span>
                            <span className={`tag ${df.change === 'added' ? 'ok' : df.change === 'removed' ? 'danger' : 'accent'}`}>
                              {df.change === 'added' ? '新增' : df.change === 'removed' ? '删除' : '修改'}
                            </span>
                          </button>
                        ))}
                      </div>
                      {activeDiffItem && (
                        activeDiffItem.before?.base64Content || activeDiffItem.after?.base64Content ? (
                          <div className="list-row-sub">
                            二进制文件 <code>{activeDiffItem.path}</code> 内容或权限发生变更。
                          </div>
                        ) : (
                          <div className="harness-diff-wrap">
                            <div className="diff-code">
                              {diffRows.map((row, idx) => (
                                <div
                                  key={idx}
                                  className={`diff-line ${row.kind === 'add' ? 'add' : row.kind === 'del' ? 'del' : ''}`}
                                >
                                  <span className="diff-ln">{row.oldLn ?? ''}</span>
                                  <span className="diff-ln">{row.newLn ?? ''}</span>
                                  <span>{row.text || ' '}</span>
                                </div>
                              ))}
                            </div>
                          </div>
                        )
                      )}
                    </div>
                  )}

                  {detail.versions.length === 0 ? (
                    <div className="empty-state" style={{ padding: 28 }}>
                      <p>尚未发布任何版本。点击右上角「发布版本」后，运行阶段才会按版本快照冻结投递。</p>
                    </div>
                  ) : (
                    <div className="list-table">
                      {detail.versions.map((v) => {
                        const open = expandedVersionId === v.id
                        const vFiles = v.bundle?.files ?? []
                        return (
                          <div key={v.id} style={{ borderBottom: '1px solid var(--line-soft)' }}>
                            <div
                              className="list-row"
                              style={{ borderBottom: 'none' }}
                              onClick={() => setExpandedVersionId(open ? null : v.id)}
                            >
                              <div className="list-row-main">
                                <div style={{ display: 'flex', alignItems: 'center', gap: 7, flexWrap: 'wrap' }}>
                                  <span className="tag ok">v{v.versionNo}</span>
                                  {asset.publishedVersionId === v.id && (
                                    <span className="tag accent">当前发布指针</span>
                                  )}
                                  {vFiles.length > 1 && (
                                    <span className="tag mono">{vFiles.length} 文件</span>
                                  )}
                                  <code className="tag mono">{v.contentSha256.slice(0, 12)}</code>
                                </div>
                                <div className="list-row-sub" style={{ marginTop: 3 }}>
                                  {v.releaseNote || '无发布说明'} · {new Date(v.publishedAt).toLocaleString()}
                                </div>
                              </div>
                            </div>
                            {open && (
                              <div style={{ padding: '0 14px 12px' }}>
                                {vFiles.length > 1 && (
                                  <div style={{ display: 'flex', flexWrap: 'wrap', gap: 5, marginBottom: 8 }}>
                                    {vFiles.map((f) => (
                                      <code key={f.path} className="tag mono">
                                        {f.path}{f.executable ? ' (+x)' : ''}
                                      </code>
                                    ))}
                                  </div>
                                )}
                                <div className="harness-preview-box" style={{ minHeight: 100 }}>
                                  <MarkdownRenderer content={getPrimaryContent(v.bundle) || '*（空）*'} />
                                </div>
                              </div>
                            )}
                          </div>
                        )
                      })}
                    </div>
                  )}
                </div>
              )}
            </>
          )}
        </div>

        {asset && (
          <div className="drawer-foot" style={{ justifyContent: readOnly ? 'flex-end' : 'space-between' }}>
            {!readOnly && (
              !confirmArchive ? (
                <button
                  type="button"
                  className="btn sm danger-outline"
                  onClick={() => setConfirmArchive(true)}
                >
                  <Archive size={13} />
                  <span>归档资产</span>
                </button>
              ) : (
                <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                  <span style={{ fontSize: 12, color: 'var(--danger)' }}>
                    归档后新任务将停止采用，历史快照不受影响。确认？
                  </span>
                  <button
                    type="button"
                    className="btn xs danger"
                    onClick={() => void handleArchive()}
                  >
                    确认归档
                  </button>
                  <button
                    type="button"
                    className="btn xs ghost"
                    onClick={() => setConfirmArchive(false)}
                  >
                    取消
                  </button>
                </div>
              )
            )}
            <button type="button" className="btn sm secondary" onClick={onClose}>
              关闭
            </button>
          </div>
        )}
      </aside>
    </div>
  )
}

function ScopeSelectorCards({
  label,
  scope,
  project,
  teamDesc,
  lockedScope,
  onSelect,
}: {
  label: string
  scope: ScopeView
  project: Project | null
  teamDesc: string
  lockedScope?: 'project' | 'team'
  onSelect: (next: ScopeView) => void
}) {
  if (lockedScope) {
    return (
      <div className="field-group">
        <label className="field-label">{label}</label>
        <div className="harness-section-card" style={{ padding: '8px 12px' }}>
          <div style={{ fontSize: 13, fontWeight: 500 }}>
            {lockedScope === 'team'
              ? '平台团队基线（跨项目共享）'
              : `本项目私有（${project ? project.name : '当前项目'}）`}
          </div>
          <div className="list-row-sub" style={{ marginTop: 2 }}>
            {lockedScope === 'team'
              ? teamDesc
              : project
                ? `仅在 ${project.name} 内管理与投放`
                : '需先选择项目'}
          </div>
        </div>
      </div>
    )
  }
  return (
    <div className="field-group">
      <label className="field-label">{label}</label>
      <div className="radio-cards">
        <button
          type="button"
          className={`radio-card ${scope === 'project' ? 'active' : ''}`}
          disabled={!project}
          onClick={() => onSelect('project')}
        >
          <div className="radio-card-title">项目私有</div>
          <div className="radio-card-desc">
            {project ? `仅在 ${project.name} 内管理与投放` : '需先选择项目'}
          </div>
        </button>
        <button
          type="button"
          className={`radio-card ${scope === 'team' ? 'active' : ''}`}
          onClick={() => onSelect('team')}
        >
          <div className="radio-card-title">团队共享</div>
          <div className="radio-card-desc">{teamDesc}</div>
        </button>
      </div>
    </div>
  )
}

function BundlePreviewList({
  title,
  items,
  actions,
  onActionChange,
}: {
  title: string
  items: BundleImportPreviewItem[]
  actions: Record<number, 'create' | 'update_draft' | 'copy' | 'skip'>
  onActionChange: (idx: number, val: 'create' | 'update_draft' | 'copy' | 'skip') => void
}) {
  if (items.length === 0) return null
  return (
    <div>
      <div className="harness-section-title">
        {title} ({items.length})
      </div>
      <div className="harness-import-list">
        {items.map((it) => (
          <div key={it.index} className="harness-import-row">
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8, flexWrap: 'wrap' }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
                <strong style={{ fontSize: 13 }}>{it.name}</strong>
                <code className="tag mono">{it.slug}</code>
                <span className={`tag ${it.kind === 'skill' ? 'accent' : ''}`}>
                  {it.kind === 'skill' ? '技能 Skill' : '规范 Rule'}
                </span>
                <span className="tag mono">
                  {it.fileCount} 文件 · {formatByteSize(it.totalBytes)}
                </span>
                {it.sha256 && <code className="tag mono">{it.sha256.slice(0, 8)}</code>}
              </div>
              {it.conflict && (
                <PopoverSelect
                  size="sm"
                  value={actions[it.index] ?? 'copy'}
                  options={[
                    { value: 'update_draft', label: '覆盖已有草稿' },
                    { value: 'copy', label: '另存副本 (新 slug)' },
                    { value: 'skip', label: '跳过此条' },
                  ]}
                  onChange={(val) =>
                    onActionChange(it.index, val as 'update_draft' | 'copy' | 'skip')
                  }
                />
              )}
            </div>
            <div className="list-row-sub" style={{ marginTop: 3 }}>
              来源：<code>{it.sourceLabel}</code>
              {it.kind === 'skill' && it.bundle.files.length > 1
                ? ` · 含 ${it.bundle.files.map((f) => f.path).slice(0, 4).join(', ')}${it.bundle.files.length > 4 ? '…' : ''}`
                : ''}
            </div>
            {it.validationError && (
              <div className="activity-harness-err" style={{ marginTop: 4 }}>
                校验失败：{it.validationError}
              </div>
            )}
            {it.conflict && (
              <div className="list-row-sub" style={{ marginTop: 4, color: 'var(--warn)' }}>
                已存在同标识资产「{it.existingAssetName || it.slug}」，请选择处理方式。
              </div>
            )}
          </div>
        ))}
      </div>
    </div>
  )
}

function CreateRuleModal({
  project,
  defaultScope,
  lockedScope,
  onClose,
  onCreated,
  onNotify,
}: {
  project: Project | null
  defaultScope: ScopeView
  lockedScope?: 'project' | 'team'
  onClose: () => void
  onCreated: (asset: HarnessAsset) => Promise<void>
  onNotify: (msg: string, isError?: boolean) => void
}) {
  const mdPickerRef = useRef<HTMLInputElement | null>(null)
  const [scope, setScope] = useState<ScopeView>(lockedScope ?? (project ? defaultScope : 'team'))
  const [name, setName] = useState('')
  const [slug, setSlug] = useState('')
  const [description, setDescription] = useState('')
  const [content, setContent] = useState('')
  const [previewMode, setPreviewMode] = useState(false)
  const [submitting, setSubmitting] = useState(false)

  async function handleLoadMd(files: FileList | null) {
    const file = files?.[0]
    if (!file) return
    const text = await file.text()
    setContent(text)
    if (!name.trim()) {
      setName(file.name.replace(/\.(md|markdown|txt)$/i, ''))
    }
    if (mdPickerRef.current) mdPickerRef.current.value = ''
  }

  async function handleSubmit() {
    if (!name.trim()) {
      onNotify('请填写规范名称', true)
      return
    }
    if (!content.trim()) {
      onNotify('请填写 RULE.md 规范正文内容', true)
      return
    }
    if (scope === 'project' && !project) {
      onNotify('当前未选择项目，请切换到「团队共享」创建', true)
      return
    }
    setSubmitting(true)
    try {
      const created = await api.createHarnessAsset({
        projectId: scope === 'project' && project ? project.id : '',
        kind: 'rule',
        slug: slug.trim() || undefined,
        name: name.trim(),
        description: description.trim(),
        content,
      })
      await onCreated(created)
    } catch (e) {
      onNotify(`创建失败：${e instanceof Error ? e.message : String(e)}`, true)
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <div className="backdrop center" onClick={onClose}>
      <div className="modal-card" onClick={(e) => e.stopPropagation()}>
        <div className="drawer-head">
          <h2>新建规范 (Rule)</h2>
          <button type="button" className="icon-btn" onClick={onClose}>
            <X size={15} />
          </button>
        </div>
        <div className="drawer-body">
          <ScopeSelectorCards
            label="归属范围"
            scope={scope}
            project={project}
            teamDesc="跨项目复用，可设为团队默认必须遵守的红线"
            lockedScope={lockedScope}
            onSelect={setScope}
          />

          <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 10, marginBottom: 12 }}>
            <div>
              <label className="field-label">规范名称</label>
              <input
                className="input"
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="例如：公开接口兼容红线"
              />
            </div>
            <div>
              <label className="field-label">唯一标识 Slug（可留空自动生成）</label>
              <input
                className="input mono"
                value={slug}
                onChange={(e) => setSlug(e.target.value)}
                placeholder="例如：api-compat-rule"
              />
            </div>
          </div>

          <div className="field-group">
            <label className="field-label">简短说明</label>
            <input
              className="input"
              value={description}
              onChange={(e) => setDescription(e.target.value)}
              placeholder="一句话概括适用边界（首轮随输入完整送达 CLI）"
            />
          </div>

          <div className="field-group" style={{ marginBottom: 0 }}>
            <div className="harness-editor-bar">
              <label className="field-label" style={{ margin: 0 }}>
                RULE.md 规范正文
              </label>
              <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                <input
                  ref={mdPickerRef}
                  type="file"
                  accept=".md,.markdown,.txt"
                  style={{ display: 'none' }}
                  onChange={(e) => void handleLoadMd(e.target.files)}
                />
                <button
                  type="button"
                  className="btn xs secondary"
                  onClick={() => mdPickerRef.current?.click()}
                >
                  <Upload size={12} />
                  <span>读取本地 .md</span>
                </button>
                <div className="seg-tabs">
                  <button
                    type="button"
                    className={`seg-tab ${!previewMode ? 'active' : ''}`}
                    onClick={() => setPreviewMode(false)}
                  >
                    <Pencil size={12} />
                    <span>编辑</span>
                  </button>
                  <button
                    type="button"
                    className={`seg-tab ${previewMode ? 'active' : ''}`}
                    onClick={() => setPreviewMode(true)}
                  >
                    <Eye size={12} />
                    <span>预览</span>
                  </button>
                </div>
              </div>
            </div>
            {previewMode ? (
              <div className="harness-preview-box" style={{ minHeight: 180 }}>
                <MarkdownRenderer content={content || '*（暂无正文内容）*'} />
              </div>
            ) : (
              <textarea
                className="textarea harness-code-textarea"
                style={{ minHeight: 180 }}
                value={content}
                onChange={(e) => setContent(e.target.value)}
                placeholder="编写执行 Agent 必须严格遵守的约定…"
              />
            )}
          </div>
        </div>
        <div className="drawer-foot">
          <button type="button" className="btn ghost" onClick={onClose}>
            取消
          </button>
          <button
            type="button"
            className="btn primary"
            disabled={submitting}
            onClick={() => void handleSubmit()}
          >
            {submitting ? '创建中…' : '创建并进入编辑'}
          </button>
        </div>
      </div>
    </div>
  )
}

function CreateSkillModal({
  project,
  defaultScope,
  lockedScope,
  onClose,
  onCreated,
  onNotify,
}: {
  project: Project | null
  defaultScope: ScopeView
  lockedScope?: 'project' | 'team'
  onClose: () => void
  onCreated: (assets: HarnessAsset[]) => Promise<void>
  onNotify: (msg: string, isError?: boolean) => void
}) {
  const zipInputRef = useRef<HTMLInputElement | null>(null)
  const [createMode, setCreateMode] = useState<'manual' | 'zip'>('manual')
  const [scope, setScope] = useState<ScopeView>(lockedScope ?? (project ? defaultScope : 'team'))

  const [name, setName] = useState('')
  const [slug, setSlug] = useState('')
  const [description, setDescription] = useState('')
  const [content, setContent] = useState('')
  const [previewMode, setPreviewMode] = useState(false)

  const [zipFile, setZipFile] = useState<File | null>(null)
  const [zipPreview, setZipPreview] = useState<BundleImportPreviewItem[]>([])
  const [actions, setActions] = useState<Record<number, 'create' | 'update_draft' | 'copy' | 'skip'>>({})
  const [busy, setBusy] = useState(false)

  const targetProjectId = scope === 'project' && project ? project.id : ''

  async function previewZipForScope(file: File, nextScope: ScopeView) {
    setBusy(true)
    try {
      const pid = nextScope === 'project' && project ? project.id : ''
      const res = await api.previewHarnessZipImport(pid, file)
      const list = res.items ?? []
      setZipPreview(list)
      const nextAct: Record<number, 'create' | 'update_draft' | 'copy' | 'skip'> = {}
      for (const it of list) {
        nextAct[it.index] = it.conflict ? 'copy' : 'create'
      }
      setActions(nextAct)
    } catch (e) {
      setZipPreview([])
      onNotify(`ZIP 解析失败：${e instanceof Error ? e.message : String(e)}`, true)
    } finally {
      setBusy(false)
    }
  }

  async function handleZipChosen(files: FileList | null) {
    const file = files?.[0]
    if (!file) return
    setZipFile(file)
    await previewZipForScope(file, scope)
    if (zipInputRef.current) zipInputRef.current.value = ''
  }

  function handleScopeSelect(nextScope: ScopeView) {
    setScope(nextScope)
    if (createMode === 'zip' && zipFile) {
      void previewZipForScope(zipFile, nextScope)
    }
  }

  const skillItems = useMemo(
    () => zipPreview.filter((it) => it.kind === 'skill'),
    [zipPreview],
  )
  const skippedNonSkillCount = zipPreview.length - skillItems.length
  const zipHasErr = skillItems.some((it) => Boolean(it.validationError))

  async function handleSubmitManual() {
    if (!name.trim()) {
      onNotify('请填写技能名称', true)
      return
    }
    if (!content.trim()) {
      onNotify('请填写 SKILL.md 正文内容', true)
      return
    }
    if (scope === 'project' && !project) {
      onNotify('当前未选择项目，请切换到「团队共享」创建', true)
      return
    }
    setBusy(true)
    try {
      const created = await api.createHarnessAsset({
        projectId: targetProjectId,
        kind: 'skill',
        slug: slug.trim() || undefined,
        name: name.trim(),
        description: description.trim(),
        content,
      })
      await onCreated([created])
    } catch (e) {
      onNotify(`创建技能失败：${e instanceof Error ? e.message : String(e)}`, true)
    } finally {
      setBusy(false)
    }
  }

  async function handleSubmitZip() {
    if (skillItems.length === 0) {
      onNotify('压缩包中未检测到 SKILL.md，请确认包含技能包目录', true)
      return
    }
    if (scope === 'project' && !project) {
      onNotify('当前未选择项目，请切换到「团队共享」创建', true)
      return
    }
    const payload: BundleImportDecision[] = skillItems.map((it) => ({
      sourceLabel: it.sourceLabel,
      kind: 'skill',
      slug: it.slug,
      name: it.name,
      description: it.description,
      bundle: it.bundle,
      action: actions[it.index] ?? (it.conflict ? 'copy' : 'create'),
    }))
    const nonSkipped = payload.filter((p) => p.action !== 'skip')
    if (nonSkipped.length === 0) {
      onNotify('没有待创建的技能（全部已跳过）', true)
      return
    }
    setBusy(true)
    try {
      const res = await api.applyHarnessBundleImport(targetProjectId, payload)
      await onCreated(res.assets ?? [])
    } catch (e) {
      onNotify(`导入技能压缩包失败：${e instanceof Error ? e.message : String(e)}`, true)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="backdrop center" onClick={onClose}>
      <div className="modal-card" style={{ width: 'min(700px, 100%)' }} onClick={(e) => e.stopPropagation()}>
        <div className="drawer-head">
          <h2>新建技能 (Skill)</h2>
          <button type="button" className="icon-btn" onClick={onClose}>
            <X size={15} />
          </button>
        </div>
        <div className="drawer-body">
          <div style={{ marginBottom: 12 }}>
            <div className="seg-tabs">
              <button
                type="button"
                className={`seg-tab ${createMode === 'manual' ? 'active' : ''}`}
                onClick={() => setCreateMode('manual')}
              >
                <Pencil size={12} />
                <span>在线编写 SKILL.md</span>
              </button>
              <button
                type="button"
                className={`seg-tab ${createMode === 'zip' ? 'active' : ''}`}
                onClick={() => setCreateMode('zip')}
              >
                <FolderUp size={12} />
                <span>上传 Skill 压缩包 (.zip)</span>
              </button>
            </div>
          </div>

          <ScopeSelectorCards
            label="归属范围"
            scope={scope}
            project={project}
            teamDesc="跨项目复用，执行时按需读取 SKILL.md 与附件"
            lockedScope={lockedScope}
            onSelect={handleScopeSelect}
          />

          {createMode === 'manual' ? (
            <>
              <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 10, marginBottom: 12 }}>
                <div>
                  <label className="field-label">技能名称</label>
                  <input
                    className="input"
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                    placeholder="例如：API 兼容性审查方法"
                  />
                </div>
                <div>
                  <label className="field-label">唯一标识 Slug（可留空自动生成）</label>
                  <input
                    className="input mono"
                    value={slug}
                    onChange={(e) => setSlug(e.target.value)}
                    placeholder="例如：api-compat-check"
                  />
                </div>
              </div>

              <div className="field-group">
                <label className="field-label">简短说明（用于目录索引展示与按需触发判断）</label>
                <input
                  className="input"
                  value={description}
                  onChange={(e) => setDescription(e.target.value)}
                  placeholder="例如：当变更涉及对外接口或响应字段时，调用 read_skill 读取检查清单"
                />
              </div>

              <div className="field-group" style={{ marginBottom: 0 }}>
                <div className="harness-editor-bar">
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                    <label className="field-label" style={{ margin: 0 }}>
                      SKILL.md 入口正文
                    </label>
                    <span className="list-row-sub">创建后可在文件树继续添加 references / scripts</span>
                  </div>
                  <div className="seg-tabs">
                    <button
                      type="button"
                      className={`seg-tab ${!previewMode ? 'active' : ''}`}
                      onClick={() => setPreviewMode(false)}
                    >
                      <Pencil size={12} />
                      <span>编辑</span>
                    </button>
                    <button
                      type="button"
                      className={`seg-tab ${previewMode ? 'active' : ''}`}
                      onClick={() => setPreviewMode(true)}
                    >
                      <Eye size={12} />
                      <span>预览</span>
                    </button>
                  </div>
                </div>
                {previewMode ? (
                  <div className="harness-preview-box" style={{ minHeight: 180 }}>
                    <MarkdownRenderer content={content || '*（暂无正文内容）*'} />
                  </div>
                ) : (
                  <textarea
                    className="textarea harness-code-textarea"
                    style={{ minHeight: 180 }}
                    value={content}
                    onChange={(e) => setContent(e.target.value)}
                    placeholder="编写 SKILL.md 操作方法、触发步骤、附带参考文件指引…"
                  />
                )}
              </div>
            </>
          ) : (
            <>
              <div className="harness-section-card">
                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 12 }}>
                  <div style={{ flex: 1, minWidth: 0 }}>
                    <div className="harness-section-title" style={{ marginBottom: 2 }}>
                      {zipFile ? `已选择：${zipFile.name}` : '上传 Skill 压缩包（.zip，最大 16 MB）'}
                    </div>
                    <div className="list-row-sub">
                      自动提取含 <code>SKILL.md</code> 的目录及 <code>references/</code>、<code>scripts/</code> 等多文件结构；创建后进入技能文件树编辑或发布。
                    </div>
                  </div>
                  <input
                    ref={zipInputRef}
                    type="file"
                    accept=".zip"
                    style={{ display: 'none' }}
                    onChange={(e) => void handleZipChosen(e.target.files)}
                  />
                  <button
                    type="button"
                    className="btn secondary"
                    style={{ flexShrink: 0 }}
                    disabled={busy}
                    onClick={() => zipInputRef.current?.click()}
                  >
                    <Upload size={14} />
                    <span>{busy ? '解析中…' : zipFile ? '重新选择 ZIP' : '选择 ZIP 压缩包'}</span>
                  </button>
                </div>
              </div>

              {zipFile && !busy && skillItems.length === 0 && (
                <div className="activity-harness-err" style={{ marginBottom: 10 }}>
                  压缩包中未检测到含 <code>SKILL.md</code> 的技能目录；若需导入零散 Markdown 规范，请使用右上角「批量导入」。
                </div>
              )}

              {skippedNonSkillCount > 0 && skillItems.length > 0 && (
                <div className="list-row-sub" style={{ marginBottom: 8 }}>
                  已自动忽略压缩包内 {skippedNonSkillCount} 个非 Skill 的独立 Markdown 文件，仅创建以下技能资产：
                </div>
              )}

              <BundlePreviewList
                title="检测到的 Skill 压缩包"
                items={skillItems}
                actions={actions}
                onActionChange={(idx, val) => setActions((prev) => ({ ...prev, [idx]: val }))}
              />
            </>
          )}
        </div>
        <div className="drawer-foot">
          <button type="button" className="btn ghost" onClick={onClose}>
            取消
          </button>
          {createMode === 'manual' ? (
            <button
              type="button"
              className="btn primary"
              disabled={busy}
              onClick={() => void handleSubmitManual()}
            >
              {busy ? '创建中…' : '创建并进入编辑'}
            </button>
          ) : (
            <button
              type="button"
              className="btn primary"
              disabled={busy || skillItems.length === 0 || zipHasErr}
              onClick={() => void handleSubmitZip()}
            >
              {busy ? '处理中…' : '创建技能草稿'}
            </button>
          )}
        </div>
      </div>
    </div>
  )
}

function HarnessImportModal({
  project,
  defaultScope,
  lockedScope,
  onClose,
  onImported,
  onNotify,
}: {
  project: Project | null
  defaultScope: ScopeView
  lockedScope?: 'project' | 'team'
  onClose: () => void
  onImported: (count: number) => Promise<void>
  onNotify: (msg: string, isError?: boolean) => void
}) {
  const mdFileRef = useRef<HTMLInputElement | null>(null)
  const zipFileRef = useRef<HTMLInputElement | null>(null)
  const [importMode, setImportMode] = useState<ImportMode>('markdown')
  const [scope, setScope] = useState<ScopeView>(lockedScope ?? (project ? defaultScope : 'team'))

  const [pasteName, setPasteName] = useState('custom-rule.md')
  const [pasteBody, setPasteBody] = useState('')
  const [dirPathInput, setDirPathInput] = useState('')

  const [mdPreview, setMdPreview] = useState<MarkdownImportPreviewItem[]>([])
  const [bundlePreview, setBundlePreview] = useState<BundleImportPreviewItem[]>([])
  const [actions, setActions] = useState<Record<number, 'create' | 'update_draft' | 'copy' | 'skip'>>({})
  const [loading, setLoading] = useState(false)

  const targetProjectId = scope === 'project' && project ? project.id : ''

  function switchMode(next: ImportMode) {
    setImportMode(next)
    setMdPreview([])
    setBundlePreview([])
    setActions({})
  }

  function initActionsForList(items: { index: number; conflict: boolean }[]) {
    const nextAct: Record<number, 'create' | 'update_draft' | 'copy' | 'skip'> = {}
    for (const it of items) {
      nextAct[it.index] = it.conflict ? 'copy' : 'create'
    }
    setActions(nextAct)
  }

  async function runMarkdownPreview(items: MarkdownImportItem[], nextScope = scope) {
    if (items.length === 0) return
    setLoading(true)
    try {
      const pid = nextScope === 'project' && project ? project.id : ''
      const res = await api.previewHarnessImport(pid, items)
      const list = res.items ?? []
      setMdPreview(list)
      setBundlePreview([])
      initActionsForList(list)
    } catch (e) {
      onNotify(`预检失败：${e instanceof Error ? e.message : String(e)}`, true)
    } finally {
      setLoading(false)
    }
  }

  async function handleMarkdownFilesChosen(files: FileList | null) {
    if (!files || files.length === 0) return
    const items: MarkdownImportItem[] = []
    for (const f of Array.from(files)) {
      items.push({ filename: f.name, content: await f.text() })
    }
    await runMarkdownPreview(items)
  }

  async function handleZipChosen(files: FileList | null) {
    const file = files?.[0]
    if (!file) return
    setLoading(true)
    try {
      const res = await api.previewHarnessZipImport(targetProjectId, file)
      const list = res.items ?? []
      setBundlePreview(list)
      setMdPreview([])
      initActionsForList(list)
    } catch (e) {
      onNotify(`ZIP 解析失败：${e instanceof Error ? e.message : String(e)}`, true)
    } finally {
      if (zipFileRef.current) zipFileRef.current.value = ''
      setLoading(false)
    }
  }

  async function handleDirPreview() {
    if (!dirPathInput.trim()) {
      onNotify('请输入要扫描的本机目录路径', true)
      return
    }
    setLoading(true)
    try {
      const res = await api.previewHarnessDirImport(targetProjectId, dirPathInput.trim())
      const list = res.items ?? []
      setBundlePreview(list)
      setMdPreview([])
      initActionsForList(list)
    } catch (e) {
      onNotify(`目录扫描失败：${e instanceof Error ? e.message : String(e)}`, true)
    } finally {
      setLoading(false)
    }
  }

  async function handleApply() {
    if (importMode === 'markdown' && mdPreview.length > 0) {
      const payload: MarkdownImportDecision[] = mdPreview.map((it) => ({
        filename: it.filename,
        content: it.content,
        kind: it.kind,
        slug: it.slug,
        name: it.name,
        description: it.description,
        action: actions[it.index] ?? (it.conflict ? 'copy' : 'create'),
      }))
      const nonSkipped = payload.filter((p) => p.action !== 'skip')
      if (nonSkipped.length === 0) {
        onNotify('没有待导入的条目（全部已跳过）', true)
        return
      }
      setLoading(true)
      try {
        const res = await api.applyHarnessImport(targetProjectId, payload)
        await onImported(res.assets?.length ?? nonSkipped.length)
      } catch (e) {
        onNotify(`导入失败：${e instanceof Error ? e.message : String(e)}`, true)
      } finally {
        setLoading(false)
      }
      return
    }

    if (bundlePreview.length > 0) {
      const payload: BundleImportDecision[] = bundlePreview.map((it) => ({
        sourceLabel: it.sourceLabel,
        kind: it.kind,
        slug: it.slug,
        name: it.name,
        description: it.description,
        bundle: it.bundle,
        action: actions[it.index] ?? (it.conflict ? 'copy' : 'create'),
      }))
      const nonSkipped = payload.filter((p) => p.action !== 'skip')
      if (nonSkipped.length === 0) {
        onNotify('没有待导入的条目（全部已跳过）', true)
        return
      }
      setLoading(true)
      try {
        const res = await api.applyHarnessBundleImport(targetProjectId, payload)
        await onImported(res.assets?.length ?? nonSkipped.length)
      } catch (e) {
        onNotify(`导入失败：${e instanceof Error ? e.message : String(e)}`, true)
      } finally {
        setLoading(false)
      }
    }
  }

  const activePreviewCount = importMode === 'markdown' ? mdPreview.length : bundlePreview.length
  const hasValidationError =
    importMode === 'markdown'
      ? mdPreview.some((it) => Boolean(it.validationError))
      : bundlePreview.some((it) => Boolean(it.validationError))

  return (
    <div className="backdrop center" onClick={onClose}>
      <div className="modal-card" style={{ width: 'min(740px, 100%)' }} onClick={(e) => e.stopPropagation()}>
        <div className="drawer-head">
          <h2>导入规范与技能</h2>
          <button type="button" className="icon-btn" onClick={onClose}>
            <X size={15} />
          </button>
        </div>
        <div className="drawer-body">
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 12, gap: 10, flexWrap: 'wrap' }}>
            <div className="seg-tabs">
              <button
                type="button"
                className={`seg-tab ${importMode === 'markdown' ? 'active' : ''}`}
                onClick={() => switchMode('markdown')}
              >
                <FileText size={12} />
                <span>Markdown 文件/粘贴</span>
              </button>
              <button
                type="button"
                className={`seg-tab ${importMode === 'zip' ? 'active' : ''}`}
                onClick={() => switchMode('zip')}
              >
                <FolderUp size={12} />
                <span>ZIP 压缩包</span>
              </button>
              <button
                type="button"
                className={`seg-tab ${importMode === 'dir' ? 'active' : ''}`}
                onClick={() => switchMode('dir')}
              >
                <FolderOpen size={12} />
                <span>本机目录</span>
              </button>
            </div>
          </div>

          <ScopeSelectorCards
            label="导入目标归属"
            scope={scope}
            project={project}
            teamDesc="导入到团队共享规范与技能库"
            lockedScope={lockedScope}
            onSelect={(nextScope) => {
              setScope(nextScope)
              if (importMode === 'markdown' && mdPreview.length > 0) void runMarkdownPreview(mdPreview, nextScope)
            }}
          />

          {importMode === 'markdown' && (
            <>
              <div className="harness-section-card">
                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 12 }}>
                  <div style={{ flex: 1, minWidth: 0 }}>
                    <div className="harness-section-title" style={{ marginBottom: 2 }}>
                      选择本地 `.md` 文件（支持多选，`SKILL.md` 自动识别为技能）
                    </div>
                    <div className="list-row-sub">导入仅落盘草稿，不会自动发布或执行任何脚本。</div>
                  </div>
                  <input
                    ref={mdFileRef}
                    type="file"
                    accept=".md,.markdown,.txt"
                    multiple
                    style={{ display: 'none' }}
                    onChange={(e) => void handleMarkdownFilesChosen(e.target.files)}
                  />
                  <button
                    type="button"
                    className="btn secondary"
                    style={{ flexShrink: 0 }}
                    onClick={() => mdFileRef.current?.click()}
                  >
                    <Upload size={14} />
                    <span>选择文件</span>
                  </button>
                </div>
              </div>

              <div className="harness-section-card">
                <div className="harness-section-title">或直接粘贴 Markdown 正文预检</div>
                <div style={{ display: 'flex', gap: 8, marginBottom: 8 }}>
                  <input
                    className="input mono"
                    style={{ maxWidth: 240 }}
                    value={pasteName}
                    onChange={(e) => setPasteName(e.target.value)}
                    placeholder="文件名，如 api-rule.md"
                  />
                  <button
                    type="button"
                    className="btn secondary"
                    disabled={!pasteBody.trim() || loading}
                    onClick={() => void runMarkdownPreview([{ filename: pasteName || 'rule.md', content: pasteBody }])}
                  >
                    解析预检
                  </button>
                </div>
                <textarea
                  className="textarea harness-code-textarea"
                  style={{ minHeight: 110 }}
                  value={pasteBody}
                  onChange={(e) => setPasteBody(e.target.value)}
                  placeholder="在此粘贴 Markdown 内容（支持 YAML frontmatter 中的 name / description）"
                />
              </div>
            </>
          )}

          {importMode === 'zip' && (
            <div className="harness-section-card">
              <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 12 }}>
                <div style={{ flex: 1, minWidth: 0 }}>
                  <div className="harness-section-title" style={{ marginBottom: 2 }}>
                    上传 Skill / Rule ZIP 压缩包（最大 16 MB）
                  </div>
                  <div className="list-row-sub">
                    自动识别含 <code>SKILL.md</code> 的技能目录及其附件/脚本、以及散落 <code>.md</code> 规范；严格拒绝符号链接与路径穿越。
                  </div>
                </div>
                <input
                  ref={zipFileRef}
                  type="file"
                  accept=".zip"
                  style={{ display: 'none' }}
                  onChange={(e) => void handleZipChosen(e.target.files)}
                />
                <button
                  type="button"
                  className="btn secondary"
                  style={{ flexShrink: 0 }}
                  disabled={loading}
                  onClick={() => zipFileRef.current?.click()}
                >
                  <Upload size={14} />
                  <span>{loading ? '解析中…' : '选择 ZIP 文件'}</span>
                </button>
              </div>
            </div>
          )}

          {importMode === 'dir' && (
            <div className="harness-section-card">
              <div className="harness-section-title">指定本机 Skill / Rule 目录路径</div>
              <div className="list-row-sub" style={{ marginBottom: 8 }}>
                按操作者明确指定的目录只读扫描，拒绝符号链接、忽略 <code>.git</code>/<code>node_modules</code>，与 ZIP 导入产生完全一致的内容 SHA-256。
              </div>
              <div style={{ display: 'flex', gap: 8 }}>
                <input
                  className="input mono"
                  value={dirPathInput}
                  onChange={(e) => setDirPathInput(e.target.value)}
                  placeholder="例如：/Users/name/.agents/skills/my-skill"
                />
                <button
                  type="button"
                  className="btn secondary"
                  disabled={loading || !dirPathInput.trim()}
                  onClick={() => void handleDirPreview()}
                >
                  {loading ? '扫描中…' : '扫描预检'}
                </button>
              </div>
            </div>
          )}

          {importMode === 'markdown' && mdPreview.length > 0 && (
            <div>
              <div className="harness-section-title">导入预检结果 ({mdPreview.length})</div>
              <div className="harness-import-list">
                {mdPreview.map((it) => (
                  <div key={it.index} className="harness-import-row">
                    <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8, flexWrap: 'wrap' }}>
                      <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
                        <strong style={{ fontSize: 13 }}>{it.name}</strong>
                        <code className="tag mono">{it.slug}</code>
                        <span className={`tag ${it.kind === 'skill' ? 'accent' : ''}`}>
                          {it.kind === 'skill' ? '技能 Skill' : '规范 Rule'}
                        </span>
                        {it.sha256 && <code className="tag mono">{it.sha256.slice(0, 8)}</code>}
                      </div>
                      {it.conflict && (
                        <PopoverSelect
                          size="sm"
                          value={actions[it.index] ?? 'copy'}
                          options={[
                            { value: 'update_draft', label: '覆盖已有草稿' },
                            { value: 'copy', label: '另存副本 (新 slug)' },
                            { value: 'skip', label: '跳过此条' },
                          ]}
                          onChange={(val) =>
                            setActions((prev) => ({
                              ...prev,
                              [it.index]: val as 'update_draft' | 'copy' | 'skip',
                            }))
                          }
                        />
                      )}
                    </div>
                    {it.validationError && (
                      <div className="activity-harness-err" style={{ marginTop: 4 }}>
                        校验失败：{it.validationError}
                      </div>
                    )}
                    {it.conflict && (
                      <div className="list-row-sub" style={{ marginTop: 4, color: 'var(--warn)' }}>
                        已存在同标识资产「{it.existingAssetName || it.slug}」，请选择处理方式。
                      </div>
                    )}
                  </div>
                ))}
              </div>
            </div>
          )}

          {importMode !== 'markdown' && bundlePreview.length > 0 && (
            <BundlePreviewList
              title="包扫描预检结果"
              items={bundlePreview}
              actions={actions}
              onActionChange={(idx, val) => setActions((prev) => ({ ...prev, [idx]: val }))}
            />
          )}
        </div>
        <div className="drawer-foot">
          <button type="button" className="btn ghost" onClick={onClose}>
            取消
          </button>
          <button
            type="button"
            className="btn primary"
            disabled={loading || activePreviewCount === 0 || hasValidationError}
            onClick={() => void handleApply()}
          >
            {loading ? '导入中…' : '确认导入为草稿'}
          </button>
        </div>
      </div>
    </div>
  )
}
