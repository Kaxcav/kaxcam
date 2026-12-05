/**
 * Página do celular (`/cam`): captura, preview e controles. O WebSocket e o `VideoEncoder` ficam no
 * worker (`./worker.ts`); o que é privilégio da main thread fica aqui: `getUserMedia`, wake lock,
 * `applyConstraints` e a lista de câmeras do `hello`.
 */

import { useCallback, useEffect, useRef, useState } from 'react'
import {
  CameraIcon,
  EyeIcon,
  EyeOffIcon,
  FlashlightIcon,
  MoonIcon,
  PauseIcon,
  PlayIcon,
  SwitchCameraIcon,
} from 'lucide-react'

import { StatusBadge } from '@/components/StatusBadge'
import { Button } from '@/components/ui/button'
import { defaultSettings, type PhoneStats, type Settings } from '@/lib/protocol'
import { formatBitrate } from '@/lib/format'
import { socketUrl } from '@/lib/socket'
import { loadToken } from '@/lib/token'
import { cn } from '@/lib/utils'
import type { CamConn, CamStreamInfo, ToMain } from './bridge'
import {
  CaptureController,
  captureParams,
  sameCapture,
  watchBattery,
  type CaptureState,
} from './capture'
import { closeControl, sendControl } from './control'

interface Notice {
  /** Muda a cada aviso, para o temporizador de limpeza recomeçar quando o mesmo erro se repete. */
  id: number
  text: string
}

let noticeSequence = 0

const NOTICE_MS = 6000

function statusLabel(capture: CaptureState, conn: CamConn, encoding: boolean): { label: string; live: boolean } {
  if (conn === 'replaced') {
    return { label: 'outro aparelho assumiu', live: false }
  }
  switch (capture.phase) {
    case 'denied':
      return { label: 'sem permissão', live: false }
    case 'paused':
      return { label: 'pausado', live: false }
    case 'failed':
      return { label: 'câmera interrompida', live: false }
  }
  if (conn !== 'open') {
    return { label: 'reconectando', live: false }
  }
  // AO VIVO só quando há quadro saindo do encoder, não apenas socket aberto e câmera ligada.
  return capture.phase === 'running' && encoding ? { label: 'AO VIVO', live: true } : { label: 'iniciando câmera', live: false }
}

/** Pré-checagem com mensagem acionável, antes de pedir a câmera. */
function precheck(): string | null {
  if (!window.isSecureContext) {
    return 'Use o cabo (localhost) ou o link https do QR.'
  }
  if (typeof VideoEncoder === 'undefined' || typeof MediaStreamTrackProcessor === 'undefined') {
    return 'Abra no Chrome.'
  }
  return null
}

