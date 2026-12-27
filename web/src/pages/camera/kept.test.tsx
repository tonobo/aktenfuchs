import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { renderPage } from '@/pages/archive/test-router'
import { useMockServer } from '@/test/mock-server'
import * as upload from '@/lib/upload'
import { CameraPage } from '.'
import { scans } from './kept'
import * as pictures from './pictures'

vi.mock('@/lib/upload', async (original) => ({ ...(await original<typeof upload>()), enqueueUploads: vi.fn(() => Promise.resolve(['1'])) }))
vi.mock('./pictures', async (original) => ({ ...(await original<typeof pictures>()), pageFromFile: vi.fn(), pdfFrom: vi.fn(() => Promise.resolve(new File(['x'], 'scan.pdf'))) }))

const shot = () => ({ blob: new Blob(['x']), url: 'blob:x', width: 10, height: 14 })
const page = (id: string): pictures.ScanPage => ({ id, photo: shot(), sheet: shot(), quad: [{ x: 0, y: 0 }, { x: 10, y: 0 }, { x: 10, y: 14 }, { x: 0, y: 14 }], found: true, look: 'color' })

/** What lies on the device: it stays when the page goes away. */
let device: pictures.ScanPage[]
beforeEach(() => {
  useMockServer()
  device = []
  vi.spyOn(scans, 'load').mockImplementation(() => Promise.resolve(device))
  vi.spyOn(scans, 'save').mockImplementation((_user, ids, changed, gone) => {
    const all = new Map([...device, ...changed].filter((p) => !gone.includes(p.id)).map((p) => [p.id, p]))
    device = ids.flatMap((id) => all.get(id) ?? [])
    return Promise.resolve()
  })
})
afterEach(() => void vi.restoreAllMocks())

const open = () => renderPage(['/camera', '/upload'], CameraPage, '/camera')
const add = (...ids: string[]) => {
  const next = [...ids]
  vi.mocked(pictures.pageFromFile).mockImplementation(() => Promise.resolve(page(next.shift()!)))
  fireEvent.change(document.querySelector('input[type=file]')!, { target: { files: ids.map((id) => new File([id], `${id}.jpg`)) } })
}
const ids = () => device.map((p) => p.id)

it('keeps the pages when the phone drops the page, and forgets them once they are sent', async () => {
  await open()
  await waitFor(() => expect(scans.load).toHaveBeenCalled())
  add('a', 'b', 'c')
  await screen.findByRole('heading', { name: '3 Seiten' })
  await waitFor(() => expect(ids()).toEqual(['a', 'b', 'c']))
  fireEvent.click(screen.getByRole('button', { name: 'Seite 3 nach vorn' }))
  await waitFor(() => expect(ids()).toEqual(['a', 'c', 'b']))
  cleanup()

  await open()
  await screen.findByRole('heading', { name: '3 Seiten' })
  expect(ids()).toEqual(['a', 'c', 'b'])
  fireEvent.click(screen.getByRole('button', { name: 'Als ein Dokument hochladen' }))
  await waitFor(() => expect(upload.enqueueUploads).toHaveBeenCalled())
  await waitFor(() => expect(ids()).toEqual([]))
})
