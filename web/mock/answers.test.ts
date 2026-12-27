import { expect, it } from 'vitest'
import answers from './answers.json'
import { createMock } from './handler'

type Keys = Map<string, { seen: number; objects: number }>

/** The same as collect in internal/modules/answers_test.go, which writes answers.json from what the server sends. */
function collect(keys: Keys, at: string, v: unknown) {
  if (Array.isArray(v)) for (const x of v) collect(keys, at, x)
  else if (v && typeof v === 'object') {
    const parent = keys.get(at)
    if (parent) parent.objects++
    for (const [name, x] of Object.entries(v)) {
      if (x === undefined) continue
      const path = at ? `${at}.${name}` : name
      const key = keys.get(path) ?? { seen: 0, objects: 0 }
      keys.set(path, { ...key, seen: key.seen + 1 })
      collect(keys, path, x)
    }
  }
}
const parentOf = (path: string) => path.slice(0, Math.max(0, path.lastIndexOf('.')))

/** Queries and ids with which the mock shows as much as it has. */
const QUERY: Record<string, string> = { '/search': '?q=Strom', '/search/quick': '?q=Strom' }

it('answers with the same keys as the server', async () => {
  const mock = createMock({ latency: 0 })
  const get = async (path: string) => {
    const res = await mock.handle(new Request(`http://localhost/api/v1${path}`))
    expect(res.status, path).toBe(200)
    return (await res.json()) as { items?: { id: string }[] }
  }
  const wrong: string[] = []
  for (const [route, lines] of Object.entries(answers)) {
    const server = new Set(lines.map((x) => x.replace(/\?$/, '')))
    const ids = route.includes('{id}') ? (await get(route.split('/{id}')[0])).items!.map((x) => x.id) : ['']
    const keys: Keys = new Map()
    for (const id of ids) collect(keys, '', await get(route.replace('{id}', id) + (QUERY[route] ?? '')))
    for (const [path] of keys) if (!server.has(path) && [...server].some((x) => x.startsWith(parentOf(path) && `${parentOf(path)}.`))) wrong.push(`${route}: the server does not send ${path}`)
    for (const line of lines) {
      if (line.endsWith('?')) continue
      const objects = parentOf(line) ? (keys.get(parentOf(line))?.objects ?? 0) : ids.length
      if ((keys.get(line)?.seen ?? 0) < objects) wrong.push(`${route}: the mock leaves out ${line}`)
    }
  }
  expect(wrong).toEqual([])
})
