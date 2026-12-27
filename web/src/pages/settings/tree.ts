import type { Tag } from '@/api'

/** Parents before their children, each level by name. A tag whose parent is missing stands at the top. */
export function tagTree(tags: readonly Tag[]): { tag: Tag; depth: number }[] {
  const ids = new Set(tags.map((t) => t.id))
  const out: { tag: Tag; depth: number }[] = []
  const seen = new Set<string>()
  const add = (parent: string | null, depth: number) => {
    for (const tag of tags.filter((t) => (t.parentId && ids.has(t.parentId) ? t.parentId : null) === parent).sort((a, b) => a.name.localeCompare(b.name))) {
      if (seen.has(tag.id)) continue
      seen.add(tag.id)
      out.push({ tag, depth })
      add(tag.id, depth + 1)
    }
  }
  add(null, 0)
  return out
}

/** The tag and everything below it: none of them may become its parent. */
export function withDescendants(tags: readonly Tag[], id: string): Set<string> {
  const found = new Set([id])
  for (let grew = true; grew; ) {
    grew = false
    for (const t of tags)
      if (t.parentId && found.has(t.parentId) && !found.has(t.id)) {
        found.add(t.id)
        grew = true
      }
  }
  return found
}
