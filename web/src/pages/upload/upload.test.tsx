import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from '@tanstack/react-router'
import { fireEvent, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { StrictMode } from 'react'
import { beforeEach, expect, it, vi } from 'vitest'
import * as upload from '@/lib/upload'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { UploadPage } from './index'

vi.mock('@/lib/upload', async (original) => ({ ...(await original<typeof upload>()), enqueueUploads: vi.fn(() => Promise.resolve()), takeIncoming: vi.fn() }))

const file = (name: string) => new File(['x'], name, { type: 'application/pdf', lastModified: 1 })
beforeEach(() => {
  useMockServer()
  vi.mocked(upload.enqueueUploads).mockClear()
})

async function open(search = '') {
  const root = createRootRoute()
  const app = createRoute({ getParentRoute: () => root, id: 'app' })
  const page = createRoute({ getParentRoute: () => app, path: '/upload', component: UploadPage })
  const camera = createRoute({ getParentRoute: () => app, path: '/camera', component: () => null })
  const router = createRouter({ routeTree: root.addChildren([app.addChildren([page, camera])]), history: createMemoryHistory({ initialEntries: [`/upload${search}`] }) })
  const view = await renderWithApp(<StrictMode><RouterProvider router={router as never} /></StrictMode>)
  await screen.findByRole('heading', { name: 'Hochladen' })
  return { router, input: view.container.querySelector<HTMLInputElement>('input[type=file]')! }
}

it('sends the chosen owner and AI rule, and a file picked twice only once', async () => {
  const { input } = await open()
  fireEvent.change(input, { target: { files: [file('a.pdf'), file('b.pdf')] } })
  fireEvent.change(input, { target: { files: [file('a.pdf')] } })
  await userEvent.click(screen.getByRole('radio', { name: /Lotte/ }))
  await userEvent.click(screen.getByRole('switch', { name: /Ohne KI/ }))
  await userEvent.click(screen.getByRole('button', { name: '2 Dateien hochladen' }))
  await waitFor(() => expect(upload.enqueueUploads).toHaveBeenCalledOnce())
  const [files, options] = vi.mocked(upload.enqueueUploads).mock.calls[0]
  expect(files.map((f) => f.name)).toEqual(['a.pdf', 'b.pdf'])
  expect(options).toMatchObject({ aiPolicy: 'none', source: 'upload' })
  expect(options.tenantId).not.toBe('')
})

it('takes shared files once, even when effects run twice', async () => {
  vi.mocked(upload.takeIncoming).mockResolvedValueOnce({ id: 'x1', files: [file('geteilt.pdf')], source: 'share_target', createdAt: 1 }).mockResolvedValue(undefined)
  const { router } = await open('?incoming=x1')
  expect(await screen.findAllByText('geteilt.pdf')).toHaveLength(1)
  await waitFor(() => expect(router.state.location.search).toEqual({}))
  expect(screen.queryByText(/nicht angekommen/)).toBeNull()
})

it('says so when sharing failed', async () => {
  await open('?incoming=failed')
  await screen.findByText(/nicht angekommen/)
})

it('takes files chosen after sharing failed, although the picker is emptied at once', async () => {
  const { input } = await open('?incoming=failed')
  await screen.findByText(/nicht angekommen/)
  // In browsers `files` is one live list, which is empty as soon as the value is.
  const live = [file('eins.pdf')]
  Object.defineProperty(input, 'files', { value: live })
  Object.defineProperty(input, 'value', { set: () => void live.splice(0) })
  fireEvent.change(input)
  expect(await screen.findByText('eins.pdf')).toBeTruthy()
})
