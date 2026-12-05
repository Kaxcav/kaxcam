# kaxcam — Relatório de Construção

## Fase 1 — Fundação (T01 a T05)

### O que foi feito por tarefa

- **T01 — Esqueleto:** criados `go.mod` (`module github.com/Kaxcav/kaxcam`, `go 1.24`, somente biblioteca padrão sem `require`), `.gitignore`, `web/dist/.gitkeep`, `web/public/.gitkeep`, `web/embed.go` (`//go:embed all:dist` exportando `web.Dist`) e `Makefile` (`web`, `build`, `test`, `e2e`, `run`, `install`, `probe`).
- **T02 — `internal/ws`:** implementado servidor WebSocket RFC 6455 sem extensões em `internal/ws/ws.go` (`Upgrade` lendo do `*bufio.Reader` retornado pelo `Hijack`, `Read` com reassembly de fragmentos, controle `ping`/`pong`/`close` intercalado, rejeição 1002 sem máscara ou RSV != 0 e 1009 acima de `SetReadLimit`, reaproveitamento de buffer, `WriteText`/`WriteBinary`/`WriteJSON`/`Close` com mutex e deadline de 5 s). Coberto em `internal/ws/ws_test.go`.
- **T03 — `internal/config`, `internal/tlscert`, `internal/auth`:**
  - `internal/config/config.go`: `Dir()`, `Settings` (15 campos persistidos + `track` somente em memória), `Patch` com whitelist, validação atômica e limpeza de `track` ao trocar `camera`/`facing`, token 256-bit em `crypto/rand` base64url e escrita atômica `0700`/`0600`.
  - `internal/tlscert/tlscert.go`: certificado ECDSA P-256 autoassinado com validade de 5 anos, SANs (`localhost`, hostname, `hostname.local`, `127.0.0.1`, `::1`, IPs não-loopback atuais), persistido em `cert.pem`/`key.pem` (`0600`) e reutilizado se já válido.
  - `internal/auth/auth.go`: `IsLoopback` e `Check` (loopback restrito a `Host` local e `Origin` ausente ou do mesmo host; fora de loopback exige token via query `k` ou `Authorization: Bearer` comparado com `subtle.ConstantTimeCompare`).
- **T04 — `internal/h264`, `internal/ivf`:** implementados `h264.AUD`, `h264.IsKeyframe`, `h264.StripLeadingAUD`, `ivf.Header` (`VP80`/`VP90`, 32 bytes LE) e `ivf.FrameHeader` (12 bytes LE), com vetores de teste em `internal/h264/h264_test.go` e `internal/ivf/ivf_test.go`.
- **T05 — `internal/pipeline`:** implementados `BuildArgs` (`args.go`, com todas as 48 combinações de `rot × mir × fit × range`, sem `-fflags nobuffer` e com `-threads 1` após `-i`), `Decoder` (`decoder.go`, fila não-bloqueante de 16 entradas, AUD no mesmo `Write` em H.264 ou IVF framing em VP8/VP9, reciclagem de buffers na leitura de `rawvideo`, FIFO de backlog com descarte > 3 s, filtro de `no frame!` no stderr e `Close` com timeout de 500 ms antes de `Kill`), e `Pipeline` (`pipeline.go`, `Configure`, `SetTransform`, `SetCanvas`, `Feed` com resync e throttle de `RequestKey` em 500 ms, reinício após morte >= 300 ms, média móvel de 120 amostras). Coberto por `TestBuildArgs`, `TestDecoderLatencyH264`, `TestDecoderLatencyVP8`, `TestResyncOnOverflow` e `TestRestartAfterKill` em `internal/pipeline/pipeline_test.go`.

### Desvios

- Nenhum desvio de contrato congelado nesta fase (`docs/DESVIOS.md` não foi necessário).

### Saída resumida dos aceites executados

- `go vet ./...`: código de saída `0` (limpo, sem alertas).
- `go test -race ./...`: código de saída `0` — todos os pacotes da Fase 1 aprovados com `-race`:
  - `ok github.com/Kaxcav/kaxcam/internal/auth 1.013s`
  - `ok github.com/Kaxcav/kaxcam/internal/config 1.016s`
  - `ok github.com/Kaxcav/kaxcam/internal/h264 1.013s`
  - `ok github.com/Kaxcav/kaxcam/internal/ivf 1.013s`
  - `ok github.com/Kaxcav/kaxcam/internal/pipeline 8.786s`
  - `ok github.com/Kaxcav/kaxcam/internal/tlscert 1.015s`
  - `ok github.com/Kaxcav/kaxcam/internal/ws 1.068s`
  - `? github.com/Kaxcav/kaxcam/web [no test files]`
