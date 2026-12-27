import { Part } from './Part'
import { EAR, HEAD, MASK } from './shapes'

/** The head alone with fewer, larger shapes: readable from 16 px. */
export function FoxMark({ uid }: { uid: string }) {
  return (
    <>
      <defs>
        <clipPath id={`${uid}-ear`}>
          <path d={EAR} />
        </clipPath>
      </defs>
      <Part name="fx-head">
        {(['l', 'r'] as const).map((side) => (
          <g key={side} transform={side === 'l' ? 'translate(-43 -44) scale(-1 1)' : 'translate(43 -44)'}>
            <Part name={`fx-ear fx-ear-${side}`}>
              <path className="fx-fur-mid" d={EAR} />
              <path className="fx-sock" clipPath={`url(#${uid}-ear)`} d="M-40 -28L40 -36V-70H-40Z" />
            </Part>
          </g>
        ))}
        <path className="fx-fur-mid" d={HEAD} />
        <path className="fx-cream-light" d={MASK} transform="translate(0 3) scale(0.930)" />
        {[-38, 38].map((x) => (
          <g key={x} transform={`translate(${x} 0)`}>
            <Part name="fx-eye-open">
              <Part name="fx-eye">
                <ellipse className="fx-ink" rx="14" ry="18" />
                <circle className="fx-glint" cx="-4" cy="-7" r="5.500" />
              </Part>
            </Part>
            <path className="fx-eye-happy" d="M-15 7C-9 -11 9 -11 15 7" />
            <path className="fx-eye-closed" d="M-15 0C-9 10 9 10 15 0" />
          </g>
        ))}
        <g className="fx-glasses">
          <circle className="fx-lens" cx="-38" cy="2" r="27" />
          <circle className="fx-lens" cx="38" cy="2" r="27" />
          <path className="fx-rim" d="M-12 0C-6 -8 6 -8 12 0" />
        </g>
        <path className="fx-ink" d="M0 50C-8 50 -19 41 -19 33C-19 26 -11 23 0 23C11 23 19 26 19 33C19 41 8 50 0 50Z" />
      </Part>
    </>
  )
}
