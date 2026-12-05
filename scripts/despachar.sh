#!/usr/bin/env bash
# Constrói o kaxcam pela Fábrica Kaxcav: quatro despachos em sequência, um por fase do plano.
#
#   bash scripts/despachar.sh              # GLM primeiro; se uma fase não entregar, agy Neon
#   bash scripts/despachar.sh --dry-run    # só mostra os comandos
#   bash scripts/despachar.sh --from 3     # retoma na fase 3
#
# Opções (ou variáveis de ambiente de mesmo nome em maiúsculas):
#   --provider <nome>      provedor da fábrica (padrão: glm)
#   --model <id>           modelo do provedor (padrão: o do provedor na fábrica)
#   --fallback <p[:m]>     segundo provedor se o primeiro não entregar (padrão:
#                          agy:gemini-pro-orchestrator-neon; "none" desliga)
#   --timeout <s>          limite por despacho (padrão: 7200)
#   --from <n> | --only <n>  fases 1 a 4
#   FABRICA=/caminho/fabrica  se o executável não estiver no PATH
#
# Como funciona:
# - Cada fase é um `fabrica dispatch --isolation direto --wait`. "direto" porque a pasta não é um
#   repositório git e porque o trabalho parcial fica na pasta: o próximo despacho continua dele.
# - O objetivo manda o agente rodar o Aceite de cada tarefa antes de fazê-la e pular as que já
#   passam, então repetir uma fase é seguro.
# - Depois de cada despacho o script roda os gates da fase por conta própria. Só avança se passarem.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PLANO="docs/superpowers/plans/2026-12-04-kaxcam-plan.md"
SPEC="docs/superpowers/specs/2026-12-04-kaxcam-design.md"

FABRICA="${FABRICA:-fabrica}"
PROVIDER="${PROVIDER:-glm}"
MODEL="${MODEL:-}"
FALLBACK="${FALLBACK:-agy:gemini-pro-orchestrator-neon}"
TIMEOUT="${TIMEOUT:-7200}"
FROM=1
ONLY=""
DRY=0

uso() { sed -n '2,15p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; }

precisa_valor() { [[ $# -ge 2 ]] || { echo "falta o valor de $1" >&2; exit 2; }; }

while [[ $# -gt 0 ]]; do
  case "$1" in
    --provider) precisa_valor "$@"; PROVIDER="$2"; shift 2 ;;
    --model)    precisa_valor "$@"; MODEL="$2"; shift 2 ;;
    --fallback) precisa_valor "$@"; FALLBACK="$2"; shift 2 ;;
    --timeout)  precisa_valor "$@"; TIMEOUT="$2"; shift 2 ;;
    --from)     precisa_valor "$@"; FROM="$2"; shift 2 ;;
    --only)     precisa_valor "$@"; ONLY="$2"; shift 2 ;;
    --dry-run)  DRY=1; shift ;;
    -h|--help)  uso; exit 0 ;;
    *) echo "opção desconhecida: $1" >&2; uso >&2; exit 2 ;;
  esac
done

[[ "$FROM" =~ ^[1-4]$ ]] || { echo "--from aceita 1 a 4" >&2; exit 2; }
[[ -z "$ONLY" || "$ONLY" =~ ^[1-4]$ ]] || { echo "--only aceita 1 a 4" >&2; exit 2; }
[[ "$TIMEOUT" =~ ^[0-9]+$ ]] || { echo "--timeout é em segundos" >&2; exit 2; }

NOME=("" "Fundação" "Saída e servidor" "Front" "Entrega")
TAREFAS=("" "T01 a T05" "T06 a T10" "T11 a T13" "T14 a T16")

gates() {
  case "$1" in
    1) printf '%s\n' "go vet ./..." "go test -race ./..." ;;
    2) printf '%s\n' "go vet ./..." "go test -race ./..." "go build -o bin/kaxcam ./cmd/kaxcam" ;;
    3) printf '%s\n' "make build" ;;
    4) printf '%s\n' "make test" "make e2e" "make probe" ;;
  esac
}

