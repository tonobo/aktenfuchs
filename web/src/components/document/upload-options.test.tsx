import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import { beforeEach, expect, it } from 'vitest'
import { api, keys } from '@/api'
import { queryClient } from '@/app/session'
import { renderWithApp, useMockServer } from '@/test/mock-server'
import { UploadOptions, useUploadChoice } from './upload-options'

beforeEach(() => void useMockServer())

function Form() {
  const choice = useUploadChoice()
  return <><output data-tenant={choice.value.tenantId}>{choice.value.aiPolicy ?? 'left to the server'}</output><UploadOptions choice={choice} /></>
}

it('names an AI rule only if the person chose one or sees that AI is off, so a stricter archive wins until the file arrives', async () => {
  await renderWithApp(<Form />)
  const sent = await screen.findByRole('status')
  const noAi = () => screen.getByRole('switch')
  expect(sent.textContent).toBe('left to the server')
  expect(noAi().getAttribute('aria-checked')).toBe('false')
  fireEvent.click(noAi())
  expect(sent.textContent).toBe('none')
  fireEvent.click(noAi())
  expect(sent.textContent).toBe('standard')
  // Allowing AI was meant for that owner.
  fireEvent.click(screen.getAllByRole('radio').find((r) => !(r as HTMLInputElement).checked)!)
  expect(sent.textContent).toBe('left to the server')

  await api.tenants.update(sent.dataset.tenant!, { aiPolicyDefault: 'none' })
  await act(() => queryClient.invalidateQueries({ queryKey: keys.me() }))
  await waitFor(() => expect(sent.textContent).toBe('none'))
  expect(noAi().getAttribute('aria-checked')).toBe('true')
})
