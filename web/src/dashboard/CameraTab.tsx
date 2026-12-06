import { SparklesIcon, RotateCcwIcon } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Slider } from '@/components/ui/slider'
import { Switch } from '@/components/ui/switch'
import { autoBitrate } from '@/cam/encoder-ladder'
import type { CodecSetting } from '@/lib/protocol'
import { formatBitrate } from '@/lib/format'
import { asRange, pick, trackNumber, trackString, useDebouncedSend, useDraft, type CapabilityRange, type TabProps } from './controls'
import { Field } from './Field'

const AUTO_CAMERA = 'auto'
const RESOLUTIONS: ReadonlyArray<readonly [number, number]> = [
  [1280, 720],
  [1920, 1080],
  [2560, 1440],
  [3840, 2160],
]
const FPS_OPTIONS = [15, 24, 30, 60]
const CODEC_OPTIONS = ['auto', 'h264', 'vp9', 'vp8'] as const satisfies ReadonlyArray<CodecSetting>
const MIN_MBPS = 2
const MAX_MBPS = 40
const STEP_MBPS = 0.5
const MAX_SANE_DIOPTERS = 15

const FACING_LABEL: Record<string, string> = { environment: 'traseira', user: 'frontal' }
const CODEC_LABEL: Record<string, string> = { auto: 'automático', h264: 'H.264', vp9: 'VP9', vp8: 'VP8' }
const MODE_LABEL: Record<string, string> = {
  continuous: 'automático (contínuo)',
  manual: 'manual',
  'single-shot': 'toque único',
  none: 'desligado',
}

const clamp = (value: number, low: number, high: number): number => Math.min(high, Math.max(low, value))
const toBps = (mbps: number): number => Math.round(mbps * 1e6)

function stringModes(raw: unknown): string[] {
  return Array.isArray(raw) ? raw.filter((mode): mode is string => typeof mode === 'string') : []
}

/** Chrome Android às vezes devolve Int64Max (9.22e18) em `focusDistance.max`; limita a dioptrias reais (0 = infinito, 10 = 10 cm). */
function saneFocusRange(raw: unknown): CapabilityRange | null {
  const r = asRange(raw)
  if (r === null) {
    return null
  }
  const max = r.max > MAX_SANE_DIOPTERS ? 10 : r.max
  const min = clamp(r.min, 0, max)
  if (max <= min) {
    return null
  }
  const step = r.step > 0 && r.step <= max - min ? r.step : 0.05
  return { min, max, step }
}

function sensorCeilingHint(caps: Record<string, unknown>): string | undefined {
  const w = asRange(caps.width)
  const h = asRange(caps.height)
  const fps = asRange(caps.frameRate)
  if (w === null || h === null) {
    return undefined
  }
  const maxW = Math.max(w.max, h.max)
  const maxH = Math.min(w.max, h.max)
  const fpsPart = fps !== null ? ` · até ${Math.round(fps.max)} fps` : ''
  return `sensor desta lente entrega até ${maxW}×${maxH}${fpsPart}`
}

