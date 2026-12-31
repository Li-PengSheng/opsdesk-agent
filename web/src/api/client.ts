import type {
  DiagnosisReport,
  Evidence,
  Fact,
  Job,
  JobTrace,
  Ticket,
  TicketCreateInput,
  TraceEvent,
  TraceLLMCall,
  TraceStep,
  WhoAmI,
} from '../types/api'

export type ApiErrorCode = 'http' | 'network' | 'timeout' | 'canceled' | 'invalid_response'

export class ApiError extends Error {
  readonly status: number
  readonly code: ApiErrorCode
  readonly serverMessage?: string

  constructor(code: ApiErrorCode, status: number, message: string, serverMessage?: string) {
    super(message)
    this.name = 'ApiError'
    this.code = code
    this.status = status
    this.serverMessage = serverMessage
  }
}

export function isUncertainError(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    (error.code === 'timeout' ||
      error.code === 'network' ||
      error.code === 'invalid_response' ||
      (error.code === 'http' && error.status >= 500))
  )
}

export function isCanceledError(error: unknown): boolean {
  return error instanceof ApiError && error.code === 'canceled'
}

const DEFAULT_TIMEOUT_MS = 15_000
const INVALID_RESPONSE_MESSAGE = '服务返回了无效的响应数据，请确认服务状态后重试'

interface RequestOptions<T> {
  method?: 'GET' | 'POST' | 'PATCH'
  body?: unknown
  apiKey?: string
  idempotencyKey?: string
  signal?: AbortSignal
  timeoutMs?: number
  parse: (value: unknown) => T | null
}

function httpMessage(status: number, serverMessage?: string): string {
  switch (status) {
    case 400:
      return serverMessage ? `请求参数无效：${serverMessage}` : '请求参数无效'
    case 401:
      return 'API Key 无效或已失效，请重新连接'
    case 403:
      return '没有权限执行该操作'
    case 404:
      return '资源不存在或无权访问'
    case 409:
      return serverMessage ? `操作冲突：${serverMessage}` : '操作冲突：当前状态不允许该操作或幂等键冲突'
    case 429:
      return '请求过于频繁，已触发限流，请稍后重试'
    case 500:
      return '服务器内部错误，请稍后重试'
    case 503:
      return '服务暂不可用（依赖不可用或触发保护），请稍后重试'
    default:
      return serverMessage ? `请求失败：${serverMessage}` : '请求失败'
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

function isInteger(value: unknown): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value)
}

function isPositiveInteger(value: unknown): value is number {
  return isInteger(value) && value > 0
}

function isNonNegativeInteger(value: unknown): value is number {
  return isInteger(value) && value >= 0
}

function isStringArray(value: unknown): value is string[] {
  return Array.isArray(value) && value.every((item) => typeof item === 'string')
}

function parseWhoAmI(value: unknown): WhoAmI | null {
  if (!isRecord(value) || !isPositiveInteger(value.user_id)) return null
  return { user_id: value.user_id }
}

function parseTicket(value: unknown): Ticket | null {
  if (!isRecord(value)) return null
  const { id, user_id, title, description, service_name, priority, status, created_at, updated_at } = value
  if (
    !isPositiveInteger(id) ||
    !isPositiveInteger(user_id) ||
    typeof title !== 'string' ||
    typeof description !== 'string' ||
    typeof service_name !== 'string' ||
    !isInteger(priority) ||
    !isInteger(status) ||
    typeof created_at !== 'string' ||
    typeof updated_at !== 'string'
  ) {
    return null
  }
  return { id, user_id, title, description, service_name, priority, status, created_at, updated_at }
}

function parseTicketList(value: unknown): Ticket[] | null {
  if (!Array.isArray(value)) return null
  const tickets: Ticket[] = []
  for (const item of value) {
    const ticket = parseTicket(item)
    if (!ticket) return null
    tickets.push(ticket)
  }
  return tickets
}

function parseJob(value: unknown): Job | null {
  if (!isRecord(value)) return null
  const { id, ticket_id, status, attempt, max_attempts, error_message, created_at, updated_at } = value
  // SubmitDiagnosis returns a safe projection without error_message; normalize the
  // omitted field to null while still validating GET /jobs responses strictly.
  const normalizedError = error_message === undefined ? null : error_message
  if (
    !isPositiveInteger(id) ||
    !isPositiveInteger(ticket_id) ||
    !isInteger(status) ||
    !isNonNegativeInteger(attempt) ||
    !isPositiveInteger(max_attempts) ||
    (normalizedError !== null && typeof normalizedError !== 'string') ||
    typeof created_at !== 'string' ||
    typeof updated_at !== 'string'
  ) {
    return null
  }
  return { id, ticket_id, status, attempt, max_attempts, error_message: normalizedError, created_at, updated_at }
}

