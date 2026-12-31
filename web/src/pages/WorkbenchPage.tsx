import { useEffect, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import {
  ArrowLeft,
  CheckCircle2,
  Clock3,
  History,
  Loader2,
  Play,
  RefreshCw,
  RotateCcw,
  Ticket as TicketIcon,
  Wrench,
} from 'lucide-react'
import {
  getErrorMessage,
  isUnauthorizedError,
  updateTicketStatus,
} from '../api/client'
import { useAuth } from '../context/AuthContext'
import { useDiagnose } from '../hooks/useDiagnose'
import { useJobWorkbench } from '../hooks/useJobWorkbench'
import type { Evidence, Ticket } from '../types/api'
import { formatDateTime, stringifyFactValue } from '../lib/format'
import { getStepFacts, traceEventKey } from '../lib/trace'
import { TimelinePanel, type HighlightTarget, type TimelineFilter } from '../components/TimelinePanel'
import { ReportPanel, type LocateNotice } from '../components/ReportPanel'
import { TicketDetailDrawer } from '../components/TicketDetailDrawer'
import {
  JobStatusBadge,
  PriorityBadge,
  TicketStatusBadge,
} from '../components/StatusBadge'
import { ConfirmDialog, InlineAlert, Spinner } from '../components/ui'

function parsePositiveID(value: string | undefined): number | null {
  if (!value || !/^[0-9]+$/.test(value)) return null
  const parsed = Number(value)
  return Number.isSafeInteger(parsed) && parsed > 0 ? parsed : null
}

function evidenceKey(evidence: Evidence, index: number): string {
  return `${evidence.step_no}:${evidence.fact_id ?? `detail:${index}`}`
}

export function WorkbenchPage() {
  const params = useParams()
  const navigate = useNavigate()
  const { apiKey, handleUnauthorized } = useAuth()
  const ticketId = parsePositiveID(params.ticketId)
  const jobId = parsePositiveID(params.jobId)

  const {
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
  } = useJobWorkbench(ticketId, jobId)

  const [filter, setFilter] = useState<TimelineFilter>('all')
  const [attemptFilter, setAttemptFilter] = useState<'all' | number>('all')
  const [expanded, setExpanded] = useState<Set<string>>(new Set())
  const [highlight, setHighlight] = useState<HighlightTarget | null>(null)
  const [selectedEvidenceKey, setSelectedEvidenceKey] = useState<string | null>(null)
  const [locateNotice, setLocateNotice] = useState<LocateNotice | null>(null)
  const [historyOpen, setHistoryOpen] = useState(false)
  const [confirmCloseOpen, setConfirmCloseOpen] = useState(false)
  const [closeBusy, setCloseBusy] = useState(false)
  const [closeError, setCloseError] = useState<string | null>(null)

  useEffect(() => {
    // Clear page-scoped selection when navigating to another job/ticket link.
    setFilter('all')
    setAttemptFilter('all')
    setExpanded(new Set())
    setHighlight(null)
    setSelectedEvidenceKey(null)
    setLocateNotice(null)
    setHistoryOpen(false)
    setConfirmCloseOpen(false)
    setCloseError(null)
  }, [ticketId, jobId])

  const diagnose = useDiagnose({
    onSuccess: (submittedTicketId, newJob) => {
      navigate(`/tickets/${submittedTicketId}/jobs/${newJob.id}`)
    },
  })

  if (ticketId === null || jobId === null) {
    return (
      <div className="mx-auto max-w-xl space-y-4">
        <InlineAlert tone="danger">URL 中的工单 ID 或任务 ID 无效，无法打开诊断工作台。</InlineAlert>
        <Link
          to="/tickets"
          className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm font-medium text-slate-700 hover:bg-slate-50"
        >
          <ArrowLeft className="h-4 w-4" /> 返回工单中心
        </Link>
      </div>
    )
  }

  function handleEvidenceClick(evidence: Evidence, index: number) {
    setSelectedEvidenceKey(evidenceKey(evidence, index))
    if (!job || !trace) {
      setLocateNotice({
        tone: 'warning',
        text: '无法定位证据：Trace 或任务信息尚未加载完成，请稍后重试或点击刷新。',
      })
      return
    }
    const finalAttempt = job.attempt
    const toolEvent = trace.events.find(
      (event) =>
        event.type === 'tool_step' &&
        event.step?.step_no === evidence.step_no &&
        event.attempt_no === finalAttempt,
    )
    if (!toolEvent || !toolEvent.step) {
      const otherAttemptExists = trace.events.some(
        (event) =>
          event.type === 'tool_step' &&
          event.step?.step_no === evidence.step_no &&
          event.attempt_no !== finalAttempt,
      )
      setLocateNotice({
        tone: 'danger',
        text: `无法定位证据：最终成功执行的是 Attempt ${finalAttempt}，该 Attempt 中不存在 Step ${evidence.step_no} 的工具步骤。${
          otherAttemptExists ? '其他 Attempt 中存在同号步骤，但按规则不会跨 Attempt 高亮。' : ''
        }`,
      })
      return
    }
    const step = toolEvent.step
    const eventKey = traceEventKey(toolEvent)
    setFilter('tool')
    setAttemptFilter(finalAttempt)
    setExpanded((current) => {
      const next = new Set(current)
      next.add(eventKey)
      return next
    })

    if (evidence.fact_id) {
      const fact = getStepFacts(step.output_json).find((item) => item.fact_id === evidence.fact_id)
      if (!fact) {
        setHighlight(null)
        setLocateNotice({
          tone: 'danger',
          text: `无法定位证据：Attempt ${finalAttempt} · Step ${evidence.step_no} 的持久化 output_json.facts 中不存在 ${evidence.fact_id}，不会在其他步骤或 Attempt 中猜测替代事实。`,
        })
        return
      }
      setHighlight({
        attemptNo: finalAttempt,
        stepNo: evidence.step_no,
        factId: evidence.fact_id,
        eventKey,
        nonce: Date.now(),
      })
      setLocateNotice({
        tone: 'info',
        text: `已定位到 Attempt ${finalAttempt} · Step ${evidence.step_no} 的事实 ${fact.fact_id}：原始值 ${stringifyFactValue(fact.value)}${
          fact.unit ?? ''
        }，来源 ${fact.source || '—'}，服务 ${fact.service ?? '—'}。`,
      })
    } else {
      setHighlight({
        attemptNo: finalAttempt,
        stepNo: evidence.step_no,
        eventKey,
        nonce: Date.now(),
      })
      setLocateNotice({
        tone: 'warning',
        text: `该证据没有 fact_id（步骤级引用），已定位并展开 Attempt ${finalAttempt} · Step ${evidence.step_no} 的工具步骤，不虚构结构化事实。`,
      })
    }
  }

  function handleManualFilterChange(value: TimelineFilter) {
    setFilter(value)
    setHighlight(null)
    setLocateNotice(null)
  }

  function handleManualAttemptChange(value: 'all' | number) {
    setAttemptFilter(value)
    setHighlight(null)
    setLocateNotice(null)
  }

  function toggleEvent(key: string) {
    setExpanded((current) => {
      const next = new Set(current)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  }

  async function closeTicket() {
    if (!apiKey || !ticket || closeBusy) return
    setCloseBusy(true)
    setCloseError(null)
    try {
      const updated = await updateTicketStatus(apiKey, ticket.id, 2)
      applyTicket(updated)
      setConfirmCloseOpen(false)
    } catch (error) {
      if (isUnauthorizedError(error)) {
        handleUnauthorized()
        return
      }
      setCloseError(getErrorMessage(error))
    } finally {
      setCloseBusy(false)
    }
  }

  const resolved = ticket?.status === 2
  const inProgress = ticket?.status === 1

  if (fatalError) {
    return (
      <div className="mx-auto max-w-2xl space-y-4">
        <InlineAlert tone="danger">{fatalError}</InlineAlert>
        <div className="flex flex-wrap gap-2">
          <button
            type="button"
            onClick={refreshAll}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm font-medium text-slate-700 hover:bg-slate-50"
          >
            <RefreshCw className="h-4 w-4" /> 刷新重试
          </button>
          <Link
            to="/tickets"
            className="inline-flex items-center gap-1.5 rounded-lg bg-blue-600 px-3 py-2 text-sm font-medium text-white hover:bg-blue-700"
          >
            <ArrowLeft className="h-4 w-4" /> 返回工单中心
          </Link>
        </div>
      </div>
    )
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex min-w-0 flex-wrap items-center gap-2 text-sm">
          <Link
            to="/tickets"
            className="inline-flex items-center gap-1 rounded-md px-2 py-1 text-slate-600 hover:bg-slate-100 hover:text-slate-900"
          >
            <ArrowLeft className="h-4 w-4" /> 工单中心
          </Link>
          <span className="text-slate-300">/</span>
          <span className="font-mono text-xs text-slate-500">工单 #{ticketId}</span>
          <span className="text-slate-300">/</span>
          <span className="font-mono text-xs text-slate-500">任务 #{jobId}</span>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            onClick={refreshAll}
            disabled={ticketLoading || jobLoading}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 bg-white px-3 py-1.5 text-sm font-medium text-slate-700 hover:bg-slate-50 disabled:opacity-60"
          >
            {ticketLoading || jobLoading ? (
              <Loader2 className="h-4 w-4 animate-spin" />
            ) : (
              <RefreshCw className="h-4 w-4" />
            )}
            刷新
          </button>
          <button
            type="button"
            onClick={() => setHistoryOpen(true)}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 bg-white px-3 py-1.5 text-sm font-medium text-slate-700 hover:bg-slate-50"
          >
            <History className="h-4 w-4" />
            诊断历史
          </button>
        </div>
      </div>

      {pollNotice ? <InlineAlert tone="warning">{pollNotice}</InlineAlert> : null}
      {longRunning ? (
        <InlineAlert tone="warning">
          任务已持续超过 60 秒仍未结束，请检查 Worker 进程、RabbitMQ 队列与租约状态。前端不会擅自把数据库任务标为失败。
        </InlineAlert>
      ) : null}
      {jobError ? (
        <InlineAlert tone="warning">
          轮询刷新任务状态失败：{jobError}。页面会按退避策略重试，当前保留上一次成功获取的数据。
        </InlineAlert>
      ) : null}

      <div className="grid grid-cols-1 items-start gap-4 xl:grid-cols-[minmax(250px,280px)_minmax(0,1fr)_minmax(330px,390px)]">
        <aside className="min-w-0 space-y-3 rounded-xl border border-slate-200 bg-white p-4 shadow-sm xl:sticky xl:top-[4.5rem]">
          <div className="flex items-center gap-2 text-xs font-medium uppercase tracking-wide text-slate-500">
            <TicketIcon className="h-4 w-4" />
            工单与任务
          </div>

          {ticketLoading && !ticket ? (
            <div className="py-4">
              <Spinner label="正在加载工单…" />
            </div>
          ) : ticketError && !ticket ? (
            <InlineAlert tone="danger">
              <p className="text-xs">加载工单失败：{ticketError}</p>
            </InlineAlert>
          ) : ticket ? (
            <div className="space-y-3">
              <div>
                <h1 className="break-words text-base font-semibold leading-snug text-slate-900">{ticket.title}</h1>
                <p className="mt-1 font-mono text-xs text-slate-500">工单 #{ticket.id}</p>
              </div>
              <div className="flex flex-wrap gap-1.5">
                <TicketStatusBadge status={ticket.status} />
                <PriorityBadge priority={ticket.priority} />
              </div>
              <dl className="space-y-2 rounded-lg border border-slate-200 bg-slate-50 p-3 text-xs">
                <div>
                  <dt className="text-slate-500">服务名</dt>
                  <dd className="mt-0.5 break-all font-mono text-slate-800">{ticket.service_name}</dd>
                </div>
                <div>
                  <dt className="text-slate-500">故障描述</dt>
                  <dd className="mt-0.5 max-h-48 overflow-y-auto whitespace-pre-wrap break-words leading-relaxed text-slate-700">
                    {ticket.description}
                  </dd>
                </div>
                <div className="grid grid-cols-2 gap-2">
                  <div>
                    <dt className="text-slate-500">优先级</dt>
                    <dd className="mt-0.5 text-slate-800">{ticket.priority}</dd>
                  </div>
                  <div>
                    <dt className="text-slate-500">工单状态</dt>
                    <dd className="mt-0.5 text-slate-800">{ticket.status}</dd>
                  </div>
                </div>
                <div>
                  <dt className="text-slate-500">工单创建 / 更新</dt>
                  <dd className="mt-0.5 leading-relaxed text-slate-700">
                    {formatDateTime(ticket.created_at)}
                    <br />
                    {formatDateTime(ticket.updated_at)}
                  </dd>
                </div>
              </dl>
            </div>
          ) : null}

          {jobLoading && !job ? (
            <div className="py-2">
              <Spinner label="正在加载任务…" />
            </div>
          ) : job ? (
            <dl className="space-y-2 rounded-lg border border-slate-200 bg-slate-50 p-3 text-xs">
              <div>
                <dt className="text-slate-500">Job ID</dt>
                <dd className="mt-0.5 break-all font-mono text-slate-800">#{job.id}</dd>
              </div>
              <div>
                <dt className="text-slate-500">任务状态</dt>
                <dd className="mt-1">
                  <JobStatusBadge status={job.status} />
                </dd>
              </div>
              <div className="grid grid-cols-2 gap-2">
                <div>
                  <dt className="text-slate-500">Attempt / MaxAttempts</dt>
                  <dd className="mt-0.5 font-mono text-slate-800">
                    {job.attempt} / {job.max_attempts}
                  </dd>
                </div>
                <div>
                  <dt className="text-slate-500">TicketID</dt>
                  <dd className="mt-0.5 font-mono text-slate-800">{job.ticket_id}</dd>
                </div>
              </div>
              <div>
                <dt className="text-slate-500">任务创建 / 更新</dt>
                <dd className="mt-0.5 leading-relaxed text-slate-700">
                  {formatDateTime(job.created_at)}
                  <br />
                  {formatDateTime(job.updated_at)}
                </dd>
              </div>
              {job.error_message ? (
                <div>
                  <dt className="text-slate-500">安全错误信息</dt>
                  <dd className="mt-0.5 break-words rounded border border-red-200 bg-red-50 px-2 py-1.5 text-red-700">
                    {job.error_message}
                  </dd>
                </div>
              ) : null}
            </dl>
          ) : jobError ? null : (
            <p className="text-xs text-slate-500">暂无任务数据。</p>
          )}

          <div className="space-y-2 border-t border-slate-200 pt-3">
            <button
              type="button"
              disabled={!ticket || resolved || diagnose.submittingTicketId !== null}
              onClick={() => ticket && diagnose.start(ticket.id)}
              title={resolved ? '已解决工单不能再次诊断' : '生成新的 Idempotency-Key 并重新提交诊断'}
              className="inline-flex w-full items-center justify-center gap-1.5 rounded-lg bg-blue-600 px-3 py-2 text-sm font-medium text-white hover:bg-blue-700 disabled:cursor-not-allowed disabled:opacity-50"
            >
              {diagnose.submittingTicketId !== null ? (
                <Loader2 className="h-4 w-4 animate-spin" />
              ) : (
                <Play className="h-4 w-4" />
              )}
              重新诊断
            </button>
            {diagnose.failure ? (
              <InlineAlert tone="danger" className="text-xs">
                <p className="break-words">提交失败：{diagnose.failure.message}</p>
                <div className="mt-2 flex flex-wrap items-center gap-2">
                  <button
                    type="button"
                    disabled={diagnose.submittingTicketId !== null}
                    onClick={diagnose.retry}
                    className="inline-flex items-center gap-1 rounded border border-red-300 bg-white px-2 py-1 text-[11px] font-medium text-red-700 hover:bg-red-50 disabled:opacity-50"
                  >
                    <RotateCcw className="h-3 w-3" /> 重试
                  </button>
                  <span className="text-[11px]">
                    {diagnose.failure.uncertain ? '重试复用原 Idempotency-Key' : '重试生成新 Idempotency-Key'}
                  </span>
                </div>
              </InlineAlert>
            ) : null}

            {inProgress ? (
              <button
                type="button"
                onClick={() => setConfirmCloseOpen(true)}
                className="inline-flex w-full items-center justify-center gap-1.5 rounded-lg border border-emerald-300 bg-white px-3 py-2 text-sm font-medium text-emerald-700 hover:bg-emerald-50"
              >
                <CheckCircle2 className="h-4 w-4" />
                人工确认关闭工单
              </button>
            ) : resolved ? (
              <p className="rounded-lg border border-emerald-200 bg-emerald-50 px-3 py-2 text-xs leading-relaxed text-emerald-800">
                工单已关闭（RESOLVED），历史诊断与报告仍可查看，不能再次诊断或回退状态。
              </p>
            ) : ticket?.status === 0 ? (
              <p className="text-xs leading-relaxed text-slate-500">
                工单仍为 OPEN；可先通过“诊断历史”打开详情并标记处理中，随后人工确认关闭。
              </p>
            ) : null}
            {closeError ? <InlineAlert tone="danger" className="text-xs">{closeError}</InlineAlert> : null}
          </div>
        </aside>

        <TimelinePanel
          trace={trace}
          loading={traceLoading}
          error={traceError}
          filter={filter}
          attemptFilter={attemptFilter}
          onFilterChange={handleManualFilterChange}
          onAttemptChange={handleManualAttemptChange}
          expanded={expanded}
          onToggle={toggleEvent}
          highlight={highlight}
          onRefresh={refreshAll}
        />

        <ReportPanel
          report={report}
          loading={reportLoading}
          error={reportError}
          job={job}
          selectedEvidenceKey={selectedEvidenceKey}
          onEvidenceClick={handleEvidenceClick}
          locateNotice={locateNotice}
          onRefresh={refreshAll}
          onCloseTicket={inProgress ? () => setConfirmCloseOpen(true) : undefined}
        />
      </div>

      <div className="rounded-lg border border-slate-200 bg-white px-4 py-3 text-xs leading-relaxed text-slate-500">
        <p className="flex items-start gap-1.5">
          <Wrench className="mt-0.5 h-3.5 w-3.5 shrink-0" />
          <span>
            时间线来自 GET /api/v1/jobs/:id/trace，按 AttemptNo 与 EventSeq 展示真实记录；模型事件仅包含安全元数据，不展示思维链。
            Token 缺失显示“不可用”，不补 0。任务状态与工单状态独立，诊断成功不会自动关闭工单。
          </span>
        </p>
        <p className="mt-1 flex items-start gap-1.5">
          <Clock3 className="mt-0.5 h-3.5 w-3.5 shrink-0" />
          <span>运行中任务约每 4 秒轮询一次，Trace 分频刷新；页面不可见时暂停，离开页面或认证失效时取消请求与轮询。</span>
        </p>
      </div>

      <TicketDetailDrawer
        ticketId={historyOpen ? ticketId : null}
        onClose={() => setHistoryOpen(false)}
        onTicketUpdated={(updated: Ticket) => applyTicket(updated)}
        onOpenWorkbench={(nextTicketId, nextJobId) => {
          setHistoryOpen(false)
          navigate(`/tickets/${nextTicketId}/jobs/${nextJobId}`)
        }}
      />

      <ConfirmDialog
        open={confirmCloseOpen}
        title="确认关闭工单"
        message={`确认将工单 #${ticketId} 标记为 RESOLVED（已解决）吗？\n\n诊断任务是独立记录：任务 SUCCEEDED 不会自动关闭工单；关闭后工单不可回退，也不能再发起新诊断。`}
        confirmLabel="确认关闭工单"
        busy={closeBusy}
        onConfirm={() => void closeTicket()}
        onClose={() => setConfirmCloseOpen(false)}
      />
    </div>
  )
}
