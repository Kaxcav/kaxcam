/**
 * Mensagens trocadas entre a página do celular (main thread) e o worker de encoder.
 * Só tipos: pode ser importado pelos dois lados sem levar código de um para o outro.
 */

import type { Camera, Codec, PhoneStats, Settings } from '@/lib/protocol'
import type { SocketStatus } from '@/lib/socket'

export type ToWorker =
  /** Abre (ou reabre, depois de `replaced`) o socket `/ws/cam`. */
  | { type: 'connect'; url: string }
  /** Fluxo novo de quadros: o anterior é descartado. */
  | { type: 'stream'; readable: ReadableStream<VideoFrame> }
  /** Pausa: para de codificar e libera o encoder. */
  | { type: 'stop' }
  /** Reenviado a cada reconexão. */
  | { type: 'hello'; ua: string; cameras: Camera[] }
  | { type: 'caps'; caps: Record<string, unknown>; current: Record<string, unknown> }
  | { type: 'visible'; visible: boolean }
  | { type: 'battery'; level: number; charging: boolean }

export type CamConn = SocketStatus | 'replaced'

/** O que o encoder está produzindo agora, para a linha de status da página. */
export interface CamStreamInfo {
  codec: Codec | ''
  width: number
  height: number
  fps: number
  /** bps efetivo. */
  bitrate: number
}

export type ToMain =
  | { type: 'conn'; status: CamConn }
  | { type: 'settings'; settings: Settings }
  | { type: 'info'; info: CamStreamInfo }
  | { type: 'stats'; stats: PhoneStats }
  | { type: 'error'; message: string }
