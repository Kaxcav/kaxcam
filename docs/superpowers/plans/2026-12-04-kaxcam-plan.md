# kaxcam — Plano de implementação

**Spec:** `docs/superpowers/specs/2026-12-04-kaxcam-design.md` (aprovado em 2026-12-04)
**Para:** agente construtor. Execute em ordem as tarefas do seu despacho (T01 → T16 no total). Cada tarefa termina quando o **Aceite** passa.

O spec diz o quê e por quê. Este plano diz como, e fixa os contratos. Onde o plano traz um valor exato (argv, constante, layout de bytes), use o valor exato: todos foram medidos ou conferidos contra os headers do kernel.

## Regras que valem para todas as tarefas

1. **Go 1.24+, só biblioteca padrão.** `go.mod` não tem `require`. `go list -m all` imprime uma linha.
2. **Front:** Vite + React + TypeScript + Tailwind v4 + shadcn/ui + tema tweakcn, com pnpm. Sem CDN, sem fonte externa: o celular pode estar só no cabo, sem internet.
3. **Contratos congelados:** protocolo WebSocket, argv do ffmpeg, constantes v4l2, regras de auth. Se precisar mudar um, pare, registre em `docs/DESVIOS.md` (o quê, por quê, medição) e siga só se o aceite da tarefa continuar passando.
4. **Sem stub.** Nada de `TODO`, função vazia ou teste pulado sem motivo escrito no próprio teste.
5. **Git:** não rode git. A entrega fica como alteração na pasta e o dono commita. Como não há commit por tarefa, registre o avanço em `docs/RELATORIO.md` ao fim de cada fase.
6. **Retomável:** antes de cada tarefa rode o Aceite dela; se já passa, pule. O build roda em quatro despachos (`scripts/despachar.sh`: T01–T05, T06–T10, T11–T13, T14–T16) e uma fase pode ser repetida.
7. **Pare e pergunte** se: um aceite não passa após duas tentativas com abordagens diferentes; uma dependência de sistema não existe; algo exigiria `sudo` fora do `scripts/setup.sh`.

## Layout

```
go.mod                      module github.com/Kaxcav/kaxcam
cmd/kaxcam/main.go          flags, wiring, sinais
internal/ws/                WebSocket servidor (RFC 6455)
internal/config/            settings, token, caminhos
internal/tlscert/           certificado autoassinado
internal/auth/              regra loopback / token
internal/h264/  internal/ivf/
internal/pipeline/          processo ffmpeg, fila, resync
internal/v4l2/              ioctl, descoberta, sinks
internal/output/            writer sempre vivo, standby, preview
internal/adb/               devices, reverse, abrir página
internal/hub/               estado, sessões, protocolo
internal/server/            HTTP(S), rotas, estáticos, MJPEG
web/                        app Vite; web/embed.go embute web/dist
scripts/setup.sh  scripts/kaxcam.service
tools/latency_probe.py      já existe; referência de medição
Makefile  README.md  AGENTS.md
```

---

## T01 — Esqueleto

- `go.mod`, `.gitignore` (`bin/`, `web/node_modules/`, `*.yuv`, `web/dist/*`, `!web/dist/.gitkeep`).
- `web/embed.go`: `//go:embed all:dist` exportando `web.Dist embed.FS`. Versione `web/dist/.gitkeep` para o `go build` funcionar antes do front existir, e mantenha uma cópia em `web/public/.gitkeep` (o Vite recopia `public/` a cada build, então o arquivo sobrevive). Sem `index.html` embutido, o servidor responde 503 com "rode make web".
- `Makefile`: `web` (pnpm install + build), `build` (web + `go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/kaxcam ./cmd/kaxcam`), `test` (`go vet ./... && go test -race ./...`), `e2e`, `run`, `install` (copia para `~/.local/bin`), `probe` (`tools/latency_probe.py`).

**Aceite:** `go build ./... && go vet ./...` limpo; `go list -m all | wc -l` = 1.

## T02 — `internal/ws`

Servidor RFC 6455 sem extensões.

```go
func Upgrade(w http.ResponseWriter, r *http.Request) (*Conn, error)
func (c *Conn) Read() (op Opcode, payload []byte, err error) // mensagem completa; payload válido até o próximo Read
func (c *Conn) WriteText(p []byte) error
func (c *Conn) WriteBinary(p []byte) error
func (c *Conn) WriteJSON(v any) error
func (c *Conn) Close(code int, reason string) error
func (c *Conn) SetReadLimit(n int64)
func (c *Conn) SetReadDeadline(t time.Time) error
```

