import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { useHotkeys, type HotkeyMap } from './hotkeys'

function Page({ map, dialog }: { map: HotkeyMap; dialog?: boolean }) {
  useHotkeys(map)
  return <><input aria-label="text" /><button>button</button>{dialog && <div role="dialog" />}</>
}

it('runs single keys and sequences', () => {
  const j = vi.fn()
  const go = vi.fn()
  render(<Page map={{ j, 'g i': go }} />)
  fireEvent.keyDown(document.body, { key: 'j' })
  fireEvent.keyDown(document.body, { key: 'i' })
  expect(j).toHaveBeenCalledOnce()
  expect(go).not.toHaveBeenCalled()
  fireEvent.keyDown(document.body, { key: 'g' })
  fireEvent.keyDown(document.body, { key: 'i' })
  expect(go).toHaveBeenCalledOnce()
})

it('stays out of text fields, buttons and dialogs', () => {
  const run = vi.fn()
  const palette = vi.fn()
  const { rerender } = render(<Page map={{ j: run, Enter: run, 'mod+k': palette }} />)
  fireEvent.keyDown(screen.getByLabelText('text'), { key: 'j' })
  fireEvent.keyDown(screen.getByRole('button'), { key: 'Enter' })
  expect(run).not.toHaveBeenCalled()
  fireEvent.keyDown(screen.getByLabelText('text'), { key: 'k', ctrlKey: true })
  expect(palette).toHaveBeenCalledOnce()
  rerender(<Page map={{ j: run }} dialog />)
  fireEvent.keyDown(document.body, { key: 'j' })
  expect(run).not.toHaveBeenCalled()
})
