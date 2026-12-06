# language: pt
@REQ-MULTI-001 @REQ-WIN-001
Funcionalidade: Salas isoladas multi-usuário na nuvem e câmera virtual nativa no Windows
  Como um grupo de amigos usando Android com PCs Windows ou Linux
  Queremos parear cada celular com o próprio PC sem conflito entre câmeras e sem instalar OBS
  Para usar a câmera kaxcam no Discord, Meet e OBS em qualquer sistema operacional

  @REQ-MULTI-001
  Cenário: Isolamento criptográfico entre salas de amigos e câmera raiz do dono
    Dado que o servidor kaxcam possui a rota raiz do dono e o registro de salas "/r/{room}"
    Quando o PC do Amigo A conecta com segredo "segredo_amigo_a_256_bits_valido" na sala derivada dele
    E o celular do Amigo A envia quadros H.264 e telemetria para "/r/{roomA}/ws/cam"
    Então o PC do Amigo A recebe os quadros e controles exclusivos da sala A
    E uma tentativa de conexão em "/r/{roomA}/ws/relay" com o segredo do Amigo B recebe HTTP 401
    E a sessão raiz "/ws/cam" do dono permanece intacta sem substituição

  @REQ-MULTI-002
  Cenário: Proteção de recursos e coleta de salas ociosas na nuvem
    Dado que salas "/r/{room}" operam em memória sem instanciar processos ffmpeg
    Quando o limite de 32 salas simultâneas é atingido
    Então uma 33ª sala nova recebe HTTP 503 sem afetar as 32 salas ativas
    E salas sem conexões ativas por mais de 5 minutos são removidas automaticamente

  @REQ-WIN-001
  Cenário: Escrita lock-free em memória compartilhada e câmera virtual DirectShow no Windows
    Dado que o kaxcam.exe no Windows abre o mapeamento "Local\KaxcamSharedFrame"
    Quando quadros YUV420p são gravados com protocolo seqlock par/ímpar
    Então o cabeçalho contém magic "KXCM", versão 1, dimensões válidas e heartbeat atualizado
    E o filtro DirectShow kaxcam-vcam.dll enumera "kaxcam" em CLSID_VideoInputDeviceCategory entregando NV12 e YUY2
