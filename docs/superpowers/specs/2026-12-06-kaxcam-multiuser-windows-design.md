# kaxcam v0.2 — Salas Multi-Usuário + Câmera Virtual Windows (Design Spec)

**Data:** 2026-12-06
**Status:** Aguardando aprovação do dono
**Escopo:** Evolução arquitetural Tier 3 (isolamento multi-inquilino em nuvem + driver user-mode DirectShow Windows + empacotamento zero-config)

---

## 1. Problema & Análise de Inversão (Pre-Mortem)

Permitir que amigos do dono (2–15 pessoas em Windows 10/11 ou Linux) usem seus próprios celulares Android como webcam (`kaxcam`) nos respectivos computadores, sem conflito entre si nem com a câmera do dono, e sem instalar OBS, Go, Node ou `ffmpeg` manualmente.

Cinco narrativas de falha identificadas em Pre-Mortem viram requisitos obrigatórios de projeto:

| Falha Pre-Mortem | Causa raiz | Requisito obrigatório nesta versão |
|---|---|---|
| **F1 — Conflito de câmera** | Um único `Hub` global no Railway faz o celular do amigo derrubar o do dono (`replaced`) ou expor vídeo cruzado | Salas criptograficamente isoladas (`/r/{room}`), onde `room = hex(SHA256("kaxcam-room-v1:" + secret)[:12])`; impossível adivinhar, enumerar ou sequestrar outra sala |
| **F2 — CPU estourada no Railway** | Rodar 10 processos `ffmpeg` na nuvem para 10 amigos esgota vCPU/RAM do container | Salas `/r/{room}` no Railway são **puramente passivas** (repassam pacotes H.264/VP8/VP9 binários + JSON de controle em memória, **zero `ffmpeg` na nuvem**; o decode roda no PC de cada amigo) |
| **F3 — `"ffmpeg não encontrado"` no Windows** | Usuários comuns no Windows não têm `ffmpeg.exe` no `PATH` | O pacote `kaxcam-windows-x64.zip` embute `ffmpeg.exe` ao lado de `kaxcam.exe`, e o binário resolve `<dir_do_exe>/ffmpeg(.exe)` antes de `PATH` |
| **F4 — Amigo abre `kaxcam.exe` e não sabe o que fazer** | Daemon sobe em silêncio sem abrir UI ou sem registrar a câmera no Discord | No Windows, dar dois cliques em `kaxcam.exe`: (1) verifica o registro COM da `kaxcam-vcam.dll` e, se ausente, solicita UAC uma única vez (`regsvr32 /s`), (2) conecta automaticamente à sua própria sala `/r/{room}` e (3) abre `http://localhost:8787` no navegador padrão já exibindo o QR Code |
| **F5 — Discord fecha/congela ou imagem sai invertida no Windows** | DirectShow RGB24 tem `biHeight` invertido (bottom-up) e filtros que bloqueiam quando o produtor fecha travam o WebRTC | `kaxcam-vcam.dll` expõe `MEDIASUBTYPE_NV12` e `MEDIASUBTYPE_YUY2` (top-down nativos do WebRTC/Discord), lê `Local\KaxcamSharedFrame` por seqlock sem bloqueio e entrega quadro standby escuro a 30 fps quando `kaxcam.exe` não está aberto |

---

## 2. Abordagens Avaliadas

### A — Salas Passivas Auto-Autenticadas no Railway (`/r/{room}`) + DirectShow DLL Própria via Shared Memory (Escolhida)
- **Como funciona:** Cada instalação gera seu `token` local de 256 bits (`config.json`) uma única vez e deriva `roomId = hex(SHA256("kaxcam-room-v1:" + token)[:12])`. O PC abre `/r/{roomId}/ws/relay?k={token}` no Railway e exibe o QR `https://<railway>/r/{roomId}/cam#k={token}` (além das opções locais Wi-Fi/USB). No Windows, `internal/v4l2` escreve `YUV420p` em `Local\KaxcamSharedFrame` e `kaxcam-vcam.dll` (DirectShow user-mode compilada em CI MSVC) entrega `NV12`/`YUY2` para Discord/Meet/OBS.
- **Vantagens:** Zero banco de dados na nuvem; zero conflito entre salas; ~0% de CPU no Railway para N amigos; zero dependência de OBS no Windows; mantém Go 100% stdlib (`CGO_ENABLED=0`).
- **Custos:** Tráfego de rede das salas passa pelo Railway quando não estão usando o QR local de Wi-Fi/USB (~8–12 Mbps por amigo ativo).