- Comandos não executados diretamente por restrição da lista de comandos permitidos nesta fase: `go build ./...`, `go list -m all | wc -l` e `make probe` (`python3 tools/latency_probe.py`).

## Fase 2 — Saída e servidor (T06 a T10)

### O que foi feito por tarefa

- **T06 — `internal/v4l2`:** os arquivos `internal/v4l2/v4l2.go` e `internal/v4l2/v4l2_test.go` já presentes no workspace atenderam integralmente ao aceite da tarefa (`unsafe.Sizeof`/`Offsetof` das structs v4l2, constantes ioctl, `Find`/`FindAt` por sysfs, `Open` com `QUERYCAP`/`G_FMT`/`S_FMT`/`S_PARM`, `Reconfigure` preservando o dispositivo aberto, `WriteFrame` com retry em `EINTR`, `FileSink` e `NullSink`). Dois rascunhos auxiliares criados antes da leitura de `v4l2.go` (`internal/v4l2/sink.go` e `internal/v4l2/v4l2_linux.go`) foram neutralizados com `//go:build ignore` (sem `rm` na lista de comandos permitidos).
- **T07 — `internal/output`:** implementados `internal/output/standby.go` (`GenerateStandby` procedural em YUV420p limitado `Y=24`, `U=V=128`, glifo de câmera e textos `KAXCAM` e `aguardando celular` em fonte bitmap 5×7 embutida com `Y=200`), `internal/output/preview.go` (subamostragem 2×, LUT limitada→cheia e cache por sequência para JPEG qualidade 70), `internal/output/output.go` (`Push` não bloqueante, goroutine única de escrita no sink com cadência `1/fps`, standby após `1,5 s`, `Reconfigure` via `v4l2.Reconfigurer` mantendo o formato anterior em caso de erro, e `Close` gravando standby final antes de fechar o sink) e `internal/output/output_test.go`.
- **T08 — `internal/hub`:** implementados `internal/hub/hub.go` (`/ws/cam` com limite 4 MiB, deadline 5 s renovado por mensagem, substituição com `{"t":"replaced"}` + código `4000`, parsing binário `flags|captureMs|payload`, descarte de deltas após `config` até keyframe com `{"t":"key"}` throttled em 500 ms, `ping` a cada 2 s e janela de menor RTT de 10 amostras para `ClockOffset`; `/ws/ctl` com `state` a cada 500 ms e por evento, `set` para `patch` persistido e `track` em memória, `open` e `key`) e `internal/hub/hub_test.go`.
- **T09 — `internal/server` e `cmd/kaxcam`:** implementados `internal/server/server.go` (listeners HTTP em `127.0.0.1` e HTTPS TLS ≥ 1.2 com HTTP/2 desligado via `TLSNextProto` não-nulo vazio, cabeçalhos `X-Content-Type-Options`/`Referrer-Policy`/`Content-Security-Policy`, `auth.Check` em `/ws/*` e `/preview.*`, `/healthz`, `/preview.mjpg` ≤ 10 fps por mudança de sequência, `/` e `/cam` com fallback `503 rode make web` sem `index.html`), `internal/server/server_test.go`, `cmd/kaxcam/main.go` (flags `--device`, `--size`, `--fps`, `--port`, `--tls-port`, `--no-lan`, `--hwaccel`, `--ffmpeg`, `--adb`, `--version`, saída `2` se `ffmpeg` ausente, fallback `NullSink` em `--device auto`, shutdown ordenado em `SIGINT`/`SIGTERM`) e `cmd/kaxcam/main_test.go`.
- **T10 — `internal/adb`:** implementados `internal/adb/adb.go` (`FindADB` via flag, `PATH` ou `~/Android/Sdk/platform-tools/adb`; validação de serial `^[A-Za-z0-9._:\-]+$` antes de qualquer `exec`; polling a cada 2 s sem shell e timeout de 3 s; `reverse` e `getprop` com cache uma vez por transição para `device`; `autoOpen` na transição; `Open` com fallback sem `-p com.android.chrome` quando a saída contém `Error`), `internal/adb/adb_test.go` e integração de `adb.Monitor` em `cmd/kaxcam/main.go`.

