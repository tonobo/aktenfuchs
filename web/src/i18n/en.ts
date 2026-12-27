import { collect } from './collect'

export default collect(
  import.meta.glob<object>('./locales/en/*.json', { eager: true, import: 'default' }),
  import.meta.glob<object>(['../pages/*/locales/en.json', '../components/*/locales/en.json'], { eager: true, import: 'default' }),
)
