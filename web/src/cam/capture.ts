/**
 * Captura na main thread da página do celular: `getUserMedia`, `MediaStreamTrackProcessor`,
 * capabilities e `applyConstraints`. O encoder e o socket ficam no worker.
 */

import type { Camera, Facing, Settings } from '@/lib/protocol'

export interface CaptureParams {
  camera: string
  facing: Facing
  width: number
  height: number
  fps: number
}

export type CapturePhase = 'idle' | 'starting' | 'running' | 'paused' | 'denied' | 'failed'

export interface CaptureState {
  phase: CapturePhase
  message: string
}

/** Campos de capabilities/settings que o painel controla e inspeciona (sensor + ISP). */
const CAPS_KEYS = [
  'width',
  'height',
  'frameRate',
  'zoom',
  'torch',
  'focusMode',
  'focusDistance',
  'exposureMode',
  'exposureTime',
  'exposureCompensation',
  'whiteBalanceMode',
  'colorTemperature',
  'iso',
  'sharpness',
  'contrast',
  'saturation',
  'brightness',
] as const

export function captureParams(settings: Settings): CaptureParams {
  return { camera: settings.camera, facing: settings.facing, width: settings.width, height: settings.height, fps: settings.fps }
}

export function sameCapture(a: CaptureParams, b: CaptureParams): boolean {
  return a.camera === b.camera && a.facing === b.facing && a.width === b.width && a.height === b.height && a.fps === b.fps
}

export function pickCaps(source: object): Record<string, unknown> {
  const record = source as Record<string, unknown>
  const picked: Record<string, unknown> = {}
  for (const key of CAPS_KEYS) {
    if (record[key] !== undefined) {
      picked[key] = record[key]
    }
  }
  return picked
}

interface BatteryManagerLike extends EventTarget {
  level: number
  charging: boolean
}

export interface BatterySource {
  level: number
  charging: boolean
}

/** Acompanha a bateria onde a API existe; devolve a função que desfaz. */
export function watchBattery(onChange: (battery: BatterySource) => void): () => void {
  const getBattery = (navigator as Navigator & { getBattery?: () => Promise<BatteryManagerLike> }).getBattery
  if (getBattery === undefined) {
    return () => undefined
  }
  let manager: BatteryManagerLike | null = null
  let active = true
  const emit = (): void => {
    if (manager !== null) {
      onChange({ level: manager.level, charging: manager.charging })
    }
  }
  // Sem a API ou sem permissão a promessa rejeita: a página segue com `battery: null`.
  getBattery
    .call(navigator)
    .then((battery) => {
      if (!active) {
        return
      }
      manager = battery
      battery.addEventListener('levelchange', emit)
      battery.addEventListener('chargingchange', emit)
      emit()
    })
    .catch(() => undefined)
  return () => {
    active = false
    manager?.removeEventListener('levelchange', emit)
    manager?.removeEventListener('chargingchange', emit)
  }
}

/** `label` só existe depois da permissão; o facing do Chrome vem em inglês mesmo com o sistema em outro idioma. */
export function facingFromLabel(label: string): string {
  if (/\b(back|rear)\b/i.test(label)) {
    return 'environment'
  }
  if (/\b(front|selfie)\b/i.test(label)) {
    return 'user'
  }
  return ''
}

async function listCameras(track: MediaStreamTrack): Promise<Camera[]> {
  const settings = track.getSettings()
  const devices = await navigator.mediaDevices.enumerateDevices()
  return devices
    .filter((device) => device.kind === 'videoinput')
    .map((device) => ({
      id: device.deviceId,
      label: device.label,
      // Só a câmera em uso informa o facing de verdade (`getSettings`); as outras vão pelo rótulo.
      facing: device.deviceId === settings.deviceId ? (settings.facingMode ?? facingFromLabel(device.label)) : facingFromLabel(device.label),
    }))
}

const sizeConstraints = (params: CaptureParams, lockMinFps: boolean): MediaTrackConstraints => ({
  width: { ideal: params.width },
  height: { ideal: params.height },
  frameRate: lockMinFps ? { min: params.fps, ideal: params.fps } : { ideal: params.fps },
})

function constraintsFor(params: CaptureParams, lockMinFps: boolean): MediaStreamConstraints {
  const video = params.camera === ''
    ? { ...sizeConstraints(params, lockMinFps), facingMode: { ideal: params.facing } }
    : { ...sizeConstraints(params, lockMinFps), deviceId: { exact: params.camera } }
  return { audio: false, video }
}

function withFacing(params: CaptureParams, lockMinFps: boolean): MediaStreamConstraints {
  return { audio: false, video: { ...sizeConstraints(params, lockMinFps), facingMode: { ideal: params.facing } } }
}

export function describeMediaError(error: unknown): CaptureState {
  const name = error instanceof DOMException ? error.name : ''
  const detail = error instanceof Error && error.message !== '' ? error.message : ''
  switch (name) {
    case 'NotAllowedError':
    case 'PermissionDeniedError':
      return { phase: 'denied', message: 'permita o uso da câmera; se bloqueou, libere pelo cadeado do navegador' }
    case 'NotFoundError':
    case 'DevicesNotFoundError':
      return { phase: 'failed', message: 'nenhuma câmera encontrada neste aparelho' }
    case 'NotReadableError':
    case 'TrackStartError':
      return { phase: 'failed', message: 'a câmera está em uso por outro aplicativo' }
    case 'OverconstrainedError':
    case 'ConstraintNotSatisfiedError':
      return { phase: 'failed', message: 'a câmera não entrega esta resolução' }
    default:
      return { phase: 'failed', message: detail === '' ? 'falha ao abrir a câmera' : detail }
  }
}

