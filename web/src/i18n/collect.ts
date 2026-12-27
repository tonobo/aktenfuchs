/** Turns glob results into `{ namespace: texts }`: the directory above `locales`, or the file name. */
export function collect(shared: Record<string, object>, pages: Record<string, object>): Record<string, object> {
  const out: Record<string, object> = {}
  for (const [path, texts] of Object.entries(shared)) out[path.replace(/^.*\/|\.json$/g, '')] = texts
  for (const [path, texts] of Object.entries(pages)) out[path.replace(/^.*\/([^/]+)\/locales\/.*$/, '$1')] = texts
  return out
}
