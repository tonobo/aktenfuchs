import type { User } from '@/api'

type Theme = User['theme']
const dark = () => window.matchMedia('(prefers-color-scheme: dark)')

let current: Theme = 'system'

function paint() {
  const resolved = current === 'dark' || (current === 'system' && dark().matches) ? 'dark' : 'light'
  document.documentElement.dataset.theme = resolved
  const canvas = getComputedStyle(document.documentElement).getPropertyValue('--c-canvas').trim()
  document.querySelector('meta[name="theme-color"]')?.setAttribute('content', canvas)
}

/** Remembers the theme for public/theme.js, which paints before the profile is loaded. */
export function applyTheme(theme: Theme) {
  current = theme
  try {
    localStorage.setItem('af-theme', theme)
  } catch {
    // The theme still applies until the page is closed.
  }
  paint()
}

export function watchTheme() {
  try {
    current = (localStorage.getItem('af-theme') as Theme | null) ?? 'system'
  } catch {
    // Keep `system`.
  }
  paint()
  dark().addEventListener('change', paint)
}
