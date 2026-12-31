import { Link, NavLink, Outlet } from 'react-router-dom'
import { Activity, KeyRound, UserRound } from 'lucide-react'
import { useAuth } from '../context/AuthContext'
import { AuthModal } from './AuthModal'
import { cx } from '../lib/format'

export function Layout() {
  const { apiKey, userId, openAuth } = useAuth()

  return (
    <div className="flex min-h-screen flex-col">
      <header className="sticky top-0 z-30 border-b border-slate-200 bg-white/95 backdrop-blur-sm">
        <div className="mx-auto flex h-14 max-w-[1600px] items-center justify-between gap-4 px-4 sm:px-6">
          <div className="flex min-w-0 items-center gap-6">
            <Link to="/tickets" className="flex items-center gap-2 text-slate-900">
              <span className="flex h-7 w-7 items-center justify-center rounded-md bg-blue-600 text-white">
                <Activity className="h-4 w-4" />
              </span>
              <span className="text-sm font-semibold tracking-tight sm:text-base">OpsDesk</span>
              <span className="hidden text-xs text-slate-500 sm:inline">运维诊断控制台</span>
            </Link>
            <nav className="flex items-center gap-1">
              <NavLink
                to="/tickets"
                className={({ isActive }) =>
                  cx(
                    'rounded-md px-3 py-1.5 text-sm font-medium transition-colors',
                    isActive ? 'bg-slate-100 text-slate-900' : 'text-slate-600 hover:bg-slate-50 hover:text-slate-900',
                  )
                }
              >
                工单中心
              </NavLink>
            </nav>
          </div>

          <button
            type="button"
            onClick={openAuth}
            className="inline-flex min-w-0 items-center gap-2 rounded-lg border border-slate-200 bg-white px-2.5 py-1.5 text-xs text-slate-700 shadow-sm hover:bg-slate-50 sm:px-3 sm:text-sm"
          >
            {apiKey && userId !== null ? (
              <>
                <span className="h-2 w-2 shrink-0 rounded-full bg-emerald-500" aria-hidden="true" />
                <UserRound className="hidden h-4 w-4 text-slate-400 sm:block" />
                <span className="truncate">
                  用户 <span className="font-mono">#{userId}</span>
                </span>
              </>
            ) : (
              <>
                <span className="h-2 w-2 shrink-0 rounded-full bg-slate-300" aria-hidden="true" />
                <KeyRound className="h-4 w-4 text-slate-400" />
                <span>连接 API Key</span>
              </>
            )}
          </button>
        </div>
      </header>

      <main className="mx-auto w-full max-w-[1600px] flex-1 px-4 py-5 sm:px-6">
        <Outlet />
      </main>

      <footer className="border-t border-slate-200 bg-white px-4 py-3 text-center text-xs text-slate-500 sm:px-6">
        OpsDesk 本地诊断工作台 · 观测数据来自后端 fixture / scenario 合成数据，诊断结果需人工复核
      </footer>
      <AuthModal />
    </div>
  )
}
