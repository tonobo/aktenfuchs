import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from '@tanstack/react-router'
import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { expect, it } from 'vitest'
import { UnsavedGuard, useUnsaved } from './unsaved'

function Form() {
  const [text, setText] = useState('')
  const saved = useUnsaved(text !== '')
  return <><input aria-label="Name" value={text} onChange={(e) => setText(e.target.value)} /><button type="button" onClick={saved}>saved</button></>
}

async function open() {
  const root = createRootRoute({ component: () => <><Outlet /><UnsavedGuard /></> })
  const form = createRoute({ getParentRoute: () => root, path: '/form', validateSearch: (s: Record<string, unknown>) => s, component: Form })
  const list = createRoute({ getParentRoute: () => root, path: '/list', component: () => <p>list</p> })
  const router = createRouter({ routeTree: root.addChildren([form, list]), history: createMemoryHistory({ initialEntries: ['/form'] }) })
  await router.load()
  render(<RouterProvider router={router as never} />)
  return { router, user: userEvent.setup() }
}

it('asks before leaving drops what was typed, and keeps it on demand', async () => {
  const { router, user } = await open()
  const field = await screen.findByLabelText('Name')
  await user.type(field, 'Scanner')
  act(() => router.history.push('/list'))
  await user.click(await screen.findByRole('button', { name: 'Abbrechen' }))
  expect(screen.getByLabelText<HTMLInputElement>('Name').value).toBe('Scanner')
  act(() => router.history.push('/list'))
  await user.click(await screen.findByRole('button', { name: 'Verwerfen' }))
  expect(await screen.findByText('list')).toBeTruthy()
})

it('does not ask without changes, after saving, or for the search part', async () => {
  const { router, user } = await open()
  await user.type(await screen.findByLabelText('Name'), 'x')
  act(() => router.history.push('/form?tab=a'))
  await waitFor(() => expect(router.state.location.href).toBe('/form?tab=a'))
  expect(screen.queryByRole('alertdialog')).toBeNull()
  await user.click(screen.getByRole('button', { name: 'saved' }))
  act(() => router.history.push('/list'))
  await waitFor(() => expect(screen.getByText('list')).toBeTruthy())
})
