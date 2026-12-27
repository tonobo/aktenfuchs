export type ClassValue = string | false | 0 | null | undefined

/** Joins class names. It does not resolve conflicts: components expose variants instead. */
export const cn = (...parts: ClassValue[]) => parts.filter(Boolean).join(' ')
