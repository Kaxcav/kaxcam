import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Slider } from '@/components/ui/slider'
import { Switch } from '@/components/ui/switch'
import { autoBitrate } from '@/cam/encoder-ladder'
import type { CodecSetting } from '@/lib/protocol'
import { formatBitrate } from '@/lib/format'
import { asRange, pick, trackNumber, trackString, useDebouncedSend, useDraft, type TabProps } from './controls'
import { Field } from './Field'

const AUTO_CAMERA = 'auto'
const RESOLUTIONS: ReadonlyArray<readonly [number, number]> = [
  [1280, 720],
  [1920, 1080],
  [2560, 1440],
  [3840, 2160],
]
const FPS_OPTIONS = [24, 30, 60]
const CODEC_OPTIONS = ['auto', 'h264', 'vp9', 'vp8'] as const satisfies ReadonlyArray<CodecSetting>
const MIN_MBPS = 2
const MAX_MBPS = 30
const STEP_MBPS = 0.5

const FACING_LABEL: Record<string, string> = { environment: 'traseira', user: 'frontal' }
const CODEC_LABEL: Record<string, string> = { auto: 'automático', h264: 'H.264', vp9: 'VP9', vp8: 'VP8' }
const FOCUS_LABEL: Record<string, string> = { continuous: 'contínuo', manual: 'manual', 'single-shot': 'toque único', none: 'desligado' }

const clamp = (value: number, low: number, high: number): number => Math.min(high, Math.max(low, value))
const toBps = (mbps: number): number => Math.round(mbps * 1e6)

