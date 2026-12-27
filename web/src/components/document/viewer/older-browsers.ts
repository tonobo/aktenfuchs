// pdf.js uses these without a check, also in the build for older browsers. Safari has them only since 17.4.
type Resolvers = { promise: Promise<unknown>; resolve: (value: unknown) => void; reject: (reason?: unknown) => void }
const P = Promise as unknown as { withResolvers?: () => Resolvers }
P.withResolvers ??= function (this: PromiseConstructor) {
  let resolve!: Resolvers['resolve'], reject!: Resolvers['reject']
  const promise = new this<unknown>((yes, no) => {
    resolve = yes
    reject = no
  })
  return { promise, resolve, reject }
}

const A = AbortSignal as unknown as { any?: (signals: Iterable<AbortSignal>) => AbortSignal }
A.any ??= (signals) => {
  const all = [...signals]
  const out = new AbortController()
  const aborted = all.find((s) => s.aborted)
  if (aborted) out.abort(aborted.reason)
  else for (const s of all) s.addEventListener('abort', () => out.abort(s.reason), { once: true, signal: out.signal })
  return out.signal
}

const B = ArrayBuffer.prototype as unknown as { transferToFixedLength?: (length?: number) => ArrayBuffer }
// A copy instead of a move: slower, but the same result.
B.transferToFixedLength ??= function (this: ArrayBuffer, length = this.byteLength) {
  const out = new Uint8Array(length)
  out.set(new Uint8Array(this, 0, Math.min(length, this.byteLength)))
  return out.buffer
}

export {}
