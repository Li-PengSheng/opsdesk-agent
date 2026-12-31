import type { Fact, TraceEvent } from '../types/api'
import { asRecord } from './format'

export function traceEventKey(event: TraceEvent): string {
  const subject =
    event.type === 'llm_call'
      ? `call:${event.llm_call?.call_no ?? 'x'}`
      : `step:${event.step?.step_no ?? 'x'}`
  return `${event.attempt_no}:${event.event_seq}:${event.type}:${subject}:${event.llm_call?.id ?? event.step?.id ?? '0'}`
}

function toFact(raw: Record<string, unknown>): Fact | null {
  const factId = typeof raw.fact_id === 'string' ? raw.fact_id : ''
  const kind = typeof raw.kind === 'string' ? raw.kind : ''
  const name = typeof raw.name === 'string' ? raw.name : ''
  const source = typeof raw.source === 'string' ? raw.source : ''
  if (!factId || !name) return null
  return {
    fact_id: factId,
    kind,
    name,
    value: raw.value,
    unit: typeof raw.unit === 'string' ? raw.unit : undefined,
    observed_at: typeof raw.observed_at === 'string' ? raw.observed_at : undefined,
    service: typeof raw.service === 'string' ? raw.service : undefined,
    source,
  }
}

export function getStepFacts(outputJSON: unknown): Fact[] {
  const output = asRecord(outputJSON)
  if (!output || !Array.isArray(output.facts)) return []
  const facts: Fact[] = []
  output.facts.forEach((item) => {
    const record = asRecord(item)
    if (!record) return
    const fact = toFact(record)
    if (fact) facts.push(fact)
  })
  return facts
}

export function getStepServiceScope(inputJSON: unknown): string {
  const input = asRecord(inputJSON)
  if (!input) return '—'
  const service = input.service_name
  return typeof service === 'string' && service ? service : '—'
}

export function eventSummary(event: TraceEvent): string {
  if (event.type === 'llm_call' && event.llm_call) {
    return `模型调用 #${event.llm_call.call_no}`
  }
  if (event.type === 'tool_step' && event.step) {
    return `工具步骤 #${event.step.step_no} · ${event.step.tool_name}`
  }
  return event.type === 'llm_call' ? '模型调用' : '工具步骤'
}