- Handshake: exige `GET`, `Upgrade: websocket`, `Connection` contendo `upgrade`, `Sec-WebSocket-Version: 13`, `Sec-WebSocket-Key`. Resposta `Sec-WebSocket-Accept = base64(sha1(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))`. Use `http.Hijacker` e **leia do `bufio.Reader` que o Hijack devolve** (pode haver bytes já lidos).
- Leitura: frames do cliente têm que vir mascarados (senão fecha 1002); RSV1-3 = 0 (senão 1002); comprimentos de 7, 16 e 64 bits; remonta fragmentos; frames de controle ≤ 125 bytes, não fragmentados, podem chegar no meio de uma mensagem fragmentada; `ping` → responde `pong` com o mesmo payload; `close` → ecoa e retorna erro `*CloseError`. Mensagem acima do limite → fecha 1009.
- Escrita: sem máscara, um mutex serializa escritores, deadline de 5 s por escrita. Frame único por mensagem.
- Reaproveite o buffer de leitura entre mensagens (chegam ~30 binários/s de dezenas de KB).

**Aceite:** `go test -race ./internal/ws` com cliente de teste sobre `net.Pipe`/`httptest`: texto e binário mascarados; mensagem fragmentada em 3; ping no meio da fragmentação; payloads de 125, 126, 65 535, 65 536 e 1 MiB; acima do limite → 1009; frame sem máscara → 1002; handshake de close nos dois sentidos; handshake recusado sem `Sec-WebSocket-Key`.

## T03 — `config`, `tlscert`, `auth`

**config**
- Diretório: `$KAXCAM_CONFIG_DIR` ou `os.UserConfigDir()/kaxcam`, modo 0700. Arquivos 0600, escrita atômica (tmp + rename).
- `Settings` (JSON camelCase) e padrões: `camera:""`, `facing:"environment"`, `width:1920`, `height:1080`, `fps:30`, `bitrate:0`, `codec:"auto"`, `fit:"cover"`, `rotate:0`, `mirror:false`, `range:"auto"`, `outWidth:1920`, `outHeight:1080`, `outFps:30`, `autoOpen:false`. Campo `track` (`map[string]any`) vive só em memória.
- `Patch(raw map[string]json.RawMessage) (changed []string, err error)` com lista branca e validação: `width` 320–3840 e `height` 240–2160 pares; `fps` ∈ {15,24,30,60}; `bitrate` 0 ou 500 000–40 000 000; `codec` ∈ {auto,h264,vp9,vp8}; `facing` ∈ {environment,user}; `fit` ∈ {cover,contain}; `rotate` ∈ {0,90,180,270}; `range` ∈ {auto,full,limited}; `outWidth`×`outHeight` ∈ {1280×720, 1920×1080}; `outFps` ∈ {30,60}. Campo desconhecido ou valor inválido → erro, nada aplicado. Trocar `camera` ou `facing` zera `track`.
- Token: 32 bytes de `crypto/rand`, base64url sem padding, criado na primeira execução.

**tlscert**
- ECDSA P-256 autoassinado, validade 5 anos, SAN: `localhost`, hostname, `hostname.local`, `127.0.0.1`, `::1`, IPs não-loopback atuais. Gera uma vez; se os arquivos existem e parseiam, reutiliza sempre.

**auth**
```go
func Check(r *http.Request, token string) bool
```
- IP remoto loopback: verdadeiro só se o hostname de `r.Host` ∈ {`localhost`, `127.0.0.1`, `::1`} **e** (`Origin` ausente **ou** host do `Origin` == `r.Host`).
- IP remoto não-loopback: verdadeiro só se o token (query `k` ou `Authorization: Bearer`) confere via `subtle.ConstantTimeCompare`.
- Protegidos: `/ws/*`, `/preview.*`. Públicos: SPA, assets, manifest, `/healthz`.

**Aceite:** testes de tabela: loopback + `Host: evil.com` → falso; loopback + `Origin: http://evil.com` → falso; loopback limpo → verdadeiro; LAN sem token → falso; LAN com token errado do mesmo tamanho → falso; LAN com token certo → verdadeiro. Patch inválido não altera nada. Reabrir o cert devolve o mesmo fingerprint.

## T04 — `h264`, `ivf`

- `h264.IsKeyframe(au []byte) bool`: varre start codes (`00 00 01` e `00 00 00 01`), verdadeiro se houver NAL tipo 5.
- `h264.StripLeadingAUD(au []byte) []byte`: remove NAL tipo 9 do início, se houver.
- `h264.AUD = []byte{0,0,0,1,0x09,0xF0}`.
- `ivf.Header(fourcc string, w, h int) [32]byte`: `"DKIF"`, `u16 0`, `u16 32`, fourcc, `u16 w`, `u16 h`, `u32 1000` (den), `u32 1` (num), `u32 0`, `u32 0`. Little-endian.
- `ivf.FrameHeader(size uint32, ptsMs uint64) [12]byte`: `u32 size`, `u64 pts`.
- fourcc: `VP80`, `VP90`.

**Aceite:** testes unitários com vetores fixos.

