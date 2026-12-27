import { createHash, randomBytes } from 'node:crypto'
import { expect, test } from '../fixtures.ts'

const CALLBACK = 'https://claude.ai/api/mcp/auth_callback'

test('an app is connected by signing in, reads what is allowed, and is disconnected', async ({ as, playwright, demo, allow }) => {
  allow(/^401 (GET|POST) .*\/(api\/v1\/me|mcp)$/)
  const page = await as(null)
  // Nothing of the test may leave this machine, so the app of the stranger answers from here.
  await page.context().route('https://claude.ai/**', (route) => route.fulfill({ contentType: 'text/html', body: '<h1>Back in the app</h1>' }))
  const app = await playwright.request.newContext()

  // What the app does before anybody sees it: ask, be refused, read where to sign in, register.
  const refused = await app.post(`${demo.url}/mcp`, { data: { jsonrpc: '2.0', id: 1, method: 'tools/list' } })
  expect(refused.status()).toBe(401)
  const about = /resource_metadata="([^"]+)"/.exec(refused.headers()['www-authenticate'] ?? '')?.[1]
  const resource = await (await app.get(about!)).json() as { resource: string; authorization_servers: string[] }
  const issuer = new URL(resource.authorization_servers[0]!)
  const server = await (await app.get(`${issuer.origin}/.well-known/oauth-authorization-server${issuer.pathname.replace(/\/$/, '')}`)).json() as Record<string, string>
  const name = `Claude ${randomBytes(3).toString('hex')}`
  const { client_id } = await (await app.post(server.registration_endpoint!, { data: { client_name: name, redirect_uris: [CALLBACK], token_endpoint_auth_method: 'none' } })).json() as { client_id: string }

  // The person signs in, comes back to the question and allows it.
  const verifier = randomBytes(32).toString('base64url')
  const query = new URLSearchParams({
    response_type: 'code', client_id, redirect_uri: CALLBACK, state: 'a+b/c=', resource: resource.resource,
    code_challenge: createHash('sha256').update(verifier).digest('base64url'), code_challenge_method: 'S256',
  })
  await page.goto(`${server.authorization_endpoint}?${query}`)
  await page.getByLabel('E-Mail').fill(demo.logins[0]!.email)
  await page.getByLabel('Passwort', { exact: true }).fill(demo.password)
  await page.getByRole('button', { name: 'Anmelden', exact: true }).click()
  await expect(page.getByRole('heading', { name: `Darf „${name}“ deine Dokumente lesen?` })).toBeVisible()
  await expect(page.getByText('claude.ai', { exact: true })).toBeVisible()
  // Everything but a business.
  await page.getByRole('checkbox', { name: 'Keramikwerkstatt Winterfeld' }).click()
  await page.getByRole('button', { name: 'Erlauben' }).click()
  await page.waitForURL(`${CALLBACK}?**`)
  const back = new URL(page.url()).searchParams
  expect(back.get('state')).toBe('a+b/c=')

  const form = { grant_type: 'authorization_code', code: back.get('code')!, redirect_uri: CALLBACK, client_id, code_verifier: verifier, resource: resource.resource }
  const { access_token } = await (await app.post(server.token_endpoint!, { form })).json() as { access_token: string }
  const headers = { Authorization: `Bearer ${access_token}`, Accept: 'application/json, text/event-stream' }
  const search = (query: string) => app.post(`${demo.url}/mcp`, { headers, data: { jsonrpc: '2.0', id: 2, method: 'tools/call', params: { name: 'search_documents', arguments: { query } } } })
  expect(await (await search('Kraftwerk Nord')).text()).toContain('Vertrag Fitnessstudio')
  expect(await (await search('Quittengelee')).text()).not.toContain('Laborbefund')
  const archives = await (await app.post(`${demo.url}/mcp`, { headers, data: { jsonrpc: '2.0', id: 3, method: 'tools/call', params: { name: 'list_documents', arguments: {} } } })).text()
  expect(archives).toContain('Mara Winterfeld')
  expect(archives).not.toContain('Keramikwerkstatt')
  // The token opens nothing but /mcp.
  expect((await app.get(`${demo.url}/api/v1/me`, { headers })).status()).toBe(401)

  await page.goto(`${demo.url}/settings/integrations`)
  await page.getByRole('button', { name: `„${name}“ trennen` }).click()
  await page.getByRole('alertdialog').getByRole('button', { name: 'Trennen' }).click()
  await expect(page.getByText(`„${name}“ ist getrennt`)).toBeVisible()
  expect((await search('Kraftwerk Nord')).status()).toBe(401)
  await app.dispose()
})

test('an app with a foreign address gets nowhere', async ({ mara: page, playwright, demo, allow }) => {
  allow(/^400 GET .*\/oauth\/request/)
  const app = await playwright.request.newContext()
  const { client_id } = await (await app.post(`${demo.url}/mcp/register`, { data: { client_name: 'X', redirect_uris: [CALLBACK] } })).json() as { client_id: string }
  await app.dispose()
  const query = new URLSearchParams({ response_type: 'code', client_id, redirect_uri: 'https://claude.ai.example/api/mcp/auth_callback', code_challenge: 'x'.repeat(43), code_challenge_method: 'S256' })
  await page.goto(`/mcp/authorize?${query}`)
  await expect(page.getByText(/die nicht zu ihr gehört/)).toBeVisible()
  await expect(page.getByRole('button', { name: 'Erlauben' })).toHaveCount(0)
})
