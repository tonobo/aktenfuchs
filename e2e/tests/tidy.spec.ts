import { expect, test, type Doc } from '../fixtures.ts'
import { pdf, word } from '../paper.ts'

test('the page for loose pages is reachable and says that there is nothing to do, or what', async ({ mara: page, api }) => {
  const name = word()
  await api.file(name, pdf([name]))
  await page.goto('/tidy')
  await expect(page.getByRole('heading', { name: 'Aufräumen' })).toBeVisible()
  const answer = await api.call<{ open: unknown[]; joined: { document: Doc }[] }>('GET', '/stacks')
  expect(Array.isArray(answer.open) && Array.isArray(answer.joined)).toBe(true)
  await page.screenshot({ path: test.info().outputPath('tidy.png') })
})
