// Ponta a ponta: Chrome headless com câmera falsa → /cam → daemon → arquivo YUV e preview.
// Uso: node web/e2e/run.mjs (a partir da raiz; `make e2e` faz o build antes).
// KAXCAM_CHROME aponta para outro executável do Chrome; sem ela usa o Chrome do sistema.

import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { mkdtemp, rm, stat } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright-core'

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..')
const BIN = join(ROOT, 'bin', 'kaxcam')
const PORT = 18787
const ORIGIN = `http://localhost:${PORT}`
const STDERR_TAIL_LINES = 40

const sleep = (ms) => new Promise((done) => setTimeout(done, ms))

class StepError extends Error {}

function check(condition, message) {
  if (!condition) {
    throw new StepError(message)
  }
}

function startDaemon(dir) {
  const child = spawn(BIN, ['--device', `file:${join(dir, 'out.yuv')}`, '--no-lan', '--port', String(PORT)], {
    env: { ...process.env, KAXCAM_CONFIG_DIR: dir },
    stdio: ['ignore', 'ignore', 'pipe'],
  })
  const stderr = []
  child.stderr.setEncoding('utf8')
  child.stderr.on('data', (text) => {
    stderr.push(...text.split('\n').filter((line) => line !== ''))
    stderr.splice(0, Math.max(0, stderr.length - STDERR_TAIL_LINES))
  })
  return { child, stderr }
}

async function waitHealthz(child, timeoutMs) {
  const deadline = Date.now() + timeoutMs
  let lastError = null
  while (Date.now() < deadline) {
    check(child.exitCode === null, `o daemon saiu na partida (código ${child.exitCode})`)
    try {
      const response = await fetch(`${ORIGIN}/healthz`)
      if (response.ok) {
        return
      }
    } catch (error) {
      lastError = error
    }
    await sleep(50)
  }
  const detail = lastError instanceof Error ? ` (${lastError.message})` : ''
  throw new StepError(`/healthz não respondeu em ${timeoutMs} ms${detail}`)
}

/** Encerra com SIGTERM e devolve o código de saída; SIGKILL se passar de 5 s. */
async function stopDaemon(child) {
  if (child.exitCode !== null || child.signalCode !== null) {
    return child.exitCode
  }
  const killer = setTimeout(() => child.kill('SIGKILL'), 5000)
  child.kill('SIGTERM')
  const [code] = await once(child, 'exit')
  clearTimeout(killer)
  return code
}

/** Abre o painel e mantém em `window.__ctl` o último `state` e os erros do `/ws/ctl`. */
async function openDashboard(context) {
  const page = await context.newPage()
  await page.goto(`${ORIGIN}/`)
  await page.evaluate(() => {
    const ctl = { state: null, errors: [], socket: new WebSocket(`ws://${location.host}/ws/ctl`) }
    ctl.socket.onmessage = (event) => {
      const message = JSON.parse(event.data)
      if (message.t === 'state') {
        ctl.state = message
      } else if (message.t === 'error') {
        ctl.errors.push(message.message)
      }
    }
    window.__ctl = ctl
  })
  return page
}

const readState = (page) => page.evaluate(() => window.__ctl.state)

const sendCtl = (page, command) => page.evaluate((text) => window.__ctl.socket.send(text), JSON.stringify(command))

/** Espera `predicate(state)` valer; no estouro, a mensagem traz o último estado visto. */
async function waitState(page, label, timeoutMs, predicate) {
  const started = Date.now()
  let state = null
  while (Date.now() - started < timeoutMs) {
    state = await readState(page)
    if (state !== null && predicate(state)) {
      return { state, elapsedMs: Date.now() - started }
    }
    await sleep(50)
  }
  const seen = state === null ? 'nenhum state recebido' : JSON.stringify({ phone: state.phone.connected, pipeline: state.pipeline, output: state.output })
  throw new StepError(`${label}: não aconteceu em ${timeoutMs} ms (${seen})`)
}

/** Desvio-padrão da luma (BT.601) do `/preview.jpg`, decodificado pelo próprio Chrome. */
function previewLuma(page) {
  return page.evaluate(async () => {
    const response = await fetch('/preview.jpg', { cache: 'no-store' })
    if (!response.ok) {
      throw new Error(`/preview.jpg respondeu ${response.status}`)
    }
    const bitmap = await createImageBitmap(await response.blob())
    const canvas = new OffscreenCanvas(bitmap.width, bitmap.height)
    const context = canvas.getContext('2d')
    context.drawImage(bitmap, 0, 0)
    const { data } = context.getImageData(0, 0, bitmap.width, bitmap.height)
    let sum = 0
    let squares = 0
    const pixels = data.length / 4
    for (let i = 0; i < data.length; i += 4) {
      const luma = 0.299 * data[i] + 0.587 * data[i + 1] + 0.114 * data[i + 2]
      sum += luma
      squares += luma * luma
    }
    const mean = sum / pixels
    return { width: bitmap.width, height: bitmap.height, stddev: Math.sqrt(Math.max(0, squares / pixels - mean * mean)) }
  })
}

