import { computed, shallowRef } from 'vue'
import { ApiError } from '../api/client'
import { t, type MessageKey } from './index'

export class LocalizedError extends Error {
  constructor(readonly explain: () => string) {
    super()
  }
}

export function errorDetail(reason: unknown): string {
  if (reason instanceof LocalizedError) return reason.explain()
  if (reason instanceof Error) return reason.message
  return typeof reason === 'string' ? reason : ''
}

export function errorMessage(key: MessageKey, reason: unknown): string {
  const details = reason instanceof ApiError ? `${reason.code}: ${reason.message}` : errorDetail(reason)
  return details ? `${t(key)} ${details}` : t(key)
}

// Keep the original error so a language change also updates an open alert.
export function useRequestError(key: MessageKey) {
  const reason = shallowRef<unknown>(null)
  return computed({
    get: () => reason.value === null ? null : errorMessage(key, reason.value),
    set: (value: unknown) => { reason.value = value },
  })
}
