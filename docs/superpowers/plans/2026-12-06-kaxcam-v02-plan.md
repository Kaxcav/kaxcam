# kaxcam v0.2 — Plano de Implementação (Salas Multi-Usuário + Windows DirectShow)

**Spec:** `docs/superpowers/specs/2026-12-06-kaxcam-multiuser-windows-design.md`

## T17 — Salas Isoladas `/r/{room}` no Servidor, Auto-Room no Cliente e Roteamento no Front
- **Arquivos:** `internal/hub/rooms.go`, `internal/hub/rooms_test.go`, `internal/hub/relay.go`, `internal/server/server.go`, `cmd/kaxcam/main.go`, `web/src/App.tsx`, `web/src/lib/socket.ts`, `web/src/lib/token.ts`.
- **O que fazer:**
  1. Implementar `RoomID(secret)` (`hex(SHA256("kaxcam-room-v1:" + secret)[:12])`) e `RoomRegistry` em `internal/hub/rooms.go`: até `32` salas simultâneas, até `4` conexões por sala, GC de salas ociosas após `5 min`, zero `ffmpeg` (repasse puro de `hello`/`caps`/`stats`/`config`/`ping`/`pong`/`set`/`key` + pacotes binários H.264/VP8/VP9 entre `/ws/cam`, `/ws/ctl` e `/ws/relay` da sala).
  2. Expor em `internal/server/server.go` as rotas `GET /r/{room}/cam`, `GET /r/{room}/ws/cam`, `GET /r/{room}/ws/ctl` e `GET /r/{room}/ws/relay` autenticadas por `VerifyRoomSecret(room, k)`.
  3. Em `ParseRelayURL`: suportar tanto URL raiz (`/#k=TOK` → `/ws/relay`) quanto URL de sala (`/r/{room}#k=TOK` → `/r/{room}/ws/relay` e `CamURL = https://host/r/{room}/cam#k=TOK`).
  4. Em `cmd/kaxcam/main.go`: adicionar `--cloud-relay` (default `https://kaxcam-production.up.railway.app` quando rodando localmente como cliente desktop com dispositivo de saída e sem `--pull` explícito) e `--no-cloud` (desliga a conexão automática à sala na nuvem; o container Docker no Railway passa `--no-cloud` no `ENTRYPOINT`). Assim, qualquer amigo que abrir `kaxcam` ou `kaxcam.exe` já entra automaticamente na sua própria sala derivada do seu `cfg.Token`!
  5. Em `web/src/App.tsx`, `socket.ts` e `token.ts`: reconhecer prefixo `/r/[0-9a-f]{24}` para `/cam`, URLs WebSocket e chave de `localStorage`.
- **Aceite:** `go test -race ./internal/hub ./internal/server ./cmd/kaxcam` verde testando isolamento entre salas A e B, `401` com token trocado, limite de 32 salas (`503`) e compatibilidade total da rota raiz.

## T18 — Sink Windows (`Local\KaxcamSharedFrame`) e Bootstrap Zero-Terminal no Windows
- **Arquivos:** `internal/v4l2/shm_format.go`, `internal/v4l2/shm_format_test.go`, `internal/v4l2/v4l2_windows.go`, `cmd/kaxcam/platform_linux.go`, `cmd/kaxcam/platform_windows.go`, `cmd/kaxcam/main.go`.
- **O que fazer:**
  1. Extrair o codificador/leitor puro do cabeçalho de 64 bytes (`KXCM`, versão 1, seqlock `seq`, `width`, `height`, `fps`, `timestampUnixMs`) em `internal/v4l2/shm_format.go` (testável em qualquer OS).
  2. Implementar `internal/v4l2/v4l2_windows.go` (`//go:build windows`): `CreateFileMappingW` + `MapViewOfFile` em `Local\KaxcamSharedFrame` (`12.441.664` bytes), escrita seqlock atômica (`atomic.StoreUint64` ímpar → `copy` → par), `FileSink`, `NullSink` e `OpenSink` compatíveis com a mesma interface usada por `cmd/kaxcam` e `internal/output`.
  3. Em `cmd/kaxcam/platform_windows.go`:
     - Resolver `ffmpeg.exe` e `adb.exe` primeiro no diretório do executável (`os.Executable()`) antes do `PATH`.
     - Na partida com `--device auto`: verificar se `HKLM\SOFTWARE\Classes\CLSID\{860BB310-5D01-11D0-BD3B-00A0C911CE86}\Instance\{D4A8C7E1-6B92-4F15-9A3D-8E2F1B5C09A4}` existe; se não existir e `kaxcam-vcam.dll` estiver ao lado de `kaxcam.exe`, disparar `ShellExecuteW` com verbo `"runas"` em `regsvr32.exe /s "<caminho>\kaxcam-vcam.dll"` para registrar a câmera com 1 clique.
     - Abrir `http://localhost:8787` automaticamente no navegador padrão (`--no-open` desativa para testes/serviço).
