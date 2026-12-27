# Design system of the web app

For everybody who builds pages in `web/src/pages`. The code is the reference: `web/src/styles.css` holds the tokens, `web/src/ui` the components, `/dev/ui` (dev server only) shows them all.

## Idea

An office folder, not a dashboard. Three layers, and nothing else:

1. **Canvas**, the grey board of the folder: page background, sidebar, mobile bar.
2. **Sheet**, the paper inside: where content lives. The active entry of the sidebar is an index tab that runs into it.
3. **Card**, a white page lying on the sheet: a thing one can pick up, such as an inbox document, an input or a menu.

The **index tab** is the one signature element. It marks the active page, and on every thumbnail (`DocumentThumb`) and name (`TenantLabel`) it shows the owner's colour. Do not use coloured side stripes for anything else.

Calm comes from leaving things out: no gradients, no boxes in boxes, no icon next to every heading. Lists are rows with hairlines. Use `Card` only if each item is a separate piece of work.

## Colour

Use the token names as Tailwind classes (`bg-sheet`, `text-ink-2`, `border-line`). The default Tailwind palette is switched off on purpose. Both themes come from the same names, so `dark:` is hardly ever needed.

| Token | Use |
|---|---|
| `canvas` `sheet` `card` | the three layers |
| `ink` `ink-2` `ink-3` | text, secondary text, placeholders. All reach 4.5:1 on `sheet`; on `canvas` use only `ink` and `ink-2` |
| `line` `line-strong` | hairlines, control borders |
| `fox` / `on-fox` | the primary button, counters, focus. **One primary action per view** |
| `fox-text` `fox-soft` | orange as text and as a tint: active, selected, processing |
| `spruce` `spruce-soft` | shared, switched on |
| `warn` `warn-soft`, `danger` `danger-soft` | needs attention, failed or destructive |
| `hover` `press` | translucent layers that work on every surface |

Colours of tenants, tags and categories are user data. Show them as a small mark next to text, never as text or background colour: contrast cannot be guaranteed.

## Type

One family, **Instrument Sans** (variable, 400 to 700, self-hosted): clear at 14 px, with enough character in headings. It has real tabular figures with normal punctuation, which the amounts need.

- Sizes: `xs` 12, `sm` 14, `base` 16, `lg` 19, `xl` 23, `2xl` 30, `3xl` 40 px. Other sizes do not exist.
- Page title `text-2xl` (from `Page`), section title `text-lg` (from `Section`), hierarchy inside rows by weight (`font-semibold`) and `ink-2`, not by more sizes.
- No capitals for labels, no letter-spaced small headings.
- Class `num` for amounts, dates and counters that stand below each other.
- Inputs are 16 px on phones, else iOS zooms in.

## Space, shape, size

- Steps of 4 px. Inside a group 8 to 12, between groups 24 to 40.
- Radius: `sm` 8 rows and small things, `md` 12 controls and cards, `lg` 18 dialogs and the sheet, `full` search and filters.
- Shadows: `card` at rest, `lift` on hover, `float` for overlays.
- Touch targets are at least 44 px on phones. `Button` and `Input` shrink to 40 px from 768 px. Class `touch` enlarges the target of something small without moving the layout.
- Breakpoints: below 768 px (`md`) bottom bar and one column; 768 to 1023 icon rail; from 1024 (`lg`) full sidebar. `useIsWide()` equals `md`.
- `Page width`: `text` (48 rem column), `list` (76 rem), `full` for split views. All start at the same left edge.
- Sticky things: top at `var(--top-h)`, bottom at `var(--bar-h)`. Both include the safe area, and `--bar-h` is 0 on wide screens. Without this a footer hides behind the mobile bar.

## Motion

Short, and only to explain: 150 ms for hover and press, about 220 for content (`animate-rise`), 300 for sheets, `ease-out` curve. No staggered entrances, no scroll effects. The fox is the only thing that plays. With `prefers-reduced-motion` everything becomes instant; the global rule in `styles.css` does that for CSS animations, not for your own JavaScript.

## Behaviour

