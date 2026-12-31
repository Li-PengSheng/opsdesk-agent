import { useCallback, useEffect, useRef, useState } from 'react'
import { getErrorMessage, isCanceledError, isUncertainError, isUnauthorizedError, submitDiagnosis } from '../api/client'
import { newIdempotencyKey } from '../api/idempotency'
import type { Job } from '../types/api'
import { useAuth } from '../context/AuthContext'

export interface DiagnoseFailure {
  ticketId: number
  message: string
  idempotencyKey: string
  uncertain: boolean
}

interface Options {
  onSuccess: (ticketId: number, job: Job) => void
}

// One explicit diagnosis action generates one Idempotency-Key. Retrying an uncertain
// network/server outcome reuses it; a fresh user action always gets a new key.
export function useDiagnose({ onSuccess }: Options) {
  const { apiKey, handleUnauthorized } = useAuth()
  const [submittingTicketId, setSubmittingTicketId] = useState<number | null>(null)
  const [failure, setFailure] = useState<DiagnoseFailure | null>(null)
  const controllerRef = useRef<AbortController | null>(null)
  const inFlightRef = useRef(false)
  const aliveRef = useRef(true)
  const successRef = useRef(onSuccess)

  useEffect(() => {
    successRef.current = onSuccess
  }, [onSuccess])

  useEffect(() => {
    aliveRef.current = true
    return () => {
      aliveRef.current = false
      controllerRef.current?.abort()
      controllerRef.current = null
    }
  }, [])

  const run = useCallback(
    async (ticketId: number, idempotencyKey: string) => {
      if (!apiKey) {
        setFailure({
          ticketId,
          message: '尚未连接 API Key，请先连接后再提交诊断。',
          idempotencyKey,
          uncertain: false,
        })
        return
      }
      controllerRef.current?.abort()
      const controller = new AbortController()
      controllerRef.current = controller
      inFlightRef.current = true
      setSubmittingTicketId(ticketId)
      setFailure(null)
      try {
        const job = await submitDiagnosis(apiKey, ticketId, idempotencyKey, controller.signal)
        if (!aliveRef.current) return
        successRef.current(ticketId, job)
      } catch (error) {
        if (!aliveRef.current || isCanceledError(error)) return
        if (isUnauthorizedError(error)) {
          handleUnauthorized()
          return
        }
        setFailure({
          ticketId,
          message: getErrorMessage(error),
          idempotencyKey,
          uncertain: isUncertainError(error),
        })
      } finally {
        if (controllerRef.current === controller) {
          controllerRef.current = null
        }
        inFlightRef.current = false
        if (aliveRef.current) {
          setSubmittingTicketId(null)
        }
      }
    },
    [apiKey, handleUnauthorized],
  )

  const start = useCallback(
    (ticketId: number) => {
      // Synchronous guard closes the gap before React disables the button, so a
      // rapid double click cannot create two jobs with different idempotency keys.
      if (inFlightRef.current || submittingTicketId !== null) return
      void run(ticketId, newIdempotencyKey())
    },
    [run, submittingTicketId],
  )

  const retry = useCallback(() => {
    if (inFlightRef.current || !failure || submittingTicketId !== null) return
    const key = failure.uncertain ? failure.idempotencyKey : newIdempotencyKey()
    void run(failure.ticketId, key)
  }, [failure, run, submittingTicketId])

  const clearFailure = useCallback(() => setFailure(null), [])

  return { submittingTicketId, failure, start, retry, clearFailure }
}
