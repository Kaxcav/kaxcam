/**
 * Conversão AVCC → Annex B, para quando o encoder só entrega o formato `avc`.
 *
 * Em `avc`, cada NAL vem precedido do próprio comprimento em `lengthSizeMinusOne + 1` bytes
 * (big-endian). O daemon só aceita Annex B (`00 00 00 01` antes de cada NAL) e, num keyframe,
 * os SPS/PPS só existem no `avcC` de `metadata.decoderConfig.description`.
 */

const START_CODE: readonly number[] = [0, 0, 0, 1]

/** `avcC` (ISO 14496-15) já validado. */
export interface AvcC {
  /** Bytes de cada campo de comprimento: 1, 2, 3 ou 4. */
  lengthSize: number
  /** SPS e PPS, cada um precedido do start code de 4 bytes. */
  parameterSets: Uint8Array
}

function toBytes(description: AllowSharedBufferSource): Uint8Array {
  return ArrayBuffer.isView(description)
    ? new Uint8Array(description.buffer, description.byteOffset, description.byteLength)
    : new Uint8Array(description)
}

/** Lê o `avcC`; `null` se veio vazio ou malformado (o chunk segue cru e o daemon se encarrega). */
export function parseAvcC(description: AllowSharedBufferSource | null | undefined): AvcC | null {
  if (description === null || description === undefined) {
    return null
  }
  const bytes = toBytes(description)
  if (bytes.length < 8 || bytes[0] !== 1) {
    return null
  }

  let position = 5
  const sets: Array<[offset: number, length: number]> = []
  const take = (count: number): boolean => {
    for (let i = 0; i < count; i++) {
      if (position + 2 > bytes.length) {
        return false
      }
      const length = (bytes[position] << 8) | bytes[position + 1]
      position += 2
      if (length === 0 || position + length > bytes.length) {
        return false
      }
      sets.push([position, length])
      position += length
    }
    return true
  }

  if (position >= bytes.length || !take(bytes[position++] & 0x1f)) {
    return null
  }
  if (position >= bytes.length || !take(bytes[position++])) {
    return null
  }
  // Pelo menos um SPS e um PPS.
  if (sets.length < 2) {
    return null
  }

  let total = 0
  for (const [, length] of sets) {
    total += START_CODE.length + length
  }
  const parameterSets = new Uint8Array(total)
  let offset = 0
  for (const [start, length] of sets) {
    parameterSets.set(START_CODE, offset)
    parameterSets.set(bytes.subarray(start, start + length), offset + START_CODE.length)
    offset += START_CODE.length + length
  }
  return { lengthSize: (bytes[4] & 0x03) + 1, parameterSets }
}

/** Comprimento do próximo NAL em `data[pos]`; `null` se truncado. Zero = preenchimento sobrando no fim. */
function readLength(data: Uint8Array, pos: number, lengthSize: number): number | null {
  const end = pos + lengthSize
  if (end > data.length) {
    return null
  }
  let length = 0
  for (let i = pos; i < end; i++) {
    length = length * 256 + data[i]
  }
  return end + length > data.length ? null : length
}

/** Tamanho que `data` ocupa em Annex B; `null` se os comprimentos não fecham com o buffer. */
export function annexBLength(data: Uint8Array, lengthSize: number): number | null {
  let pos = 0
  let total = 0
  while (pos < data.length) {
    const length = readLength(data, pos, lengthSize)
    if (length === null) {
      return null
    }
    if (length === 0) {
      break
    }
    pos += lengthSize + length
    total += START_CODE.length + length
  }
  return total
}

/**
 * Escreve `data` em Annex B dentro de `dst`, a partir de `offset`, e devolve quantos bytes escreveu.
 * Chame só depois de `annexBLength` ter devolvido um número.
 */
export function writeAnnexB(dst: Uint8Array, offset: number, data: Uint8Array, lengthSize: number): number {
  let pos = 0
  let out = offset
  while (pos < data.length) {
    const length = readLength(data, pos, lengthSize)
    if (length === null || length === 0) {
      break
    }
    pos += lengthSize
    dst.set(START_CODE, out)
    dst.set(data.subarray(pos, pos + length), out + START_CODE.length)
    out += START_CODE.length + length
    pos += length
  }
  return out - offset
}
