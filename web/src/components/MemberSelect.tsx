import { UserRound } from 'lucide-react'
import type { StageKey, StageOwners, User } from '../types'
import { getStageLabel } from '../utils'
import { PopoverSelect } from './PopoverSelect'

export function MemberAvatar({ user }: { user: User }) {
  return <span aria-hidden="true" className="member-avatar">{Array.from(user.displayName || user.username)[0]?.toUpperCase()}</span>
}

export function MemberName({ user }: { user?: User }) {
  if (!user) return null
  return <span className="member-name" title={user.displayName}><MemberAvatar user={user} /><span>{user.displayName}</span></span>
}

interface MemberSelectProps {
  label: string
  users: User[]
  value: string
  onChange: (id: string) => void
  emptyLabel?: string
  placement?: 'top' | 'bottom'
  disabled?: boolean
}

export function MemberSelect({ label, users, value, onChange, emptyLabel = '未指派', placement, disabled }: MemberSelectProps) {
  const options = users.filter((user) => !user.disabled || user.id === value).map((user) => ({
    value: user.id,
    label: user.displayName,
    meta: user.disabled ? '已停用' : user.title,
    icon: <MemberAvatar user={user} />,
    disabled: user.disabled,
  }))
  return (
    <PopoverSelect
      ariaLabel={label}
      value={value}
      options={[{ value: '', label: emptyLabel }, ...options]}
      onChange={onChange}
      icon={<UserRound size={13} />}
      size="sm" fullWidth searchable={options.length > 6} searchPlaceholder="搜索成员"
      className="member-select" placement={placement} disabled={disabled}
    />
  )
}

export const ownerStages: StageKey[] = ['clarify', 'plan', 'implement', 'accept']

export function StageOwnerFields({ users, owners, onChange, emptyLabel }: {
  users: User[]
  owners: StageOwners
  onChange: (stage: StageKey, id: string) => void
  emptyLabel: string
}) {
  return (
    <div className="stage-owners-grid">
      {ownerStages.map((stage) => (
        <div key={stage}>
          <span className="field-label">{getStageLabel(stage)}</span>
          <MemberSelect label={getStageLabel(stage) + '负责人'} users={users} value={owners[stage] || ''}
            onChange={(id) => onChange(stage, id)} emptyLabel={emptyLabel} />
        </div>
      ))}
    </div>
  )
}
