// Every moving part is drawn around its own joint at 0,0, so that CSS rotates it without an origin.
import { Part } from './Part'
import { BIB, BODY, EAR, HEAD, MASK, MUZZLE } from './shapes'

const SEGMENTS = 15
const SEGMENT_LENGTH = 12.5
const TAIL_RADII = [13, 15.5, 18.5, 22, 25.5, 29, 32, 34.5, 36, 35.5, 33.5, 30, 25, 19, 12, 3]
const FIRST_CREAM_SEGMENT = 9

/** Two circles joined by their common tangents: neighbours stay seamless at any bend. */
function capsule(r0: number, r1: number, length: number): string {
  const sin = Math.max(-0.95, Math.min(0.95, (r0 - r1) / length))
  const cos = Math.sqrt(1 - sin * sin)
  const n = (v: number) => v.toFixed(2)
  const circle = (r: number, y: number) =>
    `M${n(-r)} ${n(y)}A${n(r)} ${n(r)} 0 0 1 ${n(r)} ${n(y)}A${n(r)} ${n(r)} 0 0 1 ${n(-r)} ${n(y)}Z`
  return (
    circle(r0, 0) +
    circle(r1, -length) +
    `M${n(-r0 * cos)} ${n(-r0 * sin)}L${n(-r1 * cos)} ${n(-length - r1 * sin)}` +
    `L${n(r1 * cos)} ${n(-length - r1 * sin)}L${n(r0 * cos)} ${n(-r0 * sin)}Z`
  )
}

function TailSegment({ index, layer }: { index: number; layer: 'base' | 'light' }) {
  if (index >= SEGMENTS) return null
  const inset = layer === 'base' ? 0 : 4.5
  const radius = (i: number) => Math.max(1, TAIL_RADII[i] - inset)
  const tone = index >= FIRST_CREAM_SEGMENT ? 'cream' : 'fur'
  return (
    <Part name={`fx-seg fx-seg-${index}`}>
      <path className={`fx-${tone}-${layer}`} d={capsule(radius(index), radius(index + 1), SEGMENT_LENGTH)} />
      <TailSegment index={index + 1} layer={layer} />
      {index === FIRST_CREAM_SEGMENT - 1 && (
        <path
          className={`fx-fur-${layer}`}
          d={
            layer === 'base'
              ? 'M-36 0C-36 -9 -36 -15 -35 -21L-24 -13L-14 -28L-3 -15L8 -30L16 -14L26 -25L35 -15C36 -10 36 -5 36 0A36 36 0 0 1 -36 0Z'
              : 'M-31 0C-31 -6 -31 -10 -30 -13L-23 -7L-14 -21L-3 -9L8 -23L16 -8L25 -18L30 -10C31 -6 31 -3 31 0A31 31 0 0 1 -31 0Z'
          }
        />
      )}
    </Part>
  )
}

function Tail({ className }: { className: string }) {
  return (
    <g className={`fx-tail ${className}`}>
      <TailSegment index={0} layer="base" />
      <g className="fx-tail-light">
        <TailSegment index={0} layer="light" />
      </g>
    </g>
  )
}

function Arm({ side }: { side: 'l' | 'r' }) {
  return (
    <g transform={side === 'l' ? 'translate(135 218)' : 'translate(181 218) scale(-1 1)'}>
      <Part name={`fx-arm fx-arm-${side}`}>
        <path className="fx-fur-base" d={capsule(12, 12.5, 38)} transform="rotate(180)" />
        <path className="fx-fur-mid" d={capsule(12, 11, 38)} transform="translate(0.500 -1) rotate(180)" />
        <g transform="translate(0 38)">
          <Part name={`fx-fore fx-fore-${side}`}>
            <path className="fx-sock" d={capsule(11.5, 10.5, 30)} transform="rotate(180)" />
            <path className="fx-fur-mid" d="M-11.5 0A11.5 11.5 0 0 1 11.5 0L11 8L6 4L1 11L-4 4L-9 9L-11.3 6Z" />
            <path className="fx-sock" d="M-14 32C-14 24 -8 20 0 20C8 20 13 24 13 32C13 39 8 42 -1 42C-9 42 -14 39 -14 32Z" />
            <path className="fx-toe" d="M-5 41V35M4 41V35" />
          </Part>
        </g>
      </Part>
    </g>
  )
}

