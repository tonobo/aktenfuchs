import { act, cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18n from 'i18next'
import { initReactI18next } from 'react-i18next'
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'
import { FoxButton } from './FoxButton'
import { FoxHelper, type FoxHelperProps } from './FoxHelper'
import de from './locales/de.json'
import en from './locales/en.json'

const tips = [
  { key: 'due', text: 'Three invoices are due', href: '/deadlines' },
  { key: 'share', text: 'Share this one?' },
]
const context = { path: '/documents/1', documentId: '1' }
const foxState = () => document.querySelector<SVGSVGElement>('svg.fox')!.dataset.state

function setup(props: Partial<FoxHelperProps> = {}) {
  const onOpenChat = vi.fn()
  const onDismissTip = vi.fn()
  const element = (more: Partial<FoxHelperProps> = {}) => (
    <FoxHelper context={context} tips={tips} onOpenChat={onOpenChat} onDismissTip={onDismissTip} {...props} {...more} />
  )
  return { onOpenChat, onDismissTip, element, ...render(element()) }
}

beforeAll(async () => {
  if (!i18n.isInitialized) await i18n.use(initReactI18next).init({ resources: {} })
  await i18n.changeLanguage('de')
})
beforeEach(() => sessionStorage.clear())
afterEach(() => {
  cleanup()
  vi.useRealTimers()
})

describe('FoxHelper', () => {
  it('shows one tip at a time and holds up the sign', () => {
    setup()
    expect(screen.getByText('Three invoices are due')).toBeTruthy()
    expect(screen.queryByText('Share this one?')).toBeNull()
    expect(foxState()).toBe('tip')
  })

  it('reports "don\'t show again" with the key of the tip', async () => {
    const { onDismissTip } = setup()
    await userEvent.click(screen.getByRole('button', { name: de.dismissTip }))
    expect(onDismissTip).toHaveBeenCalledExactlyOnceWith('due')
    expect(screen.queryByText('Three invoices are due')).toBeNull()
  })

  it('closes a tip without dismissing it, and it stays closed after a remount', async () => {
    const { onDismissTip, unmount, element } = setup()
    await userEvent.click(screen.getByRole('button', { name: de.closeTip }))
    expect(onDismissTip).not.toHaveBeenCalled()
    unmount()
    render(element())
    expect(screen.queryByText('Three invoices are due')).toBeNull()
  })

  it('takes closing for an answer when a tip comes once a month', async () => {
    const { onDismissTip } = setup({ tips: [{ key: 'ai_cap_near', text: 'Nearly there', once: true }] })
    await userEvent.click(screen.getByRole('button', { name: de.closeTip }))
    expect(onDismissTip).toHaveBeenCalledExactlyOnceWith('ai_cap_near')
  })

  it('waits before it shows the next tip', () => {
    vi.useFakeTimers()
    setup({ tipPauseMs: 1000 })
    act(() => {
      screen.getByRole('button', { name: de.closeTip }).click()
    })
    expect(screen.queryByText('Share this one?')).toBeNull()
    act(() => {
      vi.advanceTimersByTime(1000)
    })
    expect(screen.getByText('Share this one?')).toBeTruthy()
  })

  it('opens the chat with the page context', async () => {
    const { onOpenChat } = setup()
    await userEvent.click(screen.getByRole('button', { name: de.askDocument }))
    expect(onOpenChat).toHaveBeenCalledExactlyOnceWith(context)
  })

  it('never takes the focus when a tip arrives', () => {
    const input = document.body.appendChild(document.createElement('input'))
    const { rerender, element } = setup({ tips: [] })
    input.focus()
    rerender(element({ tips }))
    expect(screen.getByText('Three invoices are due')).toBeTruthy()
    expect(document.activeElement).toBe(input)
    input.remove()
  })

  it('shows no tips in quiet mode and nothing at all when off', () => {
    const { rerender, element, container } = setup({ mode: 'quiet' })
    expect(screen.queryByText('Three invoices are due')).toBeNull()
    expect(screen.getByRole('button', { name: de.askDocument })).toBeTruthy()
    rerender(element({ mode: 'off' }))
    expect(container.childElementCount).toBe(0)
  })

  it('says that it may not read a document without AI', () => {
    setup({ context: { ...context, noAi: true } })
    expect(screen.getByText(de.noAi)).toBeTruthy()
    expect(screen.queryByRole('button', { name: de.askDocument })).toBeNull()
  })

  it('puts the current activity before a tip and says it in text', () => {
    setup({ state: 'read' })
    expect(foxState()).toBe('read')
    expect(screen.getByText(de.state.read)).toBeTruthy()
  })

  it('falls asleep without activity and wakes up again', () => {
    vi.useFakeTimers()
    setup({ tips: [], sleepAfterMs: 5000 })
    act(() => {
      vi.advanceTimersByTime(4000)
    })
    act(() => {
      window.dispatchEvent(new Event('keydown'))
    })
    act(() => {
      vi.advanceTimersByTime(4000)
    })
    expect(foxState()).toBe('idle')
    act(() => {
      vi.advanceTimersByTime(1000)
    })
    expect(foxState()).toBe('sleep')
    act(() => {
      window.dispatchEvent(new Event('keydown'))
    })
    expect(foxState()).toBe('idle')
  })
})

describe('FoxButton', () => {
  it('opens the chat with the page context, also when the fox is off', async () => {
    const onOpenChat = vi.fn()
    const { container } = render(<FoxButton mode="off" context={context} onOpenChat={onOpenChat} />)
    expect(container.querySelector('svg.fox')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: de.chat }))
    expect(onOpenChat).toHaveBeenCalledExactlyOnceWith(context)
  })

  it('announces a waiting tip only in full mode', () => {
    const { rerender } = render(<FoxButton hasTip context={context} onOpenChat={vi.fn()} />)
    expect(screen.getByText(de.newTip)).toBeTruthy()
    rerender(<FoxButton hasTip mode="quiet" context={context} onOpenChat={vi.fn()} />)
    expect(screen.queryByText(de.newTip)).toBeNull()
  })
})

describe('texts', () => {
  it('follow the app language', async () => {
    await i18n.changeLanguage('en')
    render(<FoxHelper context={{ path: '/' }} onOpenChat={vi.fn()} />)
    expect(screen.getByRole('button', { name: en.ask })).toBeTruthy()
    cleanup()
    await i18n.changeLanguage('de')
  })

  it('have the same keys in German and English', () => {
    const keys = (value: object): string[] =>
      Object.entries(value).flatMap(([key, child]) => (typeof child === 'object' ? keys(child).map((sub) => `${key}.${sub}`) : key))
    expect(keys(en)).toEqual(keys(de))
  })
})
