import { useEffect, useMemo, useRef, type MutableRefObject } from 'react'
import {
  Bot,
  ChevronDown,
  ChevronRight,
  Filter,
  ListTree,
  RotateCcw,
  ShieldAlert,
  Wrench,
} from 'lucide-react'
import type { Fact, JobTrace, TraceEvent } from '../types/api'
import { asRecord, cx, displayJSONValue, formatDateTime, formatDuration, stringifyFactValue } from '../lib/format'
import { eventSummary, getStepFacts, getStepServiceScope, traceEventKey } from '../lib/trace'
import { ModelBadge } from './StatusBadge'
import { EmptyState, InlineAlert, Spinner } from './ui'

export type TimelineFilter = 'all' | 'llm' | 'tool'

export interface HighlightTarget {
  attemptNo: number
  stepNo: number
  factId?: string
  eventKey: string
  nonce: number
}

interface TimelinePanelProps {
  trace: JobTrace | null
  loading: boolean
  error: string | null
  filter: TimelineFilter
  attemptFilter: 'all' | number
  onFilterChange: (filter: TimelineFilter) => void
  onAttemptChange: (attempt: 'all' | number) => void
  expanded: Set<string>
  onToggle: (key: string) => void
  highlight: HighlightTarget | null
  onRefresh?: () => void
}

function factRows(facts: Fact[]) {
  return facts.map((fact) => (
    <div key={fact.fact_id} className="grid gap-1 rounded-md border border-slate-200 bg-slate-50 p-2 text-xs sm:grid-cols-[minmax(0,1fr)_minmax(0,1.6fr)]">
      <div className="min-w-0 space-y-0.5">
        <p className="break-all font-mono font-semibold text-slate-800">{fact.fact_id}</p>
        <p className="break-words text-slate-600">
          {fact.kind} · {fact.name}
        </p>
      </div>
      <div className="min-w-0 space-y-0.5">
        <p className="break-all text-slate-800">
          值：<span className="font-mono">{stringifyFactValue(fact.value)}</span>
          {fact.unit ? <span className="ml-1 text-slate-500">{fact.unit}</span> : null}
        </p>
        <p className="break-all text-slate-500">
          服务：{fact.service ?? '—'} · 来源：{fact.source || '—'}
          {fact.observed_at ? ` · 观测：${fact.observed_at}` : ''}
        </p>
      </div>
    </div>
  ))
}

