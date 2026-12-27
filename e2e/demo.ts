import { readFileSync } from 'node:fs'

/** What `aktenfuchs demo --info` writes. */
export type Demo = { url: string; ai: string; smtp: string; password: string; logins: { name: string; email: string }[] }

export type Person = 'mara' | 'jannis'

/** A file of the running demos. */
export const file = (name: string) => new URL(`./.run/${name}`, import.meta.url).pathname

export const readDemo = (instance: string) => JSON.parse(readFileSync(file(`${instance}.json`), 'utf8')) as Demo
