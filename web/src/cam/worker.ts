/**
 * Worker da página do celular: dono do WebSocket `/ws/cam` e do `VideoEncoder`.
 *
 * Laço: `reader.read()` → frame. Sem socket aberto → `frame.close()`. Se `encodeQueueSize > 2` ou
 * `bufferedAmount > bitrate/8*0.25` → `dropped++`, `frame.close()`. Senão `encode(frame, {keyFrame})`.
 * O descarte é sempre ANTES de codificar: como o transporte é confiável, nenhum frame codificado se
 * perde e a cadeia de referência nunca quebra.
 */

import {
  CAM_HEADER_BYTES,
  CAM_KEYFRAME_FLAG,
  type Battery,
  type Camera,
  type CamToServer,
  type PhoneStats,
  type ServerToCam,
  type Settings,
} from '@/lib/protocol'
import { ReconnectingSocket } from '@/lib/socket'
import { annexBLength, parseAvcC, writeAnnexB, type AvcC } from './avcc'
import { pickEncoder, sameParams, type EncoderCandidate, type EncoderParams } from './encoder-ladder'
import type { CamStreamInfo, ToMain, ToWorker } from './bridge'

const KEYFRAME_INTERVAL_MS = 2000
const STATS_INTERVAL_MS = 1000
const MAX_ENCODE_QUEUE = 2
/** Descarta antes de codificar quando o socket já segura 250 ms de vídeo no bitrate atual. */
const BUFFERED_HEADROOM_SECONDS = 0.25
/** Depois de um erro do encoder, espera antes de tentar de novo. */
const ENCODER_RETRY_MS = 1000
const NO_BYTES = new Uint8Array(0)

interface WorkerPort {
  postMessage(message: ToMain): void
  onmessage: ((event: MessageEvent<ToWorker>) => void) | null
}

const port = globalThis as unknown as WorkerPort
const now = (): number => performance.timeOrigin + performance.now()
const even = (n: number): number => Math.max(0, n - (n % 2))

class CamWorker {
  private socket: ReconnectingSocket | null = null

  private settings: Settings | null = null
  /** Reenviados a cada reconexão. */
  private hello: { ua: string; cameras: Camera[] } | null = null
  private caps: { caps: Record<string, unknown>; current: Record<string, unknown> } | null = null
  private visible = true
  private battery: Battery | null = null

  private encoder: VideoEncoder | null = null
  private active: EncoderCandidate | null = null
  /** `avcC` do encoder atual; só importa quando o formato é `avc`. */
  private avcC: AvcC | null = null
  private readonly rejected = new Set<string>()
  private retryAt = 0
  private forceKey = true
  private lastKeyAt = Number.NEGATIVE_INFINITY
  /** `captureMs` por `timestamp` do frame, do `encode` até sair o chunk. */
  private readonly captureAt = new Map<number, number>()

  private reader: ReadableStreamDefaultReader<VideoFrame> | null = null
  private generation = 0

  private windowStart = now()
  private framesRead = 0
  private framesEncoded = 0
  private bytesSent = 0
  private dropped = 0

  /** Buffers reusados a cada chunk: `WebSocket.send` copia os bytes na hora. */
  private scratch = new Uint8Array(64 * 1024)
  private outgoing = new ArrayBuffer(64 * 1024)

  constructor() {
    setInterval(() => this.reportStats(), STATS_INTERVAL_MS)
  }

  handle(message: ToWorker): void {
    switch (message.type) {
      case 'connect':
        this.connect(message.url)
        break
      case 'stream':
        this.setStream(message.readable)
        break
      case 'stop':
        this.cancelReader()
        this.closeEncoder()
        break
      case 'hello':
        this.hello = { ua: message.ua, cameras: message.cameras }
        this.sendJson({ t: 'hello', ...this.hello })
        break
      case 'caps':
        this.caps = { caps: message.caps, current: message.current }
        this.sendJson({ t: 'caps', ...this.caps })
        break
      case 'visible':
        this.visible = message.visible
        break
      case 'battery':
        this.battery = { level: message.level, charging: message.charging }
        break
    }
  }

  private post(message: ToMain): void {
    port.postMessage(message)
  }

  private sendJson(message: CamToServer): void {
    this.socket?.send(JSON.stringify(message))
  }

  private connect(url: string): void {
    this.socket?.close()
    const socket = new ReconnectingSocket(url)
    this.socket = socket
    socket.onstatus = (status) => this.post({ type: 'conn', status })
    socket.onopen = () => this.onOpen()
    socket.onmessage = (event) => this.onServerMessage(event.data)
    // O `connecting` do construtor saiu antes de haver handler.
    this.post({ type: 'conn', status: socket.status })
  }

  /** Ao abrir (ou reabrir): `hello`, `config` e keyframe no próximo frame. */
  private onOpen(): void {
    if (this.hello !== null) {
      this.sendJson({ t: 'hello', ...this.hello })
    }
    if (this.active !== null) {
      this.sendConfig(this.active)
    }
    if (this.caps !== null) {
      this.sendJson({ t: 'caps', ...this.caps })
    }
    this.forceKey = true
  }