const isLive = (state) =>
  state.phone.connected &&
  state.output.state === 'live' &&
  state.pipeline.fpsOut >= 15 &&
  state.pipeline.decodeMs < 25 &&
  state.pipeline.backlog <= 2

async function run(dir, daemon, browser) {
  const log = (text) => console.log(`e2e: ${text}`)
  const context = await browser.newContext()
  const dashboard = await openDashboard(context)

  let cam = await context.newPage()
  await cam.goto(`${ORIGIN}/cam`)
  const first = await waitState(dashboard, 'celular ao vivo', 10_000, isLive)
  const { pipeline, output } = first.state
  log(`ao vivo em ${first.elapsedMs} ms — ${pipeline.codec} ${pipeline.inW}×${pipeline.inH}, ${pipeline.fpsOut.toFixed(1)} fps, decode ${pipeline.decodeMs.toFixed(1)} ms, backlog ${pipeline.backlog}`)

  const luma = await previewLuma(dashboard)
  check(luma.stddev > 10, `/preview.jpg uniforme: desvio-padrão da luma ${luma.stddev.toFixed(2)}`)
  log(`preview ${luma.width}×${luma.height}, desvio-padrão da luma ${luma.stddev.toFixed(1)}`)

  await sendCtl(dashboard, { t: 'set', patch: { rotate: 90 } })
  const rotated = await waitState(dashboard, 'rotação aplicada', 2000, (state) => state.settings.rotate === 90 && state.output.state === 'live')
  check((await dashboard.evaluate(() => window.__ctl.errors)).length === 0, 'o daemon recusou o set de rotação')
  log(`rotação 90° refletida em ${rotated.elapsedMs} ms`)
  // A troca reinicia o decoder: passado 1 s (as médias já são do decoder novo) o vídeo tem de seguir saindo,
  // e o primeiro pong (ping a cada 2 s) já deu o offset de relógio para a latência ponta a ponta.
  await sleep(1000)
  const resumed = await waitState(dashboard, 'ao vivo após a rotação', 4000, (state) => isLive(state) && state.pipeline.restarts === pipeline.restarts && state.pipeline.e2eMs > 0)
  const after = resumed.state.pipeline
  check(after.e2eMs < 1000, `latência ponta a ponta fora do esperado: ${after.e2eMs} ms`)
  log(`após a rotação: ${after.fpsOut.toFixed(1)} fps, decode ${after.decodeMs.toFixed(1)} ms, ponta a ponta ${after.e2eMs.toFixed(1)} ms, backlog ${after.backlog}`)

  await cam.close()
  const standby = await waitState(dashboard, 'standby após fechar a página', 3000, (state) => state.output.state === 'standby')
  log(`standby em ${standby.elapsedMs} ms`)

  cam = await context.newPage()
  await cam.goto(`${ORIGIN}/cam`)
  const back = await waitState(dashboard, 'ao vivo após reabrir', 5000, (state) => state.phone.connected && state.output.state === 'live')
  log(`de volta ao vivo em ${back.elapsedMs} ms`)

  await context.close()
  const code = await stopDaemon(daemon.child)
  check(code === 0, `o daemon saiu com código ${code} no SIGTERM`)

  const frameBytes = (output.w * output.h * 3) / 2
  const { size } = await stat(join(dir, 'out.yuv'))
  check(size > 0 && size % frameBytes === 0, `out.yuv com ${size} bytes não é múltiplo de ${frameBytes}`)
  log(`out.yuv com ${size / frameBytes} quadros de ${output.w}×${output.h}`)
}

async function main() {
  const dir = await mkdtemp(join(tmpdir(), 'kaxcam-e2e-'))
  const daemon = startDaemon(dir)
  let browser = null
  try {
    await waitHealthz(daemon.child, 5000)
    const executablePath = process.env.KAXCAM_CHROME
    browser = await chromium.launch({
      ...(executablePath ? { executablePath } : { channel: 'chrome' }),
      headless: true,
      args: ['--use-fake-device-for-media-stream', '--use-fake-ui-for-media-stream'],
    })
    await run(dir, daemon, browser)
    console.log('e2e: OK')
  } catch (error) {
    console.error(`e2e: FALHOU — ${error instanceof StepError ? error.message : (error?.stack ?? error)}`)
    if (daemon.stderr.length > 0) {
      console.error(`--- stderr do daemon (últimas linhas) ---\n${daemon.stderr.join('\n')}`)
    }
    process.exitCode = 1
  } finally {
    await browser?.close().catch(() => undefined)
    await stopDaemon(daemon.child)
    await rm(dir, { recursive: true, force: true })
  }
}

await main()
