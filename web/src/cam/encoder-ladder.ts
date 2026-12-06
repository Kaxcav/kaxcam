/**
 * Escada de configuração do `VideoEncoder`: a primeira candidata que `isConfigSupported` aceitar.
 *
 * Para cada codec na ordem (`auto` = h264, vp9, vp8; codec fixo = só ele), tenta
 * `prefer-hardware` e depois `no-preference`.
 */

import type { Codec, CodecSetting } from '@/lib/protocol'

export interface EncoderParams {
  codec: CodecSetting
  /** Dimensões codificadas, já arredondadas para par. */
  width: number
  height: number
  fps: number
  /** bps; 0 = automático (0,13 bit por pixel). */
  bitrate: number
}

export interface EncoderCandidate {
  config: VideoEncoderConfig
  /** O que vai no `config` para o daemon. */
  codec: Codec
  /** `avc` quando o encoder só entrega AVCC; o chunk é convertido antes de enviar. */
  avcFormat: 'annexb' | 'avc'
  bitrate: number
  params: EncoderParams
  /** Identidade da candidata, para não repetir a que falhou em tempo de execução. */
  key: string
}

const H264_PROFILES = ['6400', '4d00', '42e0'] // High, Main, Baseline
const HARDWARE: readonly HardwareAcceleration[] = ['prefer-hardware', 'no-preference']
const AVC_FORMATS: readonly AvcBitstreamFormat[] = ['annexb', 'avc']

const VP9_PROFILES = [
  { id: 'vp09.00.40.08', maxPixels: 1920 * 1080, maxFps: 30 }, // ≤ 1080p30
  { id: 'vp09.00.41.08', maxPixels: 1920 * 1080, maxFps: 60 }, // ≤ 1080p60
  { id: 'vp09.00.50.08', maxPixels: Number.POSITIVE_INFINITY, maxFps: Number.POSITIVE_INFINITY }, // acima
]

const AUTO_BITRATE_MIN = 2_000_000
const AUTO_BITRATE_MAX = 40_000_000

/** Nível H.264 (em hex) pela resolução e pela taxa de quadros. */
export function h264Level(width: number, height: number, fps: number): string {
  const pixels = width * height
  if (pixels <= 1280 * 720 && fps <= 30) {
    return '1f'
  }
  if (pixels <= 1920 * 1080 && fps <= 30) {
    return '28'
  }
  if (pixels <= 1920 * 1080 && fps <= 60) {
    return '2a'
  }
  if (pixels <= 2560 * 1440 && fps <= 30) {
    return '32'
  }
  if (pixels <= 3840 * 2160 && fps <= 30) {
    return '33'
  }
  return '34'
}

/** Bitrate automático: 0,18 bpp, limitado a 2–40 Mbps (1080p30 dá 11,2 Mbps; 1440p30 dá 19,9 Mbps; 4K30 dá 40 Mbps). */
export function autoBitrate(width: number, height: number, fps: number): number {
  const raw = Math.round(width * height * fps * 0.18)
  return Math.min(AUTO_BITRATE_MAX, Math.max(AUTO_BITRATE_MIN, raw))
}

export function effectiveBitrate(params: EncoderParams): number {
  return params.bitrate > 0 ? params.bitrate : autoBitrate(params.width, params.height, params.fps)
}

/** Da lista `vp09.00.40.08 / 41 / 50`, a primeira que cobre o pedido e as seguintes como reserva. */
export function vp9Profiles(width: number, height: number, fps: number): string[] {
  const pixels = width * height
  const first = VP9_PROFILES.findIndex((tier) => pixels <= tier.maxPixels && fps <= tier.maxFps)
  return VP9_PROFILES.slice(first).map((tier) => tier.id)
}

export function sameParams(a: EncoderParams, b: EncoderParams): boolean {
  return a.codec === b.codec && a.width === b.width && a.height === b.height && a.fps === b.fps && a.bitrate === b.bitrate
}

/** Candidatas na ordem de preferência. */
export function encoderCandidates(params: EncoderParams): EncoderCandidate[] {
  const bitrate = effectiveBitrate(params)
  const common = { width: params.width, height: params.height, bitrate, framerate: params.fps, latencyMode: 'realtime' } as const
  const candidates: EncoderCandidate[] = []

  const push = (
    codec: string,
    family: Codec,
    hardwareAcceleration: HardwareAcceleration,
    tag: string,
    extra: Partial<VideoEncoderConfig> = {},
  ): void => {
    candidates.push({
      config: { ...common, ...extra, codec, hardwareAcceleration },
      codec: family,
      avcFormat: extra.avc?.format === 'avc' ? 'avc' : 'annexb',
      bitrate,
      params,
      key: `${tag}|${hardwareAcceleration}`,
    })
  }

  const families: readonly Codec[] = params.codec === 'auto' ? ['h264', 'vp9', 'vp8'] : [params.codec]
  for (const family of families) {
    for (const hardwareAcceleration of HARDWARE) {
      if (family === 'h264') {
        const level = h264Level(params.width, params.height, params.fps)
        for (const profile of H264_PROFILES) {
          for (const format of AVC_FORMATS) {
            push(`avc1.${profile}${level}`, 'h264', hardwareAcceleration, `${profile}${level}|${format}`, { avc: { format } })
          }
        }
      } else if (family === 'vp9') {
        for (const id of vp9Profiles(params.width, params.height, params.fps)) {
          push(id, 'vp9', hardwareAcceleration, id)
        }
      } else {
        push('vp8', 'vp8', hardwareAcceleration, 'vp8')
      }
    }
  }
  return candidates
}

/** Primeira candidata que o `VideoEncoder` aceita, pulando as já rejeitadas; `null` se nenhuma. */
export async function pickEncoder(params: EncoderParams, rejected: ReadonlySet<string>): Promise<EncoderCandidate | null> {
  for (const candidate of encoderCandidates(params)) {
    if (rejected.has(candidate.key)) {
      continue
    }
    try {
      const { supported } = await VideoEncoder.isConfigSupported(candidate.config)
      if (supported) {
        return candidate
      }
    } catch {
      continue
    }
  }
  return null
}
