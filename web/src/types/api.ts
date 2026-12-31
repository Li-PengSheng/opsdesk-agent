export interface Ticket {
  id: number
  user_id: number
  title: string
  description: string
  service_name: string
  priority: number
  status: number
  created_at: string
  updated_at: string
}

export interface TicketCreateInput {
  title: string
  description: string
  service_name: string
  priority: number
}

export interface Job {
  id: number
  ticket_id: number
  status: number
  attempt: number
  max_attempts: number
  error_message: string | null
  created_at: string
  updated_at: string
}

export interface WhoAmI {
  user_id: number
}

export interface TraceLLMCall {
  id: number
  job_id: number
  attempt_no: number
  call_no: number
  event_seq: number
  model: string
  prompt_version: string
  duration_ms: number
  prompt_tokens: number | null
  completion_tokens: number | null
  finish_reason: string
  error_category: string
  created_at: string
}

export interface TraceStep {
  id: number
  job_id: number
  attempt_no: number
  step_no: number
  event_seq: number
  tool_name: string
  input_json: unknown
  output_json: unknown
  status: number
  duration_ms: number
  created_at: string
}

export interface TraceEvent {
  attempt_no: number
  event_seq: number
  type: 'llm_call' | 'tool_step'
  llm_call?: TraceLLMCall
  step?: TraceStep
}

export interface JobTrace {
  job_id: number
  events: TraceEvent[]
}

export interface Fact {
  fact_id: string
  kind: string
  name: string
  value: unknown
  unit?: string
  observed_at?: string
  service?: string
  source: string
}

export interface Evidence {
  step_no: number
  fact_id?: string
  detail?: string
  fact?: Fact
}

export interface DiagnosisReport {
  report_version?: string
  diagnosis_status?: string
  cause_code?: string
  summary?: string
  suspected_root_cause?: string
  evidence?: Evidence[]
  recommended_actions?: string[]
  needs_human_confirmation?: boolean
}
