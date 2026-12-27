import { act, cleanup, render } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { Fox } from './Fox'
import { FOX_STATES } from './types'

function setHidden(hidden: boolean) {
  Object.defineProperty(document, 'hidden', { configurable: true, value: hidden })
  document.dispatchEvent(new Event('visibilitychange'))
}

function setReducedMotion(reduced: boolean) {
  vi.spyOn(window, 'matchMedia').mockImplementation(
    (query) =>
      ({ matches: reduced && query.includes('reduce'), addEventListener: vi.fn(), removeEventListener: vi.fn() }) as unknown as MediaQueryList,
  )
}

const fox = (container: HTMLElement) => container.querySelector<SVGSVGElement>('svg.fox')!
const lookX = (container: HTMLElement) => Number(fox(container).style.getPropertyValue('--fox-look-x'))

const nextFrame = () => new Promise((resolve) => requestAnimationFrame(() => resolve(undefined)))
async function movePointer(x: number, y: number) {
  window.dispatchEvent(new PointerEvent('pointermove', { clientX: x, clientY: y }))
  await nextFrame()
}

describe('Fox', () => {
  beforeEach(() => setReducedMotion(false))
  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
    Reflect.deleteProperty(document, 'hidden')
  })

  it.each(FOX_STATES)('shows the state %s, on first render and as a change', (state) => {
    const first = render(<Fox state={state} />)
    expect(fox(first.container).dataset.state).toBe(state)
    const changed = render(<Fox state={state === 'idle' ? 'joy' : 'idle'} />)
    changed.rerender(<Fox state={state} />)
    expect(fox(changed.container).dataset.state).toBe(state)
  })

  it('is hidden from assistive technology and not focusable', () => {
    const { container } = render(<Fox />)
    expect(fox(container).getAttribute('aria-hidden')).toBe('true')
    expect(fox(container).getAttribute('focusable')).toBe('false')
  })

  it('draws only the head in small sizes', () => {
    expect(fox(render(<Fox size={24} />).container).querySelector('.fx-tail')).toBeNull()
    expect(fox(render(<Fox size={96} />).container).querySelector('.fx-tail')).not.toBeNull()
  })

  it('keeps ids apart when several foxes are on a page', () => {
    const { container } = render(
      <>
        <Fox />
        <Fox />
        <Fox size={24} />
      </>,
    )
    const ids = [...container.querySelectorAll('[id]')].map((element) => element.id)
    expect(ids.length).toBeGreaterThan(0)
    expect(new Set(ids).size).toBe(ids.length)
  })

  it('looks after the pointer while it is near', async () => {
    const { container } = render(<Fox />)
    await movePointer(300, 40)
    expect(lookX(container)).toBeGreaterThan(0)
    await movePointer(3000, 40)
    expect(lookX(container)).toBe(0)
  })

  it('keeps a given direction', async () => {
    const { container } = render(<Fox look={{ x: -4, y: 0.5 }} />)
    await movePointer(300, 40)
    expect(lookX(container)).toBe(-1)
  })

  it('pauses in a hidden tab and goes on afterwards', () => {
    const { container } = render(<Fox />)
    act(() => setHidden(true))
    expect(fox(container).hasAttribute('data-paused')).toBe(true)
    act(() => setHidden(false))
    expect(fox(container).hasAttribute('data-paused')).toBe(false)
  })

  it('neither follows the pointer nor starts animations under reduced motion', async () => {
    setReducedMotion(true)
    const animate = vi.fn()
    Object.defineProperty(Element.prototype, 'animate', { configurable: true, value: animate })
    const { container, rerender } = render(<Fox state="joy" />)
    rerender(<Fox state="idle" />)
    await movePointer(300, 40)
    expect(fox(container).dataset.state).toBe('idle')
    expect(lookX(container)).toBe(0)
    expect(animate).not.toHaveBeenCalled()
    Reflect.deleteProperty(Element.prototype, 'animate')
  })
})
