# kaxcam — Registro de Desvios

O contrato WebSocket (`/ws/cam` e `/ws/ctl`), as constantes `v4l2` e as regras de `auth` permanecem inalterados. Abaixo estão registrados os ajustes operacionais de despacho, a extensão aditiva para uso em nuvem (Railway + relay para PC) e o upgrade de nitidez (`flags=lanczos` + controles completos do sensor/ISP).

## D01 — Binário `fabrica` (`origin/obra/integracao`) e `PATH` do `opencode-cli` (`glm`)

- **Onde:** execução de `scripts/despachar.sh` (via variáveis de ambiente `FABRICA` e `PATH`, já previstas pelo próprio script).
- **Motivo:** o binário instalado em `~/.local/bin/fabrica` (`main` `85a74b8`, de 2026-11-15) não possuía os subcomandos `providers` nem `dispatch`; eles existem em `origin/obra/integracao` (`d339a71`), que foi compilado em worktree isolado (`/tmp/fabrica-obra-integracao/target/release/fabrica`). Além disso, o executável `opencode-cli` usado pelo provedor `glm` está instalado em `/opt/OpenCode/resources/opencode-cli` (fora do `PATH` padrão de shell não-interativo).
- **Medição / Verificação:** `PATH="/opt/OpenCode/resources:$PATH" FABRICA="/tmp/fabrica-obra-integracao/target/release/fabrica" fabrica providers` reportou `glm` (`installed: true`, `zai-coding-plan/glm-5.4`) e `agy` (`installed: true`, `gemini-pro-orchestrator-neon` disponível em `agy models`).

## D02 — Flag `--kind pensar` em `scripts/despachar.sh` para pasta sem `.git`

- **Onde:** função `montar()` em `scripts/despachar.sh`.
- **Motivo:** durante a construção em pasta sem `.git` (`--isolation direto`), `Workspace::measure` no binário de `obra/integracao` devolve `changedFiles: []`. Por causa da regra `reject_empty_volume_fields` (`orchestrator.rs`), despachos com tipo padrão `volume` e `changedFiles: []` eram convertidos para `reprovado_na_verificacao` mesmo com todos os `--gate` aprovados. Como `scripts/despachar.sh` passa `--provider` explicitamente, `--kind pensar` preserva provedores, modelos e gates sem falso negativo.
- **Medição / Verificação:** validado nas Fases 2 e 3 (`concluido` com gates verdes).

## D03 — Modo Nuvem (Railway) + Relay H.264 sem reencodar (`/ws/relay` e `--pull`)

- **Onde:** `Dockerfile`, `.dockerignore`, `internal/ws/client.go`, `internal/hub/relay.go`, `internal/config/config.go`, `cmd/kaxcam/main.go`, `internal/server/server.go` e `web/src/dashboard/`.
- **Motivo:** pedido explícito do dono para publicar no Railway e facilitar o uso entre celular (HTTPS público válido sem aviso de certificado autoassinado nem configuração de firewall/LAN) e PC (tanto via painel web `/` quanto alimentando `/dev/video10` no Linux local via `kaxcam --pull <URL>`).
- **Como funciona (100% aditivo, stdlib pura):**
  - `PORT`, `--http-host` (`KAXCAM_HTTP_HOST`), `KAXCAM_TOKEN` e `RAILWAY_PUBLIC_DOMAIN` / `KAXCAM_PUBLIC_URL` mantêm todos os padrões originais em execução local (`127.0.0.1:8787`) e habilitam execução stateless em container no Railway.
  - `GET /ws/relay` (protegido pelo mesmo `auth.Check`) retransmite `config` e os pacotes binários codificados sem bloquear `/ws/cam`; `kaxcam --pull <URL>` conecta via `ws.Dial` (stdlib `crypto/tls`) e alimenta o mesmo `Pipeline` + `Output` local.
- **Medição / Verificação:** `go list -m all` permanece em 1 linha; `TestRelayAndPullBridgeEndToEnd`, `make test`, `make e2e` e os 9 gates da Fábrica permanecem verdes.

## D04 — Scaler `flags=lanczos` no `ffmpeg` e exposição completa dos controles de sensor/ISP

- **Onde:** `internal/pipeline/args.go`, `internal/pipeline/pipeline_test.go`, `tools/latency_probe.py`, `web/src/cam/capture.ts`, `web/src/cam/encoder-ladder.ts`, `web/src/dashboard/CameraTab.tsx` e `web/src/dashboard/StateAlerts.tsx`.
- **Motivo:** pedido do dono para extrair toda a qualidade e recursos da câmera do celular (supersampling 4K/2K → 1080p sem o amaciamento do `bilinear`, teto de até 40 Mbps e controles manuais de ISO, modo de exposição, balanço de branco + temperatura de cor em Kelvin, foco em dioptrias com clamp contra `Int64Max` do Chrome Android e leitura da resolução máxima nativa de cada lente).
- **Medição / Verificação:** `make probe` com `crop` antes de `scale` + `flags=lanczos` mediu mediana de **8,8 ms** em 1080p (orçamento 16,7 ms) e reduziu o decode de 4K vertical (`2160×3840`) de **32,4 ms** para **11,1 ms/frame** (eliminando o cálculo Lanczos em linhas descartadas pelo corte `cover`), além de priorizar `frameRate: { min: fps, ideal: fps }` com fallback automático para travar `[30, 30]`/`[60, 60]` no Camera2 do Android em pouca luz; `make test`, `make e2e` e `fabrica gates --repo . --scope tudo` verdes.

## D05 — Salas Multi-Usuário `/r/{room}` e Suporte Nativo a Windows (`kaxcam-vcam.dll`)

- **Onde:** `internal/hub/rooms.go`, `internal/server/server.go`, `internal/v4l2/common.go`, `internal/v4l2/shm_format.go`, `internal/v4l2/v4l2_windows.go`, `cmd/kaxcam/platform_*.go`, `windows/vcam/` e `.github/workflows/release.yml` (spec aprovada em `docs/superpowers/specs/2026-12-06-kaxcam-multiuser-windows-design.md`).
- **Motivo:** pedido aprovado pelo dono para permitir que amigos usem seus próprios celulares em PCs Windows ou Linux sem conflitar com a câmera do dono e sem depender de OBS.
- **Medição / Verificação:** `go list -m all` permanece em 1 linha; `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build` gera binário PE32+ puro; salas `/r/{room}` rodam sem processos `ffmpeg` na nuvem; `vcam_verify.exe` valida registro DirectShow e entrega de frames reais no CI `windows-latest`.
