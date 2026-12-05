import { CopyIcon, SmartphoneIcon, UsbIcon, WifiIcon } from 'lucide-react'
import { QRCodeSVG } from 'qrcode.react'
import { toast } from 'sonner'

import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'
import type { TabProps } from './controls'
import { Field } from './Field'

const ADB_STATE: Record<string, string> = {
  device: 'autorizado',
  offline: 'offline',
  unauthorized: 'sem autorização',
  recovery: 'recovery',
  booting: 'iniciando',
}

async function copy(text: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(text)
    toast.success('URL copiada')
  } catch {
    toast.error('não foi possível copiar; selecione a URL e copie à mão')
  }
}

function isSelfSignedHost(rawUrl: string): boolean {
  try {
    const h = new URL(rawUrl).hostname
    return (
      h === 'localhost' ||
      h.endsWith('.local') ||
      /^127\./.test(h) ||
      /^10\./.test(h) ||
      /^192\.168\./.test(h) ||
      /^172\.(1[6-9]|2\d|3[01])\./.test(h) ||
      /^100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\./.test(h)
    )
  } catch {
    return true
  }
}

export function ConnectionTab({ state, send }: TabProps) {
  const { adb, urls, settings } = state

  return (
    <div className="flex flex-col gap-6">
      <section className="flex flex-col gap-3">
        <h3 className="flex items-center gap-2 text-sm font-medium">
          <UsbIcon className="size-4 text-muted-foreground" aria-hidden="true" />
          pelo cabo (adb)
        </h3>

        <Field label="adb" hint={adb.found ? undefined : 'não encontrado: instale o adb ou rode o kaxcam com --adb /caminho/do/adb'}>
          <span className="text-sm">{adb.found ? 'encontrado' : 'não encontrado'}</span>
        </Field>

        {adb.devices.length === 0 ? (
          <p className="text-sm text-muted-foreground">
            nenhum aparelho. Ative a depuração USB no celular, conecte o cabo e autorize este computador quando ele perguntar.
          </p>
        ) : (
          <ul className="flex flex-col gap-2">
            {adb.devices.map((device) => (
              <li key={device.serial} className="flex flex-wrap items-center gap-2 rounded-lg border px-3 py-2">
                <SmartphoneIcon className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
                <div className="min-w-0 flex-1">
                  <div className="truncate text-sm font-medium">{device.model || 'aparelho sem modelo'}</div>
                  <div className="truncate font-mono text-xs text-muted-foreground">{device.serial}</div>
                </div>
                <Badge variant={device.state === 'device' ? 'secondary' : 'outline'} className="text-muted-foreground">
                  {ADB_STATE[device.state] ?? device.state}
                </Badge>
                {device.reversed && <Badge variant="outline">reverse ativo</Badge>}
                <Button
                  variant="secondary"
                  size="sm"
                  disabled={device.state !== 'device'}
                  onClick={() => send({ t: 'open', serial: device.serial })}
                >
                  Abrir no celular
                </Button>
              </li>
            ))}
          </ul>
        )}

        <Field label="ao conectar" htmlFor="auto-open" hint="abre a página da câmera sozinho sempre que um aparelho for autorizado">
          <Switch
            id="auto-open"
            size="sm"
            checked={settings.autoOpen}
            onCheckedChange={(autoOpen) => send({ t: 'set', patch: { autoOpen } })}
          />
        </Field>
      </section>

      <section className="flex flex-col gap-3">
        <h3 className="flex items-center gap-2 text-sm font-medium">
          <WifiIcon className="size-4 text-muted-foreground" aria-hidden="true" />
          por Wi-Fi
        </h3>

        {urls.lan.length === 0 ? (
          <p className="text-sm text-muted-foreground">
            este kaxcam foi iniciado com --no-lan, ou o computador está sem rede: use o cabo.
          </p>
        ) : (
          <ul className="flex flex-col gap-3">
            {urls.lan.map((url) => (
              <li key={url} className="flex flex-col gap-3 rounded-lg border p-3 sm:flex-row sm:items-center">
                <div className="w-fit shrink-0 rounded-md bg-white p-2">
                  <QRCodeSVG value={url} size={176} level="M" bgColor="#ffffff" fgColor="#000000" title="QR do link da câmera" />
                </div>
                <div className="min-w-0 flex-1">
                  <p className="text-sm">leia com a câmera do celular e abra no Chrome</p>
                  <code className="mt-2 block break-all rounded bg-muted px-2 py-1.5 font-mono text-xs">{url}</code>
                  <p className="mt-2 text-xs text-muted-foreground">
                    {isSelfSignedHost(url)
                      ? 'o Chrome pede para aceitar o certificado uma única vez. O token do link é a senha da sua câmera.'
                      : 'HTTPS público válido (sem aviso de certificado). O token do link é a senha da sua câmera.'}
                  </p>
                  <Button variant="outline" size="sm" className="mt-3" onClick={() => void copy(url)}>
                    <CopyIcon /> copiar URL
                  </Button>
                </div>
              </li>
            ))}
          </ul>
        )}
      </section>
    </div>
  )
}