export function CameraTab({ state, send, resetKey }: TabProps) {
  const { settings, phone } = state
  const [schedule] = useDebouncedSend(send)

  const saved = phone.cameras.find((camera) => camera.id === settings.camera)
  const cameraLabel =
    settings.camera === ''
      ? `automática (${FACING_LABEL[settings.facing] ?? settings.facing})`
      : (saved?.label ?? 'câmera escolhida; conecte o celular para listar')

  const auto = settings.bitrate === 0
  const estimateMbps = autoBitrate(settings.width, settings.height, settings.fps) / 1e6
  const [manualMbps, setManualMbps] = useDraft(settings.bitrate / 1e6, resetKey)
  const sliderMbps = clamp(auto ? estimateMbps : manualMbps, MIN_MBPS, MAX_MBPS)

  const caps = phone.caps
  const current = phone.current
  const sensorHint = sensorCeilingHint(caps)

  const zoomRange = asRange(caps.zoom)
  const exposureModes = stringModes(caps.exposureMode)
  const exposureTimeRange = asRange(caps.exposureTime)
  const exposureRange = asRange(caps.exposureCompensation)
  const isoRange = asRange(caps.iso)
  const wbModes = stringModes(caps.whiteBalanceMode)
  const tempRange = asRange(caps.colorTemperature)
  const focusModes = stringModes(caps.focusMode)
  const distanceRange = saneFocusRange(caps.focusDistance)
  const sharpnessRange = asRange(caps.sharpness)
  const contrastRange = asRange(caps.contrast)
  const saturationRange = asRange(caps.saturation)
  const hasTorch = caps.torch === true

  const hasTrackControls =
    zoomRange !== null ||
    hasTorch ||
    focusModes.length > 0 ||
    exposureModes.length > 0 ||
    exposureRange !== null ||
    isoRange !== null ||
    wbModes.length > 0 ||
    tempRange !== null ||
    sharpnessRange !== null ||
    contrastRange !== null ||
    saturationRange !== null

  const zoomRangeOr = zoomRange ?? { min: 1, max: 1, step: 0.1 }
  const [zoom, setZoom] = useDraft(
    trackNumber(settings.track, 'zoom', typeof current.zoom === 'number' ? current.zoom : zoomRangeOr.min),
    resetKey,
  )

  const rawExpMode = trackString(settings.track, 'exposureMode') || trackString(current, 'exposureMode') || exposureModes[0] || ''
  const exposureMode = rawExpMode === 'none' ? 'manual' : rawExpMode
  const expTimeRangeOr = exposureTimeRange ?? { min: 10, max: 666, step: 10 }
  const expTimeDefault =
    typeof current.exposureTime === 'number' && current.exposureTime > 0
      ? clamp(current.exposureTime, expTimeRangeOr.min, expTimeRangeOr.max)
      : clamp(330, expTimeRangeOr.min, expTimeRangeOr.max)
  const [exposureTime, setExposureTime] = useDraft(trackNumber(settings.track, 'exposureTime', expTimeDefault), resetKey)
  const exposureDefault = typeof current.exposureCompensation === 'number' ? current.exposureCompensation : 0
  const [exposure, setExposure] = useDraft(trackNumber(settings.track, 'exposureCompensation', exposureDefault), resetKey)

  const isoRangeOr = isoRange ?? { min: 100, max: 800, step: 10 }
  const isoDefault = typeof current.iso === 'number' && current.iso > 0 ? clamp(current.iso, isoRangeOr.min, isoRangeOr.max) : isoRangeOr.min
  const [iso, setIso] = useDraft(trackNumber(settings.track, 'iso', isoDefault), resetKey)

  const wbMode = trackString(settings.track, 'whiteBalanceMode') || trackString(current, 'whiteBalanceMode') || wbModes[0] || ''
  const tempRangeOr = tempRange ?? { min: 2850, max: 7000, step: 50 }
  const tempDefault =
    typeof current.colorTemperature === 'number' && current.colorTemperature >= tempRangeOr.min
      ? clamp(current.colorTemperature, tempRangeOr.min, tempRangeOr.max)
      : 4500
  const [colorTemp, setColorTemp] = useDraft(trackNumber(settings.track, 'colorTemperature', tempDefault), resetKey)

  const focusMode = trackString(settings.track, 'focusMode') || trackString(current, 'focusMode') || focusModes[0] || ''
  const distRangeOr = distanceRange ?? { min: 0, max: 10, step: 0.05 }
  const distDefault =
    typeof current.focusDistance === 'number' ? clamp(current.focusDistance, distRangeOr.min, distRangeOr.max) : distRangeOr.min
  const [focusDist, setFocusDist] = useDraft(trackNumber(settings.track, 'focusDistance', distDefault), resetKey)

  const [sharpness, setSharpness] = useDraft(
    trackNumber(settings.track, 'sharpness', typeof current.sharpness === 'number' ? current.sharpness : (sharpnessRange?.min ?? 0)),
    resetKey,
  )
  const [contrast, setContrast] = useDraft(
    trackNumber(settings.track, 'contrast', typeof current.contrast === 'number' ? current.contrast : (contrastRange?.min ?? 0)),
    resetKey,
  )
  const [saturation, setSaturation] = useDraft(
    trackNumber(settings.track, 'saturation', typeof current.saturation === 'number' ? current.saturation : (saturationRange?.min ?? 0)),
    resetKey,
  )

  const resetTrack = (): void => {
    const cleared: Record<string, null> = {}
    for (const k of Object.keys(settings.track)) {
      cleared[k] = null
    }
    if (zoomRange !== null) {
      send({ t: 'set', track: { ...cleared, zoom: zoomRange.min, exposureCompensation: 0 } })
    } else if (Object.keys(cleared).length > 0) {
      send({ t: 'set', track: cleared })
    }
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center gap-2 rounded-lg border bg-muted/30 p-2.5">
        <span className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
          <SparklesIcon className="size-3.5" aria-hidden="true" />
          perfis rápidos:
        </span>
        <Button
          variant="secondary"
          size="sm"
          onClick={() => send({ t: 'set', patch: { width: 2560, height: 1440, fps: 30, bitrate: 12_000_000, codec: 'h264' } })}
        >
          2K Supersampling · Nuvem (12 Mbps)
        </Button>
        <Button
          variant="outline"
          size="sm"
          onClick={() => send({ t: 'set', patch: { width: 3840, height: 2160, fps: 30, bitrate: 28_000_000, codec: 'h264' } })}
        >
          4K Sensor Máximo · Cabo/Wi-Fi (28 Mbps)
        </Button>
        <Button
          variant="outline"
          size="sm"
          onClick={() => send({ t: 'set', patch: { width: 1920, height: 1080, fps: 60, bitrate: 16_000_000, codec: 'h264' } })}
        >
          1080p · 60 fps Fluido
        </Button>
        {exposureTimeRange !== null && (
          <Button
            variant="secondary"
            size="sm"
            onClick={() =>
              send({
                t: 'set',
                patch: { fps: 30 },
                track: {
                  exposureMode: 'manual',
                  exposureTime: clamp(330, expTimeRangeOr.min, expTimeRangeOr.max),
                  iso: isoRange !== null ? clamp(1600, isoRange.min, isoRange.max) : undefined,
                },
              })
            }
          >
            Travar 30 fps no Escuro (1/30s)
          </Button>
        )}
      </div>

      <Field label="câmera" hint={phone.cameras.length === 0 ? 'a lista aparece com o celular conectado' : sensorHint}>
        <Select
          value={settings.camera === '' ? AUTO_CAMERA : settings.camera}
          onValueChange={(id) => send({ t: 'set', patch: { camera: id === AUTO_CAMERA ? '' : id } })}
        >
          <SelectTrigger size="sm" className="w-full">
            <SelectValue>{cameraLabel}</SelectValue>
          </SelectTrigger>
          <SelectContent>
            <SelectItem value={AUTO_CAMERA}>automática (lente principal)</SelectItem>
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
        <Field label="resolução de captura" hint="acima de 1080p faz supersampling Lanczos (mais nitidez e menos ruído)">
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
                  {width === 3840 ? ' (4K UHD)' : width === 2560 ? ' (2K QHD)' : ''}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>

        <Field label="quadros por segundo" hint="em pouca luz, 24 ou 30 fps captam o dobro de luz por quadro vs 60 fps">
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
            : `${formatBitrate(sliderMbps * 1000)} fixos (até ${MAX_MBPS} Mbps)`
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
          <div className="flex items-center justify-between gap-2">
            <h3 className="text-sm font-medium">controles ópticos e ISP do sensor</h3>
            {Object.keys(settings.track).length > 0 && (
              <Button variant="ghost" size="sm" onClick={resetTrack}>
                <RotateCcwIcon /> restaurar sensor
              </Button>
            )}
          </div>

          {zoomRange !== null && (
            <Field label={`zoom (${zoom.toFixed(1)}×)`} hint={`de ${zoomRange.min}× a ${zoomRange.max}×`}>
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

          {exposureModes.length > 0 && (
            <Field label="modo de exposição">
              <Select value={exposureMode} onValueChange={(mode) => send({ t: 'set', track: { exposureMode: mode } })}>
                <SelectTrigger size="sm" className="w-full">
                  <SelectValue>{MODE_LABEL[exposureMode] ?? exposureMode}</SelectValue>
                </SelectTrigger>
                <SelectContent>
                  {exposureModes.map((mode) => (
                    <SelectItem key={mode} value={mode}>
                      {MODE_LABEL[mode] ?? mode}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
          )}

          {exposureRange !== null && exposureMode !== 'manual' && (
            <Field label={`compensação EV (${exposure >= 0 ? '+' : ''}${exposure.toFixed(1)})`} hint={`de ${exposureRange.min} a +${exposureRange.max} EV`}>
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

          {exposureTimeRange !== null && exposureMode === 'manual' && (
            <Field
              label={`obturador (${(exposureTime / 10).toFixed(1)} ms · ~1/${Math.max(1, Math.round(10000 / Math.max(1, exposureTime)))} s)`}
              hint="<= 33,3 ms mantém 30 fps cravados · <= 16,6 ms permite 60 fps · > 33,3 ms reduz o FPS no escuro"
            >
              <Slider
                min={exposureTimeRange.min}
                max={Math.min(exposureTimeRange.max, 667)}
                step={Math.max(exposureTimeRange.step, 5)}
                aria-label="tempo de exposição do obturador"
                value={[clamp(exposureTime, exposureTimeRange.min, Math.min(exposureTimeRange.max, 667))]}
                onValueChange={([value]) => {
                  setExposureTime(value)
                  schedule({ t: 'set', track: { exposureMode: 'manual', exposureTime: value } })
                }}
              />
            </Field>
          )}

          {isoRange !== null && (exposureModes.length === 0 || exposureMode === 'manual') && (
            <Field label={`ISO (${Math.round(iso)})`} hint={`de ${isoRange.min} (zero granulação) a ${isoRange.max}`}>
              <Slider
                min={isoRange.min}
                max={isoRange.max}
                step={isoRange.step}
                aria-label="sensibilidade ISO"
                value={[iso]}
                onValueChange={([value]) => {
                  setIso(value)
                  schedule({ t: 'set', track: { iso: Math.round(value) } })
                }}
              />
            </Field>
          )}

          {wbModes.length > 0 && (
            <Field label="balanço de branco">
              <Select value={wbMode} onValueChange={(mode) => send({ t: 'set', track: { whiteBalanceMode: mode } })}>
                <SelectTrigger size="sm" className="w-full">
                  <SelectValue>{MODE_LABEL[wbMode] ?? wbMode}</SelectValue>
                </SelectTrigger>
                <SelectContent>
                  {wbModes.map((mode) => (
                    <SelectItem key={mode} value={mode}>
                      {MODE_LABEL[mode] ?? mode}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
          )}

          {tempRange !== null && (wbModes.length === 0 || wbMode === 'manual') && (
            <Field label={`temperatura de cor (${Math.round(colorTemp)} K)`} hint={`de ${tempRange.min} K (quente) a ${tempRange.max} K (frio)`}>
              <Slider
                min={tempRange.min}
                max={tempRange.max}
                step={tempRange.step}
                aria-label="temperatura de cor"
                value={[colorTemp]}
                onValueChange={([value]) => {
                  setColorTemp(value)
                  schedule({ t: 'set', track: { colorTemperature: Math.round(value) } })
                }}
              />
            </Field>
          )}

          {focusModes.length > 0 && (
            <Field label="foco">
              <Select value={focusMode} onValueChange={(mode) => send({ t: 'set', track: { focusMode: mode } })}>
                <SelectTrigger size="sm" className="w-full">
                  <SelectValue>{MODE_LABEL[focusMode] ?? focusMode}</SelectValue>
                </SelectTrigger>
                <SelectContent>
                  {focusModes.map((mode) => (
                    <SelectItem key={mode} value={mode}>
                      {MODE_LABEL[mode] ?? mode}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
          )}

          {distanceRange !== null && focusMode === 'manual' && (
            <Field
              label={`distância do foco (${focusDist.toFixed(2)} dpt)`}
              hint={`0,00 = infinito · ${(distanceRange.max / 2).toFixed(0)} = ~${Math.round(100 / Math.max(1, distanceRange.max / 2))} cm · ${distanceRange.max} = macro`}
            >
              <Slider
                min={distanceRange.min}
                max={distanceRange.max}
                step={distanceRange.step}
                aria-label="distância do foco"
                value={[focusDist]}
                onValueChange={([value]) => {
                  setFocusDist(value)
                  schedule({ t: 'set', track: { focusDistance: value } })
                }}
              />
            </Field>
          )}

          {sharpnessRange !== null && (
            <Field label={`nitidez (${Math.round(sharpness)})`} hint={`de ${sharpnessRange.min} a ${sharpnessRange.max}`}>
              <Slider
                min={sharpnessRange.min}
                max={sharpnessRange.max}
                step={sharpnessRange.step}
                aria-label="nitidez"
                value={[sharpness]}
                onValueChange={([value]) => {
                  setSharpness(value)
                  schedule({ t: 'set', track: { sharpness: value } })
                }}
              />
            </Field>
          )}

          {contrastRange !== null && (
            <Field label={`contraste (${Math.round(contrast)})`} hint={`de ${contrastRange.min} a ${contrastRange.max}`}>
              <Slider
                min={contrastRange.min}
                max={contrastRange.max}
                step={contrastRange.step}
                aria-label="contraste"
                value={[contrast]}
                onValueChange={([value]) => {
                  setContrast(value)
                  schedule({ t: 'set', track: { contrast: value } })
                }}
              />
            </Field>
          )}

          {saturationRange !== null && (
            <Field label={`saturação (${Math.round(saturation)})`} hint={`de ${saturationRange.min} a ${saturationRange.max}`}>
              <Slider
                min={saturationRange.min}
                max={saturationRange.max}
                step={saturationRange.step}
                aria-label="saturação"
                value={[saturation]}
                onValueChange={([value]) => {
                  setSaturation(value)
                  schedule({ t: 'set', track: { saturation: value } })
                }}
              />
            </Field>
          )}
        </section>
      )}
    </div>
  )
}