export function CameraTab({ state, send, resetKey }: TabProps) {
  const { settings, phone } = state
  const [schedule] = useDebouncedSend(send)

  // Câmera: `camera` (deviceId) tem prioridade sobre `facing`.
  const saved = phone.cameras.find((camera) => camera.id === settings.camera)
  const cameraLabel =
    settings.camera === ''
      ? `automática (${FACING_LABEL[settings.facing] ?? settings.facing})`
      : (saved?.label ?? 'câmera escolhida; conecte o celular para listar')

  // Bitrate: automático (0,13 bpp) ou manual de 2 a 30 Mbps.
  const auto = settings.bitrate === 0
  const estimateMbps = autoBitrate(settings.width, settings.height, settings.fps) / 1e6
  const [manualMbps, setManualMbps] = useDraft(settings.bitrate / 1e6, resetKey)
  const sliderMbps = clamp(auto ? estimateMbps : manualMbps, MIN_MBPS, MAX_MBPS)

  // Controles de track: só existem se as capabilities do aparelho trouxerem.
  const caps = phone.caps
  const current = phone.current
  const zoomRange = asRange(caps.zoom)
  const exposureRange = asRange(caps.exposureCompensation)
  const distanceRange = asRange(caps.focusDistance)
  const focusModes = Array.isArray(caps.focusMode) ? caps.focusMode.filter((mode): mode is string => typeof mode === 'string') : []
  const hasTorch = caps.torch === true
  const hasTrackControls = zoomRange !== null || hasTorch || focusModes.length > 0 || exposureRange !== null

  const zoomRangeOr = zoomRange ?? { min: 1, max: 1, step: 1 }
  const [zoom, setZoom] = useDraft(
    trackNumber(settings.track, 'zoom', typeof current.zoom === 'number' ? current.zoom : zoomRangeOr.min),
    resetKey,
  )
  const focusMode = trackString(settings.track, 'focusMode') || trackString(current, 'focusMode') || focusModes[0] || ''
  const exposureDefault = typeof current.exposureCompensation === 'number' ? current.exposureCompensation : 0
  const [exposure, setExposure] = useDraft(trackNumber(settings.track, 'exposureCompensation', exposureDefault), resetKey)

  return (
    <div className="flex flex-col gap-4">
      <Field label="câmera" hint={phone.cameras.length === 0 ? 'a lista aparece com o celular conectado' : undefined}>
        <Select
          value={settings.camera === '' ? AUTO_CAMERA : settings.camera}
          onValueChange={(id) => send({ t: 'set', patch: { camera: id === AUTO_CAMERA ? '' : id } })}
        >
          <SelectTrigger size="sm" className="w-full">
            <SelectValue>{cameraLabel}</SelectValue>
          </SelectTrigger>
          <SelectContent>
            <SelectItem value={AUTO_CAMERA}>automática</SelectItem>
            {phone.cameras.map((camera, index) => (
              <SelectItem key={camera.id} value={camera.id}>
                {camera.label || `câmera ${index + 1}`}
                {camera.facing !== '' ? ` · ${FACING_LABEL[camera.facing] ?? camera.facing}` : ''}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </Field>

      <div className="grid gap-4 sm:grid-cols-2">
        <Field label="resolução">
          <Select
            value={`${settings.width}x${settings.height}`}
            onValueChange={(value) => {
              const [width, height] = value.split('x').map(Number)
              send({ t: 'set', patch: { width, height } })
            }}
          >
            <SelectTrigger size="sm" className="w-full">
              <SelectValue>{`${settings.width}×${settings.height}`}</SelectValue>
            </SelectTrigger>
            <SelectContent>
              {RESOLUTIONS.map(([width, height]) => (
                <SelectItem key={width} value={`${width}x${height}`}>
                  {width}×{height}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>

        <Field label="por segundo">
          <Select value={String(settings.fps)} onValueChange={(value) => send({ t: 'set', patch: { fps: Number(value) } })}>
            <SelectTrigger size="sm" className="w-full">
              <SelectValue>{`${settings.fps} fps`}</SelectValue>
            </SelectTrigger>
            <SelectContent>
              {FPS_OPTIONS.map((fps) => (
                <SelectItem key={fps} value={String(fps)}>
                  {fps} fps
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>
      </div>

      <Field
        label="bitrate"
        hint={
          auto
            ? `automático: ${formatBitrate(estimateMbps * 1000)} para ${settings.width}×${settings.height} a ${settings.fps} fps`
            : `${formatBitrate(sliderMbps * 1000)} fixos`
        }
      >
        <div className="flex items-center gap-2">
          <Switch
            id="bitrate-auto"
            size="sm"
            checked={auto}
            onCheckedChange={(on) =>
              send({ t: 'set', patch: { bitrate: on ? 0 : toBps(clamp(Math.round(estimateMbps / STEP_MBPS) * STEP_MBPS, MIN_MBPS, MAX_MBPS)) } })
            }
          />
          <label htmlFor="bitrate-auto" className="text-sm text-muted-foreground">
            automático
          </label>
        </div>
        <Slider
          className="mt-3"
          min={MIN_MBPS}
          max={MAX_MBPS}
          step={STEP_MBPS}
          disabled={auto}
          aria-label="bitrate em Mbps"
          value={[sliderMbps]}
          onValueChange={([mbps]) => {
            setManualMbps(mbps)
            schedule({ t: 'set', patch: { bitrate: toBps(mbps) } })
          }}
        />
      </Field>

      <Field label="codec">
        <Select
          value={settings.codec}
          onValueChange={(value) => {
            const codec = pick(value, CODEC_OPTIONS)
            if (codec !== null) {
              send({ t: 'set', patch: { codec } })
            }
          }}
        >
          <SelectTrigger size="sm" className="w-full">
            <SelectValue>{CODEC_LABEL[settings.codec] ?? settings.codec}</SelectValue>
          </SelectTrigger>
          <SelectContent>
            {CODEC_OPTIONS.map((codec) => (
              <SelectItem key={codec} value={codec}>
                {CODEC_LABEL[codec]}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </Field>

      {hasTrackControls && (
        <section className="flex flex-col gap-4 border-t pt-4">
          <h3 className="text-sm font-medium">controles da câmera</h3>

          {zoomRange !== null && (
            <Field label="zoom" hint={`de ${zoomRange.min}× a ${zoomRange.max}×`}>
              <Slider
                min={zoomRange.min}
                max={zoomRange.max}
                step={zoomRange.step}
                aria-label="zoom"
                value={[zoom]}
                onValueChange={([value]) => {
                  setZoom(value)
                  schedule({ t: 'set', track: { zoom: value } })
                }}
              />
            </Field>
          )}

          {hasTorch && (
            <Field label="lanterna" htmlFor="torch">
              <Switch id="torch" size="sm" checked={settings.track.torch === true} onCheckedChange={(torch) => send({ t: 'set', track: { torch } })} />
            </Field>
          )}

          {focusModes.length > 0 && (
            <Field label="foco">
              <Select value={focusMode} onValueChange={(mode) => send({ t: 'set', track: { focusMode: mode } })}>
                <SelectTrigger size="sm" className="w-full">
                  <SelectValue>{FOCUS_LABEL[focusMode] ?? focusMode}</SelectValue>
                </SelectTrigger>
                <SelectContent>
                  {focusModes.map((mode) => (
                    <SelectItem key={mode} value={mode}>
                      {FOCUS_LABEL[mode] ?? mode}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
          )}

          {distanceRange !== null && focusMode === 'manual' && (
            <Field label="distância do foco" hint={`de ${distanceRange.min} a ${distanceRange.max}`}>
              <Slider
                min={distanceRange.min}
                max={distanceRange.max}
                step={distanceRange.step}
                aria-label="distância do foco"
                value={[trackNumber(settings.track, 'focusDistance', distanceRange.min)]}
                onValueChange={([value]) => schedule({ t: 'set', track: { focusDistance: value } })}
              />
            </Field>
          )}

          {exposureRange !== null && (
            <Field label="exposição" hint={`de ${exposureRange.min} a ${exposureRange.max} EV`}>
              <Slider
                min={exposureRange.min}
                max={exposureRange.max}
                step={exposureRange.step}
                aria-label="compensação de exposição"
                value={[exposure]}
                onValueChange={([value]) => {
                  setExposure(value)
                  schedule({ t: 'set', track: { exposureCompensation: value } })
                }}
              />
            </Field>
          )}
        </section>
      )}
    </div>
  )
}