function parseJobList(value: unknown): Job[] | null {
  if (!Array.isArray(value)) return null
  const jobs: Job[] = []
  for (const item of value) {
    const job = parseJob(item)
    if (!job) return null
    jobs.push(job)
  }
  return jobs
}

function parseTraceLLMCall(value: unknown): TraceLLMCall | null {
  if (!isRecord(value)) return null
  const {
    id,
    job_id,
    attempt_no,
    call_no,
    event_seq,
    model,
    prompt_version,
    duration_ms,
    prompt_tokens,
    completion_tokens,
    finish_reason,
    error_category,
    created_at,
  } = value
  const validToken = (token: unknown): token is number | null => token === null || isNonNegativeInteger(token)
  if (
    !isPositiveInteger(id) ||
    !isPositiveInteger(job_id) ||
    !isPositiveInteger(attempt_no) ||
    !isPositiveInteger(call_no) ||
    !isNonNegativeInteger(event_seq) ||
    typeof model !== 'string' ||
    typeof prompt_version !== 'string' ||
    !isNonNegativeInteger(duration_ms) ||
    !validToken(prompt_tokens) ||
    !validToken(completion_tokens) ||
    typeof finish_reason !== 'string' ||
    typeof error_category !== 'string' ||
    typeof created_at !== 'string'
  ) {
    return null
  }
  return {
    id,
    job_id,
    attempt_no,
    call_no,
    event_seq,
    model,
    prompt_version,
    duration_ms,
    prompt_tokens,
    completion_tokens,
    finish_reason,
    error_category,
    created_at,
  }
}

function parseTraceStep(value: unknown): TraceStep | null {
  if (!isRecord(value)) return null
  const { id, job_id, attempt_no, step_no, event_seq, tool_name, input_json, output_json, status, duration_ms, created_at } = value
  if (
    !isPositiveInteger(id) ||
    !isPositiveInteger(job_id) ||
    !isPositiveInteger(attempt_no) ||
    !isPositiveInteger(step_no) ||
    !isNonNegativeInteger(event_seq) ||
    typeof tool_name !== 'string' ||
    !isInteger(status) ||
    !isNonNegativeInteger(duration_ms) ||
    typeof created_at !== 'string'
  ) {
    return null
  }
  return { id, job_id, attempt_no, step_no, event_seq, tool_name, input_json, output_json, status, duration_ms, created_at }
}

function parseTraceEvent(value: unknown): TraceEvent | null {
  if (!isRecord(value)) return null
  const { attempt_no, event_seq, type, llm_call, step } = value
  if (!isPositiveInteger(attempt_no) || !isNonNegativeInteger(event_seq)) return null
  if (type === 'llm_call') {
    const call = parseTraceLLMCall(llm_call)
    if (!call) return null
    return { attempt_no, event_seq, type, llm_call: call }
  }
  if (type === 'tool_step') {
    const parsedStep = parseTraceStep(step)
    if (!parsedStep) return null
    return { attempt_no, event_seq, type, step: parsedStep }
  }
  return null
}

function parseTrace(value: unknown): JobTrace | null {
  if (!isRecord(value) || !isPositiveInteger(value.job_id) || !Array.isArray(value.events)) return null
  const events: TraceEvent[] = []
  for (const item of value.events) {
    const event = parseTraceEvent(item)
    if (!event) return null
    events.push(event)
  }
  return { job_id: value.job_id, events }
}

function parseFact(value: unknown): Fact | null {
  if (!isRecord(value)) return null
  const { fact_id, kind, name, value: factValue, unit, observed_at, service, source } = value
  if (
    typeof fact_id !== 'string' ||
    typeof kind !== 'string' ||
    typeof name !== 'string' ||
    typeof source !== 'string' ||
    (unit !== undefined && typeof unit !== 'string') ||
    (observed_at !== undefined && typeof observed_at !== 'string') ||
    (service !== undefined && typeof service !== 'string')
  ) {
    return null
  }
  return { fact_id, kind, name, value: factValue, unit, observed_at, service, source }
}

