export function cx(...classes: Array<string | false | null | undefined>): string {
  return classes.filter(Boolean).join(' ')
}

export function formatDateTime(value: string | undefined | null): string {
  if (!value) return '—'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  return date.toLocaleString('zh-CN', { hour12: false })
}

export function formatDuration(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms)) return '—'
  return `${ms} ms`
}

export function prettyJSON(value: unknown): string {
  if (value === undefined) return '—'
  if (typeof value === 'string') {
    try {
      return JSON.stringify(JSON.parse(value), null, 2)
    } catch {
      return value
    }
  }
  try {
    return JSON.stringify(value, null, 2)
  } catch {
    return String(value)
  }
}

export function parseMaybeJSON(value: unknown): unknown {
  if (typeof value !== 'string') return value
  try {
    return JSON.parse(value)
  } catch {
    return value
  }
}

export function asRecord(value: unknown): Record<string, unknown> | null {
  const parsed = parseMaybeJSON(value)
  if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
    return parsed as Record<string, unknown>
  }
  return null
}

export function stringifyFactValue(value: unknown): string {
  if (value === null || value === undefined) return 'null'
  if (typeof value === 'string') return value
  if (typeof value === 'number' || typeof value === 'boolean') return String(value)
  try {
    return JSON.stringify(value)
  } catch {
    return String(value)
  }
}

export const ticketStatusMeta: Record<number, { label: string; className: string }> = {
  0: { label: 'OPEN · 待处理', className: 'bg-amber-50 text-amber-700 ring-amber-600/20' },
  1: { label: 'IN_PROGRESS · 处理中', className: 'bg-sky-50 text-sky-700 ring-sky-600/20' },
  2: { label: 'RESOLVED · 已解决', className: 'bg-emerald-50 text-emerald-700 ring-emerald-600/20' },
}

export const jobStatusMeta: Record<number, { label: string; className: string }> = {
  0: { label: 'PENDING · 排队中', className: 'bg-slate-100 text-slate-600 ring-slate-500/20' },
  1: { label: 'RUNNING · 运行中', className: 'bg-sky-50 text-sky-700 ring-sky-600/20' },
  2: { label: 'SUCCEEDED · 已完成', className: 'bg-emerald-50 text-emerald-700 ring-emerald-600/20' },
  3: { label: 'FAILED · 失败', className: 'bg-red-50 text-red-700 ring-red-600/20' },
}

export const priorityMeta: Record<number, { label: string; className: string }> = {
  1: { label: '高', className: 'bg-red-50 text-red-700 ring-red-600/20' },
  2: { label: '中', className: 'bg-amber-50 text-amber-700 ring-amber-600/20' },
  3: { label: '低', className: 'bg-slate-100 text-slate-600 ring-slate-500/20' },
}

export const diagnosisStatusMeta: Record<
  string,
  { label: string; className: string; note: string }
> = {
  SUPPORTED: {
    label: 'SUPPORTED · 有证据支持',
    className: 'bg-emerald-50 text-emerald-700 ring-emerald-600/20',
    note: '结论有当前观测事实支持，仍需人工复核后决定处置。',
  },
  SUSPECTED: {
    label: 'SUSPECTED · 疑似待确认',
    className: 'bg-orange-50 text-orange-700 ring-orange-600/20',
    note: '现有证据指向该方向，但尚未确认，不等同于确定根因。',
  },
  INCONCLUSIVE: {
    label: 'INCONCLUSIVE · 证据不足',
    className: 'bg-slate-100 text-slate-700 ring-slate-500/20',
    note: '现有观测不足以形成确定结论，请补查或人工检查。',
  },
  NO_ANOMALY: {
    label: 'NO_ANOMALY · 未发现异常',
    className: 'bg-teal-50 text-teal-700 ring-teal-600/20',
    note: '本轮成功观测未发现异常，不代表所有潜在故障均已排除。',
  },
}

export type ModelKind = 'scripted' | 'mock' | 'actual' | 'unknown'

export function classifyModel(model: string | undefined | null): ModelKind {
  const value = (model ?? '').trim()
  if (!value) return 'unknown'
  const lower = value.toLowerCase()
  if (lower.includes('scripted')) return 'scripted'
  if (lower.includes('mock') || lower.includes('demo')) return 'mock'
  return 'actual'
}

export function modelLabel(model: string | undefined | null): string {
  const kind = classifyModel(model)
  if (kind === 'unknown') return '未知模型'
  if (kind === 'scripted') return '脚本化演示'
  if (kind === 'mock') return '离线 Mock'
  return (model ?? '').trim()
}

export function modelClassName(model: string | undefined | null): string {
  const kind = classifyModel(model)
  switch (kind) {
    case 'scripted':
      return 'bg-cyan-50 text-cyan-700 ring-cyan-600/20'
    case 'mock':
      return 'bg-slate-100 text-slate-600 ring-slate-500/20'
    case 'actual':
      return 'bg-blue-50 text-blue-700 ring-blue-600/20'
    default:
      return 'bg-slate-100 text-slate-500 ring-slate-400/20'
  }
}

export function displayJSONValue(value: unknown): string {
  if (value === undefined) return '未提供'
  return prettyJSON(value)
}