objetivo() {
  printf '%s' "Você é o construtor do kaxcam. A arquitetura já está decidida: implemente, não redesenhe. " \
    "Leia AGENTS.md, ${SPEC} e ${PLANO}, inteiros. " \
    "Execute SOMENTE as tarefas ${TAREFAS[$1]} do plano, em ordem. " \
    "Antes de cada tarefa rode o Aceite dela: se já passa, pule para a próxima. " \
    "Use os valores exatos do plano (argv do ffmpeg, constantes v4l2, layout de bytes, nomes de campo JSON). " \
    "Go só com biblioteca padrão. " \
    "Não rode git, sudo nem scripts/setup.sh, e não toque em /dev/video*. " \
    "Desvio do plano vai em docs/DESVIOS.md com motivo e medição. " \
    "Ao terminar, acrescente em docs/RELATORIO.md uma seção desta fase com o que foi feito por tarefa e a saída resumida dos aceites."
}

montar() { # fase provedor modelo -> preenche CMD
  CMD=("$FABRICA" dispatch --kind pensar --provider "$2")
  [[ -n "$3" ]] && CMD+=(--model "$3")
  CMD+=(--isolation direto --globs "**" --timeout "$TIMEOUT")
  local g
  while IFS= read -r g; do CMD+=(--gate "$g"); done < <(gates "$1")
  CMD+=(--wait "$(objetivo "$1")")
}

mostrar() { # comando sem o objetivo (último argumento), que é impresso à parte
  printf '   '
  printf ' %q' "${CMD[@]:0:${#CMD[@]}-1}"
  printf ' "<objetivo>"\n'
}

despachar() { # fase provedor modelo
  local rotulo="$2"
  [[ -n "$3" ]] && rotulo="$2 ($3)"
  montar "$@"
  echo "-> despachando para $rotulo"
  local saida="$LOGS/fase$1-$2.json"
  if ! (cd "$ROOT" && "${CMD[@]}") | tee "$saida"; then
    echo "   $rotulo não entregou a fase $1 (saída em $saida)"
    return 1
  fi
}

conferir() { # fase
  local g log="$LOGS/fase$1-gates.log"
  : >"$log"
  while IFS= read -r g; do
    echo "-> conferindo: $g"
    if ! (cd "$ROOT" && bash -c "$g") >>"$log" 2>&1 </dev/null; then
      echo "   reprovado: $g (log em $log)"
      return 1
    fi
  done < <(gates "$1")
}

tentar() { despachar "$@" && conferir "$1"; }

FB_PROV=""
FB_MODEL=""
if [[ -n "$FALLBACK" && "$FALLBACK" != "none" ]]; then
  FB_PROV="${FALLBACK%%:*}"
  [[ "$FALLBACK" == *:* ]] && FB_MODEL="${FALLBACK#*:}"
  [[ "$FB_PROV" == "$PROVIDER" && "$FB_MODEL" == "$MODEL" ]] && FB_PROV=""
fi

[[ -f "$ROOT/$PLANO" ]] || { echo "plano não encontrado: $ROOT/$PLANO" >&2; exit 1; }

if ((DRY)); then
  for n in 1 2 3 4; do
    ((n < FROM)) && continue
    [[ -n "$ONLY" && "$n" != "$ONLY" ]] && continue
    echo "== Fase $n — ${NOME[$n]} (${TAREFAS[$n]}) =="
    echo "   objetivo: $(objetivo "$n")"
    montar "$n" "$PROVIDER" "$MODEL"; mostrar
    if [[ -n "$FB_PROV" ]]; then
      echo "   se não entregar:"
      montar "$n" "$FB_PROV" "$FB_MODEL"; mostrar
    fi
  done
  exit 0
fi

command -v "$FABRICA" >/dev/null 2>&1 || {
  echo "executável '$FABRICA' não está no PATH. Rode com FABRICA=/caminho/para/fabrica" >&2
  exit 1
}

LOGS="${TMPDIR:-/tmp}/kaxcam-despacho"
mkdir -p "$LOGS"

for n in 1 2 3 4; do
  ((n < FROM)) && continue
  [[ -n "$ONLY" && "$n" != "$ONLY" ]] && continue
  echo "== Fase $n — ${NOME[$n]} (${TAREFAS[$n]}) =="
  if tentar "$n" "$PROVIDER" "$MODEL"; then
    continue
  fi
  if [[ -n "$FB_PROV" ]] && tentar "$n" "$FB_PROV" "$FB_MODEL"; then
    continue
  fi
  echo
  echo "A fase $n não foi entregue. O que já foi feito está na pasta."
  echo "Retome com: bash scripts/despachar.sh --from $n"
  exit 1
done

echo
echo "Todas as fases pedidas passaram nos gates. Relatório: docs/RELATORIO.md"