### B — WebRTC P2P com Sinalização no Railway + OBS VirtualCam no Windows
- **Descartada porque:** (1) exige que cada amigo instale o OBS Studio no Windows (rejeitado pelo dono); (2) controlador de congestionamento do WebRTC degrada nitidez sozinho e traz dezenas de dependências externas em Go (`pion`), violando a regra `go list -m all == 1`.

### C — Driver de Kernel Windows (`AVStream` / `IMFVirtualCamera` Windows 11-only)
- **Descartada porque:** `AVStream` exige certificado EV + assinatura WHQL da Microsoft (~US$ 400/ano), e `IMFVirtualCamera` quebra amigos no Windows 10 e em apps DirectShow 64-bit clássicos. Um filtro DirectShow user-mode (`CLSID_VideoInputDeviceCategory`) roda em Windows 10 e 11 sem assinatura de kernel e é o mecanismo usado por Discord (`DeviceInfoDS`), Chrome, Zoom e OBS.

---

## 3. Arquitetura Detalhada

```
 ┌─────────────────────────┐          ┌──────────────────────────────────────────┐
 │ Celular do Amigo N      │  WSS     │ Railway (kaxcam-production.up.railway.app)│
 │ /r/{roomN}/cam#k={secN} │ ───────► │                                          │
 │ Chrome Android WebCodecs│ ◄─────── │  Rota raiz (/cam, /ws/*) ──► Hub do Dono │
 └─────────────────────────┘ settings │                                          │
                                      │  RoomRegistry (/r/{room}/*):             │
                                      │   ├─ Room A (memória, 0% CPU, sem ffmpeg)│
                                      │   ├─ Room B (memória, 0% CPU, sem ffmpeg)│
                                      │   └─ TTL 5 min ociosa · máx 32 salas     │
                                      └────────────────────┬─────────────────────┘
                                                           │ WSS /r/{roomN}/ws/relay
                                                           ▼
 ┌───────────────────────────────────────────────────────────────────────────────┐
 │ PC do Amigo N (Linux `kaxcam` ou Windows `kaxcam.exe` — Go stdlib pura)       │
 │                                                                               │
 │  PullBridge (/r/{roomN}) ─┐                                                   │
 │  Wi-Fi Local (:8788)     ─┼─► Pipeline (ffmpeg local Lanczos) ─► Output 30/60 │
 │  Cabo USB (adb :8787)    ─┘                                        │          │
 │                                         ┌──────────────────────────┴────────┐ │
 │                                         ▼ Linux                   Windows ▼ │
 │                                   /dev/video10           Local\KaxcamShared │
 │                                  (v4l2loopback)                   │         │
 │                                                          kaxcam-vcam.dll    │
 │                                                         (DirectShow NV12)   │
 │                                                                   │         │
 │                                                        Discord / Meet / OBS │
 └───────────────────────────────────────────────────────────────────────────────┘
```

---

## 4. Contratos de Dados e Interfaces

