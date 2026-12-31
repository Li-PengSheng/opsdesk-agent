import { AlertTriangle, CheckCircle2, ClipboardList, FileText, HelpCircle, RotateCcw } from 'lucide-react'
import type { DiagnosisReport, Evidence, Job } from '../types/api'
import { cx, diagnosisStatusMeta, stringifyFactValue } from '../lib/format'
import { Badge, DiagnosisStatusBadge } from './StatusBadge'
import { EmptyState, InlineAlert, Spinner } from './ui'

export interface LocateNotice {
  tone: 'info' | 'warning' | 'danger'
  text: string
}

interface ReportPanelProps {
  report: DiagnosisReport | null
  loading: boolean
  error: string | null
  job: Job | null
  selectedEvidenceKey: string | null
  onEvidenceClick: (evidence: Evidence, index: number) => void
  locateNotice: LocateNotice | null
  onRefresh: () => void
  onCloseTicket?: () => void
}

function evidenceKey(evidence: Evidence, index: number): string {
  return `${evidence.step_no}:${evidence.fact_id ?? `detail:${index}`}`
}

export function ReportPanel({
  report,
  loading,
  error,
  job,
  selectedEvidenceKey,
  onEvidenceClick,
  locateNotice,
  onRefresh,
  onCloseTicket,
}: ReportPanelProps) {
  const status = job?.status

  return (
    <section className="flex min-w-0 flex-col rounded-xl border border-slate-200 bg-white shadow-sm xl:max-h-[calc(100vh-7.5rem)]">
      <div className="flex items-center justify-between gap-2 border-b border-slate-200 px-4 py-3">
        <div className="flex items-center gap-2">
          <FileText className="h-4 w-4 text-slate-400" />
          <h2 className="text-sm font-semibold text-slate-900">诊断报告与证据</h2>
        </div>
        {report ? (
          <button
            type="button"
            onClick={onRefresh}
            className="rounded-md border border-slate-200 px-2 py-1 text-xs text-slate-600 hover:bg-slate-50"
          >
            刷新
          </button>
        ) : null}
      </div>

      <div className="min-h-0 flex-1 overflow-y-auto p-4">
        {job === null ? (
          <div className="py-8 text-center">
            <Spinner label="等待任务信息…" />
          </div>
        ) : status === 0 || status === 1 ? (
          <div className="space-y-3">
            <EmptyState
              icon={<ClipboardList className="h-9 w-9" />}
              title="报告暂不可用"
              description={
                status === 0
                  ? '任务正在排队等待 Worker 认领，完成后这里会展示最终报告。'
                  : '任务正在执行，完成后这里会展示最终报告与证据。'
              }
            />
            <p className="text-center text-xs text-slate-500">
              页面会按有界轮询自动更新状态与时间线；右侧报告仅在任务成功后加载。
            </p>
          </div>
        ) : status === 3 ? (
          <div className="space-y-3">
            <EmptyState
              icon={<AlertTriangle className="h-9 w-9" />}
              title="诊断任务失败"
              description="失败任务不会生成诊断报告；请查看左侧安全错误信息以及中栏已完成的调查步骤。"
            />
            {job.error_message ? (
              <InlineAlert tone="danger" className="text-xs">
                安全错误信息：{job.error_message}
              </InlineAlert>
            ) : null}
          </div>
        ) : loading && !report ? (
          <div className="py-10 text-center">
            <Spinner label="正在加载诊断报告…" />
          </div>
        ) : error && !report ? (
          <InlineAlert tone="danger">
            <p>加载诊断报告失败：{error}</p>
            <button type="button" onClick={onRefresh} className="mt-2 inline-flex items-center gap-1 text-xs font-medium underline underline-offset-2">
              <RotateCcw className="h-3.5 w-3.5" />
              重新获取报告
            </button>
          </InlineAlert>
        ) : !report ? (
          <EmptyState icon={<FileText className="h-9 w-9" />} title="暂无报告内容" description="任务已成功，但未获取到报告数据。" />
        ) : (
          <ReportContent
            report={report}
            selectedEvidenceKey={selectedEvidenceKey}
            onEvidenceClick={onEvidenceClick}
            locateNotice={locateNotice}
            onCloseTicket={onCloseTicket}
            job={job}
          />
        )}
      </div>
    </section>
  )
}