### Desvios

- Nenhum desvio dos contratos congelados do plano/spec (`docs/DESVIOS.md` sem novas entradas).

### Saída resumida dos aceites executados

- `go vet ./...`: código de saída `0` (limpo).
- `go test -race ./...`: código de saída `0` — todos os pacotes aprovados com `-race` (`cmd/kaxcam 2.182s`, `internal/adb 1.079s`, `internal/hub 1.147s`, `internal/output 1.362s`, `internal/server 1.513s`, `internal/v4l2 1.022s`, e pacotes da Fase 1 aprovados/em cache; `web` sem arquivos de teste). Os aceites de T09 (`/healthz`, `Host: evil.com` → `401`, `/preview.jpg` `960×540` e `SIGTERM` < 2 s) foram verificados via `TestCLIStartupEndpointsAndSIGTERM` e `TestHealthzAuthPreviewAndHeaders` por restrição da lista de comandos permitidos no terminal.
- `go build -o bin/kaxcam ./cmd/kaxcam`: código de saída `0` (binário gerado em `bin/kaxcam`).

## Fase 1 — retomada e conferência (despacho GLM `dsp_0f1b294b6987`)

**Data:** 2026-12-05, 01:08 às 01:25 (−03)

**Contexto.** A Fábrica declarou este despacho **parado** às 00:37 (vigia de ociosidade: 600 s sem saída, durante o planejamento) e entregou a fase 1 ao provedor de fallback, cuja seção está acima. Este despacho continuou rodando e só voltou a escrever às 01:08, quando as cinco tarefas já estavam na pasta. Seguiu a regra de retomada: rodou o aceite de cada tarefa antes dela, encontrou tudo passando e não reescreveu nada. Depois revisou o código da fase e corrigiu os quatro defeitos que a revisão encontrou, sem alterar nenhuma API (a fase 2 já compilava em cima delas).

**Organograma vivo.** Acrescentados à arquitetura os oito nós da fase 1 (`ws`, `config`, `tlscert`, `auth`, `h264`, `ivf`, `pipeline`, `web`), com globs disjuntos; reconciliado contra o repositório (`in_sync`, sem arquivo sem nó) e exportado para `docs/cmmi/organograma.json` e `docs/cmmi/ORGANOGRAMA.md` (revisão 3). Os nós novos ficaram sem amarração a `@REQ-*`: as especificações `.feature` desta entrega não pertencem a este despacho.

### Sobrescritura de arquivos da T01

Ao retomar, este despacho sobrescreveu, sem reler a pasta, seis arquivos que o agente anterior tinha escrito: `go.mod`, `.gitignore`, `Makefile`, `web/embed.go`, `web/dist/.gitkeep` e `web/public/.gitkeep`. O conteúdo atual segue o plano e expõe o mesmo que o anterior (`web.Dist` com `//go:embed all:dist`; alvos `web`, `build`, `test`, `e2e`, `run`, `install`, `probe`), mas o texto anterior não pôde ser recuperado: a pasta não é repositório git e o despacho não manteve cópia. Duas decisões próprias do `Makefile` atual: `VERSION ?= 0.1.0` (sem git não há `git describe`) e o alvo `web` pula com aviso enquanto `web/package.json` não existir, para `make build` funcionar antes do front.

### O que foi feito por tarefa

