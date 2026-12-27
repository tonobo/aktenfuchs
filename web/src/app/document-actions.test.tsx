import { useInfiniteQuery } from '@tanstack/react-query'
import { act, screen, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { api, ApiError, infinite } from '@/api'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { Toaster } from '@/ui'
import { useDocumentActions } from './document-actions'
import { useMe } from './session'

beforeEach(() => {
  vi.restoreAllMocks()
  useMockServer()
})

function Inbox() {
  const { file, trash } = useDocumentActions()
  const { data } = useInfiniteQuery(infinite.documents({ status: 'inbox' }))
  const docs = data?.pages.flatMap((p) => p.items).filter((d) => d.status === 'inbox') ?? []
  return (
    <>
      <output>{useMe().inboxCount}</output>
      {docs.map((d) => <article key={d.id}>{d.title}<button onClick={() => file(d.id)}>file {d.title}</button><button onClick={() => trash(d.id)}>trash {d.title}</button></article>)}
      <Toaster />
    </>
  )
}
const count = () => Number(screen.getByRole('status').textContent)
const TITLE = 'Stromrechnung November'

it('trashes at once and brings the document back with undo', async () => {
  await renderWithApp(<Inbox />)
  await screen.findByText(TITLE)
  const before = count()
  act(() => screen.getByRole('button', { name: `trash ${TITLE}` }).click())
  await waitFor(() => expect(screen.queryByText(TITLE)).toBeNull())
  expect(count()).toBe(before - 1)
  act(() => screen.getByRole('button', { name: 'Rückgängig' }).click())
  await screen.findByText(TITLE)
  await waitFor(() => expect(count()).toBe(before))
})

it('puts the document back when the server refuses', async () => {
  vi.spyOn(api.documents, 'file').mockRejectedValue(new ApiError(409, 'conflict', ''))
  await renderWithApp(<Inbox />)
  await screen.findByText(TITLE)
  const before = count()
  act(() => screen.getByRole('button', { name: `file ${TITLE}` }).click())
  await screen.findByText(/passt nicht zum aktuellen Stand/)
  expect(screen.getByText(TITLE)).toBeTruthy()
  await waitFor(() => expect(count()).toBe(before))
})
