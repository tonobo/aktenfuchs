import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { expect, it, vi } from 'vitest'
import { Combobox, MultiCombobox } from './combobox'
import { Field } from './field'

const options = [{ value: '1', label: 'Wohnung' }, { value: '2', label: 'Müll' }, { value: '3', label: 'Auto' }]

function Single({ onCreate }: { onCreate?: (s: string) => void }) {
  const [value, setValue] = useState<string | null>('1')
  return <><Field label="Tag"><Combobox options={options} value={value} onChange={setValue} onCreate={onCreate} /></Field><output>{value ?? 'none'}</output></>
}

it('filters without accents and picks with the keyboard', async () => {
  const user = userEvent.setup()
  render(<Single />)
  const input = screen.getByRole<HTMLInputElement>('combobox', { name: 'Tag' })
  expect(input.value).toBe('Wohnung')
  await user.clear(input)
  expect(screen.getByRole('status').textContent).toBe('none')
  await user.type(input, 'mull{Enter}')
  expect(screen.getByRole('status').textContent).toBe('2')
  expect(input.value).toBe('Müll')
})

it('offers to create only what does not exist', async () => {
  const user = userEvent.setup()
  const onCreate = vi.fn()
  render(<Single onCreate={onCreate} />)
  const input = screen.getByRole('combobox')
  await user.clear(input)
  await user.type(input, 'auto')
  expect(screen.getAllByRole('option')).toHaveLength(1)
  await user.clear(input)
  await user.type(input, 'Garten{Enter}')
  expect(onCreate).toHaveBeenCalledWith('Garten')
})

it('adds and removes several values', async () => {
  const user = userEvent.setup()
  const onChange = vi.fn()
  render(<MultiCombobox label="Tags" options={options} value={['1']} onChange={onChange} />)
  await user.type(screen.getByRole('combobox'), 'au{Enter}')
  expect(onChange).toHaveBeenLastCalledWith(['1', '3'])
  await user.keyboard('{Backspace}')
  expect(onChange).toHaveBeenLastCalledWith([])
})
