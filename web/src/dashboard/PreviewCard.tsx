import { useEffect, useRef, useState } from 'react'

import { Card } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { formatBitrate } from '@/lib/format'
import type { PhoneStats, StateMsg } from '@/lib/protocol'
import { withQuery } from '@/lib/token'
import { cn } from '@/lib/utils'
import { formatFps, formatMs } from './format'

const STREAM_WAIT_MS = 100
const STREAM_WAIT_LIMIT_MS = 3000
/** Depois que o vídeo para, a saída ainda segura o último quadro por 1,5 s antes do standby. */
const SETTLE_MS = 2000

interface Reading {
  label: string
  value: string
}

function Readout({ label, value }: Reading) {
  return (
    <span className="flex items-baseline gap-1.5 whitespace-nowrap">
      <span className="text-muted-foreground">{label}</span>
      <span className="font-medium">{value}</span>
    </span>
  )
}

/**
 * Preview 16:9 com leitura de latência, fps e bitrate por cima.
 *
 * Com vídeo chegando é o stream `/preview.mjpg`. Fora disso é um instantâneo `/preview.jpg`, trocado a
 * cada mudança da saída: o daemon só escreve no stream quando o quadro muda, e o navegador não
 * apresenta uma parte do multipart enquanto a seguinte não chega — em repouso o stream ficaria preto
 * ou congelado no último quadro ao vivo.
 *
 * Sem dispositivo de vídeo (`none`) a saída nunca fica `live`, mas o preview segue recebendo os
 * quadros decodificados: aí quem diz que há vídeo é o celular conectado com o decoder produzindo.
 *
 * `streamKey` muda quando o `/ws/ctl` reabre (daemon reiniciado): o `<img>` do stream é remontado
 * com outra URL, porque ele não refaz a requisição sozinho e o navegador serviria do cache.
 */
export function PreviewCard({
  state,
  token,
  stale,
  streamKey,
}: {
  state: StateMsg | null
  token: string
  /** O socket caiu: o quadro parado é antigo. */
  stale: boolean
  streamKey: number
}) {
  // `failed` guarda a época em que a imagem quebrou: quando ela muda, tenta de novo.
  const [streamFailedAt, setStreamFailedAt] = useState<number | null>(null)
  const [snapshotFailedAt, setSnapshotFailedAt] = useState<string | null>(null)
  const [streamReady, setStreamReady] = useState(false)
  const [seenLive, setSeenLive] = useState(false)
  const [settled, setSettled] = useState(0)
  const streamRef = useRef<HTMLImageElement>(null)

  const output = state?.output
  const connected = state?.phone.connected ?? false
  const hasFrames = (state?.pipeline.fpsOut ?? 0) > 0
  const live =
    output?.state === 'live' ||
    (output?.state === 'hold' && (connected || hasFrames)) ||
    (output?.state === 'none' && connected && hasFrames)
  const restMode = live ? 'live' : (output?.state ?? '')
  const snapshotKey = output === undefined ? '' : `${restMode}|${output.w}x${output.h}|${connected}|${settled}`
  const streamFailed = streamFailedAt === streamKey
  const snapshotFailed = snapshotFailedAt === snapshotKey

  // Ao entrar em AO VIVO o stream ainda não mostrou quadro nenhum desta fase.
  if (live !== seenLive) {
    setSeenLive(live)
    setStreamReady(false)
  }

  // O stream só mostra o primeiro quadro quando a parte seguinte do multipart chega.
  useEffect(() => {
    if (!live) {
      return
    }
    const startedAt = performance.now()
    const timer = setInterval(() => {
      const img = streamRef.current
      if ((img !== null && img.naturalWidth > 0) || performance.now() - startedAt > STREAM_WAIT_LIMIT_MS) {
        clearInterval(timer)
        setStreamReady(true)
      }
    }, STREAM_WAIT_MS)
    return () => clearInterval(timer)
  }, [live])

  // Sem dispositivo o estado da saída não muda quando o vídeo para: busca o instantâneo de novo
  // depois que o standby assumiu.
  useEffect(() => {
    if (live) {
      return
    }
    const timer = setTimeout(() => setSettled((count) => count + 1), SETTLE_MS)
    return () => clearTimeout(timer)
  }, [live])

  const stats: Partial<PhoneStats> = state?.phone.stats ?? {}
  const overlay = !live || !streamReady
  const denied = 'o daemon recusou o preview; abra o painel pelo link com token (aba Conexão)'

  return (
    <Card className="gap-0 overflow-hidden py-0">
      <div className="relative aspect-video bg-black">
        {state === null ? (
          <Skeleton className="absolute inset-0 rounded-none" />
        ) : streamFailed ? (
          <div className="absolute inset-0 grid place-items-center p-6 text-center text-sm text-muted-foreground">{denied}</div>
        ) : (
          <>
            <img
              key={streamKey}
              ref={streamRef}
              // Uma URL por época: quando o daemon cai, o stream termina por EOF e o navegador guarda
              // aquela imagem como recurso concluído; com a mesma URL, um <img> novo receberia o
              // quadro antigo do cache em memória em vez de pedir o stream de novo.
              src={withQuery('/preview.mjpg', token, { e: String(streamKey) })}
              alt="preview da câmera"
              className={cn('absolute inset-0 h-full w-full object-contain', (overlay || stale) && 'invisible')}
              onError={() => setStreamFailedAt(streamKey)}
            />
            {overlay &&
              (snapshotFailed ? (
                <div className="absolute inset-0 grid place-items-center p-6 text-center text-sm text-muted-foreground">{denied}</div>
              ) : (
                <img
                  src={withQuery('/preview.jpg', token, { t: snapshotKey })}
                  alt="último quadro da câmera"
                  className={cn('absolute inset-0 h-full w-full object-contain', stale && 'opacity-40')}
                  onError={() => setSnapshotFailedAt(snapshotKey)}
                />
              ))}
          </>
        )}

        {stale && <div className="absolute inset-0 grid place-items-center text-sm text-foreground">reconectando…</div>}

        <div className="absolute inset-x-0 bottom-0 flex flex-wrap gap-x-4 gap-y-1 bg-black/70 px-3 py-1.5 text-xs text-foreground">
          <Readout label="ponta a ponta" value={live && (state?.pipeline.e2eMs ?? 0) > 0 ? formatMs(state?.pipeline.e2eMs ?? 0) : '—'} />
          <Readout label="saída" value={live ? formatFps(state?.pipeline.fpsOut ?? 0) : '—'} />
          <Readout label="bitrate" value={connected && stats.kbps !== undefined ? formatBitrate(stats.kbps) : '—'} />
        </div>
      </div>
    </Card>
  )
}
