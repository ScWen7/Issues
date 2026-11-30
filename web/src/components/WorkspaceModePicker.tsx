import { useEffect, useMemo, useRef, useState } from 'react'
import { Check, ChevronDown, ChevronRight, Folder, FolderGit2, GitBranch, RefreshCw } from 'lucide-react'
import { api } from '../api'
import type { GitWorktreeInfo, WorkspaceMode } from '../types'

interface Props {
  projectId: string | undefined
  /** Local project repo path (or selected sub-repo path in multi-repo mode). */
  repoPath: string
  /** Current selected directory mode. */
  mode: WorkspaceMode
  /** Selected existing worktree path when mode === 'existing_worktree'. */
  worktreePath: string
  onChange: (next: { mode: WorkspaceMode; worktreePath: string }) => void
  /** Compact inline pill for stage footbars, or standard select row for drawers. */
  size?: 'sm' | 'md'
  placement?: 'bottom' | 'top'
  disabled?: boolean
}

function compactHomePath(raw: string): string {
  const s = raw.trim()
  if (!s) return ''
  // Shorten /Users/<name>/... or /home/<name>/... to ~/...
  return s.replace(/^\/(?:Users|home)\/[^/]+/, '~')
}

function basenameOf(raw: string): string {
  const s = raw.trim().replace(/\/+$/, '')
  if (!s) return ''
  const idx = s.lastIndexOf('/')
  return idx >= 0 ? s.slice(idx + 1) : s
}

