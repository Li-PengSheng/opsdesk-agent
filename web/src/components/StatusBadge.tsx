import type { ReactNode } from 'react'
import {
  cx,
  diagnosisStatusMeta,
  jobStatusMeta,
  modelClassName,
  modelLabel,
  priorityMeta,
  ticketStatusMeta,
} from '../lib/format'

export function Badge({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <span
      className={cx(
        'inline-flex max-w-full items-center gap-1 rounded-full px-2 py-0.5 text-xs font-medium ring-1 ring-inset',
        className ?? 'bg-slate-100 text-slate-600 ring-slate-500/20',
      )}
    >
      {children}
    </span>
  )
}

export function TicketStatusBadge({ status }: { status: number }) {
  const meta = ticketStatusMeta[status] ?? {
    label: `未知 (${status})`,
    className: 'bg-slate-100 text-slate-600 ring-slate-500/20',
  }
  return <Badge className={meta.className}>{meta.label}</Badge>
}

export function JobStatusBadge({ status }: { status: number }) {
  const meta = jobStatusMeta[status] ?? {
    label: `未知 (${status})`,
    className: 'bg-slate-100 text-slate-600 ring-slate-500/20',
  }
  return <Badge className={meta.className}>{meta.label}</Badge>
}

export function PriorityBadge({ priority }: { priority: number }) {
  const meta = priorityMeta[priority] ?? {
    label: `P${priority}`,
    className: 'bg-slate-100 text-slate-600 ring-slate-500/20',
  }
  return <Badge className={meta.className}>优先级 {meta.label}</Badge>
}

export function DiagnosisStatusBadge({ status }: { status: string | undefined }) {
  if (!status) {
    return <Badge className="bg-slate-100 text-slate-600 ring-slate-500/20">历史报告 · 无状态字段</Badge>
  }
  const meta = diagnosisStatusMeta[status]
  return (
    <Badge className={meta?.className ?? 'bg-orange-50 text-orange-700 ring-orange-600/20'}>
      {meta ? meta.label : `${status} · 未知状态`}
    </Badge>
  )
}

export function ModelBadge({ model }: { model: string | undefined | null }) {
  return <Badge className={modelClassName(model)}>{modelLabel(model)}</Badge>
}
