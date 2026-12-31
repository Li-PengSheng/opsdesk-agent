import { useEffect, useState, type FormEvent } from 'react'
import { Eye, EyeOff, KeyRound, Link2, LogOut, ShieldCheck } from 'lucide-react'
import { useAuth } from '../context/AuthContext'
import { InlineAlert } from './ui'

export function AuthModal() {
  const { authOpen, closeAuth, connect, connecting, apiKey, userId, authNotice, disconnect, clearNotice } = useAuth()
  const [keyInput, setKeyInput] = useState('')
  const [showKey, setShowKey] = useState(false)

  useEffect(() => {
    if (authOpen) {
      setKeyInput('')
      setShowKey(false)
    }
  }, [authOpen])

  async function handleSubmit(event: FormEvent) {
    event.preventDefault()
    if (connecting) return
    await connect(keyInput)
  }

  if (!authOpen) return null

  return (
    <div className="fixed inset-0 z-50 flex justify-end">
      <div className="absolute inset-0 bg-slate-900/35" aria-hidden="true" onClick={closeAuth} />
      <aside
        role="dialog"
        aria-modal="true"
        aria-label="连接 API Key"
        className="relative flex h-full w-full max-w-md flex-col border-l border-slate-200 bg-white shadow-xl"
      >
        <div className="flex items-center justify-between border-b border-slate-200 px-5 py-4">
          <div className="flex items-center gap-2">
            <KeyRound className="h-5 w-5 text-blue-600" />
            <h2 className="text-base font-semibold text-slate-900">连接 API Key</h2>
          </div>
          <button
            type="button"
            onClick={closeAuth}
            className="rounded-md px-2 py-1 text-sm text-slate-500 hover:bg-slate-100 hover:text-slate-800"
          >
            关闭
          </button>
        </div>

        <div className="flex-1 space-y-5 overflow-y-auto px-5 py-5">
          {apiKey && userId !== null ? (
            <div className="rounded-lg border border-emerald-200 bg-emerald-50 p-4">
              <div className="flex items-center gap-2 text-sm font-medium text-emerald-800">
                <ShieldCheck className="h-4 w-4" />
                当前已连接
              </div>
              <p className="mt-2 text-sm text-emerald-900">
                当前用户 ID：<span className="font-mono font-semibold">#{userId}</span>
              </p>
              <button
                type="button"
                onClick={() => {
                  disconnect()
                  closeAuth()
                }}
                className="mt-3 inline-flex items-center gap-1.5 rounded-md border border-emerald-300 bg-white px-3 py-1.5 text-sm font-medium text-emerald-800 hover:bg-emerald-50"
              >
                <LogOut className="h-4 w-4" />
                主动断开连接
              </button>
            </div>
          ) : null}

          <form onSubmit={handleSubmit} className="space-y-4">
            <div>
              <label htmlFor="api-key-input" className="mb-1.5 block text-sm font-medium text-slate-700">
                API Key
              </label>
              <div className="relative">
                <input
                  id="api-key-input"
                  type={showKey ? 'text' : 'password'}
                  value={keyInput}
                  onChange={(event) => {
                    setKeyInput(event.target.value)
                    if (authNotice) clearNotice()
                  }}
                  autoComplete="off"
                  autoCapitalize="off"
                  spellCheck={false}
                  placeholder={apiKey ? '输入新的 API Key 以切换用户' : '输入本地测试用户的 API Key'}
                  className="w-full rounded-lg border border-slate-300 bg-white py-2 pl-3 pr-10 font-mono text-sm text-slate-800 shadow-sm outline-none placeholder:font-sans placeholder:text-slate-400 focus:border-blue-500 focus:ring-2 focus:ring-blue-500/20"
                />
                <button
                  type="button"
                  onClick={() => setShowKey((value) => !value)}
                  aria-label={showKey ? '隐藏 API Key' : '显示 API Key'}
                  className="absolute right-1.5 top-1/2 -translate-y-1/2 rounded-md p-1.5 text-slate-400 hover:bg-slate-100 hover:text-slate-700"
                >
                  {showKey ? <EyeOff className="h-4 w-4" /> : <Eye className="h-4 w-4" />}
                </button>
              </div>
            </div>

            {authNotice ? <InlineAlert tone="danger">{authNotice}</InlineAlert> : null}

            <button
              type="submit"
              disabled={connecting || !keyInput.trim()}
              className="inline-flex w-full items-center justify-center gap-2 rounded-lg bg-blue-600 px-4 py-2 text-sm font-medium text-white hover:bg-blue-700 disabled:cursor-not-allowed disabled:opacity-60"
            >
              <Link2 className="h-4 w-4" />
              {connecting ? '正在验证…' : apiKey ? '切换并验证' : '连接'}
            </button>
          </form>

          <div className="rounded-lg border border-slate-200 bg-slate-50 p-4 text-xs leading-relaxed text-slate-600">
            <p className="font-medium text-slate-700">安全说明</p>
            <ul className="mt-2 list-disc space-y-1 pl-4">
              <li>API Key 仅保存在当前页面运行内存中，不写入 localStorage、sessionStorage、Cookie、URL 或构建产物。</li>
              <li>刷新页面后需要重新输入密钥；已打开的工单或任务链接会保留在 URL 中，重新连接后自动恢复。</li>
              <li>连接通过 GET /api/v1/whoami 验证；断开、切换用户或认证失效会清空旧用户数据并取消轮询。</li>
              <li>本地测试密钥由 seed 命令写入后端环境变量，请勿在共享环境或截图里展示真实密钥。</li>
            </ul>
          </div>
        </div>
      </aside>
    </div>
  )
}