## T05 — `internal/pipeline`

```go
type StreamCfg struct{ Codec string; W, H, FPS int } // h264 | vp8 | vp9
type Transform struct{ Fit string; Rotate int; Mirror bool; Range string }
type Canvas    struct{ W, H int }
func BuildArgs(s StreamCfg, t Transform, c Canvas, hwaccel string) []string
```

**argv exato** (ordem importa; cada item foi medido — ver `tools/latency_probe.py`):

```
-hide_banner -loglevel warning -nostdin
[-hwaccel <vaapi|cuda>]                       # só se hwaccel != none
-flags low_delay -probesize 32 -analyzeduration 0 -thread_type slice
-f <h264|ivf> -i pipe:0
-vf <cadeia>
-fps_mode passthrough -threads 1 -f rawvideo pipe:1
```

Três invariantes de latência, cada uma coberta por teste:

| Regra | Sem ela |
|---|---|
| **Nunca** `-fflags nobuffer` | o decoder perde o primeiro GOP inteiro |
| H.264: escrever `StripLeadingAUD(au)` + `h264.AUD` **no mesmo `Write`** | +1 frame (parser espera o próximo AU) |
| `-threads 1` **depois** do `-i` (lado da saída) | +1 frame (frame threading do encoder rawvideo) |

Sem `-probesize 32 -analyzeduration 0` a partida leva centenas de ms. VP8/VP9: `ivf.Header` uma vez, depois `FrameHeader` + payload no mesmo `Write`.

**Cadeia `-vf`** (48 combinações validadas no ffmpeg 6.1):

```
<rot><mir>scale=W:H:force_original_aspect_ratio=<increase|decrease>:flags=bilinear<rng>:out_range=tv:out_color_matrix=bt709,<crop=W:H | pad=W:H:(ow-iw)/2:(oh-ih)/2:black>,format=yuv420p
```
- `rot`: 0 → vazio; 90 → `transpose=1,`; 180 → `hflip,vflip,`; 270 → `transpose=2,`
- `mir`: `hflip,` se espelhado
- `fit`: `cover` → `increase` + `crop`; `contain` → `decrease` + `pad`
- `rng`: `auto` → vazio; `full` → `:in_range=pc`; `limited` → `:in_range=tv`

**Decoder** (um processo ffmpeg):
- `Feed(key bool, payload []byte) bool` nunca bloqueia: copia o payload para uma fila de 16 entradas consumida por uma goroutine que escreve no stdin. Fila cheia → `false`.
- Goroutine de saída: `io.ReadFull` de `W*H*3/2` bytes por frame, entrega via callback `onFrame(buf []byte) (recycle []byte)`; buffers reciclados, sem alocação por frame em regime.
- FIFO de instantes de entrada; a cada frame de saída, desempilha e registra `decodeMs`. Entrada com mais de 3 s na fila é descartada (frame que o decoder não emitiu). `Backlog()` = tamanho da FIFO.
- stderr do ffmpeg → log com prefixo `ffmpeg:`. Ao fechar o stdin o ffmpeg registra `no frame!` uma vez (o AUD final vira um AU vazio): esperado, não logar como erro.
- `Close()`: fecha stdin, espera 500 ms, `Kill`.

**Pipeline** (dono do decoder):
- `Configure(StreamCfg)` reinicia o decoder e marca `needKey`.
- `SetTransform(Transform)` / `SetCanvas(Canvas)`: se rodando, reinicia e marca `needKey`.
- `Feed(key bool, captureMs float64, payload []byte)`: com `needKey`, descarta deltas e chama `RequestKey()`; keyframe limpa `needKey`. `Decoder.Feed` devolveu `false` → entra em resync (`needKey = true`, `resyncs++`, `RequestKey()`).
- `RequestKey` é um callback, limitado a 1 chamada a cada 500 ms.
- Processo morreu: no próximo `Feed`, reinicia se passaram ≥ 300 ms da última tentativa; `restarts++`; `needKey = true`.
- `Stats()`: codec, entrada W×H, fps de entrada/saída, `decodeMs` e `e2eMs` (média móvel das últimas 120 amostras), backlog, resyncs, restarts.

**Aceite** (`go test -race ./internal/pipeline`; os de integração pulam com mensagem se o ffmpeg não tiver libx264/libvpx):
- `TestBuildArgs`: tabela cobrindo rot × mir × fit × range, sem `nobuffer` em nenhum caso, `-threads 1` após `-i`.
- `TestDecoderLatencyH264`: 90 frames 1280×720 gerados como no probe (`-bf 0 -threads 1 -x264-params aud=0:repeat-headers=1:sliced-threads=0:slices=1`), alimentados a 30 fps. Exige **todos** os frames emitidos até 300 ms após o último envio e mediana < 16 ms (`KAXCAM_LAT_BUDGET_MS` sobrepõe).
- `TestDecoderLatencyVP8`: idem via IVF (`libvpx -deadline realtime -lag-in-frames 0`).
- `TestResyncOnOverflow`: decoder falso (script que lê o stdin devagar) → `Feed` passa a devolver `false`, pipeline pede keyframe e descarta deltas até recebê-lo.
- `TestRestartAfterKill`: mata o processo; o próximo `Feed` reinicia e pede keyframe.
- `make probe` termina com `OK`.

