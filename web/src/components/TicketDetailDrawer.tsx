import { useCallback, useEffect, useState } from 'react'
import {
  ArrowLeft,
  ArrowRight,
  CheckCircle2,
  Clock3,
  ExternalLink,
  ListChecks,
  Loader2,
  Play,
  RefreshCw,
  RotateCcw,
} from 'lucide-react'
import {
  getErrorMessage,
  getTicket,
  isCanceledError,
  isUnauthorizedError,
  listTicketJobs,
  updateTicketStatus,
} from '../api/client'
import { useAuth } from '../context/AuthContext'
import { useDiagnose } from '../hooks/useDiagnose'
import type { Job, Ticket } from '../types/api'
import { formatDateTime } from '../lib/format'
import { JobStatusBadge, PriorityBadge, TicketStatusBadge } from './StatusBadge'
import { ConfirmDialog, EmptyState, InlineAlert, SideDrawer, Spinner } from './ui'

interface TicketDetailDrawerProps {
  ticketId: number | null
  onClose: () => void
  onTicketUpdated: (ticket: Ticket) => void
  onOpenWorkbench: (ticketId: number, jobId: number) => void
}

export function TicketDetailDrawer({ ticketId, onClose, onTicketUpdated, onOpenWorkbench }: TicketDetailDrawerProps) {
  const { apiKey, handleUnauthorized } = useAuth()
  const [ticket, setTicket] = useState<Ticket | null>(null)
  const [ticketLoading, setTicketLoading] = useState(false)
  const [ticketError, setTicketError] = useState<string | null>(null)
  const [jobs, setJobs] = useState<Job[]>([])
  const [jobsLoading, setJobsLoading] = useState(false)
  const [jobsError, setJobsError] = useState<string | null>(null)
  const [jobsOffset, setJobsOffset] = useState(0)
  const [jobsRefresh, setJobsRefresh] = useState(0)
  const [statusBusy, setStatusBusy] = useState(false)
  const [statusError, setStatusError] = useState<string | null>(null)
  const [confirmCloseOpen, setConfirmCloseOpen] = useState(false)
  const pageSize = 20

  const open = ticketId !== null

  useEffect(() => {
    // Clear any previously displayed ticket/jobs immediately when the drawer target
    // changes or closes, so another ticket's data never flashes under a new heading.
    setTicket(null)
    setJobs([])
    setJobsOffset(0)
    setTicketError(null)
    setJobsError(null)
    setStatusError(null)
    setConfirmCloseOpen(false)
  }, [ticketId])

  useEffect(() => {
    if (!open || ticketId === null || !apiKey) return
    const controller = new AbortController()
    let active = true
    setTicketLoading(true)
    setTicketError(null)
    getTicket(apiKey, ticketId, controller.signal)
      .then((data) => {
        if (!active) return
        setTicket(data)
      })
      .catch((error) => {
        if (!active || isCanceledError(error)) return
        if (isUnauthorizedError(error)) {
          handleUnauthorized()
          return
        }
        setTicketError(getErrorMessage(error))
      })
      .finally(() => {
        if (active) setTicketLoading(false)
      })
    return () => {
      active = false
      controller.abort()
    }
  }, [open, ticketId, apiKey, handleUnauthorized])

  useEffect(() => {
    if (!open || ticketId === null || !apiKey) return
    const controller = new AbortController()
    let active = true
    setJobsLoading(true)
    setJobsError(null)
    listTicketJobs(apiKey, ticketId, { limit: pageSize, offset: jobsOffset }, controller.signal)
      .then((data) => {
        if (!active) return
        setJobs(data)
      })
      .catch((error) => {
        if (!active || isCanceledError(error)) return
        if (isUnauthorizedError(error)) {
          handleUnauthorized()
          return
        }
        setJobsError(getErrorMessage(error))
      })
      .finally(() => {
        if (active) setJobsLoading(false)
      })
    return () => {
      active = false
      controller.abort()
    }
  }, [open, ticketId, apiKey, jobsOffset, jobsRefresh, handleUnauthorized])

  const refreshJobs = useCallback(() => setJobsRefresh((value) => value + 1), [])

  const diagnose = useDiagnose({
    onSuccess: (submittedTicketId, job) => {
      onClose()
      onOpenWorkbench(submittedTicketId, job.id)
    },
  })

  async function changeStatus(nextStatus: 1 | 2) {
    if (!apiKey || !ticket || statusBusy) return
    setStatusBusy(true)
    setStatusError(null)
    try {
      const updated = await updateTicketStatus(apiKey, ticket.id, nextStatus)
      setTicket(updated)
      onTicketUpdated(updated)
      setConfirmCloseOpen(false)
    } catch (error) {
      if (isUnauthorizedError(error)) {
        handleUnauthorized()
        return
      }
      setStatusError(getErrorMessage(error))
    } finally {
      setStatusBusy(false)
    }
  }

  const resolved = ticket?.status === 2
  const inProgress = ticket?.status === 1
  const openStatus = ticket?.status === 0

  return (
    <>
      <SideDrawer
        open={open}
        title={ticket ? `工单 #${ticket.id}` : '工单详情'}
        onClose={onClose}
        widthClass="sm:max-w-2xl"
      >
        {ticketLoading && !ticket ? (
          <div className="py-10 text-center">
            <Spinner label="正在加载工单详情…" />
          </div>
        ) : ticketError && !ticket ? (
          <InlineAlert tone="danger">
            <p>加载工单失败：{ticketError}</p>
          </InlineAlert>
        ) : ticket ? (
          <div className="space-y-6">
            <section className="space-y-3">
              <div className="flex flex-wrap items-center gap-2">
                <TicketStatusBadge status={ticket.status} />
                <PriorityBadge priority={ticket.priority} />
                <span className="font-mono text-xs text-slate-500">工单 #{ticket.id}</span>
              </div>
              <h3 className="break-words text-lg font-semibold text-slate-900">{ticket.title}</h3>
              <div className="grid gap-3 rounded-lg border border-slate-200 bg-slate-50 p-4 text-sm sm:grid-cols-2">
                <div>
                  <p className="text-xs text-slate-500">服务名称</p>
                  <p className="mt-0.5 break-all font-mono text-slate-800">{ticket.service_name}</p>
                </div>
                <div>
                  <p className="text-xs text-slate-500">优先级</p>
                  <p className="mt-0.5 text-slate-800">{ticket.priority}</p>
                </div>
                <div>
                  <p className="text-xs text-slate-500">创建时间</p>
                  <p className="mt-0.5 text-slate-800">{formatDateTime(ticket.created_at)}</p>
                </div>
                <div>
                  <p className="text-xs text-slate-500">更新时间</p>
                  <p className="mt-0.5 text-slate-800">{formatDateTime(ticket.updated_at)}</p>
                </div>
              </div>
              <div>
                <p className="mb-1 text-xs text-slate-500">故障描述</p>
                <p className="whitespace-pre-wrap break-words rounded-lg border border-slate-200 bg-white p-3 text-sm leading-relaxed text-slate-700">
                  {ticket.description}
                </p>
              </div>
            </section>

            <section className="space-y-3">
              <div className="flex flex-wrap items-center gap-2">
                <h3 className="text-sm font-semibold text-slate-900">工单状态</h3>
                <span className="text-xs text-slate-500">状态机仅允许 OPEN → IN_PROGRESS → RESOLVED</span>
              </div>
              <div className="flex flex-wrap gap-2">
                {openStatus ? (
                  <button
                    type="button"
                    disabled={statusBusy}
                    onClick={() => void changeStatus(1)}
                    className="inline-flex items-center gap-1.5 rounded-md border border-slate-300 bg-white px-3 py-1.5 text-sm font-medium text-slate-700 hover:bg-slate-50 disabled:opacity-60"
                  >
                    {statusBusy ? <Loader2 className="h-4 w-4 animate-spin" /> : <Clock3 className="h-4 w-4" />}
                    标记为处理中
                  </button>
                ) : null}
                {inProgress ? (
                  <button
                    type="button"
                    disabled={statusBusy}
                    onClick={() => setConfirmCloseOpen(true)}
                    className="inline-flex items-center gap-1.5 rounded-md border border-emerald-300 bg-white px-3 py-1.5 text-sm font-medium text-emerald-700 hover:bg-emerald-50 disabled:opacity-60"
                  >
                    <CheckCircle2 className="h-4 w-4" />
                    确认关闭工单
                  </button>
                ) : null}
                {resolved ? (
                  <p className="text-sm text-emerald-700">工单已由人工确认关闭，仍可查看历史诊断与报告，但不能再发起新诊断。</p>
                ) : null}
              </div>
              {statusError ? <InlineAlert tone="danger">{statusError}</InlineAlert> : null}
            </section>

            <section className="space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <h3 className="text-sm font-semibold text-slate-900">诊断任务</h3>
                  <p className="text-xs text-slate-500">工单状态与诊断任务状态相互独立；诊断成功不会自动关闭工单。</p>
                </div>
                <button
                  type="button"
                  disabled={resolved || diagnose.submittingTicketId !== null}
                  onClick={() => diagnose.start(ticket.id)}
                  className="inline-flex items-center gap-1.5 rounded-md bg-blue-600 px-3 py-1.5 text-sm font-medium text-white hover:bg-blue-700 disabled:cursor-not-allowed disabled:opacity-50"
                >
                  {diagnose.submittingTicketId === ticket.id ? <Loader2 className="h-4 w-4 animate-spin" /> : <Play className="h-4 w-4" />}
                  开始诊断
                </button>
              </div>
              {resolved ? (
                <p className="text-xs text-slate-500">已解决工单不能再次发起诊断，这是后端的工单状态机约束。</p>
              ) : null}
              {diagnose.failure ? (
                <InlineAlert tone="danger">
                  <p className="break-words">诊断提交失败：{diagnose.failure.message}</p>
                  <div className="mt-2 flex flex-wrap items-center gap-2">
                    <button
                      type="button"
                      disabled={diagnose.submittingTicketId !== null}
                      onClick={diagnose.retry}
                      className="inline-flex items-center gap-1.5 rounded-md border border-red-300 bg-white px-2.5 py-1 text-xs font-medium text-red-700 hover:bg-red-50 disabled:opacity-50"
                    >
                      <RotateCcw className="h-3.5 w-3.5" />
                      重试诊断
                    </button>
                    <span className="text-xs text-red-700">
                      {diagnose.failure.uncertain
                        ? '结果不确定的重试会复用原 Idempotency-Key，避免重复创建任务。'
                        : '明确失败后的重试会生成新的 Idempotency-Key。'}
                    </span>
                  </div>
                </InlineAlert>
              ) : null}
              {diagnose.submittingTicketId === ticket.id ? (
                <p className="text-xs text-slate-500">正在提交诊断请求…</p>
              ) : null}
            </section>

            <section className="space-y-3">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <ListChecks className="h-4 w-4 text-slate-400" />
                  <h3 className="text-sm font-semibold text-slate-900">历史诊断记录</h3>
                </div>
                <button
                  type="button"
                  onClick={refreshJobs}
                  disabled={jobsLoading}
                  className="inline-flex items-center gap-1 rounded-md border border-slate-200 bg-white px-2 py-1 text-xs text-slate-600 hover:bg-slate-50 disabled:opacity-50"
                >
                  {jobsLoading ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <RefreshCw className="h-3.5 w-3.5" />}
                  刷新
                </button>
              </div>

              {jobsLoading && jobs.length === 0 ? (
                <div className="py-6 text-center">
                  <Spinner label="正在加载历史任务…" />
                </div>
              ) : jobsError ? (
                <InlineAlert tone="danger">
                  <p>加载历史任务失败：{jobsError}</p>
                  <button
                    type="button"
                    onClick={refreshJobs}
                    className="mt-2 text-xs font-medium underline underline-offset-2"
                  >
                    重试
                  </button>
                </InlineAlert>
              ) : jobs.length === 0 ? (
                <EmptyState
                  icon={<ListChecks className="h-8 w-8" />}
                  title="暂无历史诊断任务"
                  description="创建或开始诊断后，任务会按创建时间倒序出现在这里。"
                />
              ) : (
                <div className="space-y-2">
                  {jobs.map((job) => (
                    <div
                      key={job.id}
                      className="rounded-lg border border-slate-200 bg-white p-3 transition-colors hover:border-slate-300"
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="font-mono text-xs text-slate-500">Job #{job.id}</span>
                          <JobStatusBadge status={job.status} />
                          <span className="text-xs text-slate-500">
                            Attempt {job.attempt}/{job.max_attempts}
                          </span>
                        </div>
                        <button
                          type="button"
                          onClick={() => onOpenWorkbench(ticket.id, job.id)}
                          className="inline-flex items-center gap-1 text-xs font-medium text-blue-700 hover:text-blue-800"
                        >
                          打开诊断工作台 <ExternalLink className="h-3.5 w-3.5" />
                        </button>
                      </div>
                      {job.error_message ? (
                        <p className="mt-2 break-words rounded bg-red-50 px-2 py-1 text-xs text-red-700">
                          安全错误信息：{job.error_message}
                        </p>
                      ) : null}
                      <div className="mt-2 flex flex-wrap gap-x-4 gap-y-1 text-xs text-slate-500">
                        <span>创建：{formatDateTime(job.created_at)}</span>
                        <span>更新：{formatDateTime(job.updated_at)}</span>
                      </div>
                    </div>
                  ))}
                  <div className="flex items-center justify-between pt-1 text-xs text-slate-600">
                    <button
                      type="button"
                      disabled={jobsOffset === 0 || jobsLoading}
                      onClick={() => setJobsOffset((value) => Math.max(0, value - pageSize))}
                      className="inline-flex items-center gap-1 rounded-md border border-slate-200 bg-white px-2 py-1 hover:bg-slate-50 disabled:cursor-not-allowed disabled:opacity-40"
                    >
                      <ArrowLeft className="h-3.5 w-3.5" /> 上一页
                    </button>
                    <span>按创建时间倒序 · 每页 {pageSize} 条</span>
                    <button
                      type="button"
                      disabled={jobs.length < pageSize || jobsLoading}
                      onClick={() => setJobsOffset((value) => value + pageSize)}
                      className="inline-flex items-center gap-1 rounded-md border border-slate-200 bg-white px-2 py-1 hover:bg-slate-50 disabled:cursor-not-allowed disabled:opacity-40"
                    >
                      下一页 <ArrowRight className="h-3.5 w-3.5" />
                    </button>
                  </div>
                </div>
              )}
            </section>
          </div>
        ) : null}
      </SideDrawer>

      <ConfirmDialog
        open={confirmCloseOpen}
        title="确认关闭工单"
        message={`确认将工单 #${ticket?.id ?? ''} 标记为 RESOLVED（已解决）吗？\n\n关闭工单是人工确认操作，关闭后不能回退或再次发起诊断。`}
        confirmLabel="确认关闭工单"
        busy={statusBusy}
        onConfirm={() => void changeStatus(2)}
        onClose={() => setConfirmCloseOpen(false)}
      />
    </>
  )
}
