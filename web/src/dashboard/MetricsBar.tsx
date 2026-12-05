import { Card } from '@/components/ui/card'

import type { StateMsg } from '@/lib/protocol'
import { formatBitrate } from '@/lib/format'
import { formatCount, formatFps, formatMs, formatPercent } from './format'

function batteryLabel(state: StateMsg): string {
  const battery = state.phone.stats?.battery
  if (battery === null || battery === undefined) {
    return '—'
  }
  const level = formatPercent(battery.level)
  return battery.charging ? `${level} · carregando` : level
}

/** Faixa de métricas do pipeline e do celular; `—` quando ainda não há leitura. */
export function MetricsBar({ state }: { state: StateMsg | null }) {
  const live = state?.phone.connected ?? false
  const pipeline = state?.pipeline
  const stats = state?.phone.stats

  const cells: Array<[label: string, value: string]> = [
    ['decode', pipeline && live ? formatMs(pipeline.decodeMs) : '—'],
    ['ponta a ponta', pipeline && live ? formatMs(pipeline.e2eMs) : '—'],
    ['entrada', pipeline && live ? `${pipeline.inW}×${pipeline.inH} · ${formatFps(pipeline.fpsIn)}` : '—'],
    ['backlog', pipeline && live ? formatCount(pipeline.backlog) : '—'],
    ['descartados', stats?.dropped === undefined ? '—' : formatCount(stats.dropped)],
    ['resyncs', pipeline && live ? formatCount(pipeline.resyncs) : '—'],
    ['bitrate', live && stats?.kbps !== undefined ? formatBitrate(stats.kbps) : '—'],
    ['bateria', state ? batteryLabel(state) : '—'],
  ]

  return (
    <Card className="py-0">
      <dl className="grid grid-cols-2 gap-px overflow-hidden bg-border sm:grid-cols-4 xl:grid-cols-8">
        {cells.map(([label, value]) => (
          <div key={label} className="flex flex-col gap-0.5 bg-card px-3 py-2">
            <dt className="text-xs text-muted-foreground">{label}</dt>
            <dd className="text-sm font-medium">{value}</dd>
          </div>
        ))}
      </dl>
    </Card>
  )
}