### 4.1 Derivação Criptográfica e Rotas de Sala (`/r/{room}`)
- **Fórmula canônica:** `RoomID(secret string) string` → `hex.EncodeToString(sha256.Sum256([]byte("kaxcam-room-v1:" + secret))[:12])` (24 caracteres hex minúsculos `[0-9a-f]{24}`).
- **Autenticação da sala:** Toda requisição a `/r/{room}/ws/cam` ou `/r/{room}/ws/relay` extrai `k` (`Authorization: Bearer <k>` ou `?k=<k>`), valida `len(k) >= 22` e verifica `subtle.ConstantTimeCompare([]byte(RoomID(k)), []byte(room)) == 1`. Sem match → `401 Unauthorized`.
- **Rotas HTTP/WS adicionadas em `internal/server`:**
  - `GET /r/{room}/cam` → entrega o mesmo `index.html` da SPA (`CamPage` detecta o prefixo `/r/{room}` pela `location.pathname` e conecta em `/r/{room}/ws/cam` e `/r/{room}/ws/ctl`!).
  - `GET /r/{room}/ws/cam` → produtor (celular da sala `{room}`).
  - `GET /r/{room}/ws/ctl` → comandos da própria página do celular (`trocar câmera`, `lanterna`) na sala `{room}`.
  - `GET /r/{room}/ws/relay` → consumidor PC (`PullBridge` do amigo `{room}`).
- **Compatibilidade retroativa total:** `/`, `/cam`, `/ws/cam`, `/ws/ctl`, `/ws/relay`, `/preview.jpg`, `/preview.mjpg` e `/healthz` continuam operando exatamente como hoje para o dono.

### 4.2 Memória Compartilhada Windows (`Local\KaxcamSharedFrame`)
Layout binário little-endian mapeado em `Local\KaxcamSharedFrame` com tamanho fixo `32 + 3840*2160*3/2 = 12.441.632 bytes` (~12,4 MiB, suporta de 720p a 4K sem realocar o mapeamento):

| Offset | Tipo | Campo | Descrição |
|---|---|---|---|
| `0` | `uint32` | `magic` | `0x4D43584B` (`"KXCM"`) |
| `4` | `uint32` | `version` | `1` |
| `8` | `uint64` | `seq` | Seqlock atômico: ímpar durante `memcpy` do escritor; incrementado para par após `MemoryBarrier` |
| `16` | `uint32` | `width` | Largura ativa (`1280` ou `1920`) |
| `20` | `uint32` | `height` | Altura ativa (`720` ou `1080`) |
| `24` | `uint32` | `fps` | Taxa alvo (`30` ou `60`) |
| `28` | `uint32` | `reserved` | `0` |
| `32` | `int64` | `timestampUnixMs` | Heartbeat `UnixMilli()` do último quadro escrito pelo `kaxcam.exe` (`40` bytes de header total alinhado a 8 bytes; pixels em `offset 64`) |
| `64` | `byte[]` | `i420` | Planos `Y` (`W*H`), `U` (`W*H/4`), `V` (`W*H/4`) contíguos |

- **Leitor (`kaxcam-vcam.dll`):**
  - Se `Local\KaxcamSharedFrame` não existir ou `nowMs - timestampUnixMs > 2000`, gera quadro standby (`1920×1080` escuro Rec.709) no compasso de `fps`.
  - Caso contrário, lê `seq1` (`Acquire`); se ímpar, usa seu último buffer local válido; copia `Y, U, V` convertendo em linha única para `NV12` (intercalando `U,V`) ou `YUY2` conforme negociado com o cliente DirectShow, e confere `seq2 == seq1`. Zero mutex, zero risco de deadlock se um processo morrer no meio do quadro!

---

## 5. Segurança & Limites Operacionais (STRIDE)

- **Spoofing / Information Disclosure:** Como `roomId` é um truncamento de 96 bits do SHA-256 do segredo de 256 bits e a conexão exige a pré-imagem `k` no handshake TLS 1.3 (`wss://`), nem adivinhar um `roomId` nem escanear portas permite ler ou injetar vídeo em outra sala.
- **Denial of Service (Proteção do Railway do dono):**
  - Limite rígido de **`32` salas simultâneas** em memória (`ErrTooManyRooms` → `503`).
  - Limite de **`4` conexões WebSocket concorrentes por sala** (1 celular + até 2 relays + 1 ctl).
  - **GC de salas ociosas:** sala sem conexões ativas por `5 minutos` é removida do mapa automaticamente.
  - Nenhum processo `ffmpeg` ou buffer de vídeo decodificado (`YUV`) é alocado nas salas `/r/{room}`.

---

## 6. Experiência do Amigo (Passo a Passo Final)

