import { useEffect, useRef, useState } from 'react'
import { FilePlus2, Loader2, Play, RotateCcw } from 'lucide-react'
import { createTicket, getErrorMessage, isCanceledError, isUncertainError, isUnauthorizedError, submitDiagnosis } from '../api/client'
import { newIdempotencyKey } from '../api/idempotency'
import { useAuth } from '../context/AuthContext'
import type { Ticket } from '../types/api'
import { Field, InlineAlert, Modal } from './ui'

interface TicketTemplate {
  id: string
  name: string
  note: string
  service_name: string
  title: string
  description: string
  priority: number
}

// Templates only fill user-submittable ticket fields. They intentionally contain no
// expected root cause, required facts, scenario answers or scoring hints.
const templates: TicketTemplate[] = [
  {
    id: 'gateway',
    name: 'gateway-api 网关错误',
    note: '适用于 gateway-api 网关故障演示；Worker 需处于对应观测模式。',
    service_name: 'gateway-api',
    title: 'gateway-api 504 错误升高',
    description: 'gateway-api 最近 15 分钟大量 504，请求延迟明显升高，请排查上游依赖与数据库连接情况。',
    priority: 1,
  },
  {
    id: 'inference',
    name: 'inference-worker GPU 与队列',
    note: '适用于 inference-worker 故障演示；Worker 需处于对应观测模式。',
    service_name: 'inference-worker',
    title: 'inference-worker GPU 显存与队列异常',
    description: '推理服务请求排队等待时间变长，GPU 显存占用率持续升高，请排查显存压力与任务队列。',
    priority: 1,
  },
  {
    id: 'local-test',
    name: 'local-test 服务异常排查',
    note: '适用于 local-test 轻量演示；Worker 默认 fixture 模式可识别该服务。',
    service_name: 'local-test',
    title: 'local-test 服务异常排查',
    description: '本地测试服务出现响应变慢与错误率波动，请检查服务指标并确认是否存在异常。',
    priority: 2,
  },
  {
    id: 'case-001',
    name: 'case-001 gateway-api 场景工单',
    note: '仅当 Worker 以 OBSERVATION_MODE=scenario、SCENARIO_ID=case-001 启动时适用；前端无法探测 Worker 实际部署模式，请先确认。',
    service_name: 'gateway-api',
    title: '订单接口错误升高',
    description: '订单接口最近十分钟大量 504',
    priority: 1,
  },
]

interface FormState {
  title: string
  service_name: string
  priority: string
  description: string
}

const emptyForm: FormState = {
  title: '',
  service_name: '',
  priority: '2',
  description: '',
}

interface FormErrors {
  title?: string
  service_name?: string
  priority?: string
  description?: string
}

function runeLength(value: string): number {
  return Array.from(value).length
}

function validateForm(form: FormState): { errors: FormErrors; normalized?: { title: string; service_name: string; priority: number; description: string } } {
  const title = form.title.trim()
  const serviceName = form.service_name.trim()
  const description = form.description.trim()
  const priority = Number(form.priority)
  const errors: FormErrors = {}
  if (!title || runeLength(title) > 200) errors.title = '标题不能为空，且不超过 200 个字符'
  if (!serviceName || runeLength(serviceName) > 64) errors.service_name = '服务名称不能为空，且不超过 64 个字符'
  if (!description || runeLength(description) > 10000) errors.description = '故障描述不能为空，且不超过 10000 个字符'
  if (![1, 2, 3].includes(priority)) errors.priority = '优先级只能为 1（高）、2（中）或 3（低）'
  if (Object.keys(errors).length > 0) return { errors }
  return { errors, normalized: { title, service_name: serviceName, description, priority } }
}

interface TicketFormModalProps {
  open: boolean
  onClose: () => void
  onCreated: (ticket: Ticket) => void
  onViewTicket: (ticket: Ticket) => void
  onOpenWorkbench: (ticketId: number, jobId: number) => void
}

interface DiagnoseFailureState {
  message: string
  idempotencyKey: string
  uncertain: boolean
}

