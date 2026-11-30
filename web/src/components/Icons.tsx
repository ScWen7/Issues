import type { SVGProps } from 'react'

type IconProps = SVGProps<SVGSVGElement> & { size?: number }

function Icon({ size = 16, children, ...rest }: IconProps) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      strokeWidth={1.5}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      {...rest}
    >
      {children}
    </svg>
  )
}

export function BrandMark({ size = 20, className }: { size?: number; className?: string }) {
  return (
    <svg
      width={size}
      height={size}
      className={className}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={1.7}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <path d="M11 6 9.4 4.4a2 2 0 0 0-2.8 0l-4.2 4.2a2 2 0 0 0 0 2.8l4.2 4.2a2 2 0 0 0 2.8 0l3.6-3.6" />
      <path d="m13 18 1.6 1.6a2 2 0 0 0 2.8 0l4.2-4.2a2 2 0 0 0 0-2.8l-4.2-4.2a2 2 0 0 0-2.8 0L11 12" />
      <circle cx="18.5" cy="5.5" r="1.6" fill="var(--accent)" stroke="none" />
    </svg>
  )
}

export function IconPlus(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M8 3.25v9.5M3.25 8h9.5" />
    </Icon>
  )
}

export function IconSparkles(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M8 2.25 9.2 5.8 12.75 7 9.2 8.2 8 11.75 6.8 8.2 3.25 7 6.8 5.8 8 2.25Z" />
      <path d="M12.5 11v2.5M11.25 12.25h2.5" />
    </Icon>
  )
}

export function IconCheckCircle(props: IconProps) {
  return (
    <Icon {...props}>
      <circle cx="8" cy="8" r="6" />
      <path d="m5.5 8.1 1.7 1.7 3.4-3.5" />
    </Icon>
  )
}

export function IconClock(props: IconProps) {
  return (
    <Icon {...props}>
      <circle cx="8" cy="8" r="6" />
      <path d="M8 4.75V8l2.25 1.25" />
    </Icon>
  )
}

export function IconAlert(props: IconProps) {
  return (
    <Icon {...props}>
      <circle cx="8" cy="8" r="6" />
      <path d="M8 5.25v3.25M8 10.75h.01" />
    </Icon>
  )
}

export function IconRefresh(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M13 4.5v3h-3" />
      <path d="M12.5 7.5A4.75 4.75 0 1 0 11.9 11" />
    </Icon>
  )
}

export function IconBook(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M3 3.25h3.75A1.75 1.75 0 0 1 8.5 5v8.25a1.25 1.25 0 0 0-1.25-1.25H3V3.25Z" />
      <path d="M13 3.25H9.25A1.75 1.75 0 0 0 7.5 5v8.25A1.25 1.25 0 0 1 8.75 12H13V3.25Z" />
    </Icon>
  )
}

export function IconFolder(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M2.25 4.25A1.25 1.25 0 0 1 3.5 3h2.6l1.3 1.5h5.1a1.25 1.25 0 0 1 1.25 1.25v6a1.25 1.25 0 0 1-1.25 1.25h-9A1.25 1.25 0 0 1 2.25 11.75v-7.5Z" />
    </Icon>
  )
}

export function IconChevronDown(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="m4 6 4 4 4-4" />
    </Icon>
  )
}

export function IconChevronRight(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="m6 4 4 4-4 4" />
    </Icon>
  )
}

export function IconX(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="m4.25 4.25 7.5 7.5M11.75 4.25l-7.5 7.5" />
    </Icon>
  )
}

export function IconSend(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M13.5 2.5 7.25 8.75" />
      <path d="m13.5 2.5-4 11-2.25-4.75L2.5 6.5l11-4Z" />
    </Icon>
  )
}

export function IconSliders(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M2.5 5h11M2.5 11h11" />
      <circle cx="5.5" cy="5" r="1.5" fill="currentColor" />
      <circle cx="10.5" cy="11" r="1.5" fill="currentColor" />
    </Icon>
  )
}

export function IconTerminal(props: IconProps) {
  return (
    <Icon {...props}>
      <rect x="2" y="3" width="12" height="10" rx="2" />
      <path d="m4.75 6.5 2 1.75-2 1.75M8.25 10h3" />
    </Icon>
  )
}

export function IconCopy(props: IconProps) {
  return (
    <Icon {...props}>
      <rect x="5.5" y="5.5" width="8" height="8" rx="1.5" />
      <path d="M3.5 10.5H3a1.5 1.5 0 0 1-1.5-1.5V3A1.5 1.5 0 0 1 3 1.5h6A1.5 1.5 0 0 1 10.5 3v.5" />
    </Icon>
  )
}

export function IconCheck(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="m3.5 8.25 3 3 6-6.5" />
    </Icon>
  )
}

export function IconHistory(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M3.25 5.25v-2.5h2.5" />
      <path d="M3.5 5.25A5 5 0 1 1 3 8" />
      <path d="M8 5.25V8l2 1.25" />
    </Icon>
  )
}

export function IconMessageSquare(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M3 4.25A1.75 1.75 0 0 1 4.75 2.5h6.5A1.75 1.75 0 0 1 13 4.25v5A1.75 1.75 0 0 1 11.25 11H6.5L3.5 13.5V11H4.75A1.75 1.75 0 0 1 3 9.25v-5Z" />
    </Icon>
  )
}

export function IconWorkflow(props: IconProps) {
  return (
    <Icon {...props}>
      <rect x="2" y="2.5" width="4" height="4" rx="1" />
      <rect x="10" y="2.5" width="4" height="4" rx="1" />
      <rect x="6" y="9.5" width="4" height="4" rx="1" />
      <path d="M6 4.5h4M8 6.5v3" />
    </Icon>
  )
}

export function IconShield(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M8 2.25 13 4.25v3.5c0 3.1-2.1 5.15-5 6-2.9-.85-5-2.9-5-6v-3.5l5-2Z" />
      <path d="m6 8 1.5 1.5L10.5 6.5" />
    </Icon>
  )
}

export function IconSquareStop(props: IconProps) {
  return (
    <Icon {...props}>
      <rect x="4" y="4" width="8" height="8" rx="1.5" fill="currentColor" />
    </Icon>
  )
}

export function IconArrowRight(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M3 8h10M9.25 4.25 13 8l-3.75 3.75" />
    </Icon>
  )
}

export function IconTrash(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M3 4.5h10M6 4.5V3h4v1.5M5 4.5l.5 8.5h5l.5-8.5" />
    </Icon>
  )
}

export function IconArrowUp(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M8 12.5V3.5M4.5 7 8 3.5 11.5 7" />
    </Icon>
  )
}

export function IconArrowDown(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M8 3.5v9M4.5 9 8 12.5 11.5 9" />
    </Icon>
  )
}

export function IconMoreHorizontal(props: IconProps) {
  return (
    <Icon {...props}>
      <circle cx="4" cy="8" r="1" fill="currentColor" />
      <circle cx="8" cy="8" r="1" fill="currentColor" />
      <circle cx="12" cy="8" r="1" fill="currentColor" />
    </Icon>
  )
}

export function IconRotateCcw(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M3 4.5v3h3" />
      <path d="M3.5 7.5A4.75 4.75 0 1 1 4.1 11" />
    </Icon>
  )
}

export function IconLayers(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="m8 2.5 5.5 3-5.5 3-5.5-3 5.5-3Z" />
      <path d="m2.5 8.5 5.5 3 5.5-3" />
      <path d="m2.5 11.25 5.5 3 5.5-3" />
    </Icon>
  )
}
