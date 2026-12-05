#!/usr/bin/env bash
# Prepara o Linux para o kaxcam: pacotes, módulo v4l2loopback com o dispositivo /dev/video10
# ("kaxcam") e grupo video. Idempotente: rodar de novo só confere.
#
#   ./scripts/setup.sh        # pede sudo só nos passos que precisam
#   sudo ./scripts/setup.sh   # também funciona
set -euo pipefail

PACOTES=(v4l2loopback-dkms v4l2loopback-utils ffmpeg adb)
DISPOSITIVO=/dev/video10
ROTULO=kaxcam
MODPROBE_CONF=/etc/modprobe.d/kaxcam.conf
MODULES_CONF=/etc/modules-load.d/kaxcam.conf
OPCOES="options v4l2loopback devices=1 video_nr=10 card_label=${ROTULO} exclusive_caps=1 max_buffers=2"
PORTA_LAN=8788

if [[ ${EUID} -eq 0 ]]; then
  SUDO=()
  USUARIO="${SUDO_USER:-root}"
else
  SUDO=(sudo)
  USUARIO="$(id -un)"
fi

info()  { printf '==> %s\n' "$*"; }
aviso() { printf 'aviso: %s\n' "$*" >&2; }
erro()  { printf 'erro: %s\n' "$*" >&2; }

# Escreve "$2" (mais a quebra de linha) em "$1" só se o conteúdo for outro.
escrever() {
  local caminho="$1" conteudo="$2"
  if [[ -f "${caminho}" && "$(cat "${caminho}")" == "${conteudo}" ]]; then
    info "${caminho} já está certo"
    return
  fi
  info "escrevendo ${caminho}"
  printf '%s\n' "${conteudo}" | "${SUDO[@]}" tee "${caminho}" >/dev/null
}

modulo_carregado() { [[ -d /sys/module/v4l2loopback ]]; }

# Imprime o /dev/videoN cujo nome em sysfs é o rótulo do kaxcam; falha se não houver.
dispositivo_kaxcam() {
  local nome
  for nome in /sys/devices/virtual/video4linux/*/name; do
    [[ -r "${nome}" ]] || continue
    if [[ "$(cat "${nome}")" == "${ROTULO}" ]]; then
      printf '/dev/%s\n' "$(basename "$(dirname "${nome}")")"
      return 0
    fi
  done
  return 1
}

secure_boot_ligado() {
  command -v mokutil >/dev/null 2>&1 && mokutil --sb-state 2>/dev/null | grep -qi 'SecureBoot enabled'
}

explicar_mok() {
  cat >&2 <<'EOF'

O Secure Boot está ligado e o kernel recusou o módulo v4l2loopback: ele foi compilado pelo DKMS
e a chave que o assina ainda não está registrada no firmware (MOK). Para registrar:

  1. sudo mokutil --import /var/lib/shim-signed/mok/MOK.der
     (em distribuições fora da família Ubuntu: /var/lib/dkms/mok.pub)
     Defina uma senha de uso único quando o comando pedir.
  2. Reinicie. Na tela azul "MOK management": Enroll MOK → Continue → Yes → digite a senha.
  3. Rode este script de novo.

A alternativa é desligar o Secure Boot no firmware.
EOF
}

# 1. Pacotes.
faltando=()
if command -v dpkg-query >/dev/null 2>&1; then
  for pacote in "${PACOTES[@]}"; do
    if [[ "$(dpkg-query -W -f='${db:Status-Status}' "${pacote}" 2>/dev/null)" != "installed" ]]; then
      faltando+=("${pacote}")
    fi
  done
else
  command -v ffmpeg >/dev/null 2>&1 || faltando+=(ffmpeg)
  command -v adb >/dev/null 2>&1 || faltando+=(adb)
  command -v v4l2loopback-ctl >/dev/null 2>&1 || faltando+=(v4l2loopback-utils)
  modinfo v4l2loopback >/dev/null 2>&1 || faltando+=(v4l2loopback-dkms)
fi

if [[ ${#faltando[@]} -eq 0 ]]; then
  info "pacotes já instalados: ${PACOTES[*]}"
elif command -v apt-get >/dev/null 2>&1; then
  info "instalando: ${faltando[*]}"
  "${SUDO[@]}" apt-get install -y "${faltando[@]}"
else
  erro "este sistema não tem apt-get. Instale pelo gerenciador de pacotes da sua distribuição:"
  printf '  %s\n' "${faltando[@]}" >&2
  erro "(nomes do Debian/Ubuntu; o módulo de kernel é o v4l2loopback) e rode este script de novo."
  exit 1
fi

# 2. Configuração do módulo e carga no boot.
escrever "${MODPROBE_CONF}" "${OPCOES}"
escrever "${MODULES_CONF}" "v4l2loopback"

# 3. Módulo e dispositivo. Um módulo já carregado nunca é descarregado: pode estar em uso.
if ! modulo_carregado; then
  info "carregando o módulo v4l2loopback"
  if ! "${SUDO[@]}" modprobe v4l2loopback; then
    erro "modprobe v4l2loopback falhou."
    if secure_boot_ligado; then
      explicar_mok
    else
      erro "veja o motivo com: sudo dmesg | tail -n 20"
    fi
    exit 1
  fi
elif ! dispositivo_kaxcam >/dev/null; then
  info "módulo já carregado sem o dispositivo ${ROTULO}; criando ${DISPOSITIVO}"
  if ! "${SUDO[@]}" v4l2loopback-ctl add -n "${ROTULO}" -x 1 "${DISPOSITIVO}"; then
    erro "não deu para criar ${DISPOSITIVO} com o módulo já carregado."
    erro "feche os programas que usam o v4l2loopback e reinicie: a configuração gravada vale no próximo boot."
    exit 1
  fi
fi

# 4. Conferência do dispositivo e do grupo.
if ! encontrado="$(dispositivo_kaxcam)"; then
  erro "o módulo está carregado, mas nenhum dispositivo se chama ${ROTULO}."
  erro "reinicie para a configuração de ${MODPROBE_CONF} valer."
  exit 1
fi
if [[ ! -c "${encontrado}" ]]; then
  erro "${encontrado} está no sysfs, mas não existe como dispositivo de caracteres."
  exit 1
fi
if [[ "${encontrado}" == "${DISPOSITIVO}" ]]; then
  info "dispositivo pronto: ${encontrado} (${ROTULO})"
else
  aviso "o dispositivo ${ROTULO} ficou em ${encontrado}, não em ${DISPOSITIVO}; o kaxcam acha pelo nome e usa esse."
fi

novo_login=0
if [[ "${USUARIO}" == "root" ]]; then
  info "rodando como root sem sudo: grupo video não se aplica"
elif id -nG "${USUARIO}" | tr ' ' '\n' | grep -qx video; then
  info "usuário ${USUARIO} já está no grupo video"
else
  info "adicionando ${USUARIO} ao grupo video"
  "${SUDO[@]}" usermod -aG video "${USUARIO}"
  novo_login=1
fi

# 6. Firewall: só informa, não altera.
if [[ -r /etc/ufw/ufw.conf ]] && grep -qi '^ENABLED=yes' /etc/ufw/ufw.conf; then
  printf '\nO ufw está ativo. Para usar o celular por Wi-Fi, libere a porta do kaxcam:\n\n  sudo ufw allow %s/tcp\n' "${PORTA_LAN}"
fi

printf '\nPronto. Inicie o kaxcam e abra http://localhost:8787 no computador.\n'
if [[ ${novo_login} -eq 1 ]]; then
  aviso "saia da sessão e entre de novo: o grupo video só vale a partir do próximo login."
fi
