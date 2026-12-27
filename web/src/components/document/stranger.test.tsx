import { screen } from '@testing-library/react'
import { beforeEach, expect, it } from 'vitest'
import { api } from '@/api'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { SuggestionRows } from './notices'

beforeEach(() => void useMockServer())

it('says that a new document is for somebody unknown', async () => {
  const { items } = await api.documents.list({ limit: 50 })
  const doc = { ...(await api.documents.get(items.find((d) => d.access.owner)!.id)), status: 'inbox' as const, suggestions: [] }
  const fact = { id: 'f', key: 'recipient', type: 'text' as const, value: 'Karl Fremd', source: 'ai' as const, confidence: 1 }
  await renderWithApp(<SuggestionRows doc={{ ...doc, facts: [fact] }} />)
  expect(screen.queryByText('Gerichtet an Karl Fremd')).not.toBeNull()
})
