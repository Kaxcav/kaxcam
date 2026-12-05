/** Leituras do painel no formato pt-BR, com uma casa decimal no máximo. */

const one = new Intl.NumberFormat('pt-BR', { maximumFractionDigits: 1 })
const whole = new Intl.NumberFormat('pt-BR', { maximumFractionDigits: 0 })

export const formatMs = (value: number): string => `${one.format(value)} ms`

export const formatFps = (value: number): string => `${one.format(value)} fps`

export const formatCount = (value: number): string => whole.format(value)

export const formatPercent = (ratio: number): string => `${whole.format(ratio * 100)}%`
