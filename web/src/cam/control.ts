/**
 * Comandos da página do celular (trocar câmera, lanterna). `set` só existe no `/ws/ctl`, então a
 * página usa um segundo socket; ele nasce no primeiro toque e fica aberto.
 */

import type { CtlCommand } from '@/lib/protocol'
import { ReconnectingSocket, opened } from '@/lib/socket'

const OPEN_TIMEOUT_MS = 4000

let socket: ReconnectingSocket | null = null

function rejectAfter(ms: number): Promise<never> {
  return new Promise((_, reject) => {
    setTimeout(() => reject(new Error('sem conexão com o daemon')), ms)
  })
}

export async function sendControl(url: string, command: CtlCommand): Promise<void> {
  socket ??= new ReconnectingSocket(url)
  const current = socket
  await Promise.race([opened(current), rejectAfter(OPEN_TIMEOUT_MS)])
  if (!current.send(JSON.stringify(command))) {
    throw new Error('sem conexão com o daemon')
  }
}

export function closeControl(): void {
  socket?.close()
  socket = null
}
