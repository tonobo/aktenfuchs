import { expect, it } from 'vitest'
import { readEventStream } from './sse'

function response(...chunks: (string | Uint8Array)[]) {
  const enc = new TextEncoder()
  return new Response(new ReadableStream({
    start(c) {
      for (const x of chunks) c.enqueue(typeof x === 'string' ? enc.encode(x) : x)
      c.close()
    },
  }))
}

it('joins events and characters that are split across chunks', async () => {
  const umlaut = new TextEncoder().encode('ü')
  const events = []
  for await (const e of readEventStream(response('event: del', 'ta\r', '\ndata: f', umlaut.slice(0, 1), umlaut.slice(1), 'r\r\n\r\n', ': comment\n\n', 'data: a\ndata: b\n\n'))) events.push(e)
  expect(events).toEqual([{ event: 'delta', data: 'für' }, { event: 'message', data: 'a\nb' }])
})
