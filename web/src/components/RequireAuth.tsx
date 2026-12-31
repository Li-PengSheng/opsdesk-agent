import type { ReactNode } from 'react'
import { KeyRound, ShieldAlert } from 'lucide-react'
import { useAuth } from '../context/AuthContext'
import { InlineAlert } from './ui'

export function RequireAuth({ children }: { children: ReactNode }) {
  const { apiKey, userId, openAuth, authNotice } = useAuth()
  if (apiKey && userId !== null) {
    return <>{children}</>
  }

  return (
    <div className="mx-auto max-w-xl rounded-xl border border-slate-200 bg-white p-6 shadow-sm sm:p-8">
      <div className="flex items-center gap-3">
        <span className="flex h-10 w-10 items-center justify-center rounded-lg bg-blue-50 text-blue-600">
          <KeyRound className="h-5 w-5" />
        </span>
        <div>
          <h1 className="text-lg font-semibold text-slate-900">连接 API Key 后继续</h1>
          <p className="text-sm text-slate-500">使用现有 X-API-Key 认证，不提供额外账号或密码登录。</p>
        </div>
      </div>

      <div className="mt-5 space-y-3 text-sm leading-relaxed text-slate-600">
        <p>
          请输入本地 seed 生成的测试用户 API Key。连接会通过 <code className="font-mono text-xs">GET /api/v1/whoami</code>{' '}
          验证身份，密钥只保存在当前页面内存中。
        </p>
        <p>如果当前页面带有工单或任务 ID，重新连接后会自动从真实 API 恢复数据；刷新页面也需要重新输入密钥。</p>
      </div>

      {authNotice ? (
        <InlineAlert tone={authNotice.includes('失效') ? 'warning' : 'danger'} className="mt-4">
          <span className="inline-flex items-center gap-1.5">
            <ShieldAlert className="h-4 w-4" />
            {authNotice}
          </span>
        </InlineAlert>
      ) : null}

      <button
        type="button"
        onClick={openAuth}
        className="mt-5 inline-flex items-center gap-2 rounded-lg bg-blue-600 px-4 py-2 text-sm font-medium text-white hover:bg-blue-700"
      >
        <KeyRound className="h-4 w-4" />
        输入 API Key 并连接
      </button>
    </div>
  )
}
