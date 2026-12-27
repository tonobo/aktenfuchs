import { Link } from '@tanstack/react-router'
import { memo, useMemo, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { Citation } from '@/api'
import { cn } from '@/lib/cn'
import { parseMarkdown, type Block, type Inline } from './markdown'

/** An amount and its unit stay on one line. */
const AMOUNT = /(\d) (€|EUR|%|kWh)(?![\p{L}\d])/gu

const NEVER = /(?!)/

type Sources = { citations: readonly Citation[]; streaming: boolean }

/** An answer as real elements. Nothing in it is ever used as HTML. */
export const AnswerText = memo(function AnswerText({ text, citations, streaming = false }: { text: string; citations: readonly Citation[]; streaming?: boolean }) {
  const blocks = useMemo(() => parseMarkdown(text, streaming), [text, streaming])
  return <div className="flex flex-col gap-3 leading-relaxed [&_li>p]:my-0">{blocks.map((b, i) => <BlockView key={i} block={b} sources={{ citations, streaming }} />)}</div>
})

const alignClass = { left: 'text-left', center: 'text-center', right: 'text-right' }

function BlockView({ block, sources }: { block: Block; sources: Sources }): ReactNode {
  const inline = (nodes: Inline[]) => <Inlines nodes={nodes} sources={sources} />
  const nested = (list: Block[]) => list.map((b, i) => <BlockView key={i} block={b} sources={sources} />)
  switch (block.type) {
    case 'paragraph': return <p>{inline(block.children)}</p>
    // The page has its own headings above these.
    case 'heading': return block.level < 3 ? <h3 className="mt-2 text-lg">{inline(block.children)}</h3> : <h4 className="mt-1 font-semibold">{inline(block.children)}</h4>
    case 'rule': return <hr className="border-line" />
    case 'quote': return <blockquote className="flex flex-col gap-2 border-l-2 border-line-strong/50 pl-4 text-ink-2">{nested(block.children)}</blockquote>
    case 'code': return <pre className="overflow-x-auto rounded-sm bg-press p-3 text-sm whitespace-pre">{block.text}</pre>
    case 'list': {
      const items = block.items.map((item, i) => <li key={i} className="flex-col gap-1.5 pl-1 marker:text-ink-2">{nested(item)}</li>)
      return block.ordered ? <ol start={block.start} className="num ml-6 list-decimal space-y-1.5">{items}</ol> : <ul className="ml-5 list-disc space-y-1.5">{items}</ul>
    }
    case 'table': return (
      <div className="-mx-1 max-w-full overflow-x-auto px-1">
        <table className="num border-collapse text-sm [overflow-wrap:normal]">
          <thead><tr className="border-b border-line-strong/50">{block.head.map((c, i) => <th key={i} scope="col" className={cn('px-3 py-2 align-bottom font-semibold first:pl-0 last:pr-0', alignClass[block.align[i] ?? 'left'])}>{inline(c)}</th>)}</tr></thead>
          <tbody>{block.rows.map((row, r) => <tr key={r} className="border-b border-line last:border-0">{row.map((c, i) => <td key={i} className={cn('min-w-20 px-3 py-2 align-top first:pl-0 last:pr-0', alignClass[block.align[i] ?? 'left'])}>{inline(c)}</td>)}</tr>)}</tbody>
        </table>
      </div>
    )
  }
}

function Inlines({ nodes, sources }: { nodes: Inline[]; sources: Sources }): ReactNode {
  return nodes.map((n, i) => {
    // A source mark never starts a line on its own.
    const glue = nodes[i + 1]?.type === 'cite' ? / $/ : NEVER
    switch (n.type) {
      case 'text': return n.text.replace(AMOUNT, '$1\u00a0$2').replace(glue, '\u00a0')
      case 'code': return <code key={i} className="rounded-xs bg-press px-1 py-0.5 text-[0.9em]">{n.text}</code>
      case 'break': return <br key={i} />
      case 'strong': return <strong key={i} className="font-semibold"><Inlines nodes={n.children} sources={sources} /></strong>
      case 'em': return <em key={i}><Inlines nodes={n.children} sources={sources} /></em>
      case 'del': return <del key={i}><Inlines nodes={n.children} sources={sources} /></del>
      case 'cite': return <Cite key={i} n={n.n} sources={sources} />
    }
  })
}

const mark = 'mx-0.5 rounded-[0.3125rem] px-1.5 py-[0.1875rem] align-[0.125em] text-[0.6875rem] leading-none font-bold no-underline'

function Cite({ n, sources: { citations, streaming } }: { n: number; sources: Sources }) {
  const { t } = useTranslation('chat')
  const c = citations.find((x) => x.n === n)
  // The sources arrive after the text; a number that belongs to none is just text.
  if (!c) return streaming ? <span className={cn(mark, 'bg-press text-ink-2')}>{n}</span> : `[${n}]`
  const name = c.page ? t('sourcePage', { title: c.title, page: c.page }) : c.title
  if (!c.available) return <span title={t('sourceGone', { title: c.title })} className={cn(mark, 'bg-press text-ink-2')}>{n}</span>
  return (
    <Link to="/documents/$documentId" params={{ documentId: c.documentId }} search={c.page ? { page: c.page } : {}} title={name} aria-label={t('source', { n, name })} className={cn(mark, 'touch bg-fox-soft text-fox-text transition-colors duration-150 hover:bg-fox hover:text-on-fox')}>
      {n}
    </Link>
  )
}
