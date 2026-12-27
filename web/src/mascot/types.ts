export type FoxState = 'idle' | 'sleep' | 'catch' | 'read' | 'search' | 'joy' | 'confused' | 'tip'

export const FOX_STATES: readonly FoxState[] = ['idle', 'sleep', 'catch', 'read', 'search', 'joy', 'confused', 'tip']

/** Where the eyes and ears go: after the pointer, straight ahead, or a fixed direction from -1 to 1. */
export type FoxLook = 'pointer' | 'ahead' | { x: number; y: number }

/** Mirrors `User.mascot`: `quiet` keeps the fox but never shows tips. */
export type FoxMode = 'full' | 'quiet' | 'off'

/** A tip whose text is already translated by the caller. */
export interface FoxTip {
  key: string
  text: string
  href?: string
  /** Closing or following it is enough, it does not come back soon. */
  once?: boolean
}

/** The page the user is on, handed back unchanged when the chat opens. */
export interface FoxPageContext {
  path: string
  documentId?: string
  /** The document is excluded from AI, so the fox says that it may not read it. */
  noAi?: boolean
}
