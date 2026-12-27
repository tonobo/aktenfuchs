/** Schemes that would run or open something here instead of leading to the app. The server refuses them too. */
const NEVER = new Set(['javascript:', 'data:', 'blob:', 'file:', 'vbscript:', 'about:'])

function parse(address: string) {
  try {
    return new URL(address)
  } catch {
    return null
  }
}

/** Leaves for the address of the app. */
export function leave(to: string) {
  const url = parse(to)
  if (url && !NEVER.has(url.protocol)) window.location.replace(to)
}

/** What people should compare: the host, or the scheme of a program. */
export function hostOf(address: string) {
  const url = parse(address)
  if (!url) return ''
  return url.protocol === 'https:' || url.protocol === 'http:' ? url.hostname : `${url.protocol}//`
}