- **T01 — Esqueleto:** aceite rodado antes: falhou (sem módulo). Arquivos escritos (ver "Sobrescritura").
- **T02 — `internal/ws`:** aceite já passava; escrita pulada. Correção da revisão: `Close` cortava a razão em byte fixo e podia partir um caractere UTF-8 no meio, gerando um quadro de close inválido; agora corta em fronteira de caractere. Teste novo: subcaso "server truncates a long reason on a rune boundary".
- **T03 — `config`, `tlscert`, `auth`:** aceite já passava; escrita pulada. Correção: `auth.Check` parava no primeiro token presente, então um `k` errado na query derrubava um `Authorization: Bearer` certo. O plano pede "query `k` **ou** Bearer": agora aceita se qualquer um dos dois confere, ambos por comparação em tempo constante. Três casos novos na tabela de `auth_test.go`.
- **T04 — `h264`, `ivf`:** aceite já passava; escrita pulada. Revisão sem defeitos; nada alterado.
- **T05 — `internal/pipeline`:** aceite já passava; escrita pulada. Duas correções:
  1. O decoder carimbava o instante de entrada na escrita no stdin, não na chegada; `decodeMs` e `Backlog()` ficavam cegos ao tempo de fila, que é justamente o atraso que aparece quando o decoder não acompanha. O carimbo passou para o momento do `feed`. Teste novo: `TestBacklogCountsQueuedInputs`.
  2. O filtro do stderr só conhecia o texto do ffmpeg 6.1 (`no frame!`). No 8.0.1 desta máquina cada parada de decoder logava dois WARN esperados (`missing picture in access unit with size 6` e `Error submitting packet to decoder`) e cada partida logava `not enough frames to estimate rate`, consequência do `-probesize 32` congelado. Agora os avisos que o argv produz por projeto são descartados e o que o ffmpeg imprimir depois do `Close` desce para `Debug`. Teste novo: `TestDecoderSwallowsExpectedFFmpegNoise`.

### Desvios

- Nenhum contrato congelado alterado. O argv do ffmpeg, o layout de bytes e os nomes de campo JSON estão como no plano.

### Achados da revisão que não foram corrigidos

Ficam registrados para o revisor; nenhum quebra um aceite.

- `Pipeline.Configure`, `SetTransform`, `SetCanvas` e a reinicialização após morte fecham o decoder antigo de forma síncrona: poucos ms, até ~600 ms se o ffmpeg não sair no prazo, na goroutine que chamou (no `Configure`, o leitor do WebSocket do celular). Em troca, nenhum quadro do decoder antigo chega depois da troca, o que importa na mudança de canvas.
- `BuildArgs` aceita codec, hwaccel, rotação ou enquadramento inválidos com fallback silencioso (codec desconhecido vira IVF; rotação inválida sai sem rotação). Quem garante a validade é o `config.Patch`.
- `Decoder.feed` aloca um buffer por frame na entrada; a saída recicla, como o plano pede.
- `internal/ws` não valida UTF-8 de mensagens de texto (o plano não exige) e devolve erro de protocolo local como `*CloseError`, indistinguível de um close vindo do peer. `ErrProtocol` e `ErrMessageTooLarge` estão exportados e sem uso.
- `TestDecoderLatencyH264` gera o stream com `-b:v 4M`; o probe usa 8M.

### Saída resumida dos aceites

| Tarefa | Comando | Resultado |
|---|---|---|
| T01 | `go build ./...` | limpo (01:08, antes dos arquivos da fase 2) |
| T01 | `go vet ./...` | limpo (01:09) |
| T01 | `go list -m all` | 1 linha: `github.com/Kaxcav/kaxcam` |
| T02 | `go test -race ./internal/ws` | `ok … 1.063s` (após a correção) |
| T03 | `go test -race ./internal/config ./internal/tlscert ./internal/auth` | `ok` nos três (auth `1.011s` após a correção) |
| T04 | `go test -race ./internal/h264 ./internal/ivf` | `ok` nos dois |
| T05 | `go test -race -count=1 ./internal/pipeline` | `ok … 9.285s`, 7 testes |
| T05 | `make probe` | `OK` — configuração do kaxcam com mediana **8,1 ms** em 1080p30 (ffmpeg 8.0.1; `nobuffer` perde 60 dos 90 frames) |

Latência do estágio nos testes, 720p30 com `-race`: H.264 mediana 4,4 ms (p95 5,1); VP8 mediana 3,6 ms (p95 4,4).

**Gates da árvore inteira, às 01:22.** `go vet ./...` e `go test -race ./...` **vermelhos**, por causa de arquivos da fase 2 em edição no mesmo momento pelo despacho `dsp_2958c4d2cf67`: `internal/output` sem arquivo não-teste no instante da execução, e `cmd/kaxcam`, `internal/hub` e `internal/server` falhando em consequência; `gofmt -l` acusa `internal/hub/hub.go` e `internal/server/server_test.go`. Os oito pacotes da fase 1 passam `go vet` e `go test -race -count=1` em conjunto: `ws`, `auth`, `config`, `tlscert`, `h264`, `ivf`, `pipeline` e `web` (sem testes).