## T06 — `internal/v4l2`

Constantes conferidas contra `linux/videodev2.h` em x86_64 (iguais em arm64). Arquivo com build tag `linux`.

```go
const (
    vidiocQueryCap = 0x80685600
    vidiocGFmt     = 0xC0D05604
    vidiocSFmt     = 0xC0D05605
    vidiocSParm    = 0xC0CC5616
    bufTypeVideoOutput = 2
    fieldNone          = 1
    colorspaceRec709   = 3
    pixFmtYUV420       = 0x32315559 // 'YU12'
)

type capability struct { // 104 bytes
    Driver [16]byte; Card [32]byte; BusInfo [32]byte
    Version, Capabilities, DeviceCaps uint32; _ [3]uint32
}
type pixFormat struct { // 48 bytes
    Width, Height, PixelFormat, Field, BytesPerLine, SizeImage,
    Colorspace, Priv, Flags, YcbcrEnc, Quantization, XferFunc uint32
}
type format struct { // 208 bytes; a union começa no offset 8
    Type uint32; _ uint32; Pix pixFormat; _ [152]byte
}
type streamparm struct { // 204 bytes; a union começa no offset 4
    Type, Capability, OutputMode, TpfNum, TpfDen, ExtendedMode, WriteBuffers uint32; _ [176]byte
}
```

- `ioctl` via `syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(unsafe.Pointer(&v)))`.
- `Find(label string) (string, error)`: lê `/sys/devices/virtual/video4linux/video*/name`; devolve o `/dev/videoN` cujo nome == label; se nenhum, o primeiro virtual; se nenhum, erro com a mensagem `rode scripts/setup.sh`.
- `Open(path string, w, h, fps int) (*Device, error)`: `O_RDWR`; `QUERYCAP` (loga driver e card); `G_FMT` com `Type=2`; preenche `Width`, `Height`, `PixelFormat=YU12`, `Field=1`, `BytesPerLine=w`, `SizeImage=w*h*3/2`, `Colorspace=3`; `S_FMT`; confere que o kernel devolveu os mesmos `Width/Height/PixelFormat` e `SizeImage ≥ w*h*3/2`, senão erro; `S_PARM` com `Type=2`, `TpfNum=1`, `TpfDen=fps` (falha aqui só gera aviso).
- `WriteFrame(b []byte) error`: um `write` por frame; repete em `EINTR`; escrita curta é erro.
- Interface `Sink { WriteFrame([]byte) error; Close() error }` com `Device`, `FileSink` (`--device file:/caminho`, acrescenta frames crus) e `NullSink` (`--device none`).

**Aceite:** teste com `unsafe.Sizeof` = 104, 48, 208, 204 e `unsafe.Offsetof(format{}.Pix)` = 8; `FileSink` grava N×`W*H*3/2` bytes; `Find` testado com sysfs falso (raiz injetável).

## T07 — `internal/output`

- Estados: `none` (sem sink), `live` (frame novo há < 1/fps × 2), `hold` (repetindo o último), `standby`.
- `Push(frame []byte) (recycle []byte)`: assume o buffer, acorda o writer, devolve um buffer livre.
- Writer (única goroutine que toca o sink): escreve cada frame novo **na chegada**; ocioso, reescreve o último a cada `1/fps`; após 1,5 s sem frame novo, passa a escrever o standby; no shutdown escreve o standby uma vez e fecha.
- Standby procedural em YUV limitado, sem asset e sem ffmpeg: fundo Y=24, U=V=128; glifo de câmera centralizado feito de retângulos; textos `KAXCAM` e `aguardando celular` com fonte bitmap 5×7 embutida no código, escalada por inteiro conforme o canvas, Y=200.
- `Reconfigure(w, h, fps)`: fecha e reabre o sink com o novo formato; em erro mantém o anterior e expõe `error` no estado.
- Preview: `JPEG() ([]byte, uint64)` devolve o quadro atual subamostrado por 2 (1920×1080 → 960×540) como `image.YCbCr` 4:2:0, qualidade 70, com LUT expandindo faixa limitada → cheia (Y: `(y-16)*255/219`, C: `(c-128)*255/224+128`, com clamp). Cache por número de sequência: sem frame novo, não recodifica.