/** Paw hooked over the top edge of the file stack. */
function Grip({ side }: { side: 'l' | 'r' }) {
  return (
    <g transform={side === 'l' ? 'translate(-64 -62)' : 'translate(56 -62) scale(-1 1)'}>
      <g className={`fx-grip fx-grip-${side}`}>
        <path className="fx-sock" d="M-14 0C-14 -10 -8 -14 0 -14C8 -14 14 -10 14 0C14 9 9 13 0 13C-9 13 -14 9 -14 0Z" />
        <path className="fx-toe" d="M-5 12V5M5 12V5" />
      </g>
    </g>
  )
}

function Ear({ side, uid }: { side: 'l' | 'r'; uid: string }) {
  return (
    <g transform={side === 'l' ? 'translate(-43 -44) scale(-1 1)' : 'translate(43 -44)'}>
      <Part name={`fx-ear fx-ear-${side}`}>
        <path className="fx-fur-base" d={EAR} />
        <g clipPath={`url(#${uid}-ear)`}>
          <path className="fx-fur-light" d="M-36 8C-28 -26 -8 -50 14 -62L6 30Z" />
          <path className="fx-sock" d="M-14 -34L-3 -29L3 -36L11 -28L18 -34L24 -27L40 -30V-70H-10Z" />
        </g>
        <path className="fx-ear-inner" d="M-13 6C-9 -12 2 -29 14 -38C18 -41 20 -38 20 -33C22 -16 20 0 14 14Z" />
        <path className="fx-cream-base" d="M-14 10C-11 -2 -6 -10 -1 -15C-1 -9 1 -5 4 -2C6 -6 9 -9 12 -11C13 -2 14 8 13 16Z" />
      </Part>
    </g>
  )
}

function Eye({ side }: { side: 'l' | 'r' }) {
  const x = side === 'l' ? -38 : 38
  return (
    <g transform={`translate(${x} 3)`}>
      <Part name="fx-eye-open">
        <Part name="fx-eye">
          <ellipse className="fx-ink" rx="12.5" ry="16.5" />
          <path className="fx-iris" d="M-9.5 5C-8 12.5 -4 14.5 0 14.5C4 14.5 8 12.5 9.5 5C5 9 -5 9 -9.5 5Z" />
          <circle className="fx-glint" cx="-3.8" cy="-6.5" r="4.8" />
          <circle className="fx-glint" cx="4.8" cy="3.5" r="2.1" />
        </Part>
      </Part>
      <path className="fx-eye-happy" d="M-12 5C-8 -8 8 -8 12 5" />
      <path className="fx-eye-closed" d="M-12 0C-7 8 7 8 12 0" />
    </g>
  )
}

function Brow({ side }: { side: 'l' | 'r' }) {
  return (
    <g transform={side === 'l' ? 'translate(-33 -25) scale(-1 1)' : 'translate(33 -25)'}>
      <path className={`fx-brow fx-brow-${side}`} d="M-9 2C-6 -6 5 -7 10 0C5 4 -4 5 -9 2Z" />
    </g>
  )
}

