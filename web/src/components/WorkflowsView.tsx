import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { api } from '../api'
import type {
  Agent,
  AliasConfig,
  DeliveryFlow,
  Project,
  ProjectStageSOPItem,
  RuntimeProvidersResponse,
  StageKey,
  StepKind,
} from '../types'
import { collectStageSOPAliasUsages, formatSpecLabel, resolveAgentEffectiveSpec } from '../utils'
import type { PopoverOption } from './PopoverSelect'
import { FlowCanvas } from './workflows/FlowCanvas'
import { InspectorPanel } from './workflows/InspectorPanel'
import { StageStepper } from './workflows/StageStepper'
import { TemplateStrip } from './workflows/TemplateStrip'
import { UnsavedDialog } from './workflows/UnsavedDialog'
import {
  buildNewStep,
  convertStepKind,
  FIXED_STAGES,
  normalizeStepForCompare,
  sanitizeStepsForSave,
  toDraftSteps,
  validateSOPDraft,
  type DraftStep,
  type InspectorTab,
  type PendingNav,
  type SOPDraft,
} from './workflows/types'

interface Props {
  project: Project | null
  flows: DeliveryFlow[]
  stageSops: ProjectStageSOPItem[]
  agents: Agent[]
  globalAliases: AliasConfig | null
  runtimeProviders: RuntimeProvidersResponse | null
  scopeMode?: 'project' | 'platform'
  embedded?: boolean
  focusFlowId?: string | null
  focusStageKey?: StageKey | null
  focusSopKey?: string | null
  onClearFocus?: () => void
  onRefresh: () => Promise<void>
  onDirtyChange?: (dirty: boolean) => void
  onOpenAgents: () => void
  onOpenPersonalAliases: () => void
  onOpenProjectGeneral?: () => void
  onOpenPlatformBaseline?: (stageKey?: StageKey) => void
  onNotify: (msg: string, isErr?: boolean) => void
}

