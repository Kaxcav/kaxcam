# kaxcam — Design Spec

**Data:** 2026-12-04
**Status:** Aprovado em 2026-12-04
**Plano:** `docs/superpowers/plans/2026-12-04-kaxcam-plan.md`
**Escopo:** sistema único, Tier 3 (standalone novo)

## Problema

Usar a câmera de um celular Android como webcam em um desktop Linux. Os apps testados falham em quatro pontos, e cada um vira requisito:

| Queixa | Causa típica | Requisito no kaxcam |
|---|---|---|
| Lag / atraso | buffers sem limite (jitter buffer, fila de decoder, socket) | latência limitada por construção: descarte na origem, filas com teto, zero buffer oculto |
| Qualidade ruim | controle de congestionamento derruba resolução/bitrate; paywall | resolução e bitrate fixos sob nosso controle, H.264 por hardware, sem downscale adaptativo |
| Cai e não reconecta | o app do PC fecha o dispositivo quando o stream para | o daemon é o único produtor do dispositivo e nunca o solta; reconexão do celular é transparente |
| Não aparece como webcam | v4l2loopback sem `exclusive_caps`, sem produtor ativo, formato mudando | `exclusive_caps=1`, produtor sempre conectado, formato fixo |

## Objetivos

- 1080p30 H.264 por padrão, com 720p/1440p/4K e 60 fps quando a câmera suportar.
- Latência codificação→dispositivo ≤ 80 ms p95 via USB em 1080p30, visível no painel.
- Reconexão sem intervenção: celular some e volta, Discord/Meet/OBS continuam com a mesma câmera.
- Nada para instalar no celular. USB (adb) e Wi-Fi.
- Um binário no PC, um script de setup.

## Não-objetivos

- iOS, Windows, macOS.
- Streaming pela internet (para isso, Tailscale + token já funciona).
- Gravação, efeitos, múltiplos celulares simultâneos.
- Microfone do celular (v1.1).

## Abordagens avaliadas

**A — PWA com WebCodecs sobre WebSocket + daemon Go + ffmpeg + v4l2loopback (escolhida)**
Uma porta TCP. Idêntico por `adb reverse`, Wi-Fi e Tailscale. O celular codifica H.264 por hardware com bitrate/resolução/keyframe sob nosso controle e descarta frames *antes* de codificar quando há pressão. Complexidade média. Perde: head-of-line do TCP em Wi-Fi ruim (mitigado pelo descarte na origem; USB é o caminho principal) e exige a página em primeiro plano.

**B — PWA com WebRTC + daemon com Pion**
UDP com NACK/PLI e pipeline nativo do browser. Perde: o controlador de congestionamento reduz qualidade sozinho (a queixa "qualidade ruim"), jitter buffer dificulta teto de latência, ICE por `adb reverse` exige ICE-TCP ou tethering, e traz ~30 módulos Go de terceiros. Ganha em Wi-Fi com perda e se o microfone sincronizado virar prioridade.

**C — Wrapper do scrcpy (`--video-source=camera --v4l2-sink`)**
Câmera nativa via adb, funciona com tela apagada, esforço baixo. Perde: o sink do scrcpy solta o dispositivo quando o stream para (a queixa "cai e não reconecta" continua), sem Wi-Fi sem adb-over-TCP, sem controle ao vivo de zoom/lanterna, e não é um app nosso. Fica como *fonte alternativa* futura alimentando o mesmo Output.

**Por que A:** (1) as queixas "não aparece" e "não reconecta" se resolvem no PC com um produtor sempre vivo, o que só A e B permitem; (2) o estágio de decode mediu 8 ms sem jitter buffer; (3) qualidade fixa, que B não garante; (4) `adb reverse` entrega `localhost`, que é contexto seguro sem certificado.

## Arquitetura

