# kaxcam — instruções para agentes

Câmera do celular Android como webcam no Linux. Página web no celular (WebCodecs H.264 sobre WebSocket), daemon em Go no PC, saída em v4l2loopback.

## Leia antes de tocar em código

1. `docs/superpowers/specs/2026-12-04-kaxcam-design.md` — o quê e por quê.
2. `docs/superpowers/plans/2026-12-04-kaxcam-plan.md` — como, tarefa por tarefa, com aceite.

## Regras

- **Go 1.24+, só biblioteca padrão.** Não adicione módulos. `go list -m all` imprime uma linha.
- **Front:** Vite + React + TypeScript + Tailwind v4 + shadcn/ui + tema tweakcn, com pnpm. Nada de CDN ou fonte externa.
- **Contratos congelados** (protocolo WebSocket, argv do ffmpeg, constantes v4l2, regra de auth): mudança só com registro em `docs/DESVIOS.md` contendo motivo e medição.
- **Latência do ffmpeg — três invariantes medidas:**
  1. nunca usar `-fflags nobuffer` (perde o primeiro GOP);
  2. em H.264, cada access unit é seguido de um AUD (`00 00 00 01 09 F0`) no mesmo `Write`;
  3. `-threads 1` no lado da saída.
  `make probe` reproduz a medição. Se o número piorar, pare.
- **O dispositivo de vídeo nunca é fechado em operação normal.** Só `internal/output` escreve nele.
- **A leitura do WebSocket do celular nunca bloqueia** esperando o decoder.
- **Auth:** loopback só é confiável com `Host` local e `Origin` do mesmo host; fora de loopback, token obrigatório.
- **Comandos externos** (ffmpeg, adb) com argv fixo, sem shell.
- **Git:** não rode git (`init`, `add`, `commit`, `push`). A entrega fica como alteração na pasta; quem commita é o dono.
- Sem stub, sem `TODO`, sem teste pulado sem motivo escrito.

## Como este repo é construído

Pela Fábrica Kaxcav, em quatro despachos: `bash scripts/despachar.sh` (veja o cabeçalho do script). Cada despacho recebe um intervalo de tarefas do plano. Antes de cada tarefa, rode o Aceite dela e pule se já passa: uma fase pode ser repetida ou retomada por outro agente.

## Comandos

```
make build     # front + bin/kaxcam
make test      # go vet + go test -race
make e2e       # Chrome headless com câmera falsa → daemon → preview
make probe     # latência do estágio de decode
make run       # sobe o daemon local
```

## Pronto significa

`make build test e2e probe` verdes, `docs/RELATORIO.md` escrito, desvios registrados em `docs/DESVIOS.md`.

## O que não dá para testar em build

O ioctl real do v4l2loopback (precisa do módulo de kernel) e o adb (precisa do aparelho). Ambos têm teste com dublê e ficam no checklist manual do README.
