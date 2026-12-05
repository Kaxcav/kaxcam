// Espelha internal/hub (T08). Os nomes de campo são contrato congelado: mudar aqui exige mudar no Go.

export type Codec = 'h264' | 'vp9' | 'vp8'
export type CodecSetting = 'auto' | Codec
export type Facing = 'environment' | 'user'
export type Fit = 'cover' | 'contain'
export type Rotation = 0 | 90 | 180 | 270
export type ColorRange = 'auto' | 'full' | 'limited'
export type OutputStateName = 'none' | 'live' | 'hold' | 'standby'

export interface Settings {
  camera: string
  facing: Facing
  width: number
  height: number
  fps: number
  /** bps; 0 = automático (0,13 bit por pixel) */
  bitrate: number
  codec: CodecSetting
  fit: Fit
  rotate: Rotation
  mirror: boolean
  range: ColorRange
  outWidth: number
  outHeight: number
  outFps: number
  autoOpen: boolean
  /** Controles de track (zoom, torch, foco...); só em memória no daemon. */
  track: Record<string, unknown>
}

export interface Camera {
  id: string
  label: string
  facing: string
}

export interface Battery {
  level: number
  charging: boolean
}

export interface PhoneStats {
  capFps: number
  encFps: number
  dropped: number
  kbps: number
  queue: number
  buffered: number
  visible: boolean
  battery: Battery | null
}

export interface PhoneState {
  connected: boolean
  via: string
  remote: string
  ua: string
  cameras: Camera[]
  caps: Record<string, unknown>
  current: Record<string, unknown>
  /** `{}` enquanto o celular não mandou a primeira estatística. */
  stats: Partial<PhoneStats> | null
}

export interface PipelineStats {
  codec: string
  inW: number
  inH: number
  fpsIn: number
  fpsOut: number
  decodeMs: number
  e2eMs: number
  backlog: number
  resyncs: number
  restarts: number
}

export interface OutputState {
  device: string
  label: string
  w: number
  h: number
  fps: number
  state: OutputStateName
  error: string
}

export interface AdbDevice {
  serial: string
  model: string
  state: string
  reversed: boolean
}

export interface AdbState {
  found: boolean
  devices: AdbDevice[]
}

export interface Urls {
  usb: string
  lan: string[]
}

/** `{"t":"state", ...}` do `/ws/ctl`. */
export interface StateMsg {
  t: 'state'
  version: string
  settings: Settings
  phone: PhoneState
  pipeline: PipelineStats
  output: OutputState
  adb: AdbState
  urls: Urls
}

export type CtlCommand =
  | { t: 'set'; patch?: Partial<Settings>; track?: Record<string, unknown> }
  | { t: 'open'; serial: string }
  | { t: 'key' }

/** `{"t":"error","message":...}` do `/ws/ctl`. */
export interface CtlErrorMsg {
  t: 'error'
  message: string
}

// ---- /ws/cam (celular → daemon) ----

/** Binário por frame: `flags:u8` (bit 0 = keyframe) · `captureMs:f64 BE` · payload. */
export const CAM_HEADER_BYTES = 9
export const CAM_KEYFRAME_FLAG = 0x01

export type CamToServer =
  | { t: 'hello'; ua: string; cameras: Camera[] }
  | { t: 'config'; codec: Codec; w: number; h: number; fps: number; bitrate: number }
  | { t: 'caps'; caps: Record<string, unknown>; current: Record<string, unknown> }
  | ({ t: 'stats' } & PhoneStats)
  | { t: 'pong'; ts: number; now: number }

export type ServerToCam =
  | { t: 'settings'; settings: Settings }
  | { t: 'key' }
  | { t: 'ping'; ts: number }
  | { t: 'replaced' }

/** Os mesmos padrões de `config.DefaultSettings`: a página começa por eles até chegar o `settings` do daemon. */
export function defaultSettings(): Settings {
  return {
    camera: '',
    facing: 'environment',
    width: 1920,
    height: 1080,
    fps: 30,
    bitrate: 0,
    codec: 'auto',
    fit: 'cover',
    rotate: 0,
    mirror: false,
    range: 'auto',
    outWidth: 1920,
    outHeight: 1080,
    outFps: 30,
    autoOpen: false,
    track: {},
  }
}
