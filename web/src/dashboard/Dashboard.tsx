/**
 * Painel (`/`): preview, estado do celular, do pipeline e da saída, e os ajustes. Fala com o daemon
 * pelo `/ws/ctl`; o preview vem de `/preview.mjpg`.
 */

import { useCallback, useEffect, useState } from 'react'
import { PlugZapIcon } from 'lucide-react'
import { toast } from 'sonner'

import { StatusBadge } from '@/components/StatusBadge'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Skeleton } from '@/components/ui/skeleton'
import { Toaster } from '@/components/ui/sonner'
import type { CtlCommand, OutputStateName } from '@/lib/protocol'
import { socketUrl, type SocketStatus } from '@/lib/socket'
import { loadToken } from '@/lib/token'
import { useCtl, type CtlSnapshot } from './ctl'
import { MetricsBar } from './MetricsBar'
import { PreviewCard } from './PreviewCard'
import { SettingsTabs } from './SettingsTabs'
import { StateAlerts } from './StateAlerts'

const OUTPUT_LABEL: Record<OutputStateName, string> = {
  none: 'sem saída',
  live: 'ao vivo',
  hold: 'repetindo o último quadro',
  standby: 'aguardando celular',
}

/** Estado geral: acento verde só quando há vídeo saindo do celular. */
function overall(state: CtlSnapshot['state'], status: SocketStatus): { label: string; live: boolean } {
  if (status !== 'open') {
    return { label: 'reconectando', live: false }
  }
  if (state === null) {
    return { label: 'conectando', live: false }
  }
  const hasFrames = state.pipeline.fpsOut > 0
  if (state.output.state === 'none') {
    if ((state.phone.connected || hasFrames) && hasFrames) {
      return { label: 'AO VIVO', live: true }
    }
    return { label: 'sem dispositivo', live: false }
  }
  if (state.output.state === 'live' || (state.output.state === 'hold' && hasFrames)) {
    return { label: 'AO VIVO', live: true }
  }
  return { label: state.phone.connected ? 'celular sem vídeo' : 'aguardando celular', live: false }
}

function Header({ state, status }: { state: CtlSnapshot['state']; status: SocketStatus }) {
  const badge = overall(state, status)
  return (
    <header className="flex flex-wrap items-center justify-between gap-x-6 gap-y-2">
      <div className="flex items-center gap-3">
        <h1 className="text-base font-semibold">kaxcam</h1>
        <StatusBadge live={badge.live}>{badge.label}</StatusBadge>
        {state !== null && <span className="text-xs text-muted-foreground">v{state.version}</span>}
      </div>
      {state !== null && (
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
          <code className="font-mono text-foreground">{state.output.device}</code>
          <span>
            {state.output.w}×{state.output.h} · {state.output.fps} fps
          </span>
          <span>
            {state.output.state === 'hold' && state.pipeline.fpsOut > 0
              ? OUTPUT_LABEL.live
              : (OUTPUT_LABEL[state.output.state] ?? state.output.state)}
          </span>
        </div>
      )}
    </header>
  )
}

export default function Dashboard() {
  const [token] = useState(loadToken)
  const [snapshot, store] = useCtl(socketUrl('/ws/ctl', token))
  const send = useCallback((command: CtlCommand) => store.send(command), [store])

  const state = snapshot.state
  const stale = snapshot.status !== 'open'
  const resetKey = snapshot.error?.id ?? 0

  // Cada reabertura do /ws/ctl remonta o `<img>` do stream de preview (estado derivado de props).
  const [seenStatus, setSeenStatus] = useState(snapshot.status)
  const [streamKey, setStreamKey] = useState(0)
  if (seenStatus !== snapshot.status) {
    setSeenStatus(snapshot.status)
    if (snapshot.status === 'open') {
      setStreamKey((key) => key + 1)
    }
  }

  // Erro do daemon vira toast.
  useEffect(() => {
    if (snapshot.error !== null) {
      toast.error(snapshot.error.message)
    }
  }, [snapshot.error])

  return (
    <div className="min-h-dvh bg-background text-foreground">
      <div className="mx-auto flex w-full max-w-6xl flex-col gap-4 px-4 py-4">
        <Header state={state} status={snapshot.status} />

        {stale && state !== null && (
          <Alert>
            <PlugZapIcon />
            <AlertTitle>sem conexão com o daemon</AlertTitle>
            <AlertDescription>
              o painel reconecta sozinho. Se o kaxcam não estiver rodando, suba com <code>make run</code>.
            </AlertDescription>
          </Alert>
        )}

        <div className="grid gap-4 lg:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
          <PreviewCard state={state} token={token} stale={stale} streamKey={streamKey} />
          <StateAlerts state={state} token={token} />
        </div>

        <MetricsBar state={state} />

        {state === null ? <Skeleton className="h-72 rounded-xl" /> : <SettingsTabs state={state} send={send} resetKey={resetKey} />}
      </div>
      <Toaster theme="dark" position="bottom-right" />
    </div>
  )
}
