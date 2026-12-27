import { collect } from './collect'

export default collect(
  import.meta.glob<object>('./locales/de/*.json', { eager: true, import: 'default' }),
  import.meta.glob<object>(['../pages/*/locales/de.json', '../components/*/locales/de.json'], { eager: true, import: 'default' }),
)