- **Act at once, offer undo.** Change the cache optimistically, show `toastUndo(title, undo)`, roll back on error with `toastError(err)`. `ConfirmDialog` only for what cannot be undone.
- **Every list has four states:** `Skeleton` in the size of the content, error with a retry button, `EmptyState` that says how things get here, and content.
- **Say what is unusual.** `DocumentBadges` shows shares, "no AI", processing and problems. An ordinary document has no badges.
- **"No AI" is always visible** wherever a document appears.
- Words: the interface says what people do ("Passt", "Teilen"), informal German ("du"), no technical terms, no exclamation marks. Errors say what happened and what to do next.
- Icons: `lucide-react`, 16 to 20 px. An icon without text needs `IconButton label`.

## Building a page

Files: `src/pages/<name>/index.tsx` exports the component that `src/router.tsx` already loads (`InboxPage`, `DocumentPage`, `UploadPage`, `CameraPage`, `ArchivePage`, `SearchPage`, `ChatPage`, `SettingsPage`, `DeadlinesPage`, `StatsPage`). Split it into more files in the same directory as you like.

**Texts:** `src/pages/<name>/locales/{de,en}.json`, namespace = directory name: `useTranslation('inbox')`. Missing keys fall back to `common`. Shared words: `common`, `errors` (API codes), `domain` (categories, facts, sources, steps, roles, badges) as `t('domain:fact.gross')`. A test compares both languages, and ESLint refuses text in JSX.

**Data:** `import { api, queries, infinite, keys } from '@/api'`.

- Read with `useQuery(queries.document(id))`, lists with `useInfiniteQuery(infinite.documents(filter))`. Optimistic updates rely on the infinite shape, so do not store other shapes below `keys.documentLists()`.
- `useDocumentActions()` files, trashes and restores with everything around it.
- `/events` already invalidates queries; do not poll.
- `api.chats.send(id, text, handlers, signal)` streams an answer.
- `contentUrl(id, 'archive')` for `<img>`, `<iframe>`, pdf.js, downloads.
- `useMe()`, `useWritableTenants()` (upload and move targets), `useScope()` (the owner chosen in the sidebar: pass it as `tenant`).
- `useFormat()` for dates, amounts, sizes. `docDate` is a calendar day: use `format.date`, never `new Date(docDate)`.

**Uploads:** always `enqueueUploads(files, { tenantId, aiPolicy, source })` from `@/lib/upload`. It stores the files first, so they survive a lost connection. `useUploads()` lists them. Shared and dropped files arrive as `/upload?incoming=<id>`: read them once with `takeIncoming(id)`; `incoming=failed` means that sharing did not work.

**Routes and search params** are typed in `src/router.tsx`: `getRouteApi('/app/archive').useSearch()`. Keep filters in the URL.

**Keys:** `useHotkeys({ j: next, 'mod+Enter': send })`. Taken by the shell: `/`, `mod+k`, `u`, `?` and `g` followed by a letter.

**Fox:** `flashFox('joy')` for a reaction, `setFoxActivity('chat', 'search')` and later `null` for something that takes a while. In empty states use `<Fox state="…" size={144} />`.

**Camera** has `bare: true`: no navigation around it, so it needs its own way back.

## Checking

```sh
npm run mock -- --port <free port>     # invented data, no backend; password "fuchsbau"
node scripts/shots.mjs http://127.0.0.1:<port> <out dir> /inbox /archive [--en] [--full]
npm run typecheck && npm run lint && npm test
```

The mock keeps changes until it restarts or gets `/__mock/reset`. `/__mock/mail?on=false` makes it a server that receives no mail. It simulates processing after an upload. The script reports script errors and pages that are too wide, at 390 and 1440 px in both themes. In tests, `useMockServer()` and `renderWithApp()` from `@/test/mock-server` use the same mock.

## Service worker

Built from `src/sw/sw.ts` into `/sw.js`; only production builds register it. It keeps the app shell offline and never stores anything from `/api`. Push messages are JSON: `{ "title": "…", "body": "…", "url": "/inbox", "tag": "…" }`.
