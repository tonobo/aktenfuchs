import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate, useParams, useRouterState } from '@tanstack/react-router'
import { MessageCircleIcon } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type Tip } from '@/api'
import { useFoxState } from '@/app/fox'
import { useMe } from '@/app/session'
import { useMediaQuery } from '@/lib/store'
import { Fox, FoxButton, FoxHelper, useCurrentTip, useMascotText, type FoxPageContext, type FoxTip } from '@/mascot'
import { Button, Sheet } from '@/ui'

/** What the fox knows about the current page, and the way into the chat from there. */
function useFox() {
  const navigate = useNavigate()
  const path = useRouterState({ select: (s) => s.location.pathname })
  const { documentId } = useParams({ strict: false })
  // Only looks into the cache: the document page loads the document itself.
  const { data: doc } = useQuery({ ...queries.document(documentId ?? ''), enabled: false })
  const { user } = useMe()
  const context: FoxPageContext = { path, documentId, noAi: documentId ? doc?.aiPolicy === 'none' : false }
  return {
    context,
    mode: user.mascot,
    state: useFoxState(),
    onOpenChat: (c: FoxPageContext) => void navigate({ to: '/chat', search: c.documentId && !c.noAi ? { documentId: c.documentId } : {} }),
    navigate,
  }
}

function useFoxTips(enabled: boolean): FoxTip[] {
  const { t, i18n } = useTranslation('shell')
  const { data } = useQuery({ ...queries.tips(), enabled })
  const text = ({ key, params }: Tip) => {
    const count = typeof params.count === 'number' ? params.count : undefined
    // A tip that this version has no text for is left out.
    return i18n.exists(`shell:tips.${key}`, { count }) ? t(`tips.${key}`, { ...params, count }) : null
  }
  return (data?.items ?? []).flatMap((tip) => {
    const s = text(tip)
    return s ? [{ key: tip.key, text: s, href: tip.href, once: tip.once }] : []
  })
}

function useDismissTip() {
  const client = useQueryClient()
  return useMutation({ mutationFn: api.tips.dismiss, onSettled: () => client.invalidateQueries({ queryKey: keys.tips() }) })
}

export function CornerFox() {
  const { navigate, ...fox } = useFox()
  const tips = useFoxTips(fox.mode === 'full')
  const small = useMediaQuery('(height < 50rem)')
  const dismiss = useDismissTip()
  return (
    <FoxHelper
      {...fox}
      size={small ? 80 : 112}
      tips={tips}
      onDismissTip={(key) => dismiss.mutate(key)}
      onFollowTip={(href) => void navigate({ href })}
    />
  )
}

/** Without room for a tip beside the fox, the first tap shows it, and the way into the chat below. */
export function BarFox({ className, active }: { className?: string; active?: boolean }) {
  const text = useMascotText()
  const { navigate, onOpenChat, ...fox } = useFox()
  const { tip, close } = useCurrentTip(useFoxTips(fox.mode === 'full'), fox.mode === 'full', 60_000)
  const dismiss = useDismissTip()
  // Stays while the sheet closes.
  const [shown, setShown] = useState<FoxTip | null>(null)
  const [open, setOpen] = useState(false)
  const leave = (then?: () => void) => {
    setOpen(false)
    if (shown) close(shown.key)
    if (shown?.once) dismiss.mutate(shown.key)
    then?.()
  }
  return (
    <>
      <FoxButton
        {...fox}
        active={active}
        hasTip={Boolean(tip)}
        className={className}
        onOpenChat={(c) => {
          if (!tip) return onOpenChat(c)
          setShown(tip)
          setOpen(true)
        }}
      />
      <Sheet open={open} onOpenChange={(on) => !on && leave()} title={text.newTip}>
        <div className="flex flex-col gap-5">
          <div className="flex items-center gap-4">
            <Fox state="tip" size={88} />
            <p className="min-w-0 flex-1 text-base font-semibold">{shown?.text}</p>
          </div>
          <div className="flex flex-col gap-2">
            {shown?.href && <Button variant="primary" size="lg" block onClick={() => leave(() => void navigate({ href: shown.href }))}>{text.openTip}</Button>}
            <Button size="lg" block icon={<MessageCircleIcon />} onClick={() => leave(() => onOpenChat(fox.context))}>{fox.context.documentId && !fox.context.noAi ? text.askDocument : text.ask}</Button>
            <Button variant="quiet" size="lg" block onClick={() => leave(() => shown && dismiss.mutate(shown.key))}>{text.dismissTip}</Button>
          </div>
        </div>
      </Sheet>
    </>
  )
}
