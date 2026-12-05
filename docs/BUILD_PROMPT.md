# Como disparar o build

## Pela Fábrica Kaxcav (caminho normal)

```
cd ~/projects/kaxcam
bash scripts/despachar.sh --dry-run   # confere os quatro comandos
bash scripts/despachar.sh             # GLM primeiro; fase que não entregar vai para a agy Neon
```

O script faz um `fabrica dispatch --isolation direto --wait` por fase (T01–T05, T06–T10, T11–T13, T14–T16), confere os gates da fase por conta própria e só então avança. Parou no meio: `bash scripts/despachar.sh --from <fase>`.

Trocar de construtor: `--provider agy --model gemini-pro-orchestrator` (Carbon), `--fallback none` para não ter segundo provedor.

## Colando em um agente, sem a fábrica

Com a pasta `~/projects/kaxcam` como diretório de trabalho:

```
Você é o construtor do kaxcam. A arquitetura já está decidida e aprovada; seu trabalho é implementar, não redesenhar.

1. Leia AGENTS.md, depois docs/superpowers/specs/2026-12-04-kaxcam-design.md, depois docs/superpowers/plans/2026-12-04-kaxcam-plan.md, inteiros.
2. Execute as tarefas T01 a T16 do plano, em ordem. Antes de cada uma rode o Aceite dela: se já passa, pule.
3. Só avance com o aceite da tarefa passando.
4. Onde o plano traz valor exato (argv do ffmpeg, constantes e structs v4l2, layout de bytes, nomes de campo JSON), use o valor exato.
5. Go só com biblioteca padrão. No front, shadcn/ui + tema tweakcn, sem CDN e sem fonte externa.
6. Desvio do plano: registre em docs/DESVIOS.md (o quê, por quê, medição) e só siga se o aceite continuar passando.
7. Pare e pergunte se: um aceite falhar após duas tentativas com abordagens diferentes; faltar dependência de sistema (ffmpeg com libx264/libvpx, Chrome, pnpm, Go 1.24+); algo exigir sudo.
8. Não rode git, sudo nem scripts/setup.sh. Não toque em /dev/video*. Os testes usam --device file: ou --device none.
9. Ao terminar, escreva docs/RELATORIO.md: o que foi feito por tarefa, saída resumida de make test / make e2e / make probe, desvios, e o que ficou para o checklist no aparelho.
```

## Revisão

Com o `docs/RELATORIO.md` escrito, a revisão confere: `make build test e2e probe`, `go list -m all` com uma linha, ausência de URL externa em `web/dist`, e o conteúdo de `docs/DESVIOS.md`.