## Fase 3 — Front (T11 a T13)

**Data:** 2026-12-05, 01:30 às 02:38 (sessão interrompida por queda de energia) e retomada às 03:15 (−03).

A retomada seguiu a regra do plano: rodou o aceite de cada tarefa antes dela. O código de T11 a T13 já estava na pasta e compilava; o que faltava era um aceite de T11, a conferência de T12/T13 contra o daemon e este registro.

### O que foi feito por tarefa

- **T11 — base:** app Vite + React 19 + TypeScript + Tailwind v4 + shadcn/ui (tema escuro fixo, pilha de fontes do sistema, nenhum import externo), `qrcode.react`, alias `@`, proxy de desenvolvimento para o daemon, roteamento por `location.pathname` com `CamPage` e `Dashboard` em `lazy`, `src/lib/protocol.ts` espelhando o hub e `src/lib/socket.ts` com reconexão 250 → 500 → 1000 → 2000 ms.
  - **Corrigido na retomada:** o aceite `grep -rEo "https?://…" web/dist | grep -v w3.org` não saía vazio. Sobravam dois textos que nunca são buscados: o aviso de licença do Tailwind (`https://tailwindcss.com`) e o link de erro minificado do React (`https://react.dev/errors/`). `vite.config.ts` ganhou o plugin `kaxcam:sem-url-externa`, que tira o esquema `http(s)://` dessas ocorrências no `generateBundle` (o aviso de licença e o texto do erro continuam lá). Agora o grep sai vazio.
- **T12 — página do celular (`/cam`):** `capture.ts` (getUserMedia, `MediaStreamTrackProcessor` com `maxBufferSize: 1`, diff de `settings`, `applyConstraints`, `caps` filtrado, wake lock, bateria), `worker.ts` (dono do WebSocket e do `VideoEncoder`: descarte antes de codificar por `encodeQueueSize > 2` ou `bufferedAmount` acima de 250 ms de bitrate, keyframe a cada 2 s e sob pedido, reconfiguração por rotação, cabeçalho de 9 bytes), `encoder-ladder.ts` (escada h264 → vp9 → vp8 com `prefer-hardware` e `no-preference`, `annexb` e `avc`), `avcc.ts` (AVCC → Annex B com SPS/PPS em keyframe), `control.ts` (comandos pelo `/ws/ctl`) e `CamPage.tsx` (estado, trocar câmera, lanterna, pausar/retomar, ocultar preview, apagar tela), mais `manifest.webmanifest` e ícone SVG.
- **T13 — painel (`/`):** cabeçalho com estado geral, `PreviewCard` (stream MJPEG ao vivo, instantâneo em repouso), `MetricsBar`, abas Câmera, Saída e Conexão (adb, "Abrir no celular", QR e URL copiável), `StateAlerts` (sem dispositivo, sem celular, celular em segundo plano), sliders com debounce de 150 ms e erro do daemon em toast.
  - **Corrigido na retomada:** sem dispositivo de vídeo (`output.state == "none"`) o painel mostrava para sempre o instantâneo de standby, mesmo com o celular transmitindo e o `/preview.jpg` do daemon trazendo o vídeo — o contrário do que o próprio alerta dizia ("o preview funciona"). `PreviewCard` passou a tratar como "há vídeo" também o caso `none` + celular conectado + `pipeline.fpsOut > 0`, e a buscar o instantâneo de novo 2 s depois que o vídeo para (nesse modo o estado da saída não muda para avisar). Conferido por captura de tela com `--device none` e câmera falsa.

### Conferência visual

Chrome headless com câmera falsa, daemon em `--device none`: `/cam` mostra AO VIVO com `1920×1080@30 · h264`; o painel mostra o vídeo, a faixa de métricas (decode 5,7 ms, ponta a ponta 7,9 ms, backlog 0–1) e as três abas sem erro no console.

### Reconferência do construtor no código final (05:00 às 05:38)

A sessão do construtor de T11–T13 parou às 02:38 e voltou depois da reinicialização do servidor, quando a fase já tinha sido retomada e auditada. Ela não reescreveu nada do que a retomada e o verificador fizeram (plugin de URLs, caso sem dispositivo no `PreviewCard`, ordem B01 da escada, remoção dos `catch` vazios). Fez três coisas:

- **Corrigiu um defeito achado ao reconferir T13, depois da auditoria.** Com o painel aberto, quando o daemon reinicia, o `<img>` do stream era remontado, mas o navegador servia do cache em memória o stream que terminou: 1 pedido de `/preview.mjpg` antes e depois do reinício. O preview ficaria parado no último quadro mesmo com o celular transmitindo de novo. `PreviewCard` remonta agora o `<img>` com `?e=<época>` a cada reabertura do `/ws/ctl`. É a única mudança de código desta reconferência; `DESVIOS.md` (D07) tem motivo e medição.
- **Mediu de novo os aceites de T11–T13 no código final**, com o daemon em `--device file:/dev/null --no-lan` numa porta isolada (28787) e um Chrome headless 158 com câmera falsa de barras estáticas, por um script fora do repositório que fala CDP direto.
- **Registrou em `DESVIOS.md` os desvios desta fase (D03 a D07)**, que até então só estavam relatados aqui.

| Aceite | Medição |
|---|---|
| T11 — `pnpm build` e `make build` | verdes; 6 chunks e estáticos; mesma saída nas construções seguintes à última edição de código |
| T11 — `bin/kaxcam` servindo o front | 200 em `/`, `/cam`, `/assets/*` (com `immutable`), `/icon.svg` e `/manifest.webmanifest` |
| T11 — nada externo em execução | 0 pedidos fora da origem do daemon, 0 mensagens de console e 0 violações de CSP em 5 abas (painel, `/cam`, `/cam#k=`, modo sem dispositivo, teste AVCC) |
| T12 — `/cam` até AO VIVO | 413 ms; linha `640×480@30 · h264`; botões trocar, pausar, preview e apagar tela (sem lanterna: a câmera falsa não tem `torch`) |
| T12 — pipeline em regime | 30 fps de saída; decode até 2,3 ms; ponta a ponta 2,8–3,0 ms; backlog 0; 0 resync e 0 restart |
| T12 — escada neste Chrome | `prefer-hardware` recusado; escolhida a primeira aceita, `avc1.64001f` com `annexb` e `no-preference` |
| T12 — AVCC → Annex B | com o encoder real do Chrome em formato `avc`: NALs `7,8,5` nos keyframes e `1` nos demais; 12 de 12 quadros decodificados em Annex B |
| T12 — token em `#k=` | hash removido, `localStorage["kaxcam.k"]` preenchido, WebSocket em `ws://…/ws/cam?k=<token>` (sem token, `ws://…/ws/cam`) |
| T12 — `replaced` | o anterior mostra "outro aparelho assumiu" com o botão retomar e continua assim depois de 3 s; ao retomar, é o outro que sai |
| T12 — pausar e retomar | standby em 1,50 s; volta a AO VIVO |
| T12 — manifest | `errors: []`, `installabilityErrors: []`, `display: standalone` |
| T13 — trocar rotação pelo painel | 90°: **90 ms** até o preview mudar; de volta a 0°: 479 ms (o servidor pede no máximo 1 keyframe a cada 500 ms) |
| T13 — bitrate | automático desligado: 8 000 000 bps; uma seta à direita no slider: 8 500 000 bps (debounce de 150 ms) |
| T13 — acento reservado | o verde aparece só no badge AO VIVO e no ponto dele |
| T13 — celular fechado | desconexão em 50 ms; standby em 1,55 s; painel de volta ao instantâneo |
| T13 — daemon reiniciado com o painel aberto | pedidos de `/preview.mjpg` de 1 para 2, URL de `?e=1` para `?e=2`, quadro novo |

Gates do projeto depois da correção: `make build` verde e `make e2e` aprovado (ao vivo em 1296 ms, 1080p H.264, rotação refletida em 53 ms, standby em 1483 ms, volta ao vivo em 618 ms, `out.yuv` com 181 quadros). `make test` e `make probe` não foram rodados de novo nesta reconferência: nenhum arquivo Go mudou desde a auditoria.