**Aceite:** com sink falso e relógio injetável: frame novo é escrito imediatamente; cadência de repetição = fps; standby após 1,5 s; nunca há duas escritas concorrentes; todo `WriteFrame` recebe exatamente `W*H*3/2` bytes; `JPEG()` de um frame de barras decodifica com dimensões 960×540.

## T08 — `internal/hub`

Estado único e os dois protocolos. Nomes de campo JSON são contrato com o front (`web/src/lib/protocol.ts` espelha estes tipos).

**`/ws/cam`** — limite de leitura 4 MiB, deadline de leitura 5 s renovado a cada mensagem. Um produtor: ao aceitar um novo, envia `{"t":"replaced"}` ao antigo e fecha com 4000.

Binário: `flags u8` (bit 0 = keyframe) · `captureMs float64 big-endian` · payload. Menos de 10 bytes → ignora.

| Dir | Mensagem |
|---|---|
| → | `{"t":"hello","ua":string,"cameras":[{"id","label","facing"}]}` |
| → | `{"t":"config","codec":"h264"\|"vp9"\|"vp8","w":int,"h":int,"fps":int,"bitrate":int}` → `Pipeline.Configure` |
| → | `{"t":"caps","caps":object,"current":object}` |
| → | `{"t":"stats","capFps","encFps","dropped","kbps","queue","buffered","visible":bool,"battery":{"level","charging"}\|null}` |
| → | `{"t":"pong","ts":number,"now":number}` |
| ← | `{"t":"settings","settings":Settings}` logo após o `hello` e a cada mudança |
| ← | `{"t":"key"}` |
| ← | `{"t":"ping","ts":number}` a cada 2 s |
| ← | `{"t":"replaced"}` |

Offset de relógio: `rtt = agora − ts`; `offset = now − (ts + rtt/2)`; guarda a amostra de menor RTT das últimas 10. `e2eMs = agoraServidor − (captureMs − offset)`, calculado quando o frame sai do decoder.

`via`: IP remoto loopback → `"usb"`, senão `"lan"`.

**`/ws/ctl`** — recebe `state` na conexão, a cada 500 ms e a cada mudança:

```json
{"t":"state","version":"0.1.0",
 "settings":{},
 "phone":{"connected":true,"via":"usb","remote":"127.0.0.1","ua":"","cameras":[],"caps":{},"current":{},"stats":{}},
 "pipeline":{"codec":"h264","inW":1920,"inH":1080,"fpsIn":30,"fpsOut":30,"decodeMs":8.1,"e2eMs":45,"backlog":0,"resyncs":0,"restarts":0},
 "output":{"device":"/dev/video10","label":"kaxcam","w":1920,"h":1080,"fps":30,"state":"live","error":""},
 "adb":{"found":true,"devices":[{"serial":"","model":"","state":"device","reversed":true}]},
 "urls":{"usb":"http://localhost:8787/cam","lan":["https://192.168.0.10:8788/cam#k=TOKEN"]}}
```

Comandos: `{"t":"set","patch":{}}` (aplica `config.Patch`; persiste; reenvia `settings` ao celular; `fit/rotate/mirror/range` → `Pipeline.SetTransform`; `outWidth/outHeight/outFps` → `Output.Reconfigure` + `Pipeline.SetCanvas`; erro volta como `{"t":"error","message":string}`), `{"t":"set","track":{}}` (mescla em `settings.track`, só memória), `{"t":"open","serial":string}`, `{"t":"key"}`.

**Aceite:** testes com `httptest` + cliente `ws` de teste: segundo produtor derruba o primeiro com `replaced`; `config` seguido de delta gera `key` e nenhum `Feed`; `set` inválido devolve `error` e não altera o estado; `set` de `rotate` chega ao celular como `settings` e reinicia o decoder; 5 s de silêncio fecham a conexão.

## T09 — `internal/server` e `cmd/kaxcam`