  private onServerMessage(data: unknown): void {
    if (typeof data !== 'string') {
      return
    }
    let message: ServerToCam
    try {
      message = JSON.parse(data) as ServerToCam
    } catch {
      return
    }
    if (typeof message !== 'object' || message === null) {
      return
    }
    switch (message.t) {
      case 'settings':
        // bitrate/codec mudaram: o próximo frame reconfigura (ensureEncoder compara os parâmetros).
        this.settings = message.settings
        this.post({ type: 'settings', settings: message.settings })
        break
      case 'key':
        this.forceKey = true
        break
      case 'ping':
        this.sendJson({ t: 'pong', ts: message.ts, now: now() })
        break
      case 'replaced':
        this.becomeReplaced()
        break
    }
  }

  /** Outro aparelho assumiu: não reconecta sozinho; a main thread decide (botão "retomar"). */
  private becomeReplaced(): void {
    this.cancelReader()
    this.closeEncoder()
    this.socket?.close()
    this.post({ type: 'conn', status: 'replaced' })
  }

  private setStream(readable: ReadableStream<VideoFrame>): void {
    this.cancelReader()
    // Fonte nova: começa com um keyframe limpo.
    this.forceKey = true
    void this.pump(readable, ++this.generation)
  }

  private cancelReader(): void {
    this.generation++
    const reader = this.reader
    this.reader = null
    if (reader !== null) {
      void reader.cancel().catch(() => undefined)
    }
  }

  private async pump(readable: ReadableStream<VideoFrame>, generation: number): Promise<void> {
    const reader = readable.getReader()
    this.reader = reader
    try {
      for (;;) {
        const { done, value } = await reader.read()
        if (done || generation !== this.generation) {
          value?.close()
          return
        }
        this.framesRead++
        await this.handleFrame(value, generation)
      }
    } catch (error) {
      if (generation === this.generation && error instanceof Error && error.name !== 'AbortError') {
        this.post({ type: 'error', message: `captura: ${error.message}` })
      }
    } finally {
      if (this.reader === reader) {
        this.reader = null
      }
      reader.releaseLock()
    }
  }

  private async handleFrame(frame: VideoFrame, generation: number): Promise<void> {
    try {
      const socket = this.socket
      if (socket === null || socket.status !== 'open') {
        return
      }
      if (this.underPressure()) {
        this.dropped++
        return
      }
      if (now() < this.retryAt) {
        return
      }
      // Pode esperar `isConfigSupported`: nesse tempo o processador segura o fluxo e descarta na origem.
      const encoder = await this.ensureEncoder(frame)
      if (encoder === null || generation !== this.generation || socket.status !== 'open') {
        return
      }

      // Keyframe: primeiro frame após configurar, após `key`, após reconectar e a cada 2 s.
      const key = this.forceKey || now() - this.lastKeyAt >= KEYFRAME_INTERVAL_MS
      this.captureAt.set(frame.timestamp, now())
      try {
        encoder.encode(frame, { keyFrame: key })
      } catch (error) {
        this.onEncoderError(error as DOMException)
        return
      }
      if (key) {
        this.forceKey = false
        this.lastKeyAt = now()
      }
    } finally {
      frame.close()
    }
  }

  private underPressure(): boolean {
    const encoder = this.encoder
    if (encoder !== null && encoder.encodeQueueSize > MAX_ENCODE_QUEUE) {
      return true
    }
    const active = this.active
    return active !== null && (this.socket?.bufferedAmount ?? 0) > (active.bitrate / 8) * BUFFERED_HEADROOM_SECONDS
  }

  /** Garante um encoder configurado para as dimensões do frame; `null` se nenhum codec serve. */
  private async ensureEncoder(frame: VideoFrame): Promise<VideoEncoder | null> {
    const width = even(frame.displayWidth)
    const height = even(frame.displayHeight)
    if (width < 2 || height < 2) {
      return null
    }
    const params: EncoderParams = {
      codec: this.settings?.codec ?? 'auto',
      width,
      height,
      fps: this.settings?.fps ?? 30,
      bitrate: this.settings?.bitrate ?? 0,
    }

    const current = this.encoder
    if (current !== null && this.active !== null && current.state === 'configured' && sameParams(this.active.params, params)) {
      return current
    }

    const candidate = await pickEncoder(params, this.rejected)
    if (candidate === null) {
      // A escada toda falhou: recomeça do zero depois de uma pausa.
      this.rejected.clear()
      this.retryAt = now() + ENCODER_RETRY_MS
      this.closeEncoder()
      this.post({ type: 'error', message: 'nenhum codec de vídeo disponível neste navegador' })
      return null
    }

    const encoder = current !== null && current.state !== 'closed'
      ? current
      : new VideoEncoder({
          output: (chunk, metadata) => this.onChunk(chunk, metadata),
          error: (error) => this.onEncoderError(error),
        })
    encoder.configure(candidate.config)
    this.encoder = encoder
    this.active = candidate
    this.avcC = null
    this.forceKey = true
    this.sendConfig(candidate)
    const info: CamStreamInfo = { codec: candidate.codec, width, height, fps: params.fps, bitrate: candidate.bitrate }
    this.post({ type: 'info', info })
    return encoder
  }

