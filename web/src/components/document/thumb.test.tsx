import { beforeEach, expect, it } from 'vitest'
import { api } from '@/api'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { DocumentThumb } from '.'

beforeEach(() => void useMockServer())

it('says what a file without a picture is', async () => {
  const [doc] = (await api.documents.list({})).items
  const { container } = await renderWithApp(<DocumentThumb doc={{ ...doc, status: 'filed', pageCount: 1, processing: undefined, hasEInvoice: false, mime: 'message/rfc822' }} />)
  expect(container.querySelector('img')).toBeNull()
  expect(container.querySelector('.lucide-mail')).toBeTruthy()
})
