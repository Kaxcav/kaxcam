/** Números de leitura no formato pt-BR, com uma casa decimal no máximo. */

const one = new Intl.NumberFormat('pt-BR', { maximumFractionDigits: 1 })

/** kbps → "8,1 Mbps"; abaixo de 1 Mbps mostra em kbps, para não arredondar para zero. */
export function formatBitrate(kbps: number): string {
  return kbps >= 1000 ? `${one.format(kbps / 1000)} Mbps` : `${one.format(kbps)} kbps`
}
