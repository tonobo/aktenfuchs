import { cleanup } from '@testing-library/react'
import { afterEach, beforeAll } from 'vitest'
import { initI18n } from '@/i18n'

beforeAll(() => initI18n('de'))
afterEach(cleanup)