export function WorkspaceModePicker({
  projectId,
  repoPath,
  mode,
  worktreePath,
  onChange,
  size = 'md',
  placement = 'bottom',
  disabled = false,
}: Props) {
  const [open, setOpen] = useState(false)
  const [existingExpanded, setExistingExpanded] = useState(mode === 'existing_worktree')
  const [resolvedPlacement, setResolvedPlacement] = useState<'bottom' | 'top'>(placement)
  const [worktrees, setWorktrees] = useState<GitWorktreeInfo[]>([])
  const [isGitRepo, setIsGitRepo] = useState<boolean>(true)
  const [loadingWt, setLoadingWt] = useState(false)
  const [loadedKey, setLoadedKey] = useState('')
  const rootRef = useRef<HTMLDivElement>(null)

  const queryKey = `${projectId ?? ''}::${repoPath}`

  useEffect(() => {
    setLoadedKey('')
    setWorktrees([])
  }, [queryKey])

  useEffect(() => {
    if (!open) return
    const handleOutside = (e: MouseEvent) => {
      if (rootRef.current && !rootRef.current.contains(e.target as Node)) {
        setOpen(false)
      }
    }
    const handleKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpen(false)
    }
    document.addEventListener('mousedown', handleOutside)
    document.addEventListener('keydown', handleKey)
    return () => {
      document.removeEventListener('mousedown', handleOutside)
      document.removeEventListener('keydown', handleKey)
    }
  }, [open])

  async function loadWorktrees(force = false) {
    if (!projectId) return
    if (!force && loadedKey === queryKey) return
    setLoadingWt(true)
    try {
      const res = await api.listProjectWorktrees(projectId, repoPath || undefined)
      setIsGitRepo(res.isGitRepo)
      setWorktrees(res.worktrees ?? [])
      setLoadedKey(queryKey)
    } catch {
      setWorktrees([])
    } finally {
      setLoadingWt(false)
    }
  }

  function handleToggle() {
    if (disabled) return
    const next = !open
    if (next) {
      if (rootRef.current) {
        const rect = rootRef.current.getBoundingClientRect()
        const spaceBelow = window.innerHeight - rect.bottom
        if (placement === 'top' || (spaceBelow < 280 && rect.top > spaceBelow)) {
          setResolvedPlacement('top')
        } else {
          setResolvedPlacement('bottom')
        }
      }
      void loadWorktrees(false)
    }
    setOpen(next)
  }

  const secondaryWorktrees = useMemo(
    () => worktrees.filter((wt) => !wt.isMain && !wt.bare && !wt.prunable),
    [worktrees],
  )

  const selectedExisting = useMemo(
    () => secondaryWorktrees.find((wt) => wt.path === worktreePath),
    [secondaryWorktrees, worktreePath],
  )

  const triggerLabel = useMemo(() => {
    if (mode === 'new_worktree') return '新建 worktree'
    if (mode === 'existing_worktree') {
      if (selectedExisting?.branch) return `worktree · ${selectedExisting.branch}`
      if (worktreePath) return `worktree · ${basenameOf(worktreePath)}`
      return '已有 worktree'
    }
    return '项目目录'
  }, [mode, selectedExisting, worktreePath])

  const triggerSub = useMemo(() => {
    if (mode === 'local') return compactHomePath(repoPath)
    if (mode === 'existing_worktree') return compactHomePath(worktreePath)
    return '进入编码时派生独立分支目录'
  }, [mode, repoPath, worktreePath])

  const TriggerIcon = mode === 'new_worktree' ? GitBranch : mode === 'existing_worktree' ? FolderGit2 : Folder

  return (
    <div ref={rootRef} className={`ws-mode-picker ${size} ${open ? 'open' : ''}`}>
      <button
        type="button"
        className="ws-mode-trigger"
        disabled={disabled}
        onClick={handleToggle}
        title={mode === 'existing_worktree' && worktreePath ? worktreePath : repoPath || triggerLabel}
      >
        <TriggerIcon size={size === 'sm' ? 13 : 14} className="ws-mode-icon" />
        <span className="ws-mode-trigger-label">{triggerLabel}</span>
        {size === 'md' && triggerSub && <span className="ws-mode-trigger-sub mono">{triggerSub}</span>}
        <ChevronDown size={13} className="ws-mode-caret" />
      </button>

      {open && (
        <div className={`ws-mode-menu placement-${resolvedPlacement}`} role="menu">
          <button
            type="button"
            role="menuitemradio"
            aria-checked={mode === 'local'}
            className={`ws-mode-item ${mode === 'local' ? 'selected' : ''}`}
            onClick={() => {
              onChange({ mode: 'local', worktreePath: '' })
              setOpen(false)
            }}
          >
            <Folder size={14} className="ws-mode-item-icon" />
            <span className="ws-mode-item-main">
              <span className="ws-mode-item-title">项目目录</span>
              {repoPath && <span className="ws-mode-item-path mono">{compactHomePath(repoPath)}</span>}
            </span>
            {mode === 'local' && <Check size={14} className="ws-mode-check" />}
          </button>

          <button
            type="button"
            role="menuitemradio"
            aria-checked={mode === 'new_worktree'}
            disabled={!isGitRepo}
            className={`ws-mode-item ${mode === 'new_worktree' ? 'selected' : ''}`}
            onClick={() => {
              onChange({ mode: 'new_worktree', worktreePath: '' })
              setOpen(false)
            }}
          >
            <GitBranch size={14} className="ws-mode-item-icon" />
            <span className="ws-mode-item-main">
              <span className="ws-mode-item-title">新建 worktree</span>
              <span className="ws-mode-item-path">
                {isGitRepo ? '并行任务时自动派生隔离目录' : '当前目录非 Git 仓库'}
              </span>
            </span>
            {mode === 'new_worktree' && <Check size={14} className="ws-mode-check" />}
          </button>

          <div className="ws-mode-divider" />

          <div className="ws-mode-existing-group">
            <div className="ws-mode-existing-head">
              <button
                type="button"
                className={`ws-mode-item ws-mode-existing-toggle ${mode === 'existing_worktree' ? 'selected' : ''}`}
                disabled={!isGitRepo}
                onClick={() => {
                  const nextExp = !existingExpanded
                  setExistingExpanded(nextExp)
                  if (nextExp && loadedKey !== queryKey) {
                    void loadWorktrees(false)
                  }
                }}
              >
                <FolderGit2 size={14} className="ws-mode-item-icon" />
                <span className="ws-mode-item-main">
                  <span className="ws-mode-item-title">
                    已有 worktree
                    {secondaryWorktrees.length > 0 && (
                      <span className="ws-mode-count">{secondaryWorktrees.length}</span>
                    )}
                  </span>
                </span>
                {existingExpanded ? <ChevronDown size={13} className="ws-mode-caret" /> : <ChevronRight size={13} className="ws-mode-caret" />}
              </button>
              {isGitRepo && (
                <button
                  type="button"
                  className="ws-mode-refresh-btn"
                  title="刷新已有 worktree 列表"
                  disabled={loadingWt}
                  onClick={() => {
                    setExistingExpanded(true)
                    void loadWorktrees(true)
                  }}
                >
                  <RefreshCw size={12} className={loadingWt ? 'spin' : ''} />
                </button>
              )}
            </div>

            {existingExpanded && (
              <div className="ws-mode-sublist">
                {loadingWt ? (
                  <div className="ws-mode-empty">正在读取 git worktree…</div>
                ) : secondaryWorktrees.length === 0 ? (
                  <div className="ws-mode-empty">当前仓库暂无已有 worktree</div>
                ) : (
                  secondaryWorktrees.map((wt) => {
                    const active = mode === 'existing_worktree' && worktreePath === wt.path
                    return (
                      <button
                        key={wt.path}
                        type="button"
                        role="menuitemradio"
                        aria-checked={active}
                        className={`ws-mode-subitem ${active ? 'selected' : ''}`}
                        onClick={() => {
                          onChange({ mode: 'existing_worktree', worktreePath: wt.path })
                          setOpen(false)
                        }}
                      >
                        <div className="ws-mode-subitem-copy">
                          <span className="ws-mode-subitem-branch mono">
                            {wt.branch || (wt.detached ? 'detached HEAD' : basenameOf(wt.path))}
                          </span>
                          <span className="ws-mode-subitem-path mono">{compactHomePath(wt.path)}</span>
                        </div>
                        {active && <Check size={13} className="ws-mode-check" />}
                      </button>
                    )
                  })
                )}
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  )
}