- Dois `http.Server`: HTTP em `127.0.0.1:<port>`; HTTPS em `0.0.0.0:<tls-port>` com TLS ≥ 1.2 e **HTTP/2 desligado** (`TLSNextProto` = mapa vazio não-nulo), porque o upgrade de WebSocket usa Hijack. `--no-lan` não sobe o segundo.
- Rotas: `/` e `/cam` → `index.html` (`Cache-Control: no-cache`); `/assets/*` com `immutable`; `/ws/cam`, `/ws/ctl`, `/preview.mjpg`, `/preview.jpg` atrás de `auth.Check` (401 se falhar); `/healthz` → `{"output":…,"phone":…,"decoder":…}`.
- MJPEG: `multipart/x-mixed-replace; boundary=frame`, no máximo 10 fps, só envia quando o número de sequência muda, encerra com o contexto do request.
- Cabeçalhos: `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, CSP `default-src 'self'; connect-src 'self' ws: wss:; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; worker-src 'self' blob:`.
- Flags: `--device auto|/dev/videoN|file:PATH|none`, `--size 1920x1080`, `--fps 30`, `--port 8787`, `--tls-port 8788`, `--no-lan`, `--hwaccel none|vaapi|cuda`, `--ffmpeg`, `--adb`, `--version`. Flags sobrepõem o `config.json` só naquela execução.
- Partida: ffmpeg ausente → mensagem e exit 2. Dispositivo ausente em `auto` → aviso com o comando de setup e segue com `NullSink` (estado `none`).
- Log com `log/slog` em stderr. Imprime na partida as URLs USB e LAN.
- `SIGINT`/`SIGTERM`: fecha listeners, fecha WebSockets com 1001, encerra o decoder, escreve standby, fecha o sink, exit 0.

**Aceite:** `bin/kaxcam --device none --no-lan --port 18787` sobe; `curl -s localhost:18787/healthz` responde; `curl -s -H 'Host: evil.com' localhost:18787/preview.jpg` → 401; `curl -s localhost:18787/preview.jpg | file -` → JPEG 960×540 (standby); `kill -TERM` sai com 0 em menos de 2 s.

## T10 — `internal/adb`

- Localiza: flag, `PATH`, `~/Android/Sdk/platform-tools/adb`. Não achou → `found:false`, sem polling.
- A cada 2 s: `adb devices`; parse das linhas `serial\tstate`. Serial tem que casar `^[A-Za-z0-9._:\-]+$`.
- Aparelho que entra em `device`: `adb -s S reverse tcp:<port> tcp:<port>`; modelo por `adb -s S shell getprop ro.product.model` (cache por serial). Com `autoOpen`, chama `Open` nessa transição e só nela.
- `Open(serial)`: `adb -s S shell am start -a android.intent.action.VIEW -d http://localhost:<port>/cam -p com.android.chrome -e com.android.browser.application_id dev.kaxcav.kaxcam`; se a saída contiver `Error`, repete sem `-p com.android.chrome`.
- Todo comando com `exec.CommandContext`, timeout 3 s, argv fixo, sem shell local.

**Aceite:** testes com um `adb` falso (script no `PATH` do teste que registra o argv e imprime saídas fixas): parse de `device`/`unauthorized`/`offline`; `reverse` chamado uma vez por conexão; serial inválido rejeitado antes do exec; fallback do `Open`.

## T11 — Front: base

```bash
pnpm create vite@latest web --template react-ts
cd web
pnpm add tailwindcss @tailwindcss/vite
pnpm add -D @types/node
```
- `vite.config.ts`: plugins `react()` e `tailwindcss()`, alias `@` → `./src`, `server.proxy` de `/ws` (ws: true), `/preview.mjpg`, `/preview.jpg`, `/healthz` para `http://localhost:8787`.
- `tsconfig.json` e `tsconfig.app.json`: `baseUrl: "."`, `paths: {"@/*": ["./src/*"]}`.
- `src/index.css`: `@import "tailwindcss";` (o init do shadcn completa).
```bash
pnpm dlx shadcn@latest init            # base neutral, CSS variables
pnpm dlx shadcn@latest add button card badge slider switch select tabs label separator tooltip sonner skeleton alert toggle-group
pnpm dlx shadcn@latest search @tweakcn -q supabase   # confirme o nome do item
pnpm dlx shadcn@latest add @tweakcn/supabase         # tema: escuro, neutro, um acento verde
pnpm add qrcode.react
```
- Se o tema importar fonte do Google, remova o import e use a pilha do sistema. `<html class="dark">` fixo.
- Direção visual: ferramenta de bancada. Denso, escuro, **um** acento reservado para "AO VIVO"; sem gradiente, sem glass; números com `tabular-nums`; todo estado vazio traz a instrução do próximo passo. Pode partir de um block do shadcn para o shell do painel se encaixar.
- Roteamento por `location.pathname`: `/cam` → `CamPage` (lazy), resto → `Dashboard` (lazy).
- `src/lib/protocol.ts`: tipos de T08. `src/lib/socket.ts`: WebSocket com reconexão (250 → 500 → 1000 → 2000 ms, zera ao abrir).

**Aceite:** `pnpm build` gera `web/dist`; `grep -rEo "https?://[^\"' )]+" web/dist | grep -v w3.org` vazio (nada externo); `make build` produz `bin/kaxcam` servindo o front.

## T12 — Front: página do celular (`/cam`)

