import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import type { ColorRange, Rotation } from '@/lib/protocol'
import { pick, useDraft, type TabProps } from './controls'
import { Field } from './Field'

const ROTATIONS: ReadonlyArray<Rotation> = [0, 90, 180, 270]
const RANGE_OPTIONS = ['auto', 'full', 'limited'] as const satisfies ReadonlyArray<ColorRange>
const RANGE_LABEL: Record<ColorRange, string> = { auto: 'automática', full: 'completa (PC)', limited: 'limitada (TV)' }

/** `1280x720` → `[1280, 720]`; qualquer outra coisa → `null`. */
function canvasOf(value: string): readonly [number, number] | null {
  const match = /^(1280x720|1920x1080)$/.exec(value)
  return match === null ? null : (match[1].split('x').map(Number) as [number, number])
}

const FIT_HELP: Record<string, string> = {
  cover: 'preenche o quadro inteiro e corta as sobras',
  contain: 'mostra tudo, com bordas pretas',
}

export function OutputTab({ state, send, resetKey }: TabProps) {
  const { settings } = state

  // Canvas e fps de saída vão juntos num "aplicar": cada troca reabre o dispositivo.
  const canvas = `${settings.outWidth}x${settings.outHeight}`
  const [draftCanvas, setDraftCanvas] = useDraft(canvas, resetKey)
  const [draftFps, setDraftFps] = useDraft(settings.outFps, resetKey)
  const pending = draftCanvas !== canvas || draftFps !== settings.outFps
  const canApply = pending && canvasOf(draftCanvas) !== null

  const apply = (): void => {
    const size = canvasOf(draftCanvas)
    if (size !== null) {
      send({ t: 'set', patch: { outWidth: size[0], outHeight: size[1], outFps: draftFps } })
    }
  }

  return (
    <div className="flex flex-col gap-4">
      <Field label="enquadramento" hint={FIT_HELP[settings.fit] ?? settings.fit}>
        <ToggleGroup
          variant="outline"
          size="sm"
          type="single"
          aria-label="enquadramento"
          value={settings.fit}
          onValueChange={(fit) => {
            if (fit === 'cover' || fit === 'contain') {
              send({ t: 'set', patch: { fit } })
            }
          }}
        >
          <ToggleGroupItem value="cover">cover</ToggleGroupItem>
          <ToggleGroupItem value="contain">contain</ToggleGroupItem>
        </ToggleGroup>
      </Field>

      <Field label="rotação" hint="no sentido horário">
        <ToggleGroup
          variant="outline"
          size="sm"
          type="single"
          aria-label="rotação"
          value={String(settings.rotate)}
          onValueChange={(value) => {
            const rotate = Number(value) as Rotation
            if (ROTATIONS.includes(rotate)) {
              send({ t: 'set', patch: { rotate } })
            }
          }}
        >
          {ROTATIONS.map((rotate) => (
            <ToggleGroupItem key={rotate} value={String(rotate)}>
              {rotate}°
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
      </Field>

      <Field label="espelho" htmlFor="mirror">
        <Switch id="mirror" size="sm" checked={settings.mirror} onCheckedChange={(mirror) => send({ t: 'set', patch: { mirror } })} />
      </Field>

      <Field label="faixa de cor" hint="use completa se a imagem sair lavada, limitada se sair escura">
        <Select
          value={settings.range}
          onValueChange={(value) => {
            const range = pick(value, RANGE_OPTIONS)
            if (range !== null) {
              send({ t: 'set', patch: { range } })
            }
          }}
        >
          <SelectTrigger size="sm" className="w-full">
            <SelectValue>{RANGE_LABEL[settings.range] ?? settings.range}</SelectValue>
          </SelectTrigger>
          <SelectContent>
            {RANGE_OPTIONS.map((range) => (
              <SelectItem key={range} value={range}>
                {RANGE_LABEL[range]}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </Field>

      <div className="grid gap-4 sm:grid-cols-2">
        <Field label="canvas">
          <Select value={draftCanvas} onValueChange={setDraftCanvas}>
            <SelectTrigger size="sm" className="w-full">
              <SelectValue>{draftCanvas.replace('x', '×')}</SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="1280x720">1280×720</SelectItem>
              <SelectItem value="1920x1080">1920×1080</SelectItem>
            </SelectContent>
          </Select>
        </Field>

        <Field label="fps de saída">
          <Select value={String(draftFps)} onValueChange={(value) => setDraftFps(Number(value))}>
            <SelectTrigger size="sm" className="w-full">
              <SelectValue>{`${draftFps} fps`}</SelectValue>
            </SelectTrigger>
            <SelectContent>
              {[30, 60].map((fps) => (
                <SelectItem key={fps} value={String(fps)}>
                  {fps} fps
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>
      </div>

      <div className="flex items-center gap-3">
        <Button variant="secondary" disabled={!canApply} onClick={apply}>
          aplicar
        </Button>
        {pending && <span className="text-xs text-muted-foreground">canvas e fps mudam juntos; o dispositivo é reaberto</span>}
      </div>
    </div>
  )
}
