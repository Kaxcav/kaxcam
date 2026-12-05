/**
 * Canal do painel com o daemon: `/ws/ctl`. O daemon manda `state` na conexão, a cada 500 ms e a
 * cada mudança; o painel manda `set`, `open` e `key`. Erros do servidor viram evento para o toast.
 */

import { useEffect, useMemo, useSyncExternalStore } from 'react'

import type { CtlCommand, CtlErrorMsg, StateMsg } from '@/lib/protocol'
import { ReconnectingSocket, type SocketStatus } from '@/lib/socket'

export interface CtlSnapshot {
  status: SocketStatus
  state: StateMsg | null
  /** `id` muda a cada erro, para o toast disparar mesmo quando a mensagem se repete. */
  error: { id: number; message: string } | null
}

export class CtlStore {
  private readonly url: string
  private socket: ReconnectingSocket | null = null
  private readonly listeners = new Set<() => void>()
  private snapshot: CtlSnapshot = { status: 'connecting', state: null, error: null }
  private errorId = 0

  constructor(url: string) {
    this.url = url
  }

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener)
    return () => {
      this.listeners.delete(listener)
    }
  }

  getSnapshot = (): CtlSnapshot => this.snapshot

  start(): void {
    if (this.socket !== null) {
      return
    }
    const socket = new ReconnectingSocket(this.url)
    this.socket = socket
    socket.onstatus = (status) => this.set({ status })
    socket.onmessage = (event) => this.onMessage(event.data)
  }

  stop(): void {
    this.socket?.close()
    this.socket = null
  }

  /** Devolve `false` se o socket estiver fechado (nada é enfileirado). */
  send(command: CtlCommand): boolean {
    return this.socket?.send(JSON.stringify(command)) ?? false
  }

  private onMessage(data: unknown): void {
    if (typeof data !== 'string') {
      return
    }
    let message: StateMsg | CtlErrorMsg
    try {
      message = JSON.parse(data) as StateMsg | CtlErrorMsg
    } catch {
      return
    }
    if (typeof message !== 'object' || message === null) {
      return
    }
    if (message.t === 'state') {
      this.set({ state: message })
    } else if (message.t === 'error') {
      this.errorId += 1
      this.set({ error: { id: this.errorId, message: message.message } })
    }
  }

  private set(patch: Partial<CtlSnapshot>): void {
    this.snapshot = { ...this.snapshot, ...patch }
    for (const listener of this.listeners) {
      listener()
    }
  }
}

const stores = new Map<string, CtlStore>()

/** Uma loja por URL: o React StrictMode monta e desmonta, e o socket não pode duplicar. */
function getStore(url: string): CtlStore {
  let store = stores.get(url)
  if (store === undefined) {
    store = new CtlStore(url)
    stores.set(url, store)
  }
  return store
}

export function useCtl(url: string): readonly [CtlSnapshot, CtlStore] {
  const store = useMemo(() => getStore(url), [url])
  useEffect(() => {
    store.start()
    return () => store.stop()
  }, [store])
  const snapshot = useSyncExternalStore(store.subscribe, store.getSnapshot, store.getSnapshot)
  return [snapshot, store] as const
}