**Main thread**
- Token: `#k=…` do hash → `localStorage["kaxcam.k"]`, depois `history.replaceState` remove o hash. URL do WS: `${wss|ws}://${host}/ws/cam` + `?k=` se houver token.
- Pré-checagem com mensagem acionável: sem `isSecureContext` → "Use o cabo (localhost) ou o link https do QR"; sem `VideoEncoder` ou `MediaStreamTrackProcessor` → "Abra no Chrome".
- Captura: `getUserMedia({audio:false, video:{deviceId|facingMode, width:{ideal}, height:{ideal}, frameRate:{ideal}}})`. Depois da permissão, `enumerateDevices()` para a lista do `hello`.
- `new MediaStreamTrackProcessor({track, maxBufferSize: 1})`; transfira `processor.readable` para o worker (`postMessage(msg, [readable])`).
- `settings` recebido → diff: mudou `camera/facing/width/height/fps` → para os tracks e recomeça a captura; mudou `bitrate/codec` → manda reconfigurar o encoder; `track` → `track.applyConstraints({advanced:[patch]})`. Após cada (re)início envie `caps` com `getCapabilities()` e `getSettings()` filtrados em `zoom, torch, focusMode, focusDistance, exposureMode, exposureCompensation, whiteBalanceMode, colorTemperature, iso`.
- Wake lock: `navigator.wakeLock.request("screen")` ao iniciar e a cada `visibilitychange` para visível. Ao voltar a ficar visível com track `ended`, recomeça a captura.

**Worker** (dono do WebSocket e do `VideoEncoder`)
- Laço: `reader.read()` → `frame`. Sem socket aberto → `frame.close()`. Se `encoder.encodeQueueSize > 2` **ou** `ws.bufferedAmount > bitrate/8*0.25` → `dropped++`, `frame.close()`. Senão `encoder.encode(frame, {keyFrame})` e `frame.close()`.
- `keyFrame` verdadeiro: primeiro frame após configurar, após `{"t":"key"}`, após reconectar, e a cada 2 s.
- `frame.displayWidth/Height` diferente do configurado (rotação) → reconfigura o encoder com as novas dimensões (arredondadas para par), envia `config`, próximo frame é keyframe.
- Escada de configuração, primeira que `VideoEncoder.isConfigSupported` aceitar. Para cada codec na ordem (`auto` = h264, vp9, vp8; codec fixo = só ele), tente `hardwareAcceleration` `prefer-hardware` e depois `no-preference`:
  - h264: `avc1.6400LL`, `avc1.4d00LL`, `avc1.42e0LL`, cada um com `avc:{format:"annexb"}` e depois `avc:{format:"avc"}`. `LL` pela resolução e fps: ≤ 1280×720@30 → `1f`; ≤ 1920×1080@30 → `28`; ≤ 1920×1080@60 → `2a`; ≤ 2560×1440@30 → `32`; ≤ 3840×2160@30 → `33`; acima → `34`.
  - vp9: `vp09.00.40.08` (≤ 1080p30), `vp09.00.41.08` (≤ 1080p60), `vp09.00.50.08` (acima).
  - vp8: `vp8`.
  - Comum: `width`, `height`, `bitrate` (0 → `round(w*h*fps*0.13)`, limitado a 1,5–30 Mbps), `framerate`, `latencyMode:"realtime"`.
- Saída: cabeçalho de 9 bytes (`flags`, `Float64` big-endian com o `captureMs` guardado num `Map` por `frame.timestamp` no momento do `encode`) + payload. `captureMs = performance.timeOrigin + performance.now()`.
- Formato `avc` (sem annexb): converta AVCC → Annex B (prefixos de `lengthSizeMinusOne+1` bytes viram `00 00 00 01`) e, em keyframe, prefixe SPS e PPS extraídos do `avcC` em `metadata.decoderConfig.description`.
- Reconexão com o backoff de T11; ao abrir: `hello`, `config`, keyframe. Em `replaced`, não reconecta; avisa a main thread.
- `pong` imediato a cada `ping`. `stats` a cada 1 s.

**UI** (shadcn): tela cheia escura; `<video muted playsInline autoPlay>` com o preview (ocultável); `Badge` de estado (AO VIVO, reconectando, sem permissão, outro aparelho assumiu + botão "retomar"); linha com resolução@fps, Mbps e descartados; botões: trocar câmera, lanterna (se `caps.torch`), parar/retomar, **apagar tela** (overlay preto com um ponto pulsando; toque sai). `manifest.webmanifest` com `display: standalone` e ícone SVG.

**Aceite:** coberto pelo T15. Manual no desktop: `chrome --use-fake-device-for-media-stream --use-fake-ui-for-media-stream http://localhost:8787/cam` mostra AO VIVO e o painel mostra o padrão de teste.

## T13 — Front: painel (`/`)