export interface CaptureHooks {
  onState(state: CaptureState): void
  /** Para o preview `<video>`. */
  onStream(stream: MediaStream): void
  /** Fluxo de quadros a transferir para o worker. */
  onFrames(readable: ReadableStream<VideoFrame>): void
  onCaps(caps: Record<string, unknown>, current: Record<string, unknown>): void
  onHello(ua: string, cameras: Camera[]): void
  /** O track acabou (outro app tomou a câmera, tela bloqueada). */
  onTrackEnded(): void
  onNotice(message: string): void
}

function stopTracks(stream: MediaStream): void {
  for (const track of stream.getTracks()) {
    track.stop()
  }
}

export class CaptureController {
  private readonly hooks: CaptureHooks
  private stream: MediaStream | null = null
  private track: MediaStreamTrack | null = null
  private onEnded: (() => void) | null = null
  private generation = 0

  constructor(hooks: CaptureHooks) {
    this.hooks = hooks
  }

  /** Para a captura anterior, pede a câmera e entrega os quadros. Cada chamada invalida a anterior. */
  async start(params: CaptureParams, trackPatch: Record<string, unknown>): Promise<void> {
    this.stop()
    const generation = ++this.generation
    this.hooks.onState({ phase: 'starting', message: '' })

    let stream: MediaStream | null = null
    try {
      // Tenta primeiro travar `min: fps` para o Camera2 do Android usar faixa fixa [30,30]/[60,60]
      // em vez de cair para [15,30] em ambiente escuro.
      stream = await navigator.mediaDevices.getUserMedia(constraintsFor(params, true))
    } catch (firstError) {
      if (generation !== this.generation) {
        return
      }
      const overconstrained =
        firstError instanceof DOMException &&
        (firstError.name === 'OverconstrainedError' || firstError.name === 'ConstraintNotSatisfiedError')
      if (!overconstrained) {
        this.hooks.onState(describeMediaError(firstError))
        return
      }
      // Se o sensor não entrega esse FPS fixo nessa resolução (ex: 4K60), relaxa para `ideal`.
      try {
        stream = await navigator.mediaDevices.getUserMedia(constraintsFor(params, false))
      } catch (relaxedError) {
        if (generation !== this.generation) {
          return
        }
        const staleCamera =
          relaxedError instanceof DOMException &&
          (relaxedError.name === 'OverconstrainedError' || relaxedError.name === 'ConstraintNotSatisfiedError') &&
          params.camera !== ''
        if (!staleCamera) {
          this.hooks.onState(describeMediaError(relaxedError))
          return
        }
        this.hooks.onNotice('a câmera salva não existe mais neste aparelho; usando a padrão')
        try {
          stream = await navigator.mediaDevices.getUserMedia(withFacing(params, false))
        } catch (fallbackError) {
          if (generation === this.generation) {
            this.hooks.onState(describeMediaError(fallbackError))
          }
          return
        }
      }
    }

    if (generation !== this.generation) {
      stopTracks(stream)
      return
    }
    const [track] = stream.getVideoTracks()
    if (track === undefined) {
      stopTracks(stream)
      this.hooks.onState({ phase: 'failed', message: 'a câmera não devolveu vídeo' })
      return
    }

    this.stream = stream
    this.track = track
    const onEnded = (): void => {
      if (this.track === track) {
        this.stop()
        this.hooks.onTrackEnded()
      }
    }
    track.addEventListener('ended', onEnded)
    this.onEnded = onEnded

    this.hooks.onStream(stream)
    this.hooks.onState({ phase: 'running', message: '' })

    const processor = new MediaStreamTrackProcessor({ track, maxBufferSize: 1 })
    this.hooks.onFrames(processor.readable)

    // Depois de cada (re)início: o patch de track em vigor e as capabilities do aparelho.
    await this.applyTrack(trackPatch)
    if (generation !== this.generation) {
      return
    }
    this.refreshCaps()

    try {
      const cameras = await listCameras(track)
      if (generation === this.generation) {
        this.hooks.onHello(navigator.userAgent, cameras)
      }
    } catch {
      this.hooks.onNotice('não foi possível listar as câmeras')
    }
  }

  stop(): void {
    this.generation++
    const track = this.track
    this.track = null
    if (track !== null && this.onEnded !== null) {
      track.removeEventListener('ended', this.onEnded)
    }
    this.onEnded = null
    if (this.stream !== null) {
      stopTracks(this.stream)
      this.stream = null
    }
  }

  /** `track.applyConstraints({advanced:[patch]})`; o que o aparelho não aceita vira aviso. */
  async applyTrack(patch: Record<string, unknown>): Promise<void> {
    const track = this.track
    if (track === null) {
      return
    }
    const advanced = Object.fromEntries(Object.entries(patch).filter(([, value]) => value !== null && value !== undefined))
    if (Object.keys(advanced).length === 0) {
      return
    }
    try {
      await track.applyConstraints({ advanced: [advanced as MediaTrackConstraintSet] })
    } catch (error) {
      const detail = error instanceof DOMException ? error.message : String(error)
      this.hooks.onNotice(`a câmera não aceitou: ${Object.keys(advanced).join(', ')} (${detail})`)
    }
  }

  /** Reenvia capabilities e settings atuais do track (depois de mudar zoom, lanterna...). */
  refreshCaps(): void {
    const track = this.track
    if (track !== null) {
      this.hooks.onCaps(pickCaps(track.getCapabilities()), pickCaps(track.getSettings()))
    }
  }
}
