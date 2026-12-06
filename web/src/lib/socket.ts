/**
 * WebSocket com reconexão: 250 → 500 → 1000 → 2000 ms, zerando assim que abre.
 * Roda na janela (painel) e em worker (a página do celular mantém o socket no worker).
 */

const BACKOFF_MS = [250, 500, 1000, 2000]

export type SocketStatus = 'connecting' | 'open' | 'closed'

export type OutgoingData = Parameters<WebSocket['send']>[0]

export class ReconnectingSocket {
  onopen: (() => void) | null = null
  onmessage: ((event: MessageEvent) => void) | null = null
  onstatus: ((status: SocketStatus) => void) | null = null

  private readonly url: string
  private ws: WebSocket | null = null
  private attempt = 0
  private timer: ReturnType<typeof setTimeout> | null = null
  private stopped = false
  private current: SocketStatus = 'connecting'

  constructor(url: string) {
    this.url = url
    this.connect()
  }

  get status(): SocketStatus {
    return this.current
  }

  /** Bytes já entregues ao socket e ainda não enviados: é a pressão de rede que o encoder sente. */
  get bufferedAmount(): number {
    return this.ws?.bufferedAmount ?? 0
  }

  /** Envia se o socket estiver aberto; devolve `false` caso contrário (nada é enfileirado). */
  send(data: OutgoingData): boolean {
    if (this.ws === null || this.ws.readyState !== WebSocket.OPEN) {
      return false
    }
    this.ws.send(data)
    return true
  }

  /** Fecha de vez: não reconecta. Dados já enfileirados saem antes do quadro de fechamento. */
  close(): void {
    this.stopped = true
    if (this.timer !== null) {
      clearTimeout(this.timer)
      this.timer = null
    }
    this.ws?.close()
    this.ws = null
    this.setStatus('closed')
  }

  private connect(): void {
    this.setStatus('connecting')
    const ws = new WebSocket(this.url)
    this.ws = ws

    ws.onopen = () => {
      this.attempt = 0
      this.setStatus('open')
      this.onopen?.()
    }
    ws.onmessage = (event) => this.onmessage?.(event)
    ws.onclose = () => {
      if (this.ws !== ws || this.stopped) {
        return
      }
      this.ws = null
      this.scheduleReconnect()
    }
  }

  private scheduleReconnect(): void {
    const delay = BACKOFF_MS[Math.min(this.attempt, BACKOFF_MS.length - 1)]
    this.attempt += 1
    this.timer = setTimeout(() => {
      this.timer = null
      if (!this.stopped) {
        this.connect()
      }
    }, delay)
  }

  private setStatus(status: SocketStatus): void {
    this.current = status
    this.onstatus?.(status)
  }
}

function roomPrefix(): string {
  const match = /^(\/r\/[0-9a-f]{24})(?:\/|$)/.exec(location.pathname)
  return match === null ? '' : match[1]
}

/** `${wss|ws}://${host}${roomPrefix}${path}`, com `?k=` quando há token (acesso por Wi-Fi ou sala na nuvem). */
export function socketUrl(path: string, token = ''): string {
  const scheme = location.protocol === 'https:' ? 'wss' : 'ws'
  const query = token === '' ? '' : `?k=${encodeURIComponent(token)}`
  return `${scheme}://${location.host}${roomPrefix()}${path}${query}`
}

/** Resolve quando o socket abrir; rejeita se ele for fechado antes disso. */
export function opened(socket: ReconnectingSocket): Promise<void> {
  if (socket.status === 'open') {
    return Promise.resolve()
  }
  if (socket.status === 'closed') {
    return Promise.reject(new Error('socket fechado'))
  }
  return new Promise((resolve, reject) => {
    const { onopen, onstatus } = socket
    const restore = () => {
      socket.onopen = onopen
      socket.onstatus = onstatus
    }
    socket.onopen = () => {
      restore()
      onopen?.()
      resolve()
    }
    socket.onstatus = (status) => {
      onstatus?.(status)
      if (status === 'closed') {
        restore()
        reject(new Error('socket fechado'))
      }
    }
  })
}