- Cabeçalho: nome, `Badge` de estado geral (AO VIVO / aguardando celular / sem dispositivo), caminho do dispositivo.
- Card de preview 16:9 com `<img src="/preview.mjpg">` e sobreposição: latência ponta-a-ponta, fps, Mbps.
- Abas:
  - **Câmera:** select de câmera; resolução (1280×720, 1920×1080, 2560×1440, 3840×2160); fps (24/30/60); bitrate (switch "auto" + slider 2–30 Mbps); codec; e, só se o `caps` trouxer: zoom (slider com min/max/step do aparelho), lanterna, foco, compensação de exposição.
  - **Saída:** enquadramento (cover/contain), rotação (0/90/180/270), espelho, faixa de cor, canvas (720p/1080p) e fps (30/60) com botão "aplicar".
  - **Conexão:** USB — estado do adb, aparelhos, botão "Abrir no celular"; Wi-Fi — QR (`qrcode.react`) e URL copiável, com a nota de que o Chrome vai pedir para aceitar o certificado uma vez.
- Faixa de métricas: decode ms, ponta-a-ponta ms, backlog, descartados, resyncs, bateria.
- Estados: `output.state == "none"` → `Alert` com `sudo ./scripts/setup.sh`; sem celular → passo a passo (cabo: ative depuração USB e clique em "Abrir no celular"; Wi-Fi: leia o QR); celular com `visible:false` → aviso "celular em segundo plano".
- Sliders enviam `set` com debounce de 150 ms; erro do servidor vira toast (`sonner`).

**Aceite:** `pnpm build` sem erro de tipo; com o daemon rodando e o Chrome de câmera falsa em `/cam`, o painel mostra preview ao vivo, e trocar rotação muda o preview em menos de 1 s.

## T14 — Setup, serviço, README

**`scripts/setup.sh`** (idempotente, `set -euo pipefail`, pede `sudo` só onde precisa):
1. `apt-get install -y v4l2loopback-dkms v4l2loopback-utils ffmpeg adb` (se `apt-get` existir; senão lista os pacotes e sai).
2. `/etc/modprobe.d/kaxcam.conf`: `options v4l2loopback devices=1 video_nr=10 card_label=kaxcam exclusive_caps=1 max_buffers=2`. `/etc/modules-load.d/kaxcam.conf`: `v4l2loopback`.
3. Módulo não carregado → `modprobe v4l2loopback`. Já carregado sem dispositivo `kaxcam` → `v4l2loopback-ctl add -n kaxcam -x 1 /dev/video10`; **não** descarregue um módulo em uso.
4. Confere `/dev/video10` e o nome em sysfs. Usuário fora do grupo `video` → `usermod -aG video` e aviso de novo login.
5. `mokutil --sb-state` com Secure Boot ligado e `modprobe` falhando → explica o registro da chave MOK.
6. `ufw` ativo → **imprime** `sudo ufw allow 8788/tcp`; não altera o firewall.

**`scripts/kaxcam.service`** (usuário): `ExecStart=%h/.local/bin/kaxcam`, `Restart=on-failure`, `WantedBy=default.target`.

**`README.md`:** início rápido por cabo e por Wi-Fi, tabela de problemas (câmera não aparece, imagem de lado, imagem lavada, latência subindo), e o checklist no aparelho do spec.

**Aceite:** `shellcheck scripts/setup.sh` limpo (se instalado); `bash -n scripts/setup.sh`.

## T15 — Ponta a ponta

`web/e2e/run.mjs` com `playwright-core` (devDependency) usando o Chrome do sistema (`channel: "chrome"` ou `KAXCAM_CHROME`).

1. Sobe `bin/kaxcam --device file:$TMP/out.yuv --no-lan --port 18787` com `KAXCAM_CONFIG_DIR=$TMP`.
2. Chrome headless com `--use-fake-device-for-media-stream --use-fake-ui-for-media-stream`; abre `http://localhost:18787/cam`.
3. Em até 10 s, lendo `/ws/ctl`: `phone.connected`, `output.state == "live"`, `pipeline.fpsOut ≥ 15`, `pipeline.decodeMs < 25`, `pipeline.backlog ≤ 2`.
4. `/preview.jpg` decodifica e não é uniforme (desvio-padrão da luma > 10).
5. Envia `set {rotate: 90}`; em até 2 s o estado volta a `live` e `restarts`/config refletem a troca.
6. Fecha a página; em até 3 s `output.state == "standby"`. Reabre; em até 5 s volta a `live`.
7. `out.yuv` tem tamanho múltiplo de `W*H*3/2`.

`make e2e` = build + este script, exit ≠ 0 em qualquer falha.

**Aceite:** `make e2e` passa três vezes seguidas.

## T16 — Fechamento

- `make build test e2e probe` verdes. `go vet` limpo. `go list -m all` com uma linha.
- `docs/RELATORIO.md`: o que foi feito por tarefa, saída resumida dos testes, números do probe e do e2e, tudo que está em `docs/DESVIOS.md`, e o que ficou para o checklist no aparelho (ioctl real do v4l2loopback e adb não são testáveis sem módulo de kernel e sem celular).

## Fora deste plano

Aceleração de decode por hardware além da flag `--hwaccel`, microfone, fonte scrcpy, empacotamento .deb, iOS.
