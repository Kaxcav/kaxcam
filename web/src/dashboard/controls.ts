/**
 * Ajustes finos dos controles: patch com debounce e valor otimista que acompanha o dedo até o
 * daemon confirmar.
 */

import { useCallback, useEffect, useRef, useState } from 'react'

import type { CtlCommand, StateMsg } from '@/lib/protocol'

export const DEBOUNCE_MS = 150

export type Send = (command: CtlCommand) => boolean

export interface TabProps {
  state: StateMsg
  send: Send
  /** Número do último erro do daemon, para os controles descartarem rascunhos recusados. */
  resetKey: number
}

/** Acumula o último comando e envio 150 ms depois da última mudança; no desmonte, envia o que ficou. */
export function useDebouncedSend(send: Send, delay = DEBOUNCE_MS): readonly [(command: CtlCommand) => void, () => void] {
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const pending = useRef<CtlCommand | null>(null)

  const flush = useCallback((): void => {
    if (timer.current !== null) {
      clearTimeout(timer.current)
      timer.current = null
    }
    const command = pending.current
    pending.current = null
    if (command !== null) {
      send(command)
    }
  }, [send])

  const schedule = useCallback(
    (command: CtlCommand): void => {
      pending.current = command
      if (timer.current !== null) {
        clearTimeout(timer.current)
      }
      timer.current = setTimeout(flush, delay)
    },
    [flush, delay],
  )

  useEffect(() => flush, [flush])

  return [schedule, flush] as const
}

/**
 * Valor mostrado num controle: o que o usuário acabou de escolher (`draft`) até o daemon ecoar o
 * mesmo valor; depois volta a ser o do servidor. `resetKey` (número do último erro) descarta o
 * rascunho quando o daemon recusa.
 *
 * O descarte é derivado durante o render (não em efeito): é estado que depende de props.
 */
export function useDraft<T>(server: T, resetKey: number): readonly [T, (draft: T | null) => void] {
  const [state, setState] = useState(() => ({ draft: null as T | null, seen: server, seenKey: resetKey }))

  let current = state
  if (!Object.is(state.seen, server) || state.seenKey !== resetKey) {
    const rejected = state.seenKey !== resetKey
    const echoed = state.draft !== null && Object.is(server, state.draft)
    current = { draft: rejected || echoed ? null : state.draft, seen: server, seenKey: resetKey }
    setState(current)
  }

  const setDraft = useCallback((draft: T | null): void => {
    setState((previous) => ({ ...previous, draft }))
  }, [])

  return [current.draft === null ? server : current.draft, setDraft] as const
}

/** Valor vindo de um controle só entra no patch se estiver na lista permitida pelo contrato. */
export function pick<T extends string>(value: string, allowed: ReadonlyArray<T>): T | null {
  return (allowed as ReadonlyArray<string>).includes(value) ? (value as T) : null
}

/** Faixa numérica de uma capability (`zoom`, `exposureCompensation`...); `null` se não vier. */
export interface CapabilityRange {
  min: number
  max: number
  step: number
}

export function asRange(value: unknown): CapabilityRange | null {
  if (typeof value !== 'object' || value === null) {
    return null
  }
  const range = value as Record<string, unknown>
  const { min, max } = range
  if (typeof min !== 'number' || typeof max !== 'number' || !Number.isFinite(min) || !Number.isFinite(max) || max <= min) {
    return null
  }
  const step = range.step
  return { min, max, step: typeof step === 'number' && step > 0 && step <= max - min ? step : (max - min) / 100 }
}

/** `settings.track[chave]` como número; `fallback` quando ainda não foi definido. */
export function trackNumber(track: Record<string, unknown>, key: string, fallback: number): number {
  const value = track[key]
  return typeof value === 'number' && Number.isFinite(value) ? value : fallback
}

export function trackString(track: Record<string, unknown>, key: string): string {
  const value = track[key]
  return typeof value === 'string' ? value : ''
}