export function TimelinePanel({
  trace,
  loading,
  error,
  filter,
  attemptFilter,
  onFilterChange,
  onAttemptChange,
  expanded,
  onToggle,
  highlight,
  onRefresh,
}: TimelinePanelProps) {
  const refs = useRef(new Map<string, HTMLElement>())
  const events = useMemo(() => trace?.events ?? [], [trace])

  const attempts = useMemo(() => {
    const set = new Set<number>()
    events.forEach((event) => set.add(event.attempt_no))
    return Array.from(set).sort((a, b) => a - b)
  }, [events])

  const shownEvents = useMemo(
    () =>
      events.filter((event) => {
        if (filter === 'llm' && event.type !== 'llm_call') return false
        if (filter === 'tool' && event.type !== 'tool_step') return false
        if (attemptFilter !== 'all' && event.attempt_no !== attemptFilter) return false
        return true
      }),
    [events, filter, attemptFilter],
  )

  useEffect(() => {
    if (!highlight) return
    const timer = window.setTimeout(() => {
      const factKey = highlight.factId
        ? `fact:${highlight.attemptNo}:${highlight.stepNo}:${highlight.factId}`
        : null
      const target =
        (factKey ? refs.current.get(factKey) : undefined) ??
        refs.current.get(`event:${highlight.eventKey}`)
      target?.scrollIntoView({ behavior: 'smooth', block: 'center' })
    }, 60)
    return () => window.clearTimeout(timer)
  }, [highlight])

  return (
    <section className="flex min-w-0 flex-col rounded-xl border border-slate-200 bg-white shadow-sm xl:max-h-[calc(100vh-7.5rem)]">
      <div className="border-b border-slate-200 px-4 py-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <ListTree className="h-4 w-4 text-slate-400" />
            <h2 className="text-sm font-semibold text-slate-900">Agent 调查时间线</h2>
            <span className="text-xs text-slate-500">
              {events.length > 0 ? `共 ${shownEvents.length}/${events.length} 条事件` : ''}
            </span>
          </div>
          {onRefresh ? (
            <button
              type="button"
              onClick={onRefresh}
              className="rounded-md border border-slate-200 px-2 py-1 text-xs text-slate-600 hover:bg-slate-50"
            >
              刷新
            </button>
          ) : null}
        </div>

        <div className="mt-3 flex flex-wrap items-center gap-2">
          <div className="inline-flex items-center gap-1 rounded-md border border-slate-200 bg-slate-50 p-0.5" role="group" aria-label="事件类型筛选">
            <Filter className="ml-1.5 h-3.5 w-3.5 text-slate-400" />
            {(
              [
                ['all', '全部事件'],
                ['llm', '仅模型调用'],
                ['tool', '仅工具步骤'],
              ] as const
            ).map(([value, label]) => (
              <button
                key={value}
                type="button"
                onClick={() => onFilterChange(value)}
                aria-pressed={filter === value}
                className={cx(
                  'rounded px-2 py-1 text-xs font-medium',
                  filter === value ? 'bg-white text-slate-900 shadow-sm' : 'text-slate-500 hover:text-slate-800',
                )}
              >
                {label}
              </button>
            ))}
          </div>

          <label htmlFor="attempt-filter" className="text-xs text-slate-500">
            Attempt
          </label>
          <select
            id="attempt-filter"
            value={attemptFilter === 'all' ? 'all' : String(attemptFilter)}
            onChange={(event) => {
              const value = event.target.value
              onAttemptChange(value === 'all' ? 'all' : Number(value))
            }}
            className="rounded-md border border-slate-300 bg-white px-2 py-1 text-xs text-slate-700 outline-none focus:border-blue-500"
          >
            <option value="all">全部 Attempt</option>
            {attempts.map((attempt) => (
              <option key={attempt} value={attempt}>
                Attempt {attempt}
              </option>
            ))}
          </select>
        </div>
      </div>

      {error && !trace ? (
        <div className="p-4">
          <InlineAlert tone="danger">
            <p>加载调查时间线失败：{error}</p>
            {onRefresh ? (
              <button
                type="button"
                onClick={onRefresh}
                className="mt-2 inline-flex items-center gap-1 text-xs font-medium underline underline-offset-2"
              >
                <RotateCcw className="h-3.5 w-3.5" />
                重新获取 Trace
              </button>
            ) : null}
          </InlineAlert>
        </div>
      ) : loading && !trace ? (
        <div className="py-12 text-center">
          <Spinner label="正在加载 Trace 时间线…" />
        </div>
      ) : !trace ? (
        <EmptyState icon={<ListTree className="h-8 w-8" />} title="暂无时间线数据" description="任务运行后会逐步产生模型调用与工具步骤事件。" />
      ) : (
        <div className="min-h-0 flex-1 space-y-2 overflow-y-auto p-3">
          {error ? (
            <InlineAlert tone="warning">
              <p className="break-words">{error}</p>
              {onRefresh ? (
                <button
                  type="button"
                  onClick={onRefresh}
                  className="mt-2 inline-flex items-center gap-1 text-xs font-medium underline underline-offset-2"
                >
                  <RotateCcw className="h-3.5 w-3.5" />
                  重新获取 Trace
                </button>
              ) : null}
            </InlineAlert>
          ) : null}
          {shownEvents.length === 0 ? (
            <EmptyState
              icon={<ListTree className="h-8 w-8" />}
              title="当前筛选条件下没有事件"
              description="可以切换事件类型或 Attempt 筛选；任务仍在运行时新事件会在后续轮询中出现。"
            />
          ) : (
            shownEvents.map((event, index) => {
              const key = traceEventKey(event)
              const isOpen = expanded.has(key)
              const previous = index > 0 ? shownEvents[index - 1] : null
              const showAttemptDivider = !previous || previous.attempt_no !== event.attempt_no
              const eventHighlighted =
                highlight !== null &&
                !highlight.factId &&
                highlight.attemptNo === event.attempt_no &&
                event.type === 'tool_step' &&
                event.step?.step_no === highlight.stepNo
              return (
                <div key={key}>
                  {showAttemptDivider ? (
                    <div className="mb-2 mt-3 flex items-center gap-2 first:mt-0">
                      <span className="rounded bg-slate-100 px-2 py-0.5 font-mono text-[11px] font-medium text-slate-600">
                        Attempt {event.attempt_no}
                      </span>
                      <span className="h-px flex-1 bg-slate-200" />
                    </div>
                  ) : null}
                  <article
                    ref={(element) => {
                      if (element) refs.current.set(`event:${key}`, element)
                      else refs.current.delete(`event:${key}`)
                    }}
                    className={cx(
                      'rounded-lg border transition-colors',
                      eventHighlighted
                        ? 'border-blue-400 bg-blue-50/50 ring-2 ring-blue-200'
                        : 'border-slate-200 bg-white hover:border-slate-300',
                    )}
                  >
                    <button
                      type="button"
                      onClick={() => onToggle(key)}
                      aria-expanded={isOpen}
                      className="flex w-full items-start gap-2.5 px-3 py-2.5 text-left"
                    >
                      <span className="mt-0.5 text-slate-400">
                        {isOpen ? <ChevronDown className="h-4 w-4" /> : <ChevronRight className="h-4 w-4" />}
                      </span>
                      <span
                        className={cx(
                          'mt-0.5 flex h-6 w-6 shrink-0 items-center justify-center rounded-md',
                          event.type === 'llm_call'
                            ? 'bg-blue-50 text-blue-600'
                            : 'bg-slate-100 text-slate-600',
                        )}
                      >
                        {event.type === 'llm_call' ? <Bot className="h-3.5 w-3.5" /> : <Wrench className="h-3.5 w-3.5" />}
                      </span>
                      <span className="min-w-0 flex-1">
                        <span className="flex flex-wrap items-center gap-x-2 gap-y-1">
                          <span className="break-words text-sm font-medium text-slate-900">{eventSummary(event)}</span>
                          <span className="font-mono text-[11px] text-slate-400">
                            Attempt {event.attempt_no} · EventSeq {event.event_seq}
                            {event.event_seq === 0 ? '（历史）' : ''}
                          </span>
                        </span>
                        <span className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-slate-500">
                          {event.type === 'llm_call' && event.llm_call ? (
                            <>
                              <ModelBadge model={event.llm_call.model} />
                              <span>{formatDuration(event.llm_call.duration_ms)}</span>
                              <span className="break-all">{event.llm_call.prompt_version}</span>
                              {event.llm_call.error_category ? (
                                <span className="text-red-600">{event.llm_call.error_category}</span>
                              ) : null}
                            </>
                          ) : null}
                          {event.type === 'tool_step' && event.step ? (
                            <>
                              <span className="font-mono">{event.step.tool_name}</span>
                              <span
                                className={cx(
                                  'rounded px-1.5 py-0.5 text-[11px] font-medium',
                                  event.step.status === 0
                                    ? 'bg-emerald-50 text-emerald-700'
                                    : 'bg-red-50 text-red-700',
                                )}
                              >
                                {event.step.status === 0 ? '成功' : '失败'}
                              </span>
                              <span>{formatDuration(event.step.duration_ms)}</span>
                            </>
                          ) : null}
                        </span>
                      </span>
                    </button>

                    {isOpen ? (
                      <div className="space-y-3 border-t border-slate-200 px-3 py-3 text-xs">
                        {event.type === 'llm_call' && event.llm_call ? (
                          <>
                            <dl className="grid gap-2 sm:grid-cols-2">
                              <div>
                                <dt className="text-slate-500">CallNo</dt>
                                <dd className="break-all font-mono text-slate-800">{event.llm_call.call_no}</dd>
                              </div>
                              <div>
                                <dt className="text-slate-500">Model</dt>
                                <dd className="flex flex-wrap items-center gap-1.5">
                                  <ModelBadge model={event.llm_call.model} />
                                  {event.llm_call.model ? (
                                    <span className="break-all font-mono text-slate-600">{event.llm_call.model}</span>
                                  ) : null}
                                </dd>
                              </div>
                              <div>
                                <dt className="text-slate-500">PromptVersion</dt>
                                <dd className="break-all font-mono text-slate-800">{event.llm_call.prompt_version || '—'}</dd>
                              </div>
                              <div>
                                <dt className="text-slate-500">DurationMS</dt>
                                <dd className="font-mono text-slate-800">{formatDuration(event.llm_call.duration_ms)}</dd>
                              </div>
                              <div>
                                <dt className="text-slate-500">PromptTokens</dt>
                                <dd className="font-mono text-slate-800">
                                  {event.llm_call.prompt_tokens === null || event.llm_call.prompt_tokens === undefined
                                    ? '不可用'
                                    : event.llm_call.prompt_tokens}
                                </dd>
                              </div>
                              <div>
                                <dt className="text-slate-500">CompletionTokens</dt>
                                <dd className="font-mono text-slate-800">
                                  {event.llm_call.completion_tokens === null || event.llm_call.completion_tokens === undefined
                                    ? '不可用'
                                    : event.llm_call.completion_tokens}
                                </dd>
                              </div>
                              <div>
                                <dt className="text-slate-500">FinishReason</dt>
                                <dd className="break-all font-mono text-slate-800">{event.llm_call.finish_reason || '—'}</dd>
                              </div>
                              <div>
                                <dt className="text-slate-500">ErrorCategory</dt>
                                <dd className="break-all font-mono text-slate-800">{event.llm_call.error_category || '—'}</dd>
                              </div>
                              <div className="sm:col-span-2">
                                <dt className="text-slate-500">CreatedAt</dt>
                                <dd className="text-slate-800">{formatDateTime(event.llm_call.created_at)}</dd>
                              </div>
                            </dl>
                            <div>
                              <p className="mb-1 text-slate-500">原始结构化 JSON（仅安全元数据，不含思维链与 prompt）</p>
                              <pre className="max-h-72 overflow-auto rounded-md border border-slate-200 bg-slate-950 p-3 font-mono text-[11px] leading-relaxed text-slate-100">
                                {displayJSONValue(event.llm_call)}
                              </pre>
                            </div>
                          </>
                        ) : null}

                        {event.type === 'tool_step' && event.step ? (
                          <ToolStepDetails event={event} highlight={highlight} refs={refs} />
                        ) : null}
                      </div>
                    ) : null}
                  </article>
                </div>
              )
            })
          )}
        </div>
      )}
    </section>
  )
}

