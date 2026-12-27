import { useEffect, useState } from 'react'
import { Fox } from './Fox'
import { FoxButton } from './FoxButton'
import { FoxHelper } from './FoxHelper'
import { useMascotText } from './text'
import { FOX_STATES, type FoxMode, type FoxPageContext, type FoxState } from './types'
import './dev-fox.css'

const SIZES = [24, 48, 96, 320]
const MODES: FoxMode[] = ['full', 'quiet', 'off']
const TOUR_MS = 3200

/** Gallery of the mascot for `/dev/fox`. */
export function DevFox() {
  const text = useMascotText()
  const { gallery } = text
  const [state, setState] = useState<FoxState>('idle')
  const [mode, setMode] = useState<FoxMode>('full')
  const [noAi, setNoAi] = useState(false)
  const [touring, setTouring] = useState(false)
  const [opened, setOpened] = useState<FoxPageContext>()
  const context: FoxPageContext = { path: '/dev/fox', documentId: 'demo', noAi }

  useEffect(() => {
    if (!touring) return
    const timer = setInterval(() => {
      setState((current) => FOX_STATES[(FOX_STATES.indexOf(current) + 1) % FOX_STATES.length])
    }, TOUR_MS)
    return () => clearInterval(timer)
  }, [touring])

  const themes = [
    ['light', gallery.light],
    ['dark', gallery.dark],
  ]

  return (
    <main className="dev-fox">
      <h1>{gallery.title}</h1>
      <div className="dev-fox-bar">
        {FOX_STATES.map((name) => (
          <button key={name} type="button" aria-pressed={state === name} onClick={() => setState(name)}>
            {text.state[name]}
          </button>
        ))}
        <label>
          <input type="checkbox" checked={touring} onChange={(event) => setTouring(event.target.checked)} /> {gallery.play}
        </label>
      </div>

      <h2>{gallery.sizes}</h2>
      {themes.map(([theme, label]) => (
        <section key={theme} className={`dev-fox-stage dev-fox-${theme}`} aria-label={label}>
          {SIZES.map((size) => (
            <Fox key={size} state={state} size={size} />
          ))}
        </section>
      ))}

      <h2>{gallery.states}</h2>
      {themes.map(([theme, label]) => (
        <section key={theme} className={`dev-fox-stage dev-fox-${theme}`} aria-label={label}>
          {FOX_STATES.map((name) => (
            <figure key={name}>
              <Fox state={name} size={160} />
              <figcaption>{text.state[name]}</figcaption>
            </figure>
          ))}
        </section>
      ))}

      <h2>{gallery.helper}</h2>
      <div className="dev-fox-bar">
        <label>
          {gallery.mode}{' '}
          <select value={mode} onChange={(event) => setMode(event.target.value as FoxMode)}>
            {MODES.map((value) => (
              <option key={value}>{value}</option>
            ))}
          </select>
        </label>
        <label>
          <input type="checkbox" checked={noAi} onChange={(event) => setNoAi(event.target.checked)} /> {gallery.noAi}
        </label>
        <output>{opened && `${gallery.chatOpened} ${JSON.stringify(opened)}`}</output>
      </div>
      {themes.map(([theme, label]) => (
        <section key={theme} className={`dev-fox-stage dev-fox-${theme}`} aria-label={label}>
          <div className="dev-fox-sidebar">
            <FoxHelper
              state={state}
              mode={mode}
              context={context}
              onOpenChat={setOpened}
              onFollowTip={() => undefined}
              tipPauseMs={3000}
              tips={[
                { key: 'sample-1', text: gallery.sampleTip, href: '#deadlines' },
                { key: 'sample-2', text: gallery.sampleTip2 },
              ]}
            />
          </div>
          <FoxButton state={state} mode={mode} hasTip context={context} onOpenChat={setOpened} />
        </section>
      ))}
    </main>
  )
}
