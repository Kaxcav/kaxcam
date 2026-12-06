/**
 * Token de acesso: vem em `#k=…` no link do QR (Wi-Fi). Vai para o localStorage e o hash sai da
 * barra de endereço, para não ficar em screenshot nem no histórico.
 */

const STORAGE_KEY = 'kaxcam.k'
const TOKEN_RE = /^[A-Za-z0-9_-]{1,256}$/
let memoryToken = ''

function storageKey(): string {
  const match = /^\/r\/([0-9a-f]{24})(?:\/|$)/.exec(location.pathname)
  return match === null ? STORAGE_KEY : `${STORAGE_KEY}.${match[1]}`
}

function readStored(): string {
  try {
    return localStorage.getItem(storageKey()) ?? memoryToken
  } catch {
    return memoryToken
  }
}

function store(token: string): void {
  memoryToken = token
  try {
    localStorage.setItem(storageKey(), token)
  } catch {
    return
  }
}

function decode(value: string): string {
  try {
    return decodeURIComponent(value)
  } catch {
    return ''
  }
}

/** Devolve o token da URL (se veio) ou o guardado; sem token, devolve `''`. */
export function loadToken(): string {
  const match = /(?:^|&)k=([^&]*)/.exec(location.hash.slice(1))
  if (match !== null) {
    history.replaceState(history.state, '', location.pathname + location.search)
    const token = decode(match[1])
    if (TOKEN_RE.test(token)) {
      store(token)
      return token
    }
  }
  return TOKEN_RE.test(readStored()) ? readStored() : ''
}

/** Caminho com `?k=` (token) e quaisquer parâmetros extras. */
export function withQuery(path: string, token: string, params: Record<string, string> = {}): string {
  const query = new URLSearchParams(params)
  if (token !== '') {
    query.set('k', token)
  }
  const text = query.toString()
  return text === '' ? path : `${path}?${text}`
}