export default function CamPage() {
  const [token] = useState(loadToken)
  const [blocker] = useState(precheck)
  const [conn, setConn] = useState<CamConn>('connecting')
  const [settings, setSettings] = useState<Settings | null>(null)
  const [info, setInfo] = useState<CamStreamInfo | null>(null)
  const [stats, setStats] = useState<PhoneStats | null>(null)
  const [caps, setCaps] = useState<Record<string, unknown>>({})
  const [capture, setCapture] = useState<CaptureState>({ phase: 'idle', message: '' })
  const [notice, setNotice] = useState<Notice | null>(null)
  const [previewHidden, setPreviewHidden] = useState(false)
  const [screenOff, setScreenOff] = useState(false)

  const workerRef = useRef<Worker | null>(null)
  const controllerRef = useRef<CaptureController | null>(null)
  const videoRef = useRef<HTMLVideoElement>(null)
  /** Último `settings` aplicado: é a referência do diff e o que vale ao retomar. */
  const applied = useRef<Settings>(defaultSettings())
  const paused = useRef(false)
  const replaced = useRef(false)
  const ended = useRef(false)

  const showNotice = useCallback((text: string): void => {
    noticeSequence += 1
    setNotice({ id: noticeSequence, text })
  }, [])

  const restart = useCallback((): void => {
    ended.current = false
    void controllerRef.current?.start(captureParams(applied.current), applied.current.track)
  }, [])

  const applySettings = useCallback(
    (next: Settings): void => {
      const prev = applied.current
      applied.current = next
      setSettings(next)

      const controller = controllerRef.current
      if (controller === null) {
        return
      }
      if (!sameCapture(captureParams(prev), captureParams(next))) {
        // camera/facing/width/height/fps: derruba os tracks e recomeça. bitrate/codec o worker
        // reconfigura sozinho no próximo frame.
        if (!paused.current && !replaced.current) {
          restart()
        }
      } else if (JSON.stringify(prev.track) !== JSON.stringify(next.track)) {
        void controller.applyTrack(next.track).then(() => controller.refreshCaps())
      }
    },
    [restart],
  )

  useEffect(() => {
    if (blocker !== null) {
      return
    }
    const worker = new Worker(new URL('./worker.ts', import.meta.url), { type: 'module' })
    workerRef.current = worker
    worker.onerror = () => showNotice('falha interna do encoder; recarregue a página')

    const controller = new CaptureController({
      onState: setCapture,
      onStream: (stream) => {
        const video = videoRef.current
        if (video !== null) {
          video.srcObject = stream
        }
      },
      onFrames: (readable) => worker.postMessage({ type: 'stream', readable }, [readable]),
      onCaps: (nextCaps, current) => {
        setCaps(nextCaps)
        worker.postMessage({ type: 'caps', caps: nextCaps, current })
      },
      onHello: (ua, cameras) => worker.postMessage({ type: 'hello', ua, cameras }),
      onTrackEnded: () => {
        ended.current = true
        if (document.visibilityState === 'visible') {
          restart()
        }
      },
      onNotice: showNotice,
    })
    controllerRef.current = controller

    worker.onmessage = (event: MessageEvent<ToMain>) => {
      const message = event.data
      switch (message.type) {
        case 'conn':
          replaced.current = message.status === 'replaced'
          setConn(message.status)
          break
        case 'settings':
          applySettings(message.settings)
          break
        case 'info':
          setInfo(message.info)
          break
        case 'stats':
          setStats(message.stats)
          break
        case 'error':
          showNotice(message.message)
          break
      }
    }

    worker.postMessage({ type: 'connect', url: socketUrl('/ws/cam', token) })
    worker.postMessage({ type: 'visible', visible: document.visibilityState === 'visible' })
    restart()

    return () => {
      worker.terminate()
      workerRef.current = null
      controller.stop()
      controllerRef.current = null
      closeControl()
    }
  }, [blocker, token, restart, showNotice, applySettings])

  // Wake lock ao iniciar e a cada volta à tela; track `ended` em segundo plano recomeça aqui.
  useEffect(() => {
    if (blocker !== null) {
      return
    }
    let wakeLock: WakeLockSentinel | null = null

    const acquire = async (): Promise<void> => {
      try {
        wakeLock = (await navigator.wakeLock?.request('screen')) ?? null
      } catch {
        // Sem suporte ou sem permissão: a câmera segue mesmo se a tela apagar.
        wakeLock = null
      }
    }

    const onVisibilityChange = (): void => {
      const visible = document.visibilityState === 'visible'
      workerRef.current?.postMessage({ type: 'visible', visible })
      if (visible) {
        void acquire()
        if (ended.current && !paused.current && !replaced.current) {
          restart()
        }
      }
    }

    void acquire()
    document.addEventListener('visibilitychange', onVisibilityChange)
    return () => {
      document.removeEventListener('visibilitychange', onVisibilityChange)
      void wakeLock?.release()
    }
  }, [blocker, restart])

  useEffect(() => {
    if (blocker !== null) {
      return
    }
    return watchBattery((battery) => workerRef.current?.postMessage({ type: 'battery', ...battery }))
  }, [blocker])

  useEffect(() => {
    if (notice === null) {
      return
    }
    const timer = setTimeout(() => setNotice(null), NOTICE_MS)
    return () => clearTimeout(timer)
  }, [notice])

  const run = async (action: () => Promise<void>): Promise<void> => {
    try {
      await action()
    } catch (error) {
      showNotice(error instanceof Error ? error.message : String(error))
    }
  }

  const switchCamera = (): void => {
    const facing = applied.current.facing === 'environment' ? 'user' : 'environment'
    // `camera` (deviceId) tem prioridade sobre `facing`: limpa os dois para a troca valer.
    void run(() => sendControl(socketUrl('/ws/ctl', token), { t: 'set', patch: { camera: '', facing } }))
  }

  const toggleTorch = (): void => {
    const torch = applied.current.track.torch !== true
    void run(() => sendControl(socketUrl('/ws/ctl', token), { t: 'set', track: { torch } }))
  }

  const pause = (): void => {
    paused.current = true
    controllerRef.current?.stop()
    workerRef.current?.postMessage({ type: 'stop' })
    if (videoRef.current !== null) {
      videoRef.current.srcObject = null
    }
    setCapture({ phase: 'paused', message: '' })
  }

  const resume = (): void => {
    paused.current = false
    restart()
  }

  /** Depois de `replaced`: reabre o socket e volta a produzir (o aparelho da frente é substituído). */
  const retake = (): void => {
    replaced.current = false
    workerRef.current?.postMessage({ type: 'connect', url: socketUrl('/ws/cam', token) })
    restart()
  }

  const hidePreview = (): void => setPreviewHidden((hidden) => !hidden)

  if (blocker !== null) {
    return (
      <main className="grid min-h-dvh place-items-center bg-black p-6 text-center text-foreground">
        <div className="flex max-w-sm flex-col items-center gap-4">
          <CameraIcon className="size-10 text-muted-foreground" aria-hidden="true" />
          <h1 className="text-lg font-medium">a câmera não abre neste navegador</h1>
          <p className="text-sm text-muted-foreground">{blocker}</p>
        </div>
      </main>
    )
  }

  const status = statusLabel(capture, conn, info !== null)
  const waiting = capture.phase === 'paused' || capture.phase === 'denied' || capture.phase === 'failed' || conn === 'replaced'
  const message = capture.message !== '' ? capture.message : (notice?.text ?? '')
  const facts = [
    info === null ? null : `${info.width}×${info.height}@${info.fps} · ${info.codec}`,
    stats === null ? null : formatBitrate(stats.kbps),
    stats === null ? null : `${stats.dropped} descartados`,
  ].filter((fact): fact is string => fact !== null)

  return (
    <main className="relative flex h-dvh flex-col bg-black text-foreground">
      <header className="flex items-center justify-between gap-3 px-4 pt-[max(env(safe-area-inset-top),0.75rem)] pb-2">
        <span className="text-sm font-medium text-muted-foreground">kaxcam</span>
        <StatusBadge live={status.live}>{status.label}</StatusBadge>
      </header>

      <section className="relative min-h-0 flex-1">
        <video
          ref={videoRef}
          muted
          autoPlay
          playsInline
          aria-label="preview da câmera"
          className={cn('absolute inset-0 h-full w-full object-contain', previewHidden && 'invisible')}
        />
        {previewHidden && (
          <div className="absolute inset-0 grid place-items-center text-sm text-muted-foreground">preview oculto</div>
        )}
        <div className="absolute inset-x-0 bottom-0 flex flex-col gap-1 bg-black/70 px-4 py-2 text-sm text-muted-foreground">
          <span>{facts.length > 0 ? facts.join(' · ') : 'aguardando a câmera'}</span>
          {message !== '' && <span className="text-foreground">{message}</span>}
        </div>
      </section>

      <footer className="flex flex-wrap items-center gap-2 px-4 pt-2 pb-[max(env(safe-area-inset-bottom),1rem)]">
        <Button variant="outline" onClick={switchCamera}>
          <SwitchCameraIcon /> trocar
        </Button>
        {caps.torch === true && (
          <Button variant="outline" aria-pressed={settings?.track.torch === true} onClick={toggleTorch} className="aria-pressed:bg-muted">
            <FlashlightIcon /> lanterna
          </Button>
        )}
        {waiting ? (
          <Button variant="secondary" onClick={conn === 'replaced' ? retake : resume}>
            <PlayIcon /> retomar
          </Button>
        ) : (
          <Button variant="outline" onClick={pause}>
            <PauseIcon /> pausar
          </Button>
        )}
        <Button
          variant="outline"
          aria-pressed={previewHidden}
          aria-label={previewHidden ? 'mostrar preview' : 'ocultar preview'}
          onClick={hidePreview}
          className="aria-pressed:bg-muted"
        >
          {previewHidden ? <EyeOffIcon /> : <EyeIcon />} preview
        </Button>
        <Button variant="outline" className="ml-auto" onClick={() => setScreenOff(true)}>
          <MoonIcon /> apagar tela
        </Button>
      </footer>

      {screenOff && (
        <button
          type="button"
          aria-label="acender a tela"
          onClick={() => setScreenOff(false)}
          className="fixed inset-0 z-50 grid place-items-center bg-black"
        >
          <span aria-hidden="true" className="size-3 animate-pulse rounded-full bg-white/25" />
        </button>
      )}
    </main>
  )
}
