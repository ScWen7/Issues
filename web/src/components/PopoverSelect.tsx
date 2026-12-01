import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Check, ChevronDown, Search } from 'lucide-react'

export interface PopoverOption {
  value: string
  label: string
  icon?: ReactNode
  description?: string
  meta?: string
  group?: string
  disabled?: boolean
  dot?: 'ok' | 'warn' | 'off'
}

interface Props {
  ariaLabel?: string
  value: string
  options: PopoverOption[]
  onChange: (value: string) => void
  placeholder?: string
  icon?: ReactNode
  variant?: 'default' | 'ghost'
  searchable?: boolean
  searchPlaceholder?: string
  align?: 'left' | 'right'
  placement?: 'bottom' | 'top'
  size?: 'sm' | 'md'
  fullWidth?: boolean
  menuLayout?: 'inline' | 'stacked'
  className?: string
  disabled?: boolean
  triggerDot?: 'ok' | 'warn' | 'off'
  footerAction?: { label: string; onClick: () => void }
  footerActions?: { label: string; onClick: () => void }[]
}

export function PopoverSelect({
  ariaLabel,
  value,
  options,
  onChange,
  placeholder = '请选择',
  icon,
  variant = 'default',
  searchable = false,
  searchPlaceholder = '搜索…',
  align = 'left',
  placement = 'bottom',
  size = 'md',
  fullWidth = false,
  menuLayout = 'inline',
  className = '',
  disabled = false,
  triggerDot,
  footerAction,
  footerActions,
}: Props) {
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [resolvedPlacement, setResolvedPlacement] = useState<'bottom' | 'top'>(placement)
  const rootRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    setResolvedPlacement(placement)
  }, [placement])

  useEffect(() => {
    if (!open) {
      setQuery('')
      return
    }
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

  const selected = options.find((o) => o.value === value)
  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    if (!q) return options
    return options.filter(
      (o) =>
        o.label.toLowerCase().includes(q) ||
        o.value.toLowerCase().includes(q) ||
        (o.description || '').toLowerCase().includes(q),
    )
  }, [options, query])

  const groups = new Map<string, PopoverOption[]>()
  for (const opt of filtered) {
    const g = opt.group || ''
    if (!groups.has(g)) groups.set(g, [])
    groups.get(g)!.push(opt)
  }

  function handleToggleOpen() {
    if (!open && placement === 'bottom' && rootRef.current) {
      const rect = rootRef.current.getBoundingClientRect()
      const spaceBelow = window.innerHeight - rect.bottom
      setResolvedPlacement(spaceBelow < 260 && rect.top > spaceBelow ? 'top' : 'bottom')
    } else if (!open) {
      setResolvedPlacement(placement)
    }
    setOpen((v) => !v)
  }

  const allFooterActions = footerActions ?? (footerAction ? [footerAction] : [])

  return (
    <div
      ref={rootRef}
      className={`pop-select ${size} variant-${variant} ${fullWidth ? 'full-width' : ''} ${open ? 'open' : ''} ${className}`}
    >
      <button
        type="button"
        className="pop-select-trigger"
        aria-label={ariaLabel}
        aria-haspopup="listbox"
        aria-expanded={open}
        disabled={disabled}
        onClick={handleToggleOpen}
      >
        {(selected?.icon || icon) && <span className="pop-select-icon">{selected?.icon || icon}</span>}
        {triggerDot && (
          <span
            className={`status-dot ${triggerDot === 'ok' ? 'ok' : triggerDot === 'warn' ? 'warn' : ''}`}
            aria-hidden="true"
          />
        )}
        <span className="pop-select-label">{selected?.label ?? (value || placeholder)}</span>
        {variant !== 'ghost' && menuLayout !== 'stacked' && selected?.meta && (
          <span className="pop-select-meta">{selected.meta}</span>
        )}
        <ChevronDown size={13} className="pop-select-chevron" />
      </button>

      {open && (
        <div
          className={`pop-select-menu align-${align} place-${resolvedPlacement} layout-${menuLayout}`}
          role="listbox"
          aria-label={ariaLabel || placeholder}
        >
          {searchable && (
            <div className="pop-select-search">
              <Search size={12} />
              <input
                autoFocus
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder={searchPlaceholder}
              />
            </div>
          )}

          {filtered.length === 0 ? (
            <div className="sb-empty" style={{ textAlign: 'center', padding: 12 }}>
              无匹配项
            </div>
          ) : (
            Array.from(groups.entries()).map(([groupName, items]) => (
              <div key={groupName || '_default'} className="pop-select-group">
                {groupName && <div className="pop-select-group-title">{groupName}</div>}
                {items.map((opt) => {
                  const isActive = opt.value === value
                  return (
                    <button
                      key={opt.value}
                      type="button"
                      role="option"
                      aria-selected={isActive}
                      disabled={opt.disabled}
                      className={`pop-select-item ${isActive ? 'active' : ''}`}
                      onClick={() => {
                        onChange(opt.value)
                        setOpen(false)
                      }}
                    >
                      {opt.icon}
                      {opt.dot && (
                        <span
                          className={`status-dot ${opt.dot === 'ok' ? 'ok' : opt.dot === 'warn' ? 'warn' : ''}`}
                        />
                      )}
                      <div className="pop-select-item-body">
                        <div className="pop-select-item-top">
                          <span className="pop-select-item-label">{opt.label}</span>
                          {opt.meta && menuLayout !== 'stacked' && (
                            <span className="pop-select-item-meta">{opt.meta}</span>
                          )}
                        </div>
                        {opt.meta && menuLayout === 'stacked' && (
                          <div className="pop-select-item-meta-line">{opt.meta}</div>
                        )}
                        {opt.description && opt.description !== opt.meta && (
                          <div className="pop-select-item-desc">{opt.description}</div>
                        )}
                      </div>
                      <span className="pop-select-check">{isActive && <Check size={13} />}</span>
                    </button>
                  )
                })}
              </div>
            ))
          )}

          {allFooterActions.length > 0 && (
            <div className="pop-select-footer">
              {allFooterActions.map((act) => (
                <button
                  key={act.label}
                  type="button"
                  className="pop-select-footer-btn"
                  onClick={() => {
                    setOpen(false)
                    act.onClick()
                  }}
                >
                  {act.label}
                </button>
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  )
}
