import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ApiError } from '@/api'
import { dismissToast, errorText, toast, Toaster, toastError, toastUndo } from './toast'

beforeEach(() => void vi.useFakeTimers())
afterEach(() => vi.useRealTimers())

it('offers undo and then goes away', () => {
  const undo = vi.fn()
  render(<Toaster />)
  act(() => void toastUndo('Gelöscht', undo))
  act(() => screen.getByRole('button', { name: 'Rückgängig' }).click())
  expect(undo).toHaveBeenCalledOnce()
  expect(screen.queryByText('Gelöscht')).toBeNull()
})

it('shows only the newest, and the one before again if it still has time', () => {
  render(<Toaster />)
  act(() => ['a', 'b', 'c', 'd'].forEach((title) => toast({ title, duration: title === 'd' ? 500 : 1000 })))
  expect(screen.getAllByRole('listitem').map((i) => i.textContent)).toEqual(['d'])
  act(() => void vi.advanceTimersByTime(600))
  expect(screen.getAllByRole('listitem').map((i) => i.textContent)).toEqual(['c'])
  act(() => void vi.advanceTimersByTime(500))
  expect(screen.queryAllByRole('listitem')).toHaveLength(0)
})

it('shows errors in the language of the user', () => {
  render(<Toaster />)
  let id = ''
  act(() => void (id = toastError(new ApiError(403, 'forbidden', 'internal text'))))
  expect(screen.getByText('Dafür fehlt dir die Berechtigung.')).toBeTruthy()
  act(() => dismissToast(id))
})

it('explains a refusal if there is a reason', () => {
  expect(errorText(new ApiError(422, 'unprocessable', '', { ids: 'different_owners' }))).toMatch(/desselben Besitzers/)
  expect(errorText(new ApiError(422, 'unprocessable', '', { id: 'no_pdf' }))).toMatch(/kein PDF/)
  expect(errorText(new ApiError(422, 'unprocessable', '', { title: 'required' }))).toBe('Bitte prüfe deine Eingaben.')
})

it('undoes with Z, but not while somebody types', () => {
  const undo = vi.fn()
  render(<><Toaster /><input aria-label="Text" /></>)
  act(() => void toastUndo('Abgelegt', undo))
  expect(screen.getByText(/Rückgängig machen mit Z/)).toBeTruthy()
  fireEvent.keyDown(screen.getByLabelText('Text'), { key: 'z', ctrlKey: true })
  expect(undo).not.toHaveBeenCalled()
  fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true })
  fireEvent.keyDown(document.body, { key: 'z' })
  expect(undo).toHaveBeenCalledOnce()
})

it('tells when undo is no longer possible', () => {
  const gone = vi.fn()
  render(<Toaster />)
  act(() => void toast({ title: 'a', duration: 1000, onGone: gone, action: { label: 'zurück', onClick: () => undefined } }))
  act(() => screen.getByRole('button', { name: 'zurück' }).click())
  expect(gone).not.toHaveBeenCalled()
  act(() => void toast({ title: 'b', duration: 1000, onGone: gone }))
  act(() => void vi.advanceTimersByTime(1100))
  expect(gone).toHaveBeenCalledOnce()
})