function ToolStepDetails({
  event,
  highlight,
  refs,
}: {
  event: TraceEvent
  highlight: HighlightTarget | null
  refs: MutableRefObject<Map<string, HTMLElement>>
}) {
  const step = event.step
  if (!step) return null
  const facts = getStepFacts(step.output_json)
  const outputRecord = asRecord(step.output_json)
  const errorText = outputRecord && typeof outputRecord.error === 'string' ? outputRecord.error : null

  return (
    <>
      <dl className="grid gap-2 sm:grid-cols-2">
        <div>
          <dt className="text-slate-500">StepNo</dt>
          <dd className="font-mono text-slate-800">{step.step_no}</dd>
        </div>
        <div>
          <dt className="text-slate-500">ToolName</dt>
          <dd className="break-all font-mono text-slate-800">{step.tool_name}</dd>
        </div>
        <div>
          <dt className="text-slate-500">服务范围</dt>
          <dd className="break-all font-mono text-slate-800">{getStepServiceScope(step.input_json)}</dd>
        </div>
        <div>
          <dt className="text-slate-500">DurationMS / 执行状态</dt>
          <dd className="font-mono text-slate-800">
            {formatDuration(step.duration_ms)} · {step.status === 0 ? '成功' : '失败'}
          </dd>
        </div>
      </dl>

      {errorText ? (
        <InlineAlert tone="danger" className="text-xs">
          <span className="inline-flex items-center gap-1.5">
            <ShieldAlert className="h-3.5 w-3.5" />
            安全错误信息：{errorText}
          </span>
        </InlineAlert>
      ) : null}

      <div className="grid gap-3 xl:grid-cols-2">
        <div>
          <p className="mb-1 text-slate-500">已脱敏输入 JSON</p>
          <pre className="max-h-64 overflow-auto rounded-md border border-slate-200 bg-slate-950 p-3 font-mono text-[11px] leading-relaxed text-slate-100">
            {displayJSONValue(step.input_json)}
          </pre>
        </div>
        <div>
          <p className="mb-1 text-slate-500">已持久化输出 JSON</p>
          <pre className="max-h-64 overflow-auto rounded-md border border-slate-200 bg-slate-950 p-3 font-mono text-[11px] leading-relaxed text-slate-100">
            {displayJSONValue(step.output_json)}
          </pre>
        </div>
      </div>

      <div>
        <p className="mb-1.5 text-slate-500">Facts（{facts.length}）</p>
        {facts.length === 0 ? (
          <p className="rounded-md border border-dashed border-slate-300 px-3 py-2 text-xs text-slate-500">
            该步骤输出没有可引用 facts。
          </p>
        ) : (
          <div className="space-y-2">
            {facts.map((fact) => {
              const selected =
                highlight !== null &&
                highlight.attemptNo === step.attempt_no &&
                highlight.stepNo === step.step_no &&
                highlight.factId === fact.fact_id
              const key = `fact:${step.attempt_no}:${step.step_no}:${fact.fact_id}`
              return (
                <div
                  key={fact.fact_id}
                  ref={(element) => {
                    if (element) refs.current.set(key, element)
                    else refs.current.delete(key)
                  }}
                  className={cx(
                    'rounded-md transition-colors',
                    selected ? 'ring-2 ring-amber-400 ring-offset-1' : '',
                  )}
                >
                  <div className={selected ? 'rounded-md bg-amber-50' : ''}>{factRows([fact])}</div>
                </div>
              )
            })}
          </div>
        )}
      </div>
    </>
  )
}
