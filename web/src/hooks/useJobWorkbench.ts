import { useCallback, useEffect, useState } from 'react'
import {
  ApiError,
  getErrorMessage,
  getJob,
  getReport,
  getTicket,
  getTrace,
  isCanceledError,
  isUnauthorizedError,
} from '../api/client'
import { useAuth } from '../context/AuthContext'
import type { DiagnosisReport, Job, JobTrace, Ticket } from '../types/api'

const POLL_INTERVAL_MS = 4000
const TRACE_INTERVAL_MS = 8000
const LONG_RUNNING_MS = 60_000

interface WorkbenchData {
  ticket: Ticket | null
  job: Job | null
  trace: JobTrace | null
  report: DiagnosisReport | null
  ticketLoading: boolean
  jobLoading: boolean
  traceLoading: boolean
  reportLoading: boolean
  ticketError: string | null
  jobError: string | null
  traceError: string | null
  reportError: string | null
  fatalError: string | null
  pollNotice: string | null
  longRunning: boolean
  refreshAll: () => void
  applyTicket: (ticket: Ticket) => void
}

export function useJobWorkbench(ticketId: number | null, jobId: number | null): WorkbenchData {
  const { apiKey, handleUnauthorized } = useAuth()
  const [reloadNonce, setReloadNonce] = useState(0)
  const [ticket, setTicket] = useState<Ticket | null>(null)
  const [job, setJob] = useState<Job | null>(null)
  const [trace, setTrace] = useState<JobTrace | null>(null)
  const [report, setReport] = useState<DiagnosisReport | null>(null)
  const [ticketLoading, setTicketLoading] = useState(true)
  const [jobLoading, setJobLoading] = useState(true)
  const [traceLoading, setTraceLoading] = useState(true)
  const [reportLoading, setReportLoading] = useState(false)
  const [ticketError, setTicketError] = useState<string | null>(null)
  const [jobError, setJobError] = useState<string | null>(null)
  const [traceError, setTraceError] = useState<string | null>(null)
  const [reportError, setReportError] = useState<string | null>(null)
  const [fatalError, setFatalError] = useState<string | null>(null)
  const [pollNotice, setPollNotice] = useState<string | null>(null)
  const [longRunning, setLongRunning] = useState(false)

  useEffect(() => {
    // Reset all job-specific data at the start of every identity/URL scope so stale
    // reports, traces, or errors can never leak into another ticket/job/user.
    setTicket(null)
    setJob(null)
    setTrace(null)
    setReport(null)
    setTicketError(null)
    setJobError(null)
    setTraceError(null)
    setReportError(null)
    setFatalError(null)
    setPollNotice(null)
    setLongRunning(false)
    setTicketLoading(true)
    setJobLoading(true)
    setTraceLoading(true)
    setReportLoading(false)

    if (!apiKey || ticketId === null || jobId === null) {
      setTicketLoading(false)
      setJobLoading(false)
      setTraceLoading(false)
      return
    }

    let active = true
    let stopped = false
    let pollTimer: number | null = null
    let waitingVisible = false
    let initialJobLoaded = false
    let hasTrace = false
    let reportLoaded = false
    let lastTraceFetchAt = 0
    let lastStatus = -1
    let lastAttempt = -1
    let lastUpdatedAt = ''
    let firstActiveAt: number | null = null
    let longRunningShown = false
    let backoffMs = 0
    const controllers = new Set<AbortController>()

    const fetchControlled = async <T,>(fn: (signal: AbortSignal) => Promise<T>): Promise<T> => {
      const controller = new AbortController()
      controllers.add(controller)
      try {
        return await fn(controller.signal)
      } finally {
        controllers.delete(controller)
      }
    }

    const clearPoll = () => {
      if (pollTimer !== null) {
        window.clearTimeout(pollTimer)
        pollTimer = null
      }
    }

    const stopPolling = () => {
      stopped = true
      clearPoll()
    }

    const loadTicketOnce = async () => {
      setTicketLoading(true)
      setTicketError(null)
      try {
        const data = await fetchControlled((signal) => getTicket(apiKey, ticketId, signal))
        if (!active) return
        setTicket(data)
      } catch (error) {
        if (!active || isCanceledError(error)) return
        if (isUnauthorizedError(error)) {
          stopPolling()
          handleUnauthorized()
          return
        }
        setTicketError(getErrorMessage(error))
      } finally {
        if (active) setTicketLoading(false)
      }
    }

    const loadTrace = async (forceLoading: boolean, terminal: boolean) => {
      if (!active || stopped) return
      if (forceLoading || !hasTrace) setTraceLoading(true)
      setTraceError(null)
      lastTraceFetchAt = Date.now()
      try {
        const data = await fetchControlled((signal) => getTrace(apiKey, jobId, signal))
        if (!active) return
        setTrace(data)
        hasTrace = true
      } catch (error) {
        if (!active || isCanceledError(error)) return
        if (isUnauthorizedError(error)) {
          stopPolling()
          handleUnauthorized()
          return
        }
        const terminalHint = '任务已进入终态，常规轮询已停止，请点击“刷新”手动重新获取。'
        if (error instanceof ApiError && error.status === 429) {
          setTraceError(
            terminal
              ? `Trace 获取触发限流（HTTP 429）。${terminalHint}`
              : 'Trace 刷新触发限流（HTTP 429），将在后续轮询中重试。',
          )
        } else {
          const message = getErrorMessage(error)
          setTraceError(terminal ? `${message}。${terminalHint}` : `${message}。将在后续轮询中重试。`)
        }
      } finally {
        if (active) setTraceLoading(false)
      }
    }

    const loadReport = async () => {
      if (!active || stopped) return
      setReportLoading(true)
      setReportError(null)
      try {
        const data = await fetchControlled((signal) => getReport(apiKey, jobId, signal))
        if (!active) return
        setReport(data)
        reportLoaded = true
      } catch (error) {
        if (!active || isCanceledError(error)) return
        if (isUnauthorizedError(error)) {
          stopPolling()
          handleUnauthorized()
          return
        }
        const manualHint = '任务已进入终态，常规轮询已停止，请点击“重新获取报告”手动重试。'
        if (error instanceof ApiError && error.status === 409) {
          setReportError(`报告暂不可用：任务尚未成功完成（HTTP 409）。${manualHint}`)
        } else if (error instanceof ApiError && error.status === 429) {
          setReportError(`报告获取触发限流（HTTP 429）。${manualHint}`)
        } else {
          setReportError(`${getErrorMessage(error)}。${manualHint}`)
        }
      } finally {
        if (active) setReportLoading(false)
      }
    }

    const schedule = (delay: number) => {
      clearPoll()
      if (!active || stopped) return
      if (document.hidden) {
        waitingVisible = true
        return
      }
      waitingVisible = false
      pollTimer = window.setTimeout(() => {
        pollTimer = null
        void pollOnce()
      }, delay)
    }

    const pollOnce = async () => {
      if (!active || stopped) return
      if (document.hidden) {
        waitingVisible = true
        return
      }
      setJobLoading(!initialJobLoaded)
      try {
        const nextJob = await fetchControlled((signal) => getJob(apiKey, jobId, signal))
        if (!active) return
        if (nextJob.ticket_id !== ticketId || nextJob.id !== jobId) {
          // Never combine data from two unrelated tickets when the URL disagrees with the API.
          stopped = true
          clearPoll()
          setFatalError(
            `URL 中的工单 #${ticketId} 与任务 #${jobId} 返回的 ticket_id=${nextJob.ticket_id} 不一致，已停止加载以避免混合展示。`,
          )
          return
        }
        initialJobLoaded = true
        setJob(nextJob)
        setJobError(null)
        setPollNotice(null)
        backoffMs = 0

        const now = Date.now()
        if (nextJob.status === 0 || nextJob.status === 1) {
          if (firstActiveAt === null) firstActiveAt = now
          if (!longRunningShown && now - firstActiveAt >= LONG_RUNNING_MS) {
            longRunningShown = true
            setLongRunning(true)
          }
        } else {
          firstActiveAt = null
        }

        const statusChanged =
          nextJob.status !== lastStatus || nextJob.attempt !== lastAttempt || nextJob.updated_at !== lastUpdatedAt
        lastStatus = nextJob.status
        lastAttempt = nextJob.attempt
        lastUpdatedAt = nextJob.updated_at

        const terminal = nextJob.status === 2 || nextJob.status === 3
        if (!hasTrace || statusChanged || terminal || now - lastTraceFetchAt >= TRACE_INTERVAL_MS) {
          await loadTrace(!hasTrace, terminal)
        }
        if (nextJob.status === 2 && !reportLoaded) {
          await loadReport()
        }

        if (!active) return
        if (terminal) {
          stopPolling()
          return
        }
        schedule(POLL_INTERVAL_MS)
      } catch (error) {
        if (!active || isCanceledError(error)) return
        if (isUnauthorizedError(error)) {
          stopPolling()
          handleUnauthorized()
          return
        }
        if (error instanceof ApiError && (error.status === 404 || error.status === 400)) {
          stopPolling()
          setFatalError(getErrorMessage(error))
          return
        }
        setJobLoading(false)
        if (error instanceof ApiError && error.status === 429) {
          backoffMs = Math.min(backoffMs === 0 ? 8000 : backoffMs * 2, 30_000)
          setPollNotice(`请求触发限流（HTTP 429），已退避 ${Math.round(backoffMs / 1000)} 秒后重试。`)
          schedule(backoffMs)
          return
        }
        setJobError(getErrorMessage(error))
        backoffMs = Math.min(backoffMs === 0 ? 6000 : backoffMs * 2, 30_000)
        schedule(backoffMs)
      }
    }

    const onVisibilityChange = () => {
      if (!document.hidden && waitingVisible && active && !stopped) {
        waitingVisible = false
        schedule(400)
      }
    }

    document.addEventListener('visibilitychange', onVisibilityChange)
    void loadTicketOnce()
    void pollOnce()

    return () => {
      active = false
      clearPoll()
      document.removeEventListener('visibilitychange', onVisibilityChange)
      controllers.forEach((controller) => controller.abort())
      controllers.clear()
    }
  }, [apiKey, ticketId, jobId, reloadNonce, handleUnauthorized])

  const refreshAll = useCallback(() => setReloadNonce((value) => value + 1), [])
  const applyTicket = useCallback((updated: Ticket) => {
    setTicket(updated)
    setTicketError(null)
  }, [])

  return {
    ticket,
    job,
    trace,
    report,
    ticketLoading,
    jobLoading,
    traceLoading,
    reportLoading,
    ticketError,
    jobError,
    traceError,
    reportError,
    fatalError,
    pollNotice,
    longRunning,
    refreshAll,
    applyTicket,
  }
}