```
 ANDROID (Chrome, /cam)                        PC LINUX (daemon kaxcam, Go stdlib)
 ┌─────────────────────────┐    WebSocket    ┌────────────────────────────────────────────┐
 │ getUserMedia            │  (1 porta TCP)  │ /ws/cam ─► Pipeline ─► ffmpeg (decode+scale)│
 │  └► MediaStreamTrack-   │ ──────────────► │              │   raw yuv420p, canvas fixo   │
 │      Processor          │  USB: adb       │              ▼                              │
 │  └► VideoEncoder H.264  │  reverse →      │           Output (sempre vivo) ─► /dev/video10 ─► Discord / Meet / OBS
 │      (hardware, annexb) │  localhost      │              │  standby sem celular         │
 │  Worker: encoder + WS   │  Wi-Fi: HTTPS   │              └─► preview MJPEG              │
 │  descarta ANTES de      │  + token        │ /ws/ctl ◄─► painel React/shadcn             │
 │  codificar              │ ◄────────────── │ adb: reverse automático, abrir página       │
 └─────────────────────────┘ settings, pedido └────────────────────────────────────────────┘
                             de keyframe
```

Componentes:

- **Página do celular (`/cam`)** — captura, codifica, envia. Main thread: `getUserMedia`, UI, wake lock. Worker dedicado: `VideoEncoder`, WebSocket, laço de leitura (o `ReadableStream` do `MediaStreamTrackProcessor` é transferido para o worker).
- **Pipeline** — dono do processo ffmpeg. Recebe access units, entrega frames crus no canvas fixo. Reinicia o decoder em mudança de codec/transformação ou crash.
- **Output** — dono do fd de `/dev/videoN`. Escreve cada frame decodificado na chegada; sem frame novo, repete o último na cadência do fps; após 1,5 s sem celular, escreve o frame de standby (desenhado em código, sem asset). Nunca fecha o fd em operação normal.
- **Servidor** — HTTP em `127.0.0.1:8787` (painel local e celular via adb), HTTPS em `0.0.0.0:8788` (Wi-Fi), estáticos embutidos, dois WebSockets, preview MJPEG.
- **adb** — detecta aparelho, aplica `adb reverse tcp:8787 tcp:8787`, opcionalmente abre a página no celular.
- **Painel (`/`)** — preview, estado, estatísticas, controles, QR do Wi-Fi.

Decisões:

1. **Daemon em Go, só biblioteca padrão.** ioctl de v4l2, controle de processos e binário estático único com o front embutido. WebSocket (RFC 6455, servidor) implementado no projeto; QR gerado no front. Sem módulos de terceiros, `go build` funciona offline.
2. **ffmpeg como processo, não libavcodec via cgo.** Mantém o binário estático e troca de decoder (software/vaapi/nvdec) por flag. O custo são as três armadilhas de latência abaixo, já medidas e travadas por teste.
3. **Canvas fixo.** O ffmpeg sempre entrega W×H yuv420p (escala + pad ou crop). Rotação do celular ou troca de resolução nunca muda o formato do dispositivo.
4. **Descarte só antes de codificar.** Como o transporte é confiável, nenhum frame codificado se perde e a cadeia de referência nunca quebra; keyframe extra só em reinício de decoder.

### Estágio de decode: medições (ffmpeg 6.1.1, 1080p30 High 8 Mbps, 2 vCPU)

| Configuração | Latência mediana | Observação |
|---|---|---|
| `-fflags nobuffer` (receita comum) | perde o 1º GOP inteiro | o pacote lido no probe é descartado, decoder espera o próximo IDR |
| H.264 cru, sem AUD | 75 ms | parser só fecha o access unit ao ver o início do próximo |
| + AUD após cada AU (ou framing IVF) | 42 ms | sobra 1 frame |
| + `-threads 1` na **saída** | **8,2 ms** (p95 10,4) | o encoder `rawvideo` tem frame threading e segurava 1 frame |

Linha de comando resultante:

