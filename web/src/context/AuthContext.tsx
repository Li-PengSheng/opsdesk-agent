import { createContext, useCallback, useContext, useMemo, useState, type ReactNode } from 'react'
import { getErrorMessage, whoami } from '../api/client'

interface AuthContextValue {
  apiKey: string | null
  userId: number | null
  connecting: boolean
  authNotice: string | null
  authOpen: boolean
  openAuth: () => void
  closeAuth: () => void
  connect: (key: string) => Promise<boolean>
  disconnect: (notice?: string) => void
  handleUnauthorized: () => void
  clearNotice: () => void
}

const AuthContext = createContext<AuthContextValue | null>(null)

export function AuthProvider({ children }: { children: ReactNode }) {
  // Security boundary: the API key lives only in this React state (current page memory).
  // It is never written to storage, cookies, URLs, env vars, build output, or console logs.
  const [apiKey, setApiKey] = useState<string | null>(null)
  const [userId, setUserId] = useState<number | null>(null)
  const [connecting, setConnecting] = useState(false)
  const [authNotice, setAuthNotice] = useState<string | null>(null)
  const [authOpen, setAuthOpen] = useState(false)

  const connect = useCallback(async (rawKey: string): Promise<boolean> => {
    const key = rawKey.trim()
    if (!key) {
      setAuthNotice('请输入 API Key')
      return false
    }
    setConnecting(true)
    setAuthNotice(null)
    try {
      const result = await whoami(key)
      // Only after whoami succeeds do we adopt the key; changing userId also remounts
      // page components so old-user data and polling cannot leak across identities.
      setApiKey(key)
      setUserId(result.user_id)
      setAuthNotice(null)
      setAuthOpen(false)
      return true
    } catch (error) {
      setAuthNotice(getErrorMessage(error))
      return false
    } finally {
      setConnecting(false)
    }
  }, [])

  const disconnect = useCallback((notice?: string) => {
    setApiKey(null)
    setUserId(null)
    setConnecting(false)
    setAuthNotice(notice ?? null)
  }, [])

  const handleUnauthorized = useCallback(() => {
    setApiKey(null)
    setUserId(null)
    setConnecting(false)
    setAuthNotice('认证已失效，请重新输入 API Key 连接')
  }, [])

  const value = useMemo<AuthContextValue>(
    () => ({
      apiKey,
      userId,
      connecting,
      authNotice,
      authOpen,
      openAuth: () => setAuthOpen(true),
      closeAuth: () => setAuthOpen(false),
      connect,
      disconnect,
      handleUnauthorized,
      clearNotice: () => setAuthNotice(null),
    }),
    [apiKey, userId, connecting, authNotice, authOpen, connect, disconnect, handleUnauthorized],
  )

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>
}

export function useAuth(): AuthContextValue {
  const context = useContext(AuthContext)
  if (!context) {
    throw new Error('useAuth must be used within AuthProvider')
  }
  return context
}
