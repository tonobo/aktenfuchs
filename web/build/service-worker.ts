import { createHash } from 'node:crypto'
import { readdir, readFile } from 'node:fs/promises'
import { join, relative, sep } from 'node:path'
import { build, type Plugin, type ResolvedConfig } from 'vite'
import { BROWSERS } from './browsers.ts'

/** Bundles src/sw/sw.ts into one classic /sw.js that knows every file of this build. */
export function serviceWorker(): Plugin {
  let config: ResolvedConfig
  return {
    name: 'aktenfuchs-service-worker',
    apply: 'build',
    configResolved: (c) => void (config = c),
    async closeBundle() {
      const outDir = join(config.root, config.build.outDir)
      const entries = await readdir(outDir, { recursive: true, withFileTypes: true })
      const files = entries
        .filter((f) => f.isFile())
        .map((f) => relative(outDir, join(f.parentPath, f.name)).split(sep).join('/'))
        .filter((f) => f !== 'sw.js' && !f.startsWith('.') && !f.endsWith('.map'))
        .sort()
      const hash = createHash('sha256')
      for (const f of files) hash.update(f).update(await readFile(join(outDir, f)))
      await build({
        configFile: false,
        root: config.root,
        publicDir: false,
        logLevel: 'warn',
        define: { __FILES__: JSON.stringify(files.map((f) => `/${f}`)), __VERSION__: JSON.stringify(hash.digest('hex').slice(0, 12)) },
        build: {
          outDir: config.build.outDir,
          emptyOutDir: false,
          target: BROWSERS,
          lib: { entry: 'src/sw/sw.ts', formats: ['iife'], name: 'sw', fileName: () => 'sw.js' },
        },
      })
    },
  }
}
