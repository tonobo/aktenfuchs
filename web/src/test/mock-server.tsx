import { QueryClientProvider } from '@tanstack/react-query'
import { render } from '@testing-library/react'
import type { ReactNode } from 'react'
import { vi } from 'vitest'
import { createMock } from '../../mock/handler.ts'
import { queryClient } from '@/app/session'
import { queries } from '@/api'

/** Answers `fetch` from the mock backend, without delays. Call it in `beforeEach`. */
export function useMockServer() {
  const mock = createMock({ latency: 0, stepMs: 5 })
  const requests: string[] = []
  vi.stubGlobal('fetch', (input: string | Request, init?: RequestInit) => {
    const url = new URL(typeof input === 'string' ? input : input.url, 'http://localhost')
    requests.push(`${init?.method ?? 'GET'} ${url.pathname}${url.search}`)
    return mock.handle(new Request(url, init))
  })
  queryClient.clear()
  return { requests, reset: mock.reset, stacks: mock.stacks, duplicates: mock.duplicates, backup: mock.backup }
}

/** Renders with the app's query client and a signed-in user. */
export async function renderWithApp(ui: ReactNode) {
  await queryClient.fetchQuery(queries.me())
  return render(<QueryClientProvider client={queryClient}>{ui}</QueryClientProvider>)
}