function ReportContent({
  report,
  selectedEvidenceKey,
  onEvidenceClick,
  locateNotice,
  onCloseTicket,
  job,
}: {
  report: DiagnosisReport
  selectedEvidenceKey: string | null
  onEvidenceClick: (evidence: Evidence, index: number) => void
  locateNotice: LocateNotice | null
  onCloseTicket?: () => void
  job: Job
}) {
  const hasProtocol =
    report.report_version === 'v0.2' &&
    typeof report.diagnosis_status === 'string' &&
    typeof report.cause_code === 'string'
  const isLegacy = !hasProtocol
  const evidence = Array.isArray(report.evidence) ? report.evidence : []
  const actions = Array.isArray(report.recommended_actions) ? report.recommended_actions : []
  const statusMeta = report.diagnosis_status ? diagnosisStatusMeta[report.diagnosis_status] : undefined

  return (
    <div className="space-y-4 text-sm">
      {isLegacy ? (
        <InlineAlert tone="warning">
          <p className="font-medium">历史报告（旧协议）</p>
          <p className="mt-1 text-xs leading-relaxed">
            该报告缺少 v0.2 必需协议字段（report_version="v0.2"、diagnosis_status、cause_code 中至少一项缺失或不匹配）。
            后端按历史数据只读兼容，前端不会补造新协议状态、原因码或证据。
          </p>
        </InlineAlert>
      ) : null}

      <div className="flex flex-wrap items-center gap-2">
        {hasProtocol ? (
          <>
            <Badge className="bg-blue-50 text-blue-700 ring-blue-600/20">报告版本 {report.report_version}</Badge>
            <DiagnosisStatusBadge status={report.diagnosis_status} />
            <Badge className="bg-slate-100 text-slate-700 ring-slate-500/20">
              <span className="font-mono">{report.cause_code}</span>
            </Badge>
          </>
        ) : (
          <Badge className="bg-slate-200 text-slate-700 ring-slate-500/20">历史报告 · 旧协议</Badge>
        )}
      </div>

      {hasProtocol && statusMeta ? (
        <p
          className={cx(
            'rounded-lg border px-3 py-2 text-xs leading-relaxed',
            report.diagnosis_status === 'SUSPECTED'
              ? 'border-orange-200 bg-orange-50 text-orange-800'
              : 'border-slate-200 bg-slate-50 text-slate-600',
          )}
        >
          {statusMeta.note}
        </p>
      ) : null}

      {isLegacy ? (
        <dl className="grid gap-2 rounded-lg border border-slate-200 bg-slate-50 p-3 text-xs sm:grid-cols-2">
          <div>
            <dt className="text-slate-500">report_version</dt>
            <dd className="break-all font-mono text-slate-800">{report.report_version ?? '缺失'}</dd>
          </div>
          <div>
            <dt className="text-slate-500">diagnosis_status</dt>
            <dd className="break-all font-mono text-slate-800">{report.diagnosis_status ?? '缺失'}</dd>
          </div>
          <div>
            <dt className="text-slate-500">cause_code</dt>
            <dd className="break-all font-mono text-slate-800">{report.cause_code ?? '缺失'}</dd>
          </div>
          <div>
            <dt className="text-slate-500">needs_human_confirmation</dt>
            <dd className="break-all font-mono text-slate-800">
              {report.needs_human_confirmation === undefined ? '缺失' : String(report.needs_human_confirmation)}
            </dd>
          </div>
        </dl>
      ) : null}

      <div className="space-y-2">
        <h3 className="text-xs font-semibold uppercase tracking-wide text-slate-500">摘要</h3>
        <p className="whitespace-pre-wrap break-words rounded-lg border border-slate-200 bg-white p-3 leading-relaxed text-slate-800">
          {report.summary ?? '未提供 summary'}
        </p>
      </div>

      <div className="space-y-2">
        <h3 className="text-xs font-semibold uppercase tracking-wide text-slate-500">
          疑似根因 / 结论说明
        </h3>
        <div
          className={cx(
            'rounded-lg border p-3 leading-relaxed',
            report.diagnosis_status === 'SUSPECTED'
              ? 'border-orange-200 bg-orange-50/60 text-orange-900'
              : 'border-slate-200 bg-white text-slate-800',
          )}
        >
          <div className="flex items-start gap-2">
            {report.diagnosis_status === 'SUSPECTED' ? (
              <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-orange-600" />
            ) : hasProtocol ? (
              <CheckCircle2 className="mt-0.5 h-4 w-4 shrink-0 text-slate-400" />
            ) : (
              <HelpCircle className="mt-0.5 h-4 w-4 shrink-0 text-slate-400" />
            )}
            <p className="min-w-0 whitespace-pre-wrap break-words">
              {report.suspected_root_cause ?? '未提供 suspected_root_cause'}
            </p>
          </div>
        </div>
      </div>

      <div className="space-y-2">
        <div className="flex items-center justify-between gap-2">
          <h3 className="text-xs font-semibold uppercase tracking-wide text-slate-500">
            证据（{evidence.length}）
          </h3>
          <span className="text-[11px] text-slate-400">点击可定位中栏步骤与事实</span>
        </div>
        {locateNotice ? (
          <InlineAlert tone={locateNotice.tone} className="text-xs">
            {locateNotice.text}
          </InlineAlert>
        ) : null}
        {evidence.length === 0 ? (
          <p className="rounded-lg border border-dashed border-slate-300 p-3 text-xs text-slate-500">
            该报告未引用证据。INCONCLUSIVE 可以没有证据；其他状态应按后端规则引用有效事实。
          </p>
        ) : (
          <div className="space-y-2">
            {evidence.map((item, index) => {
              const key = evidenceKey(item, index)
              const selected = selectedEvidenceKey === key
              return (
                <button
                  key={key}
                  type="button"
                  onClick={() => onEvidenceClick(item, index)}
                  className={cx(
                    'w-full rounded-lg border p-3 text-left transition-colors',
                    selected
                      ? 'border-blue-400 bg-blue-50 ring-2 ring-blue-200'
                      : 'border-slate-200 bg-white hover:border-slate-300 hover:bg-slate-50',
                  )}
                >
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="rounded bg-slate-100 px-1.5 py-0.5 font-mono text-[11px] text-slate-600">
                      Step {item.step_no}
                    </span>
                    {item.fact_id ? (
                      <span className="rounded bg-blue-50 px-1.5 py-0.5 font-mono text-[11px] text-blue-700">
                        {item.fact_id}
                      </span>
                    ) : (
                      <span className="rounded bg-slate-100 px-1.5 py-0.5 text-[11px] text-slate-500">步骤级证据（无 fact_id）</span>
                    )}
                  </div>
                  {item.detail ? (
                    <p className="mt-2 break-words font-mono text-xs leading-relaxed text-slate-700">{item.detail}</p>
                  ) : null}
                  {item.fact ? (
                    <p className="mt-1 break-words text-xs text-slate-500">
                      {item.fact.service ?? '—'} · {item.fact.name} = {stringifyFactValue(item.fact.value)}
                      {item.fact.unit ?? ''} · 来源 {item.fact.source || '—'}
                    </p>
                  ) : null}
                </button>
              )
            })}
          </div>
        )}
      </div>

      <div className="space-y-2">
        <h3 className="text-xs font-semibold uppercase tracking-wide text-slate-500">建议措施</h3>
        {actions.length === 0 ? (
          <p className="text-xs text-slate-500">未提供 recommended_actions。</p>
        ) : (
          <ul className="list-disc space-y-1.5 pl-5 text-sm leading-relaxed text-slate-700">
            {actions.map((action, index) => (
              <li key={index} className="break-words">
                {action}
              </li>
            ))}
          </ul>
        )}
      </div>

      <div className="flex flex-wrap items-center gap-2 border-t border-slate-200 pt-3 text-xs text-slate-600">
        <span>needs_human_confirmation：</span>
        {report.needs_human_confirmation === true ? (
          <Badge className="bg-amber-50 text-amber-700 ring-amber-600/20">需要人工确认</Badge>
        ) : report.needs_human_confirmation === false ? (
          <Badge className="bg-slate-100 text-slate-600 ring-slate-500/20">false（仍需人工复核）</Badge>
        ) : (
          <Badge className="bg-slate-100 text-slate-500 ring-slate-400/20">缺失 / 历史字段</Badge>
        )}
      </div>

      {job.status === 2 && job.ticket_id ? (
        <div className="rounded-lg border border-slate-200 bg-slate-50 p-3 text-xs leading-relaxed text-slate-600">
          诊断成功不会自动关闭工单。{onCloseTicket ? '确认结论后可在左侧人工确认关闭工单。' : ''}
        </div>
      ) : null}
    </div>
  )
}
