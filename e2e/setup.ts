import { request } from '@playwright/test'
import { spawn, type ChildProcess } from 'node:child_process'
import { closeSync, existsSync, mkdirSync, openSync, readFileSync, rmSync } from 'node:fs'
import { setTimeout as sleep } from 'node:timers/promises'
import { file, type Demo } from './demo.ts'
import { instances } from './playwright.config.ts'

const binary = process.env.E2E_BINARY ?? new URL('../bin/aktenfuchs', import.meta.url).pathname
const database = process.env.E2E_DATABASE_URL ?? 'postgres://postgres:dev@127.0.0.1:55432/postgres?sslmode=disable'
const START_MS = 90_000

/** Starts one demo per project and signs in its people. The returned function ends them; they remove their databases. */
export default async function setup() {
  if (!existsSync(binary)) throw new Error(`${binary} is missing: run "make build", or "make e2e" for everything`)
  rmSync(file(''), { recursive: true, force: true })
  mkdirSync(file(''), { recursive: true })
  const running: ChildProcess[] = []
  const stop = async () => {
    await Promise.all(running.map((p) => p.exitCode !== null || p.signalCode !== null ? undefined : new Promise((done) => {
      p.once('exit', done)
      p.kill('SIGTERM')
    })))
  }
  try {
    await Promise.all(instances.map(async ({ name, port }) => {
      const log = openSync(file(`${name}.log`), 'w')
      const child = spawn(binary, ['demo', '--database', `aktenfuchs_e2e_${name}`, '--info', file(`${name}.json`)], {
        stdio: ['ignore', log, log],
        env: {
          ...process.env,
          AKTENFUCHS_DATABASE_URL: database, AKTENFUCHS_DATABASE_MAX_CONNS: '4',
          AKTENFUCHS_LISTEN: `127.0.0.1:${port}`, AKTENFUCHS_BASE_URL: `http://localhost:${port}`, AKTENFUCHS_LOG_FORMAT: 'text',
        },
      })
      closeSync(log)
      running.push(child)
      let failed: Error | undefined
      child.once('error', (err) => (failed = err))
      for (const end = Date.now() + START_MS; !existsSync(file(`${name}.json`)); await sleep(100)) {
        if (failed || child.exitCode !== null || Date.now() > end) throw new Error(`the ${name} demo did not start:\n${failed ?? readFileSync(file(`${name}.log`), 'utf8').slice(-3000)}`)
      }
      const demo = JSON.parse(readFileSync(file(`${name}.json`), 'utf8')) as Demo
      for (const [i, person] of (['mara', 'jannis'] as const).entries()) {
        const api = await request.newContext({ baseURL: demo.url })
        const res = await api.post('/api/v1/auth/local', { data: { email: demo.logins[i]?.email, password: demo.password } })
        if (!res.ok()) throw new Error(`login of ${person}: ${res.status()}`)
        await api.storageState({ path: file(`${name}-${person}.json`) })
        await api.dispose()
      }
    }))
  } catch (err) {
    await stop()
    throw err
  }
  return stop
}