### No Windows (zero terminal, zero OBS)
1. Baixa `kaxcam-windows-x64.zip` nos **Releases** do GitHub e extrai uma pasta qualquer.
2. Abre **`kaxcam.exe`**:
   - Na 1ª vez, aparece o prompt padrão do Windows (*"Deseja permitir que registrador...?"* → **Sim**) para registrar a câmera **`kaxcam`**.
   - O navegador abre sozinho em `http://localhost:8787` já conectado à sala exclusiva dele no Railway.
3. Escaneia o **QR Code** com o celular Android → abre no Chrome → permite a câmera.
4. No Discord / Meet / OBS, escolhe a câmera **`kaxcam`**.
   *(Se quiser fechar ou desinstalar depois: inclui `desinstalar-camera.bat` que remove o registro COM em 1 clique).*

### No Linux
1. Baixa `kaxcam-linux-x64.tar.gz`, roda `./setup.sh` uma vez (cria `/dev/video10`) e `./kaxcam`.
2. Abre `http://localhost:8787`, escaneia seu QR Code exclusivo (sala própria automática, sem conflitar com ninguém) e escolhe **`kaxcam`** no Discord.

---

## 7. Estratégia de Testes & Empacotamento CI

1. **Testes Go (`make test`):**
   - `internal/room` / `internal/hub`: isolamento entre Sala A, Sala B e rota raiz do dono; rejeição `401` com chave trocada; expiração TTL de sala ociosa; limite de 32 salas; encaminhamento bidirecional de vídeo H.264 + controles de câmera (`zoom`, `ISO`, `exposureTime`).
   - Compilação cruzada verificada localmente: `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...` e `go build ./cmd/kaxcam`.
   - Teste unitário do layout `SharedFrame` (seqlock par/ímpar, limites de dimensão, serialização de header).
2. **GitHub Actions (`.github/workflows/release.yml`):**
   - **Job `linux-x64` (`ubuntu-latest`):** `pnpm build`, `go test -race ./...`, empacota `kaxcam`, `setup.sh`, `kaxcam.service` e `README.txt` em `kaxcam-linux-x64.tar.gz`.
   - **Job `windows-x64` (`windows-latest`):**
     - Compila `windows/vcam/kaxcam_vcam.cpp` com MSVC (`cl.exe /LD`) gerando `kaxcam-vcam.dll` (64-bit).
     - Testa no próprio runner Windows: `regsvr32 /s kaxcam-vcam.dll`, enumera `CLSID_VideoInputDeviceCategory` via PowerShell/C++ test harness confirmando que o Windows lista a webcam **`kaxcam`** e lê frames do `kaxcam.exe`!
     - Baixa `ffmpeg.exe` release essencial (com verificação SHA-256), junta `kaxcam.exe` + `kaxcam-vcam.dll` + `ffmpeg.exe` + `desinstalar-camera.bat` em `kaxcam-windows-x64.zip`.
   - **Job `release`:** Publica os dois pacotes na aba **Releases** do GitHub (repositório público ou link direto de download).

---

## 8. Sequenciamento de Implementação

1. **T17 — Salas Isoladas `/r/{room}` no Servidor & `CamPage` / `PullBridge` Auto-Room** (backend Go + rotas `/r/{room}/*` + detecção de rota no front `/r/{room}/cam` + testes de isolamento e segurança).
2. **T18 — Sink Windows (`internal/v4l2/v4l2_windows.go`) + Bootstrap Windows (`ffmpeg.exe` local, auto-registro UAC e abertura do navegador)** (`GOOS=windows` limpo com stdlib pura).
3. **T19 — Filtro DirectShow `kaxcam-vcam.dll` (`windows/vcam/`)** (C++17 COM server `NV12`/`YUY2` com seqlock + standby integrado).
4. **T20 — Workflow CI/Release (`.github/workflows/release.yml`) + Deploy Railway + Release `v0.2.0`** (validação real no runner Windows do GitHub Actions + deploy `SUCCESS` no Railway sem interromper a câmera atual do dono).