function parseEvidence(value: unknown): Evidence | null {
  if (!isRecord(value) || !isPositiveInteger(value.step_no)) return null
  const { step_no, fact_id, detail, fact } = value
  if ((fact_id !== undefined && typeof fact_id !== 'string') || (detail !== undefined && typeof detail !== 'string')) {
    return null
  }
  if (fact !== undefined) {
    const parsedFact = parseFact(fact)
    if (!parsedFact) return null
    return { step_no, fact_id, detail, fact: parsedFact }
  }
  return { step_no, fact_id, detail }
}

function parseDiagnosisReport(value: unknown): DiagnosisReport | null {
  if (!isRecord(value)) return null
  const report: DiagnosisReport = {}
  if ('report_version' in value) {
    if (typeof value.report_version !== 'string') return null
    report.report_version = value.report_version
  }
  if ('diagnosis_status' in value) {
    if (typeof value.diagnosis_status !== 'string') return null
    report.diagnosis_status = value.diagnosis_status
  }
  if ('cause_code' in value) {
    if (typeof value.cause_code !== 'string') return null
    report.cause_code = value.cause_code
  }
  if ('summary' in value) {
    if (typeof value.summary !== 'string') return null
    report.summary = value.summary
  }
  if ('suspected_root_cause' in value) {
    if (typeof value.suspected_root_cause !== 'string') return null
    report.suspected_root_cause = value.suspected_root_cause
  }
  if ('needs_human_confirmation' in value) {
    if (typeof value.needs_human_confirmation !== 'boolean') return null
    report.needs_human_confirmation = value.needs_human_confirmation
  }
  if ('recommended_actions' in value) {
    if (!isStringArray(value.recommended_actions)) return null
    report.recommended_actions = value.recommended_actions
  }
  if ('evidence' in value) {
    if (!Array.isArray(value.evidence)) return null
    const evidence: Evidence[] = []
    for (const item of value.evidence) {
      const parsed = parseEvidence(item)
      if (!parsed) return null
      evidence.push(parsed)
    }
    report.evidence = evidence
  }
  return report
}

function extractServerMessage(text: string): string | undefined {
  if (!text) return undefined
  try {
    const parsed: unknown = JSON.parse(text)
    if (isRecord(parsed) && typeof parsed.error === 'string' && parsed.error.length <= 120) {
      return parsed.error
    }
  } catch {
    return undefined
  }
  return undefined
}

async function request<T>(path: string, options: RequestOptions<T>): Promise<T> {
  const controller = new AbortController()
  let timedOut = false
  const timeoutMs = options.timeoutMs ?? DEFAULT_TIMEOUT_MS
  const timer = window.setTimeout(() => {
    timedOut = true
    controller.abort()
  }, timeoutMs)

  const externalSignal = options.signal
  const onExternalAbort = () => controller.abort()
  if (externalSignal) {
    if (externalSignal.aborted) {
      controller.abort()
    } else {
      externalSignal.addEventListener('abort', onExternalAbort, { once: true })
    }
  }

  const headers: Record<string, string> = {
    Accept: 'application/json',
  }
  if (options.apiKey) {
    headers['X-API-Key'] = options.apiKey
  }
  if (options.body !== undefined) {
    headers['Content-Type'] = 'application/json'
  }
  if (options.idempotencyKey) {
    headers['Idempotency-Key'] = options.idempotencyKey
  }

  try {
    // Keep fetch, body read, JSON parsing and validation under the same timeout,
    // cancellation and network error classification. The cleanup belongs in finally
    // so a body-stream interruption after response headers is still classified.
    const response = await fetch(path, {
      method: options.method ?? 'GET',
      headers,
      body: options.body === undefined ? undefined : JSON.stringify(options.body),
      signal: controller.signal,
      credentials: 'same-origin',
      cache: 'no-store',
    })

    if (!response.ok) {
      // The HTTP status is already a definitive business response. A body-read
      // failure must not be reclassified as a network error for this case.
      let errorText = ''
      try {
        errorText = await response.text()
      } catch {
        errorText = ''
      }
      const serverMessage = extractServerMessage(errorText)
      throw new ApiError(
        'http',
        response.status,
        `${httpMessage(response.status, serverMessage)}（HTTP ${response.status}）`,
        serverMessage,
      )
    }

    const text = await response.text()
    if (!text.trim()) {
      throw new ApiError('invalid_response', response.status, '服务返回了空响应，请重试或确认服务状态')
    }
    let parsed: unknown
    try {
      parsed = JSON.parse(text)
    } catch {
      throw new ApiError('invalid_response', response.status, '服务返回了无法解析的响应数据，请重试或确认服务状态')
    }
    const result = options.parse(parsed)
    if (result === null) {
      throw new ApiError('invalid_response', response.status, INVALID_RESPONSE_MESSAGE)
    }
    return result
  } catch (error) {
    if (error instanceof ApiError) {
      throw error
    }
    if (externalSignal?.aborted) {
      throw new ApiError('canceled', 0, '请求已取消')
    }
    if (timedOut) {
      throw new ApiError('timeout', 0, '请求超时，请稍后重试')
    }
    throw new ApiError('network', 0, '无法连接后端服务，请确认 API 服务与代理已启动')
  } finally {
    window.clearTimeout(timer)
    externalSignal?.removeEventListener('abort', onExternalAbort)
  }
}

