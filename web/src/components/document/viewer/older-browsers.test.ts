import { expect, it, vi } from 'vitest'

it('stands in for what older browsers lack', async () => {
  vi.stubGlobal('Promise', class extends Promise<unknown> {})
  Object.defineProperty(Promise, 'withResolvers', { value: undefined, writable: true })
  vi.stubGlobal('AbortSignal', class extends EventTarget {})
  Object.defineProperty(ArrayBuffer.prototype, 'transferToFixedLength', { value: undefined, writable: true })
  await import('./older-browsers')
  const r = Promise.withResolvers<number>()
  r.resolve(3)
  expect(await r.promise).toBe(3)
  const [a, b] = [new AbortController(), new AbortController()]
  const any = AbortSignal.any([a.signal, b.signal])
  expect(any.aborted).toBe(false)
  b.abort('x')
  expect([any.aborted, any.reason]).toEqual([true, 'x'])
  expect(AbortSignal.any([a.signal, b.signal]).aborted).toBe(true)
  const fixed = (length?: number) => [...new Uint8Array((Uint8Array.of(1, 2, 3).buffer as unknown as { transferToFixedLength: (n?: number) => ArrayBuffer }).transferToFixedLength(length))]
  expect([fixed(), fixed(2), fixed(4)]).toEqual([[1, 2, 3], [1, 2], [1, 2, 3, 0]])
  vi.unstubAllGlobals()
})