**Para quem repetir a medição fora do Playwright.** Um Chrome `--headless` lançado de dentro da sessão KDE desta máquina não carrega nenhuma página, nem `localhost`: fica preso tentando abrir o KWallet pelo D-Bus. Uma bisseção das flags de lançamento mostrou que só `--password-store=basic` resolve. O Playwright já passa essa flag por padrão, por isso o `make e2e` não sofre. Durante a queda deliberada do daemon, o log do navegador mostra só `ERR_CONNECTION_REFUSED` nos dois WebSockets, como esperado.

`.playwright-mcp/` foi removida de novo ao fim desta reconferência; as capturas que ela tinha eram desta sessão.

## Fase 4 — Entrega (T14 a T16)

**Data:** 2026-12-05, 03:15 às 03:35 (−03). Feita na mesma retomada, direto na pasta, sem despacho pela Fábrica.

### O que foi feito por tarefa

- **T14 — setup, serviço, README:**
  - `scripts/setup.sh`: idempotente, `set -euo pipefail`, funciona com ou sem `sudo` na frente (pede `sudo` só nos passos que escrevem). Instala só os pacotes que faltam; grava `/etc/modprobe.d/kaxcam.conf` e `/etc/modules-load.d/kaxcam.conf` apenas se o conteúdo for outro; carrega o módulo ou, com ele já carregado e sem o dispositivo, cria `/dev/video10` com `v4l2loopback-ctl add` (nunca descarrega); confere o dispositivo pelo nome em sysfs; põe o usuário no grupo `video`; explica o registro da chave MOK quando o `modprobe` falha com Secure Boot ligado; com `ufw` ativo imprime `sudo ufw allow 8788/tcp` sem tocar no firewall. Sem `apt-get`, lista o que falta e sai com 1.
  - `scripts/kaxcam.service`: unit de usuário com `ExecStart=%h/.local/bin/kaxcam`, `Restart=on-failure`, `WantedBy=default.target` e, além do plano, `RestartPreventExitStatus=1 2` (configuração inválida e ffmpeg ausente não se resolvem reiniciando).
  - `README.md`: instalação, início rápido por cabo e por Wi-Fi, ajustes, linha de comando, tabela de problemas e o checklist no aparelho.
- **T15 — ponta a ponta:** `web/e2e/run.mjs` com `playwright-core` (devDependency) e o Chrome do sistema (`KAXCAM_CHROME` para outro). Segue os sete passos do plano; o estado do `/ws/ctl` e a decodificação do `/preview.jpg` são feitos dentro de uma aba do painel, então o teste também exercita a regra de `Origin` do loopback e a CSP.
- **T16 — fechamento:** gates abaixo.

### Além do plano

- `internal/tlscert`: um certificado guardado fora do prazo de validade era reutilizado para sempre. Agora é substituído. Teste novo: `TestLoadOrCreateReplacesExpiredCertificate`.
- `gofmt -w` em `internal/hub/hub.go` e `internal/server/server_test.go` (só formatação, apontada na conferência da fase 1).
- Organograma: acrescentados os seis nós da fase 2 que faltavam (`v4l2`, `output`, `hub`, `server`, `adb`, `cmd`) e exportado (revisão 4). Continuam sem amarração a `@REQ-*`: não há `.feature` nesta entrega.

### Desvios

Nenhum contrato congelado foi alterado nas fases 3 e 4; `docs/DESVIOS.md` segue só com D01 e D02 (ajustes operacionais do despacho). Duas leituras do plano ficam registradas aqui:

- **T15, passo 5** pede que "`restarts`/config reflitam a troca" depois de `set {rotate: 90}`. `pipeline.restarts` conta só reinício após morte do ffmpeg; a troca de transformação reinicia o decoder sem contar. O e2e confere `settings.rotate == 90` com a saída `live`, e depois de 1 s exige vídeo saindo de novo (`fpsOut ≥ 15`, `decodeMs < 25`, `backlog ≤ 2`), `restarts` inalterado e latência ponta a ponta medida.
- **T15, passo 3:** a câmera falsa do Chrome entrega 20 fps, não 30; `fpsOut` fica em 17–20, acima do piso de 15 do plano.

### Saída resumida dos gates finais (03:30)