```
ffmpeg -hide_banner -loglevel warning -nostdin \
  -flags low_delay -probesize 32 -analyzeduration 0 -thread_type slice \
  -f h264 -i pipe:0 \            # ou -f ivf para VP8/VP9
  -vf "<rotação/espelho>,scale=W:H:force_original_aspect_ratio=<decrease|increase>:out_color_matrix=bt709:out_range=tv,<pad|crop>,format=yuv420p" \
  -fps_mode passthrough -threads 1 -f rawvideo pipe:1
```

Um teste de integração reproduz essa medição com stream sintético e falha se a latência do estágio passar de meio intervalo de frame; isso protege contra mudança de comportamento entre versões do ffmpeg.

## Dados

Não há banco. Estado em memória, mais três arquivos em `~/.config/kaxcam/` (modo 0600):

- `config.json` — settings persistidos e token.
- `cert.pem`, `key.pem` — certificado autoassinado ECDSA P-256, gerado uma vez e mantido (trocar o certificado invalidaria a exceção salva no Chrome do celular).

Settings:

| Campo | Padrão | Aplicado em |
|---|---|---|
| `camera` (deviceId), `facing` | `""`, `environment` | celular |
| `width`×`height`, `fps` | 1920×1080, 30 | celular |
| `bitrate` (bps, 0 = auto 0,13 bpp) | 0 → 8 Mbps em 1080p30 | celular |
| `codec` | `auto` (H.264 High → Main → Baseline → VP9 → VP8) | celular |
| `track` (zoom, torch, focusMode, exposureCompensation) | vazio, não persiste, zera ao trocar de câmera | celular |
| `fit`, `rotate`, `mirror`, `range` | `cover`, 0, false, `auto` | servidor (filtro) |
| `outWidth`×`outHeight`, `outFps` | 1920×1080, 30 | servidor (dispositivo) |
| `autoOpen` | false | adb |

Fluxo do vídeo: sensor → `VideoFrame` → H.264 Annex B → WS binário → stdin do ffmpeg → yuv420p → `write()` em `/dev/videoN`. Nada é gravado em disco.

## Interfaces

### WebSocket `/ws/cam` (celular → daemon), um produtor por vez; o mais novo substitui o anterior

Binário, por frame: `flags:u8` (bit 0 = keyframe) · `captureMs:f64 BE` (relógio do celular) · payload (access unit Annex B, ou frame VP8/VP9).

Texto (JSON, campo `t`):

| Direção | `t` | Conteúdo |
|---|---|---|
| → | `hello` | user agent, lista de câmeras |
| → | `config` | `codec`, `w`, `h`, `fps`, `bitrate` — enviado a cada (re)configuração do encoder; o próximo binário é keyframe |
| → | `caps` | capabilities e settings atuais do track (zoom, torch, foco, exposição) |
| → | `stats` | a cada 1 s: fps capturado/codificado, descartados, bitrate real, fila, bateria, visibilidade |
| → | `pong` | eco do `ts` do servidor + relógio do celular |
| ← | `settings` | settings completos (o celular aplica o diff) |
| ← | `key` | pedido de keyframe |
| ← | `ping` | `ts` do servidor, para offset de relógio (amostra de menor RTT) |
| ← | `replaced` | outro produtor assumiu; o celular não reconecta sozinho |

Invariantes: após `config`, o servidor descarta deltas até o primeiro keyframe e pede `key`. Mensagem maior que 4 MiB fecha a conexão. 5 s sem mensagem fecha a conexão.

### WebSocket `/ws/ctl` (painel ↔ daemon)

← `state` a 2 Hz e a cada mudança: settings, celular (conectado, modelo, via USB ou Wi-Fi, caps, stats), pipeline (codec, resolução de entrada, fps de saída, latência decode e ponta-a-ponta, backlog, resyncs), saída (dispositivo, formato, erro), adb (encontrado, aparelhos, reverse), URLs de conexão.
→ `set` (patch de settings), `open` (abrir página no aparelho `serial`), `key`.