function Head({ uid }: { uid: string }) {
  return (
    <g transform="translate(158 190)">
      <Part name="fx-head">
        <g transform="translate(0 -62)">
          <Ear side="l" uid={uid} />
          <Ear side="r" uid={uid} />
          <path className="fx-fur-base" d={HEAD} />
          <g clipPath={`url(#${uid}-head)`}>
            <ellipse className="fx-fur-light" cx="0" cy="-24" rx="70" ry="60" />
          </g>
          <g className="fx-face">
            <path className="fx-cream-base" d={MASK} />
            <path className="fx-cream-light" d={MUZZLE} />
            <ellipse className="fx-blush" cx="-59" cy="29" rx="10" ry="6" />
            <ellipse className="fx-blush" cx="59" cy="29" rx="10" ry="6" />
            <g className="fx-brows">
              <Brow side="l" />
              <Brow side="r" />
            </g>
            <Eye side="l" />
            <Eye side="r" />
            <g className="fx-glasses">
              <circle className="fx-lens" cx="-38" cy="4" r="22" />
              <circle className="fx-lens" cx="38" cy="4" r="22" />
              <path className="fx-rim" d="M-16 2C-10 -6 10 -6 16 2M-60 0L-72 -7M60 0L72 -7" />
              <path className="fx-lens-shine" d="M-49 -4L-42 -12M27 -4L34 -12" />
            </g>
            <g transform="translate(0 40)">
              <g className="fx-snout">
                <path className="fx-mouth fx-mouth-smile" d="M0 0V6C-2 13 -11 13 -14 6M0 6C2 13 11 13 14 6" />
                <g className="fx-mouth-open">
                  <path className="fx-maw" d="M-14 5C-6 8 6 8 14 5C13 19 6 25 0 25C-6 25 -13 19 -14 5Z" />
                  <path className="fx-tongue" d="M-8 18C-5 13 5 13 8 18C5 23 2 24.500 0 24.500C-2 24.500 -5 23 -8 18Z" />
                </g>
                <path className="fx-mouth fx-mouth-wavy" d="M-11 13C-8 7 -4 7 0 11C4 15 8 14 11 9" />
                <path className="fx-ink" d="M0 2C-5 2 -12 -4 -12 -9C-12 -13 -7 -15 0 -15C7 -15 12 -13 12 -9C12 -4 5 2 0 2Z" />
                <ellipse className="fx-nose-shine" cx="-3.500" cy="-10.500" rx="4" ry="2" />
              </g>
            </g>
          </g>
        </g>
      </Part>
    </g>
  )
}

function Sheet({ className }: { className: string }) {
  return (
    <Part name={`fx-sheet ${className}`}>
      <path className="fx-paper-edge" d="M-45 -34H29L47 -17V36C47 38 46 39 44 39H-45C-47 39 -48 38 -48 36V-31C-48 -33 -47 -34 -45 -34Z" />
      <path className="fx-paper" d="M-44 -31.500H27V-15H44.500V35C44.500 36 44 36.500 43 36.500H-44C-45 36.500 -45.500 36 -45.500 35V-30C-45.500 -31 -45 -31.500 -44 -31.500Z" />
      <path className="fx-paper-fold" d="M28 -32L45 -16H31C29 -16 28 -17 28 -19Z" />
      <path className="fx-print fx-print-title" d="M-34 -19H0" />
      <path className="fx-print" d="M-34 -6H32M-34 5H32M-34 16H8" />
      <circle className="fx-stamp" cx="27" cy="21" r="7.500" />
    </Part>
  )
}