- **Aceite:** `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go vet ./...` e `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -o /tmp/kaxcam.exe ./cmd/kaxcam` sem erros; `go test -race ./internal/v4l2` verde.

## T19 — Filtro DirectShow 64-bit `kaxcam-vcam.dll` e Verificador Nativo (`windows/vcam/`)
- **Arquivos:** `windows/vcam/kaxcam_vcam.cpp`, `windows/vcam/kaxcam_vcam.def`, `windows/vcam/vcam_verify.cpp`, `windows/desinstalar-camera.bat`.
- **O que fazer:**
  1. Implementar em C++17 puro (Win32 + DirectShow SDK headers nativos do MSVC: `dshow.h`, `dvdmedia.h`, `olectl.h`, sem dependências externas) o servidor COM in-proc `kaxcam-vcam.dll` (`CLSID_KaxcamVirtualCamera = {D4A8C7E1-6B92-4F15-9A3D-8E2F1B5C09A4}`):
     - `DllRegisterServer` / `DllUnregisterServer` registrando em `HKLM\SOFTWARE\Classes\CLSID` e em `IFilterMapper2::RegisterFilter` sob `CLSID_VideoInputDeviceCategory` com nome amigável **`kaxcam`**.
     - `IBaseFilter`, `IEnumPins`, `IPin` (saída), `IAMStreamConfig` (`GetNumberOfCapabilities`, `GetStreamCaps`, `SetFormat`, `GetFormat`), `IKsPropertySet` (`AMPROPSETID_Pin` → `PIN_CATEGORY_CAPTURE`), `IAMFilterMiscFlags` (`AM_FILTER_MISC_FLAGS_IS_SOURCE`).
     - Formatos anunciados: `MEDIASUBTYPE_NV12` e `MEDIASUBTYPE_YUY2` em `1920×1080` e `1280×720` (`30` e `60` fps), convertendo o `YUV420p` de `Local\KaxcamSharedFrame` via seqlock (com escalonamento simples se o app pedir `1280×720` de uma fonte `1920×1080`, e geração de standby Rec.709 escuro se `kaxcam.exe` estiver fechado ou ocioso > 2 s).
  2. Implementar `windows/vcam/vcam_verify.cpp`: executável de teste para CI que enumera `CLSID_VideoInputDeviceCategory`, localiza o moniker `"kaxcam"`, instancia `IBaseFilter`, consulta `IAMStreamConfig` e valida formatos e leitura de memória compartilhada.
- **Aceite:** Compila com `cl.exe /LD /EHsc /O2` no `windows-latest` e `vcam_verify.exe` passa 0 erros após `regsvr32 /s kaxcam-vcam.dll`.

## T20 — GitHub Actions Release (`v0.2.0`), Repo Público e Deploy Railway
- **Arquivos:** `.github/workflows/release.yml`, `Dockerfile`, `README.md`, `docs/DESVIOS.md`.
- **O que fazer:**
  1. Atualizar `Dockerfile` com `--no-cloud` no `ENTRYPOINT` (para que a instância do Railway nunca tente fazer `--pull` de si mesma).
  2. Criar `.github/workflows/release.yml` disparado em tags `v*` e `workflow_dispatch`, gerando e testando `kaxcam-windows-x64.zip` (`kaxcam.exe` + `kaxcam-vcam.dll` + `ffmpeg.exe` + `desinstalar-camera.bat` + `LEIAME.txt`) e `kaxcam-linux-x64.tar.gz` (`kaxcam` + `setup.sh` + `kaxcam.service` + `LEIAME.txt`), e anexando ambos ao GitHub Release.
  3. Tornar `Kaxcav/kaxcam` público (aprovado pelo dono), publicar `v0.2.0`, aguardar os jobs `windows-x64`, `linux-x64` e `release` ficarem `success`, e validar o deploy `SUCCESS` no Railway com teste real de isolamento entre uma sala `/r/{room}` e a câmera raiz do dono.