### HTTP

`GET /` e `/cam` (SPA), `GET /preview.mjpg` (multipart, ≤10 fps, 960×540, só com espectador), `GET /preview.jpg`, `GET /healthz`.

### CLI

`kaxcam [--device auto|/dev/videoN|file:PATH|none] [--size 1920x1080] [--fps 30] [--port 8787] [--tls-port 8788] [--no-lan] [--hwaccel none|vaapi|cuda] [--ffmpeg path] [--adb path]`
`file:PATH` grava frames crus em arquivo e existe para os testes.
Saída 0 em SIGINT/SIGTERM com drenagem; 1 em erro de configuração; 2 se o ffmpeg não existe.

### v4l2

Descoberta por `/sys/devices/virtual/video4linux/*/name` (prefere label `kaxcam`). `VIDIOC_G_FMT`/`VIDIOC_S_FMT` tipo OUTPUT: YU12, `field=NONE`, `bytesperline=W`, `sizeimage=W*H*3/2`, `colorspace=REC709`. `VIDIOC_S_PARM` com `1/fps`. Depois, um `write()` por frame.

Módulo: `v4l2loopback devices=1 video_nr=10 card_label=kaxcam exclusive_caps=1 max_buffers=2`.

## Segurança

Superfície: feed de câmera e controle do pipeline, expostos em loopback e (opcional) na LAN.

| STRIDE | Ameaça concreta | Mitigação |
|---|---|---|
| Spoofing | dispositivo na LAN se passa por celular ou painel | token de 256 bits obrigatório fora de loopback, comparado em tempo constante; vai no fragmento da URL do QR e segue na query do WS sob TLS |
| Spoofing | página maliciosa no browser do PC abre `ws://localhost:8787` | loopback só é confiável com `Host` ∈ {localhost, 127.0.0.1, [::1]} e `Origin` do mesmo host; cobre CSWSH e DNS rebinding |
| Tampering / Disclosure | sniff na Wi-Fi | TLS 1.2+ no listener da LAN; HTTP puro só em 127.0.0.1 |
| DoS | mensagem gigante, flood | teto de 4 MiB por mensagem, filas com limite, um produtor, deadlines de leitura |
| Elevation | injeção em comando adb/ffmpeg | argv fixo, sem shell; serial validado por regex; caminhos vindos só de flag/config local |
| Repudiation | — | log de conexão com origem e via; usuário único |

O daemon roda como usuário comum (grupo `video`). `sudo` só no script de setup.

## Erros e resiliência

| Falha | Detecção | Reação |
|---|---|---|
| Celular cai / página fecha | close ou 5 s de silêncio | Output repete último frame, standby após 1,5 s; celular reconecta com backoff 250 ms → 2 s e reenvia `config` + keyframe |
| Página vai para segundo plano | `visibilitychange` + stats | painel mostra "celular em segundo plano"; wake lock readquirido ao voltar |
| Decoder mais lento que a entrada | fila de entrada (16 AUs) cheia | modo resync: descarta até keyframe, pede `key` (no máx. 1 a cada 500 ms); a leitura do WS nunca bloqueia |
| Rede lenta | `bufferedAmount` > 250 ms de bitrate ou `encodeQueueSize` > 2 | celular descarta o frame antes de codificar |
| ffmpeg morre | `Wait()` retorna | reinício no próximo frame (mín. 300 ms entre tentativas) + pedido de keyframe |
| Sem `/dev/videoN` | descoberta falha | daemon sobe em modo sem saída; painel mostra o comando de correção; preview continua |
| Encoder H.264 sem `annexb` | `isConfigSupported` | formato `avc` + conversão AVCC→Annex B no worker |
| Sem H.264 por hardware | escada de codecs | VP9, depois VP8, via IVF |
| `S_FMT` recusado (EBUSY) ao mudar canvas | errno | mantém formato atual, erro no painel |