export function getErrorMessage(error: unknown): string {
  if (error instanceof ApiError) {
    return error.message
  }
  if (error instanceof Error) {
    return error.message || '请求失败'
  }
  return '请求失败，请稍后重试'
}

export function isUnauthorizedError(error: unknown): boolean {
  return error instanceof ApiError && error.status === 401
}

export function whoami(apiKey: string, signal?: AbortSignal): Promise<WhoAmI> {
  return request('/api/v1/whoami', { apiKey, signal, timeoutMs: 10_000, parse: parseWhoAmI })
}

export function listTickets(
  apiKey: string,
  params: { status?: number; limit?: number; offset?: number },
  signal?: AbortSignal,
): Promise<Ticket[]> {
  const query = new URLSearchParams()
  if (params.status !== undefined) query.set('status', String(params.status))
  if (params.limit !== undefined) query.set('limit', String(params.limit))
  if (params.offset !== undefined) query.set('offset', String(params.offset))
  const suffix = query.toString()
  return request(`/api/v1/tickets${suffix ? `?${suffix}` : ''}`, { apiKey, signal, parse: parseTicketList })
}

export function createTicket(
  apiKey: string,
  input: TicketCreateInput,
  signal?: AbortSignal,
): Promise<Ticket> {
  return request('/api/v1/tickets', { method: 'POST', apiKey, body: input, signal, parse: parseTicket })
}

export function getTicket(apiKey: string, ticketId: number, signal?: AbortSignal): Promise<Ticket> {
  return request(`/api/v1/tickets/${ticketId}`, { apiKey, signal, parse: parseTicket })
}

export function updateTicketStatus(
  apiKey: string,
  ticketId: number,
  status: number,
  signal?: AbortSignal,
): Promise<Ticket> {
  return request(`/api/v1/tickets/${ticketId}`, {
    method: 'PATCH',
    apiKey,
    body: { status },
    signal,
    parse: parseTicket,
  })
}

export function listTicketJobs(
  apiKey: string,
  ticketId: number,
  params: { limit?: number; offset?: number },
  signal?: AbortSignal,
): Promise<Job[]> {
  const query = new URLSearchParams()
  if (params.limit !== undefined) query.set('limit', String(params.limit))
  if (params.offset !== undefined) query.set('offset', String(params.offset))
  const suffix = query.toString()
  return request(`/api/v1/tickets/${ticketId}/jobs${suffix ? `?${suffix}` : ''}`, {
    apiKey,
    signal,
    parse: parseJobList,
  })
}

export function submitDiagnosis(
  apiKey: string,
  ticketId: number,
  idempotencyKey: string,
  signal?: AbortSignal,
): Promise<Job> {
  return request(`/api/v1/tickets/${ticketId}/diagnose`, {
    method: 'POST',
    apiKey,
    // The backend has no diagnosis options in this version; send a stable empty object.
    body: {},
    idempotencyKey,
    signal,
    parse: parseJob,
  })
}

export function getJob(apiKey: string, jobId: number, signal?: AbortSignal): Promise<Job> {
  return request(`/api/v1/jobs/${jobId}`, { apiKey, signal, parse: parseJob })
}

export function getTrace(apiKey: string, jobId: number, signal?: AbortSignal): Promise<JobTrace> {
  return request(`/api/v1/jobs/${jobId}/trace`, { apiKey, signal, parse: parseTrace })
}

export function getReport(apiKey: string, jobId: number, signal?: AbortSignal): Promise<DiagnosisReport> {
  return request(`/api/v1/jobs/${jobId}/report`, { apiKey, signal, parse: parseDiagnosisReport })
}