export function WorkflowsView({
  project,
  flows,
  stageSops,
  agents,
  globalAliases,
  runtimeProviders,
  scopeMode = 'project',
  embedded = false,
  focusFlowId,
  focusStageKey,
  focusSopKey,
  onClearFocus,
  onRefresh,
  onDirtyChange,
  onOpenAgents,
  onOpenPersonalAliases,
  onOpenProjectGeneral,
  onOpenPlatformBaseline,
  onNotify,
}: Props) {
  const isPlatformMode = scopeMode === 'platform'
  const [selectedStageKey, setSelectedStageKey] = useState<StageKey>('implement')
  const [selectedSOPKey, setSelectedSOPKey] = useState<string>('default')
  const [creatingSubSOP, setCreatingSubSOP] = useState(false)
  const [newSubSOPKey, setNewSubSOPKey] = useState('')
  const [sopKeyTouched, setSopKeyTouched] = useState(false)

  const [customizing, setCustomizing] = useState(false)
  const [draft, setDraft] = useState<SOPDraft | null>(null)
  const [selectedStepUid, setSelectedStepUid] = useState<string | null>(null)
  const [justInsertedUid, setJustInsertedUid] = useState<string | null>(null)
  const [inspectorTab, setInspectorTab] = useState<InspectorTab>('step')
  const [inspectorOpenNarrow, setInspectorOpenNarrow] = useState(false)

  const [attemptedSave, setAttemptedSave] = useState(false)
  const [confirmReset, setConfirmReset] = useState(false)
  const [saving, setSaving] = useState(false)
  const [saveError, setSaveError] = useState('')
  const [pendingNav, setPendingNav] = useState<PendingNav | null>(null)
  const [dialogError, setDialogError] = useState('')

  const [undoDelete, setUndoDelete] = useState<{
    step: DraftStep
    index: number
    timerId: number
  } | null>(null)

  const stepNameInputRef = useRef<HTMLInputElement | null>(null)
  const sopKeyInputRef = useRef<HTMLInputElement | null>(null)
  const insertHighlightTimerRef = useRef<number | null>(null)
  const prevProjectIdRef = useRef<string | undefined>(project?.id)

  const clearUndoToast = useCallback(() => {
    setUndoDelete((prev) => {
      if (prev) window.clearTimeout(prev.timerId)
      return null
    })
  }, [])

  useEffect(() => {
    return () => {
      if (insertHighlightTimerRef.current) {
        window.clearTimeout(insertHighlightTimerRef.current)
      }
    }
  }, [])

  // Reset sub-template selection if the active project changes in the sidebar.
  useEffect(() => {
    if (prevProjectIdRef.current !== project?.id) {
      prevProjectIdRef.current = project?.id
      setSelectedSOPKey('default')
      setCreatingSubSOP(false)
      setNewSubSOPKey('')
      setSopKeyTouched(false)
      setPendingNav(null)
      setDialogError('')
      setInspectorOpenNarrow(false)
      clearUndoToast()
    }
  }, [project?.id, clearUndoToast])

  // Honor deep links from Chat cards or TaskWorkspace ("打开查看 ↗").
  useEffect(() => {
    if (focusStageKey || focusSopKey) {
      if (focusStageKey) {
        setSelectedStageKey(focusStageKey)
      }
      setSelectedSOPKey(focusSopKey || 'default')
      setCreatingSubSOP(false)
      setPendingNav(null)
    }
    if (focusFlowId || focusStageKey || focusSopKey) {
      onClearFocus?.()
    }
  }, [focusFlowId, focusStageKey, focusSopKey, onClearFocus])

  const selectedFlow = useMemo(
    () => flows.find((f) => f.id === project?.defaultWorkflowId) ?? flows[0],
    [flows, project?.defaultWorkflowId],
  )

  const currentStageItem = useMemo(
    () => stageSops.find((s) => s.stageKey === selectedStageKey),
    [stageSops, selectedStageKey],
  )

  const implementTemplates = useMemo(() => {
    if (selectedStageKey !== 'implement' || !currentStageItem) return []
    return currentStageItem.templates && currentStageItem.templates.length > 0
      ? currentStageItem.templates
      : [currentStageItem.sop]
  }, [selectedStageKey, currentStageItem])

  const effectiveSOPKey = selectedStageKey === 'implement' ? selectedSOPKey : 'default'
  const isFinalGate = selectedStageKey === 'implement' && effectiveSOPKey === '_final_gate'
  const hasFinalGateSaved = useMemo(
    () => implementTemplates.some((t) => (t.sopKey || 'default') === '_final_gate'),
    [implementTemplates],
  )

  const activeTemplateSOP = useMemo(() => {
    if (selectedStageKey !== 'implement') return currentStageItem?.sop
    return implementTemplates.find((t) => (t.sopKey || 'default') === effectiveSOPKey)
  }, [selectedStageKey, currentStageItem, implementTemplates, effectiveSOPKey])

  const activeIsServerSaved = useMemo(() => {
    if (!currentStageItem) return false
    if (effectiveSOPKey === 'default') return currentStageItem.isOverride
    return Boolean(activeTemplateSOP)
  }, [currentStageItem, effectiveSOPKey, activeTemplateSOP])

  const currentStageName = useMemo(
    () =>
      FIXED_STAGES.find((st) => st.key === selectedStageKey)?.name ||
      currentStageItem?.stageName ||
      selectedStageKey,
    [selectedStageKey, currentStageItem],
  )

  // Sync draft whenever project, stageKey, sub-SOP key, or server-saved SOP changes.
  useEffect(() => {
    setConfirmReset(false)
    setSaveError('')
    setAttemptedSave(false)
    setSopKeyTouched(false)
    setPendingNav(null)
    setDialogError('')
    clearUndoToast()

    if (selectedStageKey === 'accept' || !currentStageItem) {
      setCustomizing(false)
      setDraft(null)
      setSelectedStepUid(null)
      setInspectorTab('step')
      return
    }

    if (creatingSubSOP && selectedStageKey === 'implement') {
      const initialSteps = toDraftSteps([
        {
          key: 'implement',
          name: '开发实现',
          kind: 'agent',
          modelAlias: project?.defaultModelAlias || 'implementer',
          gateTool: 'submit_implement_result',
        },
      ])
      setCustomizing(true)
      setDraft({
        name: newSubSOPKey.trim() ? `${newSubSOPKey.trim()} 开发模板` : '新开发模板',
        description: '',
        whenToUse: '',
        targetRepo: '',
        steps: initialSteps,
      })
      setSelectedStepUid(initialSteps[0]?._uid ?? null)
      setInspectorTab('template')
      setInspectorOpenNarrow(true)
      window.requestAnimationFrame(() => sopKeyInputRef.current?.focus())
      return
    }

    if (isFinalGate) {
      if (activeTemplateSOP) {
        const steps = toDraftSteps(activeTemplateSOP.steps)
        setCustomizing(true)
        setDraft({
          name: activeTemplateSOP.name || '项目最终门禁',
          description: activeTemplateSOP.description || '',
          whenToUse: '',
          targetRepo: '',
          steps,
        })
        setSelectedStepUid(steps[0]?._uid ?? null)
      } else {
        // Leave unenabled _final_gate in clean read-only state until user clicks "启用最终门禁".
        setCustomizing(false)
        setDraft(null)
        setSelectedStepUid(null)
      }
      setInspectorTab('step')
      return
    }

    if (effectiveSOPKey !== 'default' && activeTemplateSOP) {
      const steps = toDraftSteps(activeTemplateSOP.steps)
      setCustomizing(true)
      setDraft({
        name: activeTemplateSOP.name,
        description: activeTemplateSOP.description || '',
        whenToUse: activeTemplateSOP.whenToUse || '',
        targetRepo: activeTemplateSOP.targetRepo || '',
        steps,
      })
      setSelectedStepUid(steps[0]?._uid ?? null)
      setInspectorTab('step')
      return
    }

    if (currentStageItem.isOverride || isPlatformMode) {
      const steps = toDraftSteps(currentStageItem.sop.steps)
      setCustomizing(true)
      setDraft({
        name: currentStageItem.sop.name,
        description: currentStageItem.sop.description || '',
        whenToUse: currentStageItem.sop.whenToUse || '',
        targetRepo: currentStageItem.sop.targetRepo || '',
        steps,
      })
      setSelectedStepUid(steps[0]?._uid ?? null)
    } else {
      setCustomizing(false)
      setDraft(null)
      const firstRo = currentStageItem.sop.steps?.[0]
      setSelectedStepUid(firstRo ? `ro-${firstRo.key}-0` : null)
    }
    setInspectorTab('step')
  }, [
    isPlatformMode,
    project?.id,
    project?.defaultModelAlias,
    selectedStageKey,
    effectiveSOPKey,
    isFinalGate,
    creatingSubSOP,
    currentStageItem?.isOverride,
    currentStageItem?.sop.updatedAt,
    activeTemplateSOP?.id,
    activeTemplateSOP?.updatedAt,
    clearUndoToast,
  ])

  const isDirty = useMemo(() => {
    if (!draft || !currentStageItem) return false
    if (creatingSubSOP) return true
    if (!isPlatformMode && !activeIsServerSaved) return customizing
    const refSOP = isPlatformMode || effectiveSOPKey === 'default' ? currentStageItem.sop : activeTemplateSOP!
    const saved = {
      name: refSOP.name,
      description: refSOP.description || '',
      whenToUse: refSOP.whenToUse || '',
      targetRepo: refSOP.targetRepo || '',
      steps: (refSOP.steps ?? []).map(normalizeStepForCompare),
    }
    const current = {
      name: draft.name,
      description: draft.description,
      whenToUse: draft.whenToUse,
      targetRepo: draft.targetRepo,
      steps: draft.steps.map(normalizeStepForCompare),
    }
    return JSON.stringify(current) !== JSON.stringify(saved)
  }, [
    draft,
    currentStageItem,
    customizing,
    creatingSubSOP,
    effectiveSOPKey,
    activeTemplateSOP,
    activeIsServerSaved,
  ])

  useEffect(() => {
    onDirtyChange?.(isDirty)
    return () => onDirtyChange?.(false)
  }, [isDirty, onDirtyChange])

  const fullValidation = useMemo(
    () =>
      validateSOPDraft(draft, {
        creatingSubSOP,
        newSubSOPKey,
        isFinalGate,
      }),
    [draft, creatingSubSOP, newSubSOPKey, isFinalGate],
  )

  const displayValidation = useMemo(
    () => ({
      ...fullValidation,
      sopKeyError:
        attemptedSave || sopKeyTouched ? fullValidation.sopKeyError : undefined,
    }),
    [fullValidation, attemptedSave, sopKeyTouched],
  )

  const providers = runtimeProviders?.providers ?? []
  const installedProviderSet = useMemo(
    () => new Set(providers.filter((p) => p.available).map((p) => p.provider)),
    [providers],
  )

  const agentOptions = useMemo<PopoverOption[]>(() => {
    const opts: PopoverOption[] = [{ value: '', label: '不绑定 Agent（直接指定模型）' }]
    for (const a of agents) {
      const eff = resolveAgentEffectiveSpec(
        a,
        project,
        globalAliases,
        providers,
        installedProviderSet,
      )
      opts.push({
        value: a.id,
        label: a.name,
        meta: eff.alias ? `模型 ${eff.alias}` : eff.specLabel,
        description: eff.alias
          ? `本机：${eff.specLabel}${a.role ? ` · ${a.role}` : ''}`
          : a.role,
        dot: eff.ready ? 'ok' : 'warn',
        group: a.projectId ? '项目专属 Agent' : '平台 Agent',
      })
    }
    return opts
  }, [agents, project, globalAliases, providers, installedProviderSet])

  const knownAliasNames = useMemo(() => {
    const set = new Set<string>(['fast', 'strong', 'implementer', 'reviewer'])
    for (const k of Object.keys(globalAliases?.aliases ?? {})) set.add(k)
    for (const k of Object.keys(project?.modelAliases ?? {})) set.add(k)
    for (const a of agents) {
      if (a.modelAlias?.trim()) set.add(a.modelAlias.trim())
    }
    for (const k of collectStageSOPAliasUsages(stageSops).keys()) set.add(k)
    for (const st of draft?.steps ?? []) {
      if (st.modelAlias?.trim()) set.add(st.modelAlias.trim())
    }
    return Array.from(set).sort()
  }, [globalAliases, project?.modelAliases, agents, stageSops, draft?.steps])

  const aliasSlotOptions = useMemo<PopoverOption[]>(() => {
    const defaultAlias =
      project?.defaultModelAlias || globalAliases?.defaultAlias || 'implementer'
    const opts: PopoverOption[] = [
      {
        value: '',
        label: `继承默认模型（${defaultAlias}）`,
        meta: formatSpecLabel(
          globalAliases?.aliases?.[defaultAlias] ?? project?.modelAliases?.[defaultAlias],
          providers,
        ),
      },
    ]
    for (const alias of knownAliasNames) {
      const globSpec = globalAliases?.aliases?.[alias]
      const projSpec = project?.modelAliases?.[alias]
      const eff = globSpec?.provider ? globSpec : projSpec
      const ready =
        Boolean(eff?.provider) &&
        (eff!.provider === 'mock' || installedProviderSet.has(eff!.provider))
      opts.push({
        value: alias,
        label: alias,
        meta: eff?.provider ? formatSpecLabel(eff, providers) : '待配置模型',
        description: globSpec?.provider
          ? '来自个人模型别名映射'
          : projSpec?.provider
            ? '来自历史项目配置'
            : '可在个人设置「模型别名映射」中绑定本地 CLI',
        dot: ready ? 'ok' : 'warn',
      })
    }
    return opts
  }, [knownAliasNames, project, globalAliases, providers, installedProviderSet])

  const applyNavigation = useCallback((nav: PendingNav) => {
    if (nav.kind === 'stage') {
      setCreatingSubSOP(false)
      setNewSubSOPKey('')
      setSelectedSOPKey('default')
      setSelectedStageKey(nav.stageKey)
    } else if (nav.kind === 'template') {
      setCreatingSubSOP(false)
      setNewSubSOPKey('')
      setSelectedSOPKey(nav.sopKey)
    } else {
      setNewSubSOPKey('')
      setCreatingSubSOP(true)
    }
  }, [])

  function requestSwitchStage(nextKey: StageKey) {
    if (nextKey === selectedStageKey) return
    if (isDirty) {
      setDialogError('')
      setPendingNav({ kind: 'stage', stageKey: nextKey })
      return
    }
    applyNavigation({ kind: 'stage', stageKey: nextKey })
  }

  function requestSwitchTemplate(sopKey: string) {
    if (!creatingSubSOP && effectiveSOPKey === sopKey) return
    if (isDirty) {
      setDialogError('')
      setPendingNav({ kind: 'template', sopKey })
      return
    }
    applyNavigation({ kind: 'template', sopKey })
  }

  function requestCreateTemplate() {
    if (creatingSubSOP && selectedStageKey === 'implement') {
      setInspectorTab('template')
      setInspectorOpenNarrow(true)
      window.requestAnimationFrame(() => sopKeyInputRef.current?.focus())
      return
    }
    if (isDirty) {
      setDialogError('')
      setPendingNav({ kind: 'create-template' })
      return
    }
    applyNavigation({ kind: 'create-template' })
  }

  function startCustomizing() {
    if (!currentStageItem) return
    const clonedSteps = toDraftSteps(currentStageItem.sop.steps)
    setDraft({
      name: currentStageItem.sop.name || `${currentStageItem.stageName} SOP`,
      description: currentStageItem.sop.description || '',
      whenToUse: currentStageItem.sop.whenToUse || '',
      targetRepo: currentStageItem.sop.targetRepo || '',
      steps: clonedSteps,
    })
    setCustomizing(true)
    setSelectedStepUid(clonedSteps[0]?._uid ?? null)
    setSaveError('')
    setAttemptedSave(false)
  }

  function enableFinalGate() {
    const initialSteps = toDraftSteps([
      {
        key: 'final-check',
        name: '最终集成检查',
        kind: 'check',
        commands: ['go test ./...'],
        onFail: 'block',
      },
    ])
    setDraft({
      name: '项目最终门禁',
      description: '全部工作包完成后自动运行的最终集成检查/审查',
      whenToUse: '',
      targetRepo: '',
      steps: initialSteps,
    })
    setCustomizing(true)
    setSelectedStepUid(initialSteps[0]?._uid ?? null)
    setInspectorTab('step')
    setInspectorOpenNarrow(true)
    setSaveError('')
    setAttemptedSave(false)
  }

  function discardDraft(navAfter?: PendingNav | null) {
    setSaveError('')
    setDialogError('')
    setConfirmReset(false)
    setPendingNav(null)
    setAttemptedSave(false)
    clearUndoToast()

    if (navAfter) {
      applyNavigation(navAfter)
      return
    }
    if (creatingSubSOP) {
      setCreatingSubSOP(false)
      setSelectedSOPKey('default')
      setNewSubSOPKey('')
      return
    }
    if (activeIsServerSaved && currentStageItem) {
      const refSOP = effectiveSOPKey === 'default' ? currentStageItem.sop : activeTemplateSOP!
      const resetSteps = toDraftSteps(refSOP.steps)
      setDraft({
        name: refSOP.name,
        description: refSOP.description || '',
        whenToUse: refSOP.whenToUse || '',
        targetRepo: refSOP.targetRepo || '',
        steps: resetSteps,
      })
      setSelectedStepUid(resetSteps[0]?._uid ?? null)
    } else {
      setCustomizing(false)
      setDraft(null)
      const firstRo = currentStageItem?.sop.steps?.[0]
      setSelectedStepUid(
        isFinalGate ? null : firstRo ? `ro-${firstRo.key}-0` : null,
      )
    }
  }

  const handleSaveSOP = useCallback(
    async (navAfter?: PendingNav | null) => {
      if ((!isPlatformMode && !project) || !draft || selectedStageKey === 'accept' || saving) return
      setAttemptedSave(true)
      setSaveError('')
      setDialogError('')

      const res = validateSOPDraft(draft, {
        creatingSubSOP,
        newSubSOPKey,
        isFinalGate,
      })

      if (!res.valid) {
        const errMsg = res.firstErrorMessage || '请先修正模板或步骤中的错误'
        if (res.sopKeyError) {
          setInspectorTab('template')
          setInspectorOpenNarrow(true)
          window.requestAnimationFrame(() => sopKeyInputRef.current?.focus())
        } else if (res.firstErrorStepUid) {
          setSelectedStepUid(res.firstErrorStepUid)
          setInspectorTab('step')
          setInspectorOpenNarrow(true)
        }
        if (navAfter) {
          setDialogError(errMsg)
        } else {
          setSaveError(errMsg)
        }
        return
      }

      const targetKey = creatingSubSOP ? newSubSOPKey.trim() : effectiveSOPKey
      setSaving(true)
      try {
        const cleanSteps = sanitizeStepsForSave(draft.steps)
        const body = {
          name: draft.name.trim() || `${currentStageName} SOP`,
          description: draft.description.trim() || undefined,
          whenToUse: draft.whenToUse.trim() || undefined,
          targetRepo: draft.targetRepo.trim() || undefined,
          steps: cleanSteps,
        }
        if (isPlatformMode) {
          await api.updatePlatformStageSOP(selectedStageKey, {
            name: body.name,
            description: body.description,
            steps: cleanSteps,
          })
          clearUndoToast()
          await onRefresh()
          onNotify(`已保存平台默认「${currentStageName}」SOP`)
        } else {
          if (selectedStageKey === 'implement' && targetKey !== 'default') {
            await api.updateProjectSubSOP(project!.id, selectedStageKey, targetKey, body)
            if (!navAfter) {
              setCreatingSubSOP(false)
              setSelectedSOPKey(targetKey)
              setNewSubSOPKey('')
            }
          } else {
            await api.updateProjectStageSOP(project!.id, selectedStageKey, body)
          }
          clearUndoToast()
          await onRefresh()
          onNotify(`已保存「${body.name}」`)
        }
        setPendingNav(null)
        setAttemptedSave(false)
        if (navAfter) {
          applyNavigation(navAfter)
        }
      } catch (err) {
        const msg = err instanceof Error ? err.message : String(err)
        if (navAfter) {
          setDialogError(msg)
        } else {
          setSaveError(msg)
        }
      } finally {
        setSaving(false)
      }
    },
    [
      isPlatformMode,
      project,
      draft,
      selectedStageKey,
      saving,
      creatingSubSOP,
      newSubSOPKey,
      isFinalGate,
      effectiveSOPKey,
      currentStageName,
      onRefresh,
      onNotify,
      clearUndoToast,
      applyNavigation,
    ],
  )

  async function handleConfirmResetDefault() {
    if (!project || selectedStageKey === 'accept' || saving) return
    setSaving(true)
    setSaveError('')
    try {
      if (selectedStageKey === 'implement' && effectiveSOPKey !== 'default') {
        await api.deleteProjectSubSOP(project.id, selectedStageKey, effectiveSOPKey)
        setSelectedSOPKey('default')
        onNotify(`已删除模板「${effectiveSOPKey}」`)
      } else {
        await api.deleteProjectStageSOP(project.id, selectedStageKey)
        onNotify(`已恢复「${currentStageName}」阶段为平台默认 SOP`)
      }
      setConfirmReset(false)
      setCustomizing(false)
      setDraft(null)
      clearUndoToast()
      await onRefresh()
    } catch (err) {
      setSaveError(err instanceof Error ? err.message : String(err))
    } finally {
      setSaving(false)
    }
  }

  function updateStep(stepUid: string, patch: Partial<DraftStep>) {
    if (!draft) return
    setSaveError('')
    setDraft({
      ...draft,
      steps: draft.steps.map((s) => (s._uid === stepUid ? { ...s, ...patch } : s)),
    })
  }

  function changeStepKind(stepUid: string, nextKind: StepKind) {
    if (!draft) return
    if (isFinalGate && nextKind === 'agent') return
    setSaveError('')
    setDraft({
      ...draft,
      steps: draft.steps.map((s) =>
        s._uid === stepUid
          ? convertStepKind(s, nextKind, selectedStageKey, project?.defaultModelAlias)
          : s,
      ),
    })
  }

  function moveStep(index: number, delta: -1 | 1) {
    if (!draft) return
    const target = index + delta
    if (target < 0 || target >= draft.steps.length) return
    setSaveError('')
    const nextSteps = [...draft.steps]
    const [moved] = nextSteps.splice(index, 1)
    nextSteps.splice(target, 0, moved)
    setDraft({ ...draft, steps: nextSteps })
    setSelectedStepUid(moved._uid)
  }

  function removeStep(index: number) {
    if (!draft || draft.steps.length <= 1) return
    const removed = draft.steps[index]
    setSaveError('')
    const nextSteps = draft.steps.filter((_, i) => i !== index)
    setDraft({ ...draft, steps: nextSteps })
    if (selectedStepUid === removed._uid) {
      const fallback = nextSteps[Math.min(index, nextSteps.length - 1)]
      setSelectedStepUid(fallback?._uid ?? null)
    }

    clearUndoToast()
    const timerId = window.setTimeout(() => {
      setUndoDelete(null)
    }, 5000)
    setUndoDelete({ step: removed, index, timerId })
  }

  function handleUndoDelete() {
    if (!undoDelete || !draft) return
    window.clearTimeout(undoDelete.timerId)
    const insertAt = Math.max(0, Math.min(undoDelete.index, draft.steps.length))
    const nextSteps = [...draft.steps]
    nextSteps.splice(insertAt, 0, undoDelete.step)
    setDraft({ ...draft, steps: nextSteps })
    setSelectedStepUid(undoDelete.step._uid)
    setInspectorTab('step')
    setUndoDelete(null)
  }

  function insertStep(insertAt: number, kind: StepKind) {
    if (!draft) return
    if (isFinalGate && kind === 'agent') return
    setSaveError('')
    const newStep = buildNewStep(
      draft.steps,
      kind,
      selectedStageKey,
      project?.defaultModelAlias,
    )
    const nextSteps = [...draft.steps]
    const clampedIndex = Math.max(0, Math.min(insertAt, nextSteps.length))
    nextSteps.splice(clampedIndex, 0, newStep)
    setDraft({ ...draft, steps: nextSteps })
    setSelectedStepUid(newStep._uid)
    setInspectorTab('step')
    setInspectorOpenNarrow(true)

    if (insertHighlightTimerRef.current) {
      window.clearTimeout(insertHighlightTimerRef.current)
    }
    setJustInsertedUid(newStep._uid)
    insertHighlightTimerRef.current = window.setTimeout(() => {
      setJustInsertedUid(null)
    }, 600)

    window.requestAnimationFrame(() => {
      stepNameInputRef.current?.focus()
      stepNameInputRef.current?.select()
    })
  }

  // Register Cmd/Ctrl+S save, Escape dismissal, and browser beforeunload guard.
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 's') {
        e.preventDefault()
        if (isDirty && !saving) {
          void handleSaveSOP()
        }
        return
      }
      if (e.key === 'Escape') {
        if (document.querySelector('.sop-insert-popover')) return
        if (pendingNav) {
          setPendingNav(null)
          return
        }
        if (inspectorOpenNarrow) {
          setInspectorOpenNarrow(false)
          return
        }
        if (draft && inspectorTab === 'step') {
          setInspectorTab('template')
        }
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [isDirty, saving, handleSaveSOP, pendingNav, inspectorOpenNarrow, draft, inspectorTab])

  useEffect(() => {
    if (!isDirty) return
    const onBeforeUnload = (e: BeforeUnloadEvent) => {
      e.preventDefault()
      e.returnValue = ''
    }
    window.addEventListener('beforeunload', onBeforeUnload)
    return () => window.removeEventListener('beforeunload', onBeforeUnload)
  }, [isDirty])

  const currentLabel = useMemo(() => {
    if (creatingSubSOP) return draft?.name.trim() || '新开发模板'
    if (selectedStageKey === 'implement' && effectiveSOPKey !== 'default') {
      return draft?.name.trim() || effectiveSOPKey
    }
    return `「${currentStageName}」SOP`
  }, [creatingSubSOP, draft?.name, selectedStageKey, effectiveSOPKey, currentStageName])

  const targetLabel = useMemo(() => {
    if (!pendingNav) return ''
    if (pendingNav.kind === 'stage') {
      const name =
        FIXED_STAGES.find((s) => s.key === pendingNav.stageKey)?.name || pendingNav.stageKey
      return `阶段「${name}」`
    }
    if (pendingNav.kind === 'create-template') return '新建开发模板'
    if (pendingNav.sopKey === 'default') return '默认模板'
    if (pendingNav.sopKey === '_final_gate') return '项目最终门禁'
    const matched = implementTemplates.find((t) => t.sopKey === pendingNav.sopKey)
    return matched?.name || pendingNav.sopKey
  }, [pendingNav, implementTemplates])

  if (!isPlatformMode && !project) {
    return (
      <div className="page-shell">
        <div className="empty-state">请先在左侧选择或注册一个项目</div>
      </div>
    )
  }

  return (
    <div className={embedded ? 'wf-page platform-sop-embed' : 'wf-page'}>
      {/* Compact Page Header */}
      {!embedded && (
        <header className="wf-header">
          <div className="wf-header-left">
            <h1 className="wf-header-title">阶段 SOP</h1>
            <span
              className="wf-header-sub"
              title="所有任务固定按「需求澄清 → 技术方案 → 开发实现 → 人工验收」四阶段交付"
            >
              按四阶段编排步骤、命令门禁与异构审查
            </span>
          </div>
          <div className="wf-header-right">
            <span className="wf-header-meta">
              {project ? project.name : '平台默认基线'}
              {selectedFlow
                ? ` · 验收后自动沉淀：${selectedFlow.distillAfterAccept ? '已开启' : '未开启'}`
                : ''}
            </span>
          </div>
        </header>
      )}

      {/* Fixed 4-Stage Horizontal Stepper */}
      <StageStepper
        selectedStageKey={selectedStageKey}
        stageSops={stageSops}
        onSelectStage={requestSwitchStage}
      />

      {/* Implement Stage Template Catalog Strip */}
      {!isPlatformMode && project && selectedStageKey === 'implement' && (
        <TemplateStrip
          project={project}
          templates={implementTemplates}
          effectiveSOPKey={effectiveSOPKey}
          creatingSubSOP={creatingSubSOP}
          isDirty={isDirty}
          onSelectTemplate={requestSwitchTemplate}
          onStartCreateTemplate={requestCreateTemplate}
          onOpenProjectParallel={onOpenProjectGeneral}
        />
      )}

      {/* Full-Height Split Workspace: Dot-Grid Flow Canvas + Inspector */}
      <div className="wf-workspace">
        <FlowCanvas
          project={project}
          scopeMode={scopeMode}
          selectedStageKey={selectedStageKey}
          currentStageName={currentStageName}
          currentStageItem={currentStageItem}
          effectiveSOPKey={effectiveSOPKey}
          isFinalGate={isFinalGate}
          creatingSubSOP={creatingSubSOP}
          customizing={customizing}
          activeIsServerSaved={activeIsServerSaved}
          hasFinalGateSaved={hasFinalGateSaved}
          draft={draft}
          validation={displayValidation}
          isDirty={isDirty}
          saving={saving}
          saveError={saveError}
          selectedStepUid={selectedStepUid}
          justInsertedUid={justInsertedUid}
          agents={agents}
          globalAliases={globalAliases}
          providers={providers}
          installedProviderSet={installedProviderSet}
          undoDelete={undoDelete ? { step: undoDelete.step, index: undoDelete.index } : null}
          onStartCustomizing={startCustomizing}
          onEnableFinalGate={enableFinalGate}
          onSave={() => void handleSaveSOP()}
          onDiscard={() => discardDraft()}
          onSelectStep={(uid) => {
            setSelectedStepUid(uid)
            setInspectorTab('step')
            setInspectorOpenNarrow(true)
          }}
          onOpenTemplateSettings={() => {
            setInspectorTab('template')
            setInspectorOpenNarrow(true)
          }}
          onCanvasBlankClick={() => {
            if (selectedStageKey !== 'accept') {
              setInspectorTab('template')
            }
            setInspectorOpenNarrow(false)
          }}
          onInsertStep={insertStep}
          onMoveStep={moveStep}
          onRemoveStep={removeStep}
          onUndoDelete={handleUndoDelete}
          onOpenPlatformBaseline={onOpenPlatformBaseline}
        />

        {inspectorOpenNarrow && (
          <div
            className="sop-inspector-backdrop"
            aria-hidden="true"
            onClick={() => setInspectorOpenNarrow(false)}
          />
        )}

        <InspectorPanel
          project={project}
          scopeMode={scopeMode}
          selectedFlow={selectedFlow}
          selectedStageKey={selectedStageKey}
          currentStageName={currentStageName}
          currentStageItem={currentStageItem}
          effectiveSOPKey={effectiveSOPKey}
          isFinalGate={isFinalGate}
          creatingSubSOP={creatingSubSOP}
          newSubSOPKey={newSubSOPKey}
          customizing={customizing}
          activeIsServerSaved={activeIsServerSaved}
          hasFinalGateSaved={hasFinalGateSaved}
          draft={draft}
          selectedStepUid={selectedStepUid}
          inspectorTab={inspectorTab}
          validation={displayValidation}
          confirmReset={confirmReset}
          saving={saving}
          agents={agents}
          globalAliases={globalAliases}
          providers={providers}
          installedProviderSet={installedProviderSet}
          agentOptions={agentOptions}
          aliasSlotOptions={aliasSlotOptions}
          stepNameInputRef={stepNameInputRef}
          sopKeyInputRef={sopKeyInputRef}
          isOpenNarrow={inspectorOpenNarrow}
          onCloseNarrow={() => setInspectorOpenNarrow(false)}
          onChangeTab={setInspectorTab}
          onChangeNewSubSOPKey={(val) => {
            setSaveError('')
            setDialogError('')
            setSopKeyTouched(true)
            setNewSubSOPKey(val)
          }}
          onUpdateDraft={(patch) => {
            if (!draft) return
            setSaveError('')
            setDialogError('')
            setDraft({ ...draft, ...patch })
          }}
          onUpdateStep={updateStep}
          onChangeStepKind={changeStepKind}
          onMoveStep={moveStep}
          onRemoveStep={removeStep}
          onStartCustomizing={startCustomizing}
          onEnableFinalGate={enableFinalGate}
          onSetConfirmReset={setConfirmReset}
          onConfirmResetDefault={() => void handleConfirmResetDefault()}
          onOpenAgents={onOpenAgents}
          onOpenPersonalAliases={onOpenPersonalAliases}
        />
      </div>

      <UnsavedDialog
        pendingNav={pendingNav}
        currentLabel={currentLabel}
        targetLabel={targetLabel}
        saving={saving}
        error={dialogError}
        onCancel={() => {
          setPendingNav(null)
          setDialogError('')
        }}
        onDiscard={() => discardDraft(pendingNav)}
        onSaveAndContinue={() => void handleSaveSOP(pendingNav)}
      />
    </div>
  )
}
