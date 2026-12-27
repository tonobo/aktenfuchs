import i18next from 'i18next'
import { initReactI18next } from 'react-i18next'

export type Lang = 'de' | 'en'
export const LANGS: readonly Lang[] = ['de', 'en']

type Bundle = Record<string, object>
const loaders: Record<Lang, () => Promise<{ default: Bundle }>> = {
  de: () => import('./de'),
  en: () => import('./en'),
}

export const i18n = i18next.createInstance()

/** The user's choice, else the last one on this device, else the browser's language. */
export function detectLang(): Lang {
  try {
    const stored = localStorage.getItem('af-lang')
    if (stored === 'de' || stored === 'en') return stored
  } catch {
    // Storage may be blocked; the browser language is good enough.
  }
  return navigator.language.startsWith('de') ? 'de' : 'en'
}

async function load(lang: Lang) {
  if (i18n.hasResourceBundle(lang, 'common')) return
  const { default: bundle } = await loaders[lang]()
  for (const [ns, texts] of Object.entries(bundle)) i18n.addResourceBundle(lang, ns, texts)
}

export async function initI18n(lang: Lang = detectLang()) {
  await i18n.use(initReactI18next).init({
    lng: lang,
    fallbackLng: false,
    resources: {},
    defaultNS: 'common',
    // Keys are looked up in the page's namespace first, then in `common`.
    fallbackNS: 'common',
    interpolation: { escapeValue: false },
    react: { useSuspense: false },
  })
  await load(lang)
  await i18n.changeLanguage(lang)
  mark(lang)
}

/** For screen readers, and for the names an installed app gets on the home screen. */
function mark(lang: Lang) {
  document.documentElement.lang = lang
  document.querySelector('link[rel="manifest"]')?.setAttribute('href', lang === 'en' ? '/manifest.en.webmanifest' : '/manifest.webmanifest')
}

export async function setLang(lang: Lang) {
  if (i18n.language === lang) return
  await load(lang)
  await i18n.changeLanguage(lang)
  mark(lang)
  try {
    localStorage.setItem('af-lang', lang)
  } catch {
    // See detectLang.
  }
}
