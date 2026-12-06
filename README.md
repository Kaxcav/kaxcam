# kaxcam

A câmera do celular Android como webcam no **Linux** e no **Windows 10/11**. O celular abre uma página no
Chrome, codifica o vídeo em H.264 por hardware e manda por WebSocket; o daemon em Go decodifica com o
`ffmpeg` (Lanczos) e alimenta a webcam virtual **`kaxcam`** (`/dev/video10` no Linux via `v4l2loopback`,
ou filtro DirectShow `kaxcam-vcam.dll` no Windows via memória compartilhada lock-free) — pronta para
Discord, Meet, OBS e Firefox, sem aplicativo para instalar no celular e sem conflito entre amigos
(cada PC gera sua própria sala criptográfica isolada `/r/<sala>`).

## Download pronto para amigos (Windows & Linux)

Baixe o pacote pronto na página de [**Releases**](https://github.com/Kaxcav/kaxcam/releases/latest):

- **Windows 10/11 (`kaxcam-windows-x64.zip`):** extraia a pasta e abra **`kaxcam.exe`** (confirme o aviso
  do Windows na 1ª vez para registrar a câmera **`kaxcam`**; o `ffmpeg.exe` já vem incluso e o navegador
  abre sozinho em `http://localhost:8787` com o seu QR Code exclusivo).
- **Linux (`kaxcam-linux-x64.tar.gz`):** extraia, rode `./setup.sh` uma vez (cria `/dev/video10`) e
  inicie `./kaxcam`, abrindo `http://localhost:8787`.

## Requisitos

- Linux com `ffmpeg` 6.0 ou mais novo, o módulo `v4l2loopback` e, para usar o cabo, `adb`.
  `scripts/setup.sh` instala e configura os três em Debian/Ubuntu.
- Celular com Android 10+ e Chrome 107+.
- Para compilar: Go 1.24+, Node e pnpm.

## Instalação

```bash
./scripts/setup.sh   # pacotes, módulo de kernel, /dev/video10 e grupo video (pede sudo)
make install         # compila o front e o daemon e instala em ~/.local/bin/kaxcam
```

O setup pode pedir um novo login (grupo `video`) e, com Secure Boot ligado, o registro da chave
MOK; ele explica o que fazer nos dois casos. Rodar de novo é seguro: ele só confere.

Para subir junto com a sessão:

```bash
install -Dm644 scripts/kaxcam.service ~/.config/systemd/user/kaxcam.service
systemctl --user enable --now kaxcam
```

## Início rápido

Inicie o daemon (`kaxcam`, ou `make run` a partir do repositório) e abra o painel em
<http://localhost:8787>. Inicie o kaxcam **antes** do programa que vai usar a câmera.

### Pelo cabo (menor latência)

1. No celular, ative a depuração USB (Opções do desenvolvedor) e conecte o cabo.
2. Aceite no celular o pedido para autorizar este computador.
3. No painel, aba **Conexão**, clique em **Abrir no celular**. O daemon faz o `adb reverse` e abre
   `http://localhost:8787/cam` no Chrome do aparelho. Com "ao conectar" ligado, isso acontece
   sozinho toda vez que o aparelho é autorizado.
4. Permita o uso da câmera. O painel passa a mostrar **AO VIVO**.

### Por Wi-Fi

1. No painel, aba **Conexão**, leia o QR com a câmera do celular (ou copie o link).
2. O Chrome avisa que o certificado não é confiável: ele é gerado nesta máquina. Toque em
   **Avançado → Continuar** uma vez.
3. Permita o uso da câmera.

O link do QR leva um token de acesso no fragmento (`#k=…`); sem ele o daemon recusa qualquer
conexão que não venha do próprio computador. Se o `ufw` estiver ativo, libere a porta:
`sudo ufw allow 8788/tcp`. Para não escutar na rede, inicie com `--no-lan`.

### Pela nuvem / Railway (sem cabo e sem abrir porta na rede)

Com o container rodando no Railway (`Dockerfile` incluso, variáveis `KAXCAM_TOKEN` e domínio público
gerado):

1. No **celular**, abra `https://<dominio>/cam#k=<TOKEN>` (ou leia o QR na aba **Conexão** do painel).
   O HTTPS já é público e válido — não há aviso de certificado.
2. No **PC (navegador)**, abra `https://<dominio>/#k=<TOKEN>` para ver o vídeo ao vivo e controlar
   lente, zoom, lanterna, rotação e resolução em tempo real.
3. No **PC Linux (webcam `/dev/video10` para Discord/Meet/OBS)**, puxe o stream H.264/VP8/VP9 sem
   re-encode direto da instância Railway:
   ```bash
   kaxcam --pull "https://<dominio>#k=<TOKEN>"
   ```

### No programa de vídeo

Escolha a câmera **kaxcam**. Sem celular conectado ela mostra uma tela de espera; o dispositivo
fica sempre aberto, então o programa não perde a câmera quando o celular cai e volta.

## Ajustes

Tudo é feito pelo painel e vale na hora:

- **Câmera:** qual câmera, resolução (720p a 4K), fps, bitrate, codec e, quando o aparelho
  oferece, zoom, lanterna, foco e compensação de exposição.
- **Saída:** enquadramento (`cover` preenche e corta, `contain` mostra tudo com bordas), rotação, espelho, faixa de cor e o canvas do
  dispositivo (720p ou 1080p, 30 ou 60 fps).

Na página do celular há trocar câmera, lanterna, pausar e **apagar tela** (a tela fica preta sem
parar a captura; um toque volta).

## Linha de comando

```
kaxcam [--device auto|/dev/videoN|file:PATH|none] [--size 1920x1080] [--fps 30]
       [--http-host 127.0.0.1] [--port 8787] [--tls-port 8788] [--no-lan]
       [--pull URL#k=TOKEN] [--cloud-relay URL] [--no-cloud] [--no-open]
       [--hwaccel none|vaapi|cuda] [--ffmpeg caminho] [--adb caminho] [--version]
```

As flags valem só para aquela execução; o que é ajustado no painel fica em
`~/.config/kaxcam/config.json` (ou em `$KAXCAM_CONFIG_DIR`). `file:PATH` grava os quadros crus num
arquivo e existe para os testes. Códigos de saída: 0 ao receber SIGINT/SIGTERM, 1 em erro de
configuração, 2 se o ffmpeg não foi encontrado.

## Problemas

| Sintoma | Causa provável | O que fazer |
|---|---|---|
| A câmera **kaxcam** não aparece no programa | módulo não carregado, ou o programa foi aberto antes do kaxcam | o painel mostra "sem dispositivo" se o módulo falta: rode `./scripts/setup.sh` e reinicie o kaxcam. Se o painel está normal, feche e abra o programa (em navegador, recarregue a aba) |
| O painel mostra "sem dispositivo" depois do setup | usuário ainda fora do grupo `video`, ou Secure Boot barrando o módulo | saia da sessão e entre de novo; confira com `ls -l /dev/video10` e `cat /sys/devices/virtual/video4linux/video10/name` |
| "Abrir no celular" não faz nada | aparelho não autorizado ou `adb` ausente | a aba Conexão mostra o estado do adb; reconecte o cabo e aceite o pedido no celular |
| A página do celular diz "Use o cabo (localhost) ou o link https do QR" | aberta por `http://` com o IP da máquina | a câmera só abre em contexto seguro: use o QR (https) ou o cabo |
| A página do celular diz "Abra no Chrome" | navegador sem WebCodecs | use o Chrome do Android |
| Imagem de lado ou de cabeça para baixo | o celular foi girado | aba Saída → rotação |
| Imagem espelhada | câmera frontal | aba Saída → espelho |
| Imagem lavada (preto acinzentado) ou escura demais | faixa de cor trocada | aba Saída → faixa de cor: "completa" se lavada, "limitada" se escura |
| Barras pretas nas laterais | proporção da câmera diferente do canvas | aba Saída → enquadramento `cover` |
| Latência subindo com o tempo | o decoder ou a rede não acompanham | veja a faixa de métricas: **backlog** e **resyncs** crescendo indicam decoder lento (baixe a resolução ou use `--hwaccel vaapi`); **descartados** crescendo indica rede lenta (baixe o bitrate ou use o cabo) |
| "celular em segundo plano" no painel | o Chrome saiu da frente no celular | volte para a aba do kaxcam; use "apagar tela" em vez de bloquear o aparelho |
| O Chrome pede o certificado de novo | o IP da máquina mudou, e a exceção do Chrome vale por endereço | aceite outra vez |

O daemon registra em stderr cada conexão, configuração de stream, resync e reinício de decoder:
`journalctl --user -u kaxcam -f` se estiver como serviço.

## Desenvolvimento

```
make build     # front + bin/kaxcam
make test      # go vet + go test -race
make e2e       # Chrome headless com câmera falsa → daemon → preview
make probe     # latência do estágio de decode
make run       # sobe o daemon local
```

`make e2e` usa o Chrome do sistema; `KAXCAM_CHROME=/caminho/chrome` aponta para outro. O desenho
está em `docs/superpowers/specs/`, o plano em `docs/superpowers/plans/`, e o que foi medido na
construção em `docs/RELATORIO.md`.

## Checklist no aparelho

O `ioctl` real do v4l2loopback precisa do módulo de kernel e o adb precisa de um celular: nenhum
dos dois roda nos testes automáticos (ambos têm teste com dublê). Confira à mão depois de instalar:

- [ ] `./scripts/setup.sh` termina com "dispositivo pronto: /dev/video10 (kaxcam)".
- [ ] `kaxcam` sobe sem o aviso de dispositivo ausente e o painel mostra `/dev/video10`.
- [ ] `v4l2-ctl -d /dev/video10 --get-fmt-video-out` mostra `YU12`, 1920×1080.
- [ ] `ffplay /dev/video10` mostra a tela de espera sem celular e o vídeo com celular.
- [ ] Cabo: o aparelho aparece na aba Conexão, "Abrir no celular" abre a página e o `adb reverse` fica ativo (`adb reverse --list`).
- [ ] Wi-Fi: o QR abre a página por https e a câmera inicia depois de aceitar o certificado.
- [ ] Discord, Meet, OBS e Firefox listam **kaxcam** e mostram o vídeo.
- [ ] Girar o celular e ajustar a rotação no painel corrige a imagem em menos de 1 s.
- [ ] Lanterna e zoom respondem pelo painel (em aparelho que ofereça).
- [ ] Trocar o canvas para 720p com um programa lendo a câmera: ou troca, ou o painel mostra o erro e a imagem continua.
- [ ] Fechar a página no celular: o programa de vídeo passa para a tela de espera em ~1,5 s e volta sozinho ao reabrir.
- [ ] 30 minutos de sessão: a latência ponta a ponta do painel não cresce e o backlog fica em 0–2.