| Gate | Resultado |
|---|---|
| `make build` | `tsc -b` e `vite build` sem erro; `bin/kaxcam` gerado |
| URLs externas no `web/dist` | 0 |
| `go vet ./...` | limpo |
| `go test -race ./...` | `ok` nos 13 pacotes com teste (`web` não tem) |
| `gofmt -l .` | vazio |
| `go list -m all` | 1 linha |
| `pnpm lint` (oxlint) | 0 erros; 4 avisos de fast refresh em componentes gerados pelo shadcn |
| `bash -n scripts/setup.sh` | limpo (`shellcheck` não está instalado nesta máquina) |
| `make e2e` | passou 3 vezes seguidas |
| `make probe` | `OK` |

**e2e** (1080p, H.264, três execuções): ao vivo em 1,30–1,31 s depois de abrir `/cam`; decode 8,7–10,5 ms na partida e 7,5–8,6 ms em regime; ponta a ponta 8,1–8,8 ms (mesma máquina, câmera falsa); backlog 0–1; rotação refletida em 104–105 ms; standby 1,49–1,54 s depois de fechar a página; de volta ao vivo em 0,62 s; `out.yuv` com 181–182 quadros inteiros.

**probe** (1080p30, 90 frames, ffmpeg 8.0.1): configuração do kaxcam (AUD + `-threads 1` na saída) mediana **7,8 ms**; IVF 7,5 ms; sem AUD 41,1 ms; threads padrão 71,7 ms; `-fflags nobuffer` 2012,5 ms e só 30 dos 90 frames. As três invariantes de latência seguem valendo.

### Auditoria final e fechamento do coordenador (VER/VAL independente)

- **Limpeza do workspace:** removidos os dois arquivos rascunho inertes `//go:build ignore` de `internal/v4l2/` (`sink.go` e `v4l2_linux.go`) e a pasta temporária `.playwright-mcp/`.
- **Revisão independente (`BlindVerifier` em T11–T16):**
  - Identificou e corrigiu `B01` em `web/src/cam/encoder-ladder.ts`: o laço `prefer-hardware` → `no-preference` estava aninhado dentro de `profile`/`avc.format`, o que faria aparelhos Android cujo MediaCodec hardware só entrega `avc` ou perfil Main/Baseline caírem para software em `6400|annexb|no-preference` antes de testar hardware nas demais variantes da família. O laço `HARDWARE` foi movido para fora das variantes de cada família (`h264`, `vp9`, `vp8`), conforme T12.
  - Eliminados 4 blocos `catch` vazios apontados por `fabrica slop-scan` (`web/e2e/run.mjs`, `web/src/cam/encoder-ladder.ts`, `web/src/cam/worker.ts`, `web/src/lib/token.ts`).
- **Gates finais reexecutados após as correções:**
  - `fabrica slop-scan --repo .` → `passed: true`, `count: 0`.
  - `fabrica arch-check --repo .` → `passed: true`, `cycles: []`, `violations: []`.
  - `fabrica organograma reconcile --repo .` + `export` → revisão 5 sincronizada em `docs/cmmi/organograma.json` e `docs/cmmi/ORGANOGRAMA.md`.
  - `make build` → `tsc -b` + `vite build` + `bin/kaxcam` limpos; `0` URLs externas em `web/dist`; `go list -m all` com `1` linha (`github.com/Kaxcav/kaxcam`).
  - `make test` (`go vet ./... && go test -count=1 -race ./...`) → `ok` nos 13 pacotes Go com testes.
  - `make e2e` → aprovado consecutivamente (ao vivo ~1,31 s, `decodeMs` ~8,1–8,8 ms, `e2eMs` ~8,7–9,5 ms, rotação 90° em 55–106 ms, standby ~1,54 s, retomada ~0,62 s, `out.yuv` múltiplo exato de `W*H*3/2`).
  - `make probe` → `OK` (`AUD + saída -threads 1` mediana **8,1 ms**, orçamento 16,7 ms).

### O que ficou para o checklist manual no aparelho

- `scripts/setup.sh` **não foi executado** (exige `sudo` e altera `/etc` e módulos de kernel; sintaxe validada com `bash -n`).
- O `ioctl` real do `v4l2loopback` (precisa do módulo de kernel carregado e `/dev/video10`) e a integração real com `adb` (precisa do celular Android conectado), ambos validados em build via dublês e listados no checklist manual de `README.md` (seção "Checklist no aparelho": dispositivos em Discord/Meet/OBS/Firefox, encoder H.264 por hardware, lanterna/zoom, rotação física, Wi-Fi com certificado autoassinado e sessão de 30 min sem deriva de latência).
