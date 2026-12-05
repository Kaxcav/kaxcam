import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { MonitorOffIcon, SmartphoneIcon, TriangleAlertIcon } from 'lucide-react'

import type { StateMsg } from '@/lib/protocol'

/** Estados que pedem ação. Cada aviso traz o próximo passo. */
export function StateAlerts({ state }: { state: StateMsg | null }) {
  if (state === null) {
    return null
  }

  const { output, phone } = state
  const inBackground = phone.connected && phone.stats?.visible === false

  return (
    <div className="flex flex-col gap-3">
      {output.state === 'none' && (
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