export function TicketFormModal({ open, onClose, onCreated, onViewTicket, onOpenWorkbench }: TicketFormModalProps) {
  const { apiKey, handleUnauthorized } = useAuth()
  const [form, setForm] = useState<FormState>(emptyForm)
  const [errors, setErrors] = useState<FormErrors>({})
  const [selectedTemplate, setSelectedTemplate] = useState<string | null>(null)
  const [action, setAction] = useState<'create' | 'diagnose' | null>(null)
  const [createdTicket, setCreatedTicket] = useState<Ticket | null>(null)
  const [submitError, setSubmitError] = useState<string | null>(null)
  const [createUncertain, setCreateUncertain] = useState(false)
  const [diagnoseFailure, setDiagnoseFailure] = useState<DiagnoseFailureState | null>(null)
  const controllerRef = useRef<AbortController | null>(null)
  const busyRef = useRef(false)
  const aliveRef = useRef(true)

  useEffect(() => {
    aliveRef.current = true
    return () => {
      aliveRef.current = false
      controllerRef.current?.abort()
    }
  }, [])

  useEffect(() => {
    if (!open) return
    setForm(emptyForm)
    setErrors({})
    setSelectedTemplate(null)
    setAction(null)
    setCreatedTicket(null)
    setSubmitError(null)
    setCreateUncertain(false)
    setDiagnoseFailure(null)
    busyRef.current = false
  }, [open])

  const busy = action !== null

  async function handleCreate(withDiagnose: boolean) {
    if (busyRef.current || busy || !apiKey) return
    const { errors: nextErrors, normalized } = validateForm(form)
    setErrors(nextErrors)
    if (!normalized) return

    setSubmitError(null)
    setCreateUncertain(false)
    busyRef.current = true
    setAction('create')
    const controller = new AbortController()
    controllerRef.current = controller

    try {
      // Creating a ticket and submitting diagnosis are separate requests. Never recreate
      // the ticket after a successful creation even if diagnosis submission fails.
      const ticket = await createTicket(apiKey, normalized, controller.signal)
      if (!aliveRef.current) return
      setCreatedTicket(ticket)
      onCreated(ticket)

      if (!withDiagnose) {
        onClose()
        return
      }

      const idempotencyKey = newIdempotencyKey()
      setAction('diagnose')
      try {
        const job = await submitDiagnosis(apiKey, ticket.id, idempotencyKey, controller.signal)
        if (!aliveRef.current) return
        onOpenWorkbench(ticket.id, job.id)
        onClose()
      } catch (error) {
        if (!aliveRef.current || isCanceledError(error)) return
        if (isUnauthorizedError(error)) {
          handleUnauthorized()
          onClose()
          return
        }
        setDiagnoseFailure({
          message: getErrorMessage(error),
          idempotencyKey,
          uncertain: isUncertainError(error),
        })
      }
    } catch (error) {
      if (!aliveRef.current || isCanceledError(error)) return
      if (isUnauthorizedError(error)) {
        handleUnauthorized()
        onClose()
        return
      }
      setSubmitError(getErrorMessage(error))
      setCreateUncertain(isUncertainError(error))
    } finally {
      if (controllerRef.current === controller) controllerRef.current = null
      busyRef.current = false
      if (aliveRef.current) setAction(null)
    }
  }

  async function retryDiagnosis() {
    if (!createdTicket || !apiKey || busyRef.current || busy) return
    // Reuse the original Idempotency-Key only for an uncertain network/server outcome;
    // a clear rejection can be retried as a fresh explicit submission.
    const key = diagnoseFailure?.uncertain ? diagnoseFailure.idempotencyKey : newIdempotencyKey()
    busyRef.current = true
    setAction('diagnose')
    setDiagnoseFailure(null)
    setSubmitError(null)
    const controller = new AbortController()
    controllerRef.current = controller
    try {
      const job = await submitDiagnosis(apiKey, createdTicket.id, key, controller.signal)
      if (!aliveRef.current) return
      onOpenWorkbench(createdTicket.id, job.id)
      onClose()
    } catch (error) {
      if (!aliveRef.current || isCanceledError(error)) return
      if (isUnauthorizedError(error)) {
        handleUnauthorized()
        onClose()
        return
      }
      setDiagnoseFailure({
        message: getErrorMessage(error),
        idempotencyKey: key,
        uncertain: isUncertainError(error),
      })
    } finally {
      if (controllerRef.current === controller) controllerRef.current = null
      busyRef.current = false
      if (aliveRef.current) setAction(null)
    }
  }

  const footer = createdTicket ? (
    <>
      <button
        type="button"
        disabled={busy}
        onClick={() => {
          const ticket = createdTicket
          onClose()
          onViewTicket(ticket)
        }}
        className="rounded-md border border-slate-300 bg-white px-3 py-1.5 text-sm font-medium text-slate-700 hover:bg-slate-50 disabled:opacity-50"
      >
        查看已创建工单
      </button>
      {diagnoseFailure ? (
        <button
          type="button"
          disabled={busy}
          onClick={() => void retryDiagnosis()}
          className="inline-flex items-center gap-1.5 rounded-md bg-blue-600 px-3 py-1.5 text-sm font-medium text-white hover:bg-blue-700 disabled:cursor-not-allowed disabled:opacity-60"
        >
          {busy ? <Loader2 className="h-4 w-4 animate-spin" /> : <RotateCcw className="h-4 w-4" />}
          重试诊断
        </button>
      ) : null}
    </>
  ) : (
    <>
      <button
        type="button"
        disabled={busy}
        onClick={onClose}
        className="rounded-md border border-slate-300 bg-white px-3 py-1.5 text-sm font-medium text-slate-700 hover:bg-slate-50 disabled:opacity-50"
      >
        取消
      </button>
      <button
        type="button"
        disabled={busy}
        onClick={() => void handleCreate(false)}
        className="inline-flex items-center gap-1.5 rounded-md border border-blue-200 bg-white px-3 py-1.5 text-sm font-medium text-blue-700 hover:bg-blue-50 disabled:cursor-not-allowed disabled:opacity-60"
      >
        {action === 'create' ? <Loader2 className="h-4 w-4 animate-spin" /> : <FilePlus2 className="h-4 w-4" />}
        仅创建
      </button>
      <button
        type="button"
        disabled={busy}
        onClick={() => void handleCreate(true)}
        className="inline-flex items-center gap-1.5 rounded-md bg-blue-600 px-3 py-1.5 text-sm font-medium text-white hover:bg-blue-700 disabled:cursor-not-allowed disabled:opacity-60"
      >
        {action !== null ? <Loader2 className="h-4 w-4 animate-spin" /> : <Play className="h-4 w-4" />}
        创建并诊断
      </button>
    </>
  )

  return (
    <Modal
      open={open}
      title="新建工单"
      subtitle="表单只在点击提交后发送请求；创建与诊断是两个独立请求。"
      onClose={onClose}
      preventClose={busy}
      size="xl"
      footer={footer}
    >
      {createdTicket ? (
        <div className="space-y-4">
          <InlineAlert tone="success">
            工单已创建：<span className="font-mono font-semibold">#{createdTicket.id}</span>「{createdTicket.title}」。
            它已保存在后端，不会因后续诊断提交失败而重复创建。
          </InlineAlert>
          {diagnoseFailure ? (
            <InlineAlert tone="danger">
              <p className="font-medium">诊断提交失败</p>
              <p className="mt-1 break-words">{diagnoseFailure.message}</p>
              <p className="mt-1 text-xs">
                {diagnoseFailure.uncertain
                  ? '网络超时或服务端错误导致结果不确定；重试时会复用同一个 Idempotency-Key，避免重复创建任务。'
                  : '本次请求被明确拒绝；再次点击“重试诊断”会作为新的诊断意图生成新的 Idempotency-Key。'}
              </p>
            </InlineAlert>
          ) : (
            <p className="text-sm text-slate-600">正在提交诊断任务，请稍候…</p>
          )}
        </div>
      ) : (
        <div className="space-y-5">
          <section>
            <div className="mb-2 flex items-center justify-between gap-2">
              <h3 className="text-sm font-medium text-slate-700">可编辑模板</h3>
              <span className="text-xs text-slate-500">模板只填写表单，不会自动提交</span>
            </div>
            <div className="grid gap-2 sm:grid-cols-2">
              {templates.map((template) => (
                <button
                  key={template.id}
                  type="button"
                  disabled={busy}
                  onClick={() => {
                    setSelectedTemplate(template.id)
                    setForm({
                      title: template.title,
                      service_name: template.service_name,
                      priority: String(template.priority),
                      description: template.description,
                    })
                    setErrors({})
                  }}
                  className={
                    selectedTemplate === template.id
                      ? 'rounded-lg border border-blue-400 bg-blue-50 px-3 py-2 text-left text-sm text-blue-900 ring-1 ring-blue-200'
                      : 'rounded-lg border border-slate-200 bg-white px-3 py-2 text-left text-sm text-slate-700 hover:border-slate-300 hover:bg-slate-50'
                  }
                >
                  <span className="block font-medium">{template.name}</span>
                  <span className="mt-0.5 block text-xs leading-relaxed text-slate-500">{template.note}</span>
                </button>
              ))}
            </div>
            <p className="mt-2 text-xs leading-relaxed text-slate-500">
              模板只包含可提交的工单字段；Worker 当前观测模式与场景由后端启动配置决定，前端无法探测，请先确认 Worker 启动参数。
              {selectedTemplate
                ? ` 当前模板适用说明：${templates.find((item) => item.id === selectedTemplate)?.note ?? ''}`
                : ''}
            </p>
          </section>

          <form
            className="space-y-4"
            onSubmit={(event) => {
              event.preventDefault()
              void handleCreate(false)
            }}
          >
            <Field label="标题" htmlFor="ticket-title" error={errors.title} hint={`${runeLength(form.title.trim())} / 200 字符`}>
              <input
                id="ticket-title"
                value={form.title}
                onChange={(event) => setForm((current) => ({ ...current, title: event.target.value }))}
                disabled={busy}
                maxLength={250}
                className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-800 shadow-sm outline-none focus:border-blue-500 focus:ring-2 focus:ring-blue-500/20 disabled:bg-slate-50"
                placeholder="简要描述故障现象"
              />
            </Field>

            <div className="grid gap-4 sm:grid-cols-2">
              <Field label="服务名称" htmlFor="ticket-service" error={errors.service_name} hint="例如 gateway-api、inference-worker、local-test">
                <input
                  id="ticket-service"
                  value={form.service_name}
                  onChange={(event) => setForm((current) => ({ ...current, service_name: event.target.value }))}
                  disabled={busy}
                  maxLength={100}
                  className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 font-mono text-sm text-slate-800 shadow-sm outline-none focus:border-blue-500 focus:ring-2 focus:ring-blue-500/20 disabled:bg-slate-50"
                  placeholder="service_name"
                />
              </Field>
              <Field label="优先级" htmlFor="ticket-priority" error={errors.priority}>
                <select
                  id="ticket-priority"
                  value={form.priority}
                  onChange={(event) => setForm((current) => ({ ...current, priority: event.target.value }))}
                  disabled={busy}
                  className="w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm text-slate-800 shadow-sm outline-none focus:border-blue-500 focus:ring-2 focus:ring-blue-500/20 disabled:bg-slate-50"
                >
                  <option value="1">1 · 高</option>
                  <option value="2">2 · 中（默认）</option>
                  <option value="3">3 · 低</option>
                </select>
              </Field>
            </div>

            <Field
              label="故障描述"
              htmlFor="ticket-description"
              error={errors.description}
              hint={`${runeLength(form.description.trim())} / 10000 字符；内容将被视为不可信文本，不会作为指令执行`}
            >
              <textarea
                id="ticket-description"
                value={form.description}
                onChange={(event) => setForm((current) => ({ ...current, description: event.target.value }))}
                disabled={busy}
                rows={5}
                className="w-full resize-y rounded-lg border border-slate-300 bg-white px-3 py-2 text-sm leading-relaxed text-slate-800 shadow-sm outline-none focus:border-blue-500 focus:ring-2 focus:ring-blue-500/20 disabled:bg-slate-50"
                placeholder="描述故障时间段、现象与已知影响范围"
              />
            </Field>

            {submitError ? (
              <InlineAlert tone={createUncertain ? 'warning' : 'danger'}>
                <p className="break-words">{submitError}</p>
                {createUncertain ? (
                  <p className="mt-1 text-xs">
                    工单创建请求的网络结果不确定，后端未提供创建幂等协议。请先关闭并刷新工单列表，确认是否已创建，避免重复提交。
                  </p>
                ) : null}
              </InlineAlert>
            ) : null}
          </form>
        </div>
      )}
    </Modal>
  )
}
