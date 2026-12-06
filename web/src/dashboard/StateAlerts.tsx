import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { MonitorOffIcon, SmartphoneIcon, TriangleAlertIcon } from 'lucide-react'

import type { StateMsg } from '@/lib/protocol'

/** Estados que pedem ação. Cada aviso traz o próximo passo. */
export function StateAlerts({ state, token = '' }: { state: StateMsg | null; token?: string }) {
  if (state === null) {
    return null
  }

  const { output, phone, pipeline, settings } = state
  const inBackground = phone.connected && phone.stats?.visible === false
  const portraitCropped =
    phone.connected &&
    pipeline.inW > 0 &&
    pipeline.inW < pipeline.inH &&
    output.w > output.h &&
    settings.fit === 'cover' &&
    settings.rotate !== 90 &&
    settings.rotate !== 270
  const isCloud = typeof location !== 'undefined' && location.protocol === 'https:' && output.state === 'none'
  const pullCmd =
    typeof location !== 'undefined'
      ? `kaxcam --pull "${location.origin}${token !== '' ? `#k=${token}` : ''}"`
      : 'kaxcam --pull "<URL>"'

  return (
    <div className="flex flex-col gap-3">
      {output.state === 'none' && isCloud && (
        <Alert>
          <MonitorOffIcon />
          <AlertTitle>modo nuvem (relay ativo)</AlertTitle>
          <AlertDescription>
            preview e controles funcionam direto no navegador. Para expor como webcam <code>/dev/video10</code> no PC Linux:
            <code className="mt-1 block break-all rounded bg-muted px-2 py-1 text-xs">{pullCmd}</code>
          </AlertDescription>
        </Alert>
      )}

      {output.state === 'none' && !isCloud && (
        <Alert>
          <MonitorOffIcon />
          <AlertTitle>sem dispositivo de vídeo</AlertTitle>
          <AlertDescription>
            o preview funciona, mas nenhum programa enxerga a câmera. Rode no terminal e reinicie o kaxcam:
            <code className="mt-1 block w-fit rounded bg-muted px-2 py-1 text-xs">sudo ./scripts/setup.sh</code>
          </AlertDescription>
        </Alert>
      )}

      {output.state !== 'none' && output.error !== '' && (
        <Alert variant="destructive">
          <MonitorOffIcon />
          <AlertTitle>dispositivo com erro</AlertTitle>
          <AlertDescription>{output.error}</AlertDescription>
        </Alert>
      )}

      {!phone.connected && (
        <Alert>
          <SmartphoneIcon />
          <AlertTitle>aguardando celular</AlertTitle>
          <AlertDescription>
            <ol className="list-decimal space-y-1 pl-4">
              <li>
                <strong className="font-medium text-foreground">Pelo cabo:</strong> ative a depuração USB no celular, conecte e
                clique em “Abrir no celular” (aba Conexão).
              </li>
              <li>
                <strong className="font-medium text-foreground">Por Wi-Fi:</strong> leia o QR da aba Conexão com a câmera do
                celular.
              </li>
              <li>Na página do celular, permita o uso da câmera.</li>
            </ol>
          </AlertDescription>
        </Alert>
      )}

      {portraitCropped && (
        <Alert>
          <SmartphoneIcon />
          <AlertTitle>celular em pé cortando o sensor ({pipeline.inW}×{pipeline.inH} → {output.w}×{output.h})</AlertTitle>
          <AlertDescription>
            na vertical com <code>cover</code>, ~68% dos pixels da altura são cortados. Deite o celular na horizontal ou ative o
            perfil <strong>2K / 4K Supersampling</strong> na aba Câmera para usar toda a nitidez da lente.
          </AlertDescription>
        </Alert>
      )}

      {inBackground && (
        <Alert variant="destructive">
          <TriangleAlertIcon />
          <AlertTitle>celular em segundo plano</AlertTitle>
          <AlertDescription>
            a página do kaxcam não está na tela: o Chrome pode reduzir ou parar a câmera. Volte para ela para manter o vídeo.
          </AlertDescription>
        </Alert>
      )}
    </div>
  )
}
