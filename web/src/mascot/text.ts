import { useTranslation } from 'react-i18next'
import de from './locales/de.json'
import en from './locales/en.json'

export type MascotText = typeof de

export const mascotTexts: Record<'de' | 'en', MascotText> = { de, en }

/** The mascot's own texts in the app language, usable before any namespace is registered. */
export function useMascotText(): MascotText {
  const { i18n } = useTranslation()
  const language = i18n?.resolvedLanguage ?? i18n?.language ?? 'de'
  return language.startsWith('en') ? mascotTexts.en : mascotTexts.de
}
