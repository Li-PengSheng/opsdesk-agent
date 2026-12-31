import { useCallback, useEffect, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import {
  ArrowLeft,
  ArrowRight,
  FilePlus2,
  Inbox,
  ListChecks,
  Loader2,
  Play,
  RefreshCw,
  RotateCcw,
} from 'lucide-react'
import { getErrorMessage, isCanceledError, isUnauthorizedError, listTickets } from '../api/client'
import { useAuth } from '../context/AuthContext'
import { useDiagnose } from '../hooks/useDiagnose'
import type { Ticket } from '../types/api'
import { cx, formatDateTime } from '../lib/format'
import { PriorityBadge, TicketStatusBadge } from '../components/StatusBadge'
import { TicketDetailDrawer } from '../components/TicketDetailDrawer'
import { TicketFormModal } from '../components/TicketFormModal'
import { EmptyState, InlineAlert, Spinner } from '../components/ui'

const PAGE_SIZE = 20

const statusFilters: Array<{ value: 'all' | '0' | '1' | '2'; label: string }> = [
  { value: 'all', label: '全部' },
  { value: '0', label: 'OPEN' },
  { value: '1', label: 'IN_PROGRESS' },
  { value: '2', label: 'RESOLVED' },
]

export function TicketsPage() {
  const { apiKey, handleUnauthorized } = useAuth()
  const navigate = useNavigate()
  const [filter, setFilter] = useState<'all' | '0' | '1' | '2'>('all')
  const [offset, setOffset] = useState(0)
  const [tickets, setTickets] = useState<Ticket[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [refreshNonce, setRefreshNonce] = useState(0)
  const [formOpen, setFormOpen] = useState(false)
  const [detailTicketId, setDetailTicketId] = useState<number | null>(null)

  const refresh = useCallback(() => setRefreshNonce((value) => value + 1), [])

  useEffect(() => {
    if (!apiKey) return
    const controller = new AbortController()
    let active = true
    setLoading(true)
    setError(null)
    setTickets([])
    listTickets(
      apiKey,
      {
        status: filter === 'all' ? undefined : Number(filter),
        limit: PAGE_SIZE,
        offset,
      },
      controller.signal,
    )
      .then((data) => {
        if (!active) return
        setTickets(data)
      })
      .catch((requestError) => {
        if (!active || isCanceledError(requestError)) return
        if (isUnauthorizedError(requestError)) {
          handleUnauthorized()
          return
        }
        setError(getErrorMessage(requestError))
      })
      .finally(() => {
        if (active) setLoading(false)
      })
    return () => {
      active = false
      controller.abort()
    }
  }, [apiKey, filter, offset, refreshNonce, handleUnauthorized])

  const diagnose = useDiagnose({
    onSuccess: (ticketId, job) => {
      navigate(`/tickets/${ticketId}/jobs/${job.id}`)
    },
  })

  function changeFilter(value: 'all' | '0' | '1' | '2') {
    setFilter(value)
    setOffset(0)
    diagnose.clearFailure()
  }

  function handleTicketChanged() {
    refresh()
  }

  function handleCreated(ticket: Ticket) {
    refresh()
    if (ticket.status === 0 && filter !== 'all' && filter !== '0') {
      setFilter('all')
      setOffset(0)
    }
  }

  const rangeText =
    tickets.length > 0
      ? `当前显示第 ${offset + 1}–${offset + tickets.length} 条`
      : offset > 0
        ? `当前偏移 ${offset}，本页无记录`
        : ''

  return (
    <div className="space-y-5">
      <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
        <div>
          <h1 className="text-xl font-semibold tracking-tight text-slate-900">工单中心</h1>
          <p className="mt-1 text-sm text-slate-500">
            查看并管理当前用户的运维工单。工单状态与诊断任务状态分开显示；诊断成功不会自动关闭工单。
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            onClick={refresh}
            disabled={loading}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm font-medium text-slate-700 hover:bg-slate-50 disabled:opacity-60"
          >
            {loading ? <Loader2 className="h-4 w-4 animate-spin" /> : <RefreshCw className="h-4 w-4" />}
            刷新
          </button>
          <button
            type="button"
            onClick={() => setFormOpen(true)}
            className="inline-flex items-center gap-1.5 rounded-lg bg-blue-600 px-3 py-2 text-sm font-medium text-white hover:bg-blue-700"
          >
            <FilePlus2 className="h-4 w-4" />
            新建工单
          </button>
        </div>
      </div>

      {diagnose.failure ? (
        <InlineAlert tone="danger">
          <div className="flex flex-wrap items-start justify-between gap-3">
            <div className="min-w-0">
              <p className="break-words">
                提交工单 <span className="font-mono">#{diagnose.failure.ticketId}</span> 的诊断失败：
                {diagnose.failure.message}
              </p>
              <p className="mt-1 text-xs">
                {diagnose.failure.uncertain
                  ? '网络超时或服务端错误导致结果不确定，重试将复用同一 Idempotency-Key。'
                  : '本次请求被明确拒绝，重试会生成新的 Idempotency-Key。'}
              </p>
            </div>
            <div className="flex shrink-0 items-center gap-2">
              <button
                type="button"
                disabled={diagnose.submittingTicketId !== null}
                onClick={diagnose.retry}
                className="inline-flex items-center gap-1 rounded-md border border-red-300 bg-white px-2.5 py-1 text-xs font-medium text-red-700 hover:bg-red-50 disabled:opacity-50"
              >
                <RotateCcw className="h-3.5 w-3.5" />
                重试
              </button>
              <button
                type="button"
                onClick={diagnose.clearFailure}
                className="rounded-md px-2 py-1 text-xs font-medium text-red-700 hover:bg-red-100"
              >
                关闭
              </button>
            </div>
          </div>
        </InlineAlert>
      ) : null}

      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="inline-flex flex-wrap rounded-lg border border-slate-200 bg-white p-1 shadow-sm" role="group" aria-label="按工单状态过滤">
          {statusFilters.map((item) => (
            <button
              key={item.value}
              type="button"
              onClick={() => changeFilter(item.value)}
              aria-pressed={filter === item.value}
              className={cx(
                'rounded-md px-3 py-1.5 text-sm font-medium transition-colors',
                filter === item.value
                  ? 'bg-slate-900 text-white'
                  : 'text-slate-600 hover:bg-slate-100 hover:text-slate-900',
              )}
            >
              {item.label}
            </button>
          ))}
        </div>
        <p className="text-xs text-slate-500">{rangeText || '按创建时间倒序'}</p>
      </div>

      <div className="overflow-hidden rounded-xl border border-slate-200 bg-white shadow-sm">
        {loading ? (
          <div className="flex items-center justify-center py-16">
            <Spinner label="正在加载工单列表…" />
          </div>
        ) : error ? (
          <div className="p-5">
            <InlineAlert tone="danger">
              <p>加载工单列表失败：{error}</p>
              <button type="button" onClick={refresh} className="mt-2 text-xs font-medium underline underline-offset-2">
                重新加载
              </button>
            </InlineAlert>
          </div>
        ) : tickets.length === 0 ? (
          <EmptyState
            icon={<Inbox className="h-10 w-10" />}
            title={filter === 'all' ? '暂无工单' : '当前状态下没有工单'}
            description={
              filter === 'all'
                ? '点击“新建工单”填写故障信息，或使用内置模板快速体验诊断流程。'
                : '可以切换状态过滤，或新建一张工单。'
            }
            action={
              <button
                type="button"
                onClick={() => setFormOpen(true)}
                className="inline-flex items-center gap-1.5 rounded-lg bg-blue-600 px-3 py-2 text-sm font-medium text-white hover:bg-blue-700"
              >
                <FilePlus2 className="h-4 w-4" />
                新建工单
              </button>
            }
          />
        ) : (
          <>
            <div className="hidden overflow-x-auto lg:block">
              <table className="w-full min-w-[960px] border-collapse text-left text-sm">
                <thead>
                  <tr className="border-b border-slate-200 bg-slate-50 text-xs uppercase tracking-wide text-slate-500">
                    <th className="px-4 py-3 font-medium">工单 ID</th>
                    <th className="px-4 py-3 font-medium">标题</th>
                    <th className="px-4 py-3 font-medium">服务名称</th>
                    <th className="px-4 py-3 font-medium">优先级</th>
                    <th className="px-4 py-3 font-medium">工单状态</th>
                    <th className="px-4 py-3 font-medium">创建时间</th>
                    <th className="px-4 py-3 font-medium">更新时间</th>
                    <th className="px-4 py-3 text-right font-medium">操作</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-100">
                  {tickets.map((ticket) => (
                    <tr key={ticket.id} className="align-top hover:bg-slate-50/70">
                      <td className="whitespace-nowrap px-4 py-3 font-mono text-xs text-slate-600">#{ticket.id}</td>
                      <td className="max-w-[260px] px-4 py-3">
                        <p className="break-words font-medium text-slate-900">{ticket.title}</p>
                        <p className="mt-0.5 line-clamp-2 break-words text-xs text-slate-500">{ticket.description}</p>
                      </td>
                      <td className="max-w-[160px] break-all px-4 py-3 font-mono text-xs text-slate-700">{ticket.service_name}</td>
                      <td className="whitespace-nowrap px-4 py-3">
                        <PriorityBadge priority={ticket.priority} />
                      </td>
                      <td className="whitespace-nowrap px-4 py-3">
                        <TicketStatusBadge status={ticket.status} />
                      </td>
                      <td className="whitespace-nowrap px-4 py-3 text-xs text-slate-500">{formatDateTime(ticket.created_at)}</td>
                      <td className="whitespace-nowrap px-4 py-3 text-xs text-slate-500">{formatDateTime(ticket.updated_at)}</td>
                      <td className="whitespace-nowrap px-4 py-3">
                        <div className="flex items-center justify-end gap-2">
                          <button
                            type="button"
                            onClick={() => setDetailTicketId(ticket.id)}
                            className="inline-flex items-center gap-1 rounded-md border border-slate-300 bg-white px-2.5 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-50"
                          >
                            <ListChecks className="h-3.5 w-3.5" />
                            详情 / 历史
                          </button>
                          <button
                            type="button"
                            disabled={ticket.status === 2 || diagnose.submittingTicketId !== null}
                            onClick={() => diagnose.start(ticket.id)}
                            title={ticket.status === 2 ? '已解决工单不能再次发起诊断' : '提交新的诊断任务'}
                            className="inline-flex items-center gap-1 rounded-md bg-blue-600 px-2.5 py-1.5 text-xs font-medium text-white hover:bg-blue-700 disabled:cursor-not-allowed disabled:opacity-50"
                          >
                            {diagnose.submittingTicketId === ticket.id ? (
                              <Loader2 className="h-3.5 w-3.5 animate-spin" />
                            ) : (
                              <Play className="h-3.5 w-3.5" />
                            )}
                            开始诊断
                          </button>
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>

            <div className="divide-y divide-slate-100 lg:hidden">
              {tickets.map((ticket) => (
                <article key={ticket.id} className="space-y-3 p-4">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-mono text-xs text-slate-500">#{ticket.id}</span>
                    <TicketStatusBadge status={ticket.status} />
                    <PriorityBadge priority={ticket.priority} />
                  </div>
                  <div>
                    <h3 className="break-words font-medium text-slate-900">{ticket.title}</h3>
                    <p className="mt-1 line-clamp-3 break-words text-sm text-slate-600">{ticket.description}</p>
                  </div>
                  <dl className="grid grid-cols-2 gap-x-3 gap-y-1 text-xs text-slate-500">
                    <div className="col-span-2">
                      <dt className="inline">服务：</dt>
                      <dd className="inline break-all font-mono text-slate-700">{ticket.service_name}</dd>
                    </div>
                    <div>
                      <dt className="inline">创建：</dt>
                      <dd className="inline">{formatDateTime(ticket.created_at)}</dd>
                    </div>
                    <div>
                      <dt className="inline">更新：</dt>
                      <dd className="inline">{formatDateTime(ticket.updated_at)}</dd>
                    </div>
                  </dl>
                  <div className="flex flex-wrap gap-2">
                    <button
                      type="button"
                      onClick={() => setDetailTicketId(ticket.id)}
                      className="inline-flex flex-1 items-center justify-center gap-1 rounded-md border border-slate-300 bg-white px-2.5 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-50"
                    >
                      <ListChecks className="h-3.5 w-3.5" />
                      详情 / 历史
                    </button>
                    <button
                      type="button"
                      disabled={ticket.status === 2 || diagnose.submittingTicketId !== null}
                      onClick={() => diagnose.start(ticket.id)}
                      className="inline-flex flex-1 items-center justify-center gap-1 rounded-md bg-blue-600 px-2.5 py-1.5 text-xs font-medium text-white hover:bg-blue-700 disabled:cursor-not-allowed disabled:opacity-50"
                    >
                      {diagnose.submittingTicketId === ticket.id ? (
                        <Loader2 className="h-3.5 w-3.5 animate-spin" />
                      ) : (
                        <Play className="h-3.5 w-3.5" />
                      )}
                      开始诊断
                    </button>
                  </div>
                </article>
              ))}
            </div>
          </>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-slate-200 bg-slate-50 px-4 py-3 text-xs text-slate-600">
          <button
            type="button"
            disabled={offset === 0 || loading}
            onClick={() => setOffset((value) => Math.max(0, value - PAGE_SIZE))}
            className="inline-flex items-center gap-1 rounded-md border border-slate-300 bg-white px-2.5 py-1.5 font-medium hover:bg-slate-50 disabled:cursor-not-allowed disabled:opacity-40"
          >
            <ArrowLeft className="h-3.5 w-3.5" />
            上一页
          </button>
          <span>每页 {PAGE_SIZE} 条 · 后端未提供总数，不展示虚构总计</span>
          <button
            type="button"
            disabled={tickets.length < PAGE_SIZE || loading}
            onClick={() => setOffset((value) => value + PAGE_SIZE)}
            className="inline-flex items-center gap-1 rounded-md border border-slate-300 bg-white px-2.5 py-1.5 font-medium hover:bg-slate-50 disabled:cursor-not-allowed disabled:opacity-40"
          >
            下一页
            <ArrowRight className="h-3.5 w-3.5" />
          </button>
        </div>
      </div>

      <TicketFormModal
        open={formOpen}
        onClose={() => setFormOpen(false)}
        onCreated={handleCreated}
        onViewTicket={(ticket) => setDetailTicketId(ticket.id)}
        onOpenWorkbench={(ticketId, jobId) => navigate(`/tickets/${ticketId}/jobs/${jobId}`)}
      />

      <TicketDetailDrawer
        ticketId={detailTicketId}
        onClose={() => setDetailTicketId(null)}
        onTicketUpdated={handleTicketChanged}
        onOpenWorkbench={(ticketId, jobId) => {
          setDetailTicketId(null)
          navigate(`/tickets/${ticketId}/jobs/${jobId}`)
        }}
      />
    </div>
  )
}