  private sendConfig(candidate: EncoderCandidate): void {
    const { width, height, fps } = candidate.params
    // Depois desta mensagem o próximo binário é keyframe, e o daemon descarta deltas até lá.
    this.sendJson({ t: 'config', codec: candidate.codec, w: width, h: height, fps, bitrate: candidate.bitrate })
  }

  private closeEncoder(): void {
    this.captureAt.clear()
    const encoder = this.encoder
    this.encoder = null
    this.active = null
    if (encoder !== null && encoder.state !== 'closed') {
      encoder.close()
    }
  }

  private onEncoderError(error: DOMException): void {
    // Essa candidata falhou em tempo de execução: a escada segue pela próxima.
    if (this.active !== null) {
      this.rejected.add(this.active.key)
    }
    this.retryAt = now() + ENCODER_RETRY_MS
    this.closeEncoder()
    this.post({ type: 'error', message: `encoder: ${error.message}` })
  }

  private onChunk(chunk: EncodedVideoChunk, metadata: EncodedVideoChunkMetadata | undefined): void {
    const active = this.active
    if (this.socket === null || active === null || this.socket.status !== 'open') {
      // Sem socket o chunk se perde; ao reabrir, `config` + keyframe recomeçam o GOP.
      return
    }
    if (active.avcFormat === 'avc' && this.avcC === null) {
      // O `avcC` chega com o primeiro chunk depois de configurar.
      const description = metadata?.decoderConfig?.description
      if (description !== undefined) {
        this.avcC = parseAvcC(description)
      }
    }

    const key = chunk.type === 'key'
    const captured = this.captureAt.get(chunk.timestamp)
    this.captureAt.delete(chunk.timestamp)

    const avcC = active.avcFormat === 'avc' ? this.avcC : null
    if (avcC === null) {
      const out = this.outputBytes(CAM_HEADER_BYTES + chunk.byteLength)
      chunk.copyTo(out.subarray(CAM_HEADER_BYTES))
      this.flush(out, key, captured ?? now())
      return
    }

    const data = this.scratchBytes(chunk.byteLength)
    chunk.copyTo(data)
    const length = annexBLength(data, avcC.lengthSize)
    if (length === null) {
      // AVCC que não fecha: segue cru e o daemon pede `key` quando não conseguir decodificar.
      const out = this.outputBytes(CAM_HEADER_BYTES + chunk.byteLength)
      out.set(data, CAM_HEADER_BYTES)
      this.flush(out, key, captured ?? now())
      return
    }
    // Em keyframe, SPS e PPS na frente: no formato `avc` eles só existem no `avcC`.
    const sets = key ? avcC.parameterSets : NO_BYTES
    const out = this.outputBytes(CAM_HEADER_BYTES + sets.length + length)
    out.set(sets, CAM_HEADER_BYTES)
    writeAnnexB(out, CAM_HEADER_BYTES + sets.length, data, avcC.lengthSize)
    this.flush(out, key, captured ?? now())
  }

  /** Cabeçalho de 9 bytes (`flags`, `captureMs` big-endian) e envio. */
  private flush(out: Uint8Array<ArrayBuffer>, key: boolean, captureMs: number): void {
    const view = new DataView(out.buffer, out.byteOffset, out.byteLength)
    view.setUint8(0, key ? CAM_KEYFRAME_FLAG : 0)
    view.setFloat64(1, captureMs, false)
    this.socket?.send(out)
    this.framesEncoded++
    this.bytesSent += out.byteLength
  }

  private outputBytes(size: number): Uint8Array<ArrayBuffer> {
    if (this.outgoing.byteLength < size) {
      this.outgoing = new ArrayBuffer(size)
    }
    return new Uint8Array(this.outgoing, 0, size)
  }

  private scratchBytes(size: number): Uint8Array<ArrayBuffer> {
    if (this.scratch.byteLength < size) {
      this.scratch = new Uint8Array(size)
    }
    return this.scratch.subarray(0, size)
  }

  private reportStats(): void {
    const timestamp = now()
    const seconds = Math.max((timestamp - this.windowStart) / 1000, 1e-3)
    const stats: PhoneStats = {
      capFps: this.framesRead / seconds,
      encFps: this.framesEncoded / seconds,
      dropped: this.dropped,
      kbps: (this.bytesSent * 8) / 1000 / seconds,
      queue: this.encoder?.encodeQueueSize ?? 0,
      buffered: this.socket?.bufferedAmount ?? 0,
      visible: this.visible,
      battery: this.battery,
    }
    this.windowStart = timestamp
    this.framesRead = 0
    this.framesEncoded = 0
    this.bytesSent = 0
    this.sendJson({ t: 'stats', ...stats })
    this.post({ type: 'stats', stats })
  }
}

const worker = new CamWorker()
port.onmessage = (event: MessageEvent<ToWorker>) => worker.handle(event.data)