## Operação

- Log em stderr, uma linha por evento (conexão, config, resync, restart de decoder, erro de v4l2), sem frames.
- `/healthz`: 200 com `{output, phone, decoder}`.
- Métricas no painel: fps de entrada e saída, bitrate, latência decode, latência ponta-a-ponta, backlog do decoder, frames descartados no celular, resyncs, bateria.
- Shutdown: fecha listeners, encerra ffmpeg, escreve um último frame de standby, fecha o fd.
- `scripts/setup.sh` idempotente: pacotes (`v4l2loopback-dkms`, `ffmpeg`, `adb`), `/etc/modules-load.d` e `/etc/modprobe.d`, grupo `video`, aviso de Secure Boot/MOK. Unit systemd de usuário opcional.

## Testes

- **Unidade (Go):** framing WebSocket (máscara, fragmentação, controle, limites), utilitários NAL (keyframe, strip/append de AUD), writer IVF, regras de auth/Host/Origin, merge de settings.
- **Integração (Go + ffmpeg):** stream sintético libx264/libvpx → Pipeline → sink em arquivo; verifica contagem 1:1, latência do estágio, resync por overflow, restart após kill do ffmpeg.
- **Ponta a ponta (workspace):** Chrome headless com câmera falsa abre `/cam` → daemon → `/preview.jpg` não-preto e stats coerentes; reconexão forçada.
- **No aparelho (manual, checklist no README):** `ioctl` real do v4l2loopback, `adb reverse`, Discord/Meet/OBS/Firefox enxergando o dispositivo, rotação, lanterna/zoom, 30 min de sessão sem deriva de latência. Estes dois primeiros itens não são testáveis no ambiente de build (sem módulo de kernel e sem aparelho).

## Sequência de implementação

1. **Fundação:** WebSocket stdlib, config/token/cert, servidor com auth, Pipeline + teste de latência.
2. **Núcleo (MVP):** Output v4l2 + standby, página `/cam` (captura, worker, backpressure, reconexão), painel com preview/estado/settings, QR.
3. **Endurecimento:** adb (reverse, abrir página), resync, restart de decoder, modo sem saída, setup.sh, systemd, README.
4. **Controles de câmera:** zoom, lanterna, foco, exposição; modo blackout; manifest PWA.

Adiados: aceleração por hardware no decode (só se o painel mostrar decode > 15 ms no desktop real); microfone; fonte scrcpy.

## MVP e futuro

- **MVP:** itens 1–3.
- **v1.0:** item 4.
- **v1.1:** microfone como fonte PipeWire, fonte scrcpy (tela apagada), vaapi/nvdec, HEVC/AV1, ícone de bandeja, pacote .deb.

## Premissas (não bloqueiam; corrigir se estiverem erradas)

- Chrome ≥ 107 em Android 10+.
- Consumidores principais: Discord, Meet e OBS.
- ffmpeg ≥ 6.0 no PC.

## Log de decisões

| Decisão | Escolha | Alternativas | Motivo |
|---|---|---|---|
| Transporte | WebCodecs + WebSocket | WebRTC | qualidade fixa, teto de latência, uma porta, funciona por `adb reverse` |
| Daemon | Go stdlib | Node/TS, Python | ioctl + binário único; sem dependência de rede no build |
| Decode | ffmpeg processo | cgo libavcodec, GStreamer | binário estático; latência medida em 8 ms |
| Saída | writer próprio sempre vivo | ffmpeg `-f v4l2`, `keep_format`/timeout do módulo | única forma de o consumidor nunca perder a câmera |
| Lado do celular | PWA | app nativo | escolha do usuário; zero instalação |
| Auth | token na LAN, loopback com checagem de Host/Origin | sem auth | feed de câmera na rede local |