/** The complete figure. State and motion live entirely in fox.css, keyed on `data-state`. */
export function FoxArt({ uid }: { uid: string }) {
  return (
    <>
      <defs>
        <clipPath id={`${uid}-head`}>
          <path d={HEAD} />
        </clipPath>
        <clipPath id={`${uid}-ear`}>
          <path d={EAR} />
        </clipPath>
        <clipPath id={`${uid}-body`}>
          <path d={BODY} />
        </clipPath>
      </defs>
      <g transform="translate(160 305)">
        <Part name="fx-shadow">
          <ellipse rx="96" ry="8" />
        </Part>
      </g>
      <g transform="translate(158 262)">
        <g className="fx-flying fx-flying-a">
          <path className="fx-paper-edge" d="M-15 -19H15V19H-15Z" />
          <path className="fx-print" d="M-8 -9H8M-8 -1H8M-8 7H2" />
        </g>
        <g className="fx-flying fx-flying-b">
          <path className="fx-paper-edge" d="M-15 -19H15V19H-15Z" />
          <path className="fx-print" d="M-8 -9H8M-8 -1H8M-8 7H2" />
        </g>
      </g>
      <g transform="translate(160 304)">
        <Part name="fx-figure">
          <g transform="translate(-160 -304)">
            <g transform="translate(200 286)">
              <Tail className="fx-tail-back" />
            </g>
            <g transform="translate(158 304)">
              <Part name="fx-body">
                <g transform="translate(-158 -304)">
                  <path className="fx-sock" d="M84 304C80 294 90 287 102 287C114 287 122 294 120 304ZM196 304C194 294 202 287 214 287C226 287 236 294 232 304Z" />
                  <path className="fx-fur-base" d={BODY} />
                  <g clipPath={`url(#${uid}-body)`}>
                    <path className="fx-fur-mid" d="M100 300C98 262 112 206 134 180H182C204 206 218 262 216 300C190 312 126 312 100 300Z" />
                    <path className="fx-haunch" d="M96 306C88 270 104 248 122 254C140 262 142 290 136 306ZM220 306C228 270 212 248 194 254C176 262 174 290 180 306Z" />
                  </g>
                  <path className="fx-cream-base" d={BIB} />
                  <path className="fx-cream-light" d="M134 190H182C186 206 185 222 181 234L172 230L167 246L158 238L149 246L144 230L135 234C131 222 130 206 134 190Z" />
                </g>
              </Part>
              <Part name="fx-loaf">
                <path className="fx-fur-base" d="M-80 0C-100 -40 -58 -88 4 -92C62 -94 108 -62 106 -28C105 -10 92 0 74 0Z" />
                <path className="fx-fur-light" d="M-52 -60C-36 -78 -14 -86 6 -86C54 -87 94 -62 99 -34C70 -60 0 -74 -52 -60Z" />
              </Part>
            </g>
            <Head uid={uid} />
            <g transform="translate(160 226)">
              <Sheet className="fx-sheet-held" />
            </g>
            <g transform="translate(58 216)">
              <Part name="fx-sign">
                <path className="fx-pole" d="M0 28V-110" />
                <rect className="fx-board-edge" x="-46" y="-178" width="86" height="72" rx="11" />
                <rect className="fx-board" x="-42" y="-174" width="78" height="64" rx="8" />
                <path className="fx-bulb" d="M-3 -166C-15 -166 -22 -157 -22 -148C-22 -138 -13 -135 -12 -128H6C7 -135 16 -138 16 -148C16 -157 9 -166 -3 -166Z" />
                <path className="fx-bulb-base" d="M-10 -122H4M-7 -116H1" />
              </Part>
            </g>
            <g className="fx-arms">
              <Arm side="l" />
              <Arm side="r" />
            </g>
            <g transform="translate(244 282)">
              <Tail className="fx-tail-front" />
            </g>
          </g>
        </Part>
      </g>
      <g transform="translate(158 306)">
        <Part name="fx-stack">
          <rect className="fx-file-c" x="-92" y="-18" width="184" height="18" rx="4" />
          <rect className="fx-file-label" x="-70" y="-13" width="36" height="8" rx="2" />
          <path className="fx-paper-edge" d="M-80 -24H84V-18H-80Z" />
          <rect className="fx-file-a" x="-84" y="-41" width="170" height="18" rx="4" />
          <rect className="fx-file-label" x="30" y="-36" width="36" height="8" rx="2" />
          <path className="fx-paper-edge" d="M-74 -47L78 -46V-41H-74Z" />
          <rect className="fx-file-b" x="-88" y="-63" width="166" height="17" rx="4" />
          <rect className="fx-file-label" x="-66" y="-58" width="30" height="8" rx="2" />
          <Grip side="l" />
          <Grip side="r" />
        </Part>
      </g>
      <g className="fx-sparks">
        <path className="fx-spark fx-spark-a" d="M46 92L50 104L62 108L50 112L46 124L42 112L30 108L42 104Z" />
        <path className="fx-spark fx-spark-b" d="M266 60L269 69L278 72L269 75L266 84L263 75L254 72L263 69Z" />
        <path className="fx-spark fx-spark-c" d="M66 38L68 44L74 46L68 48L66 54L64 48L58 46L64 44Z" />
      </g>
      <g className="fx-question" transform="translate(26 -32)">
        <path className="fx-question-mark" d="M254 52C254 41 262 35 271 35C281 35 288 42 288 51C288 62 272 63 271 75M271 90V90.500" />
      </g>
      <g className="fx-zzz">
        <path className="fx-z fx-z-a" d="M192 150H206L192 166H206" />
        <path className="fx-z fx-z-b" d="M214 118H232L214 138H232" />
        <path className="fx-z fx-z-c" d="M240 78H262L240 102H262" />
      </g>
    </>
  )
}
