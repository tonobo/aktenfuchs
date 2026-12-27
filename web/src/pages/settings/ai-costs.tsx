import { useQuery } from '@tanstack/react-query'
import { SlidersHorizontalIcon } from 'lucide-react'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api, keys, queries, type AiCosts as Costs, type AiPerson } from '@/api'
import { useMe } from '@/app/session'
import { useFormat } from '@/lib/format'
import { Badge, Banner, Button, Dialog, Field, Sheet, Switch } from '@/ui'
import { Amount, capText, parseCap, useDecimal } from './amount'
import { Estimate, Meter, Parts, useCost } from './ai'
import { Block, Choices, Loaded, Row, RowButton, Rows, useAct } from './parts'

const NEAR = 0.8
const REFRESH = [keys.ai(), keys.adminUsers(), keys.tips()]

/** Who may use AI at the cost of the installation, what it costs, and the limits. */
export function AiCosts() {
  const { t } = useTranslation('settings')
  const costs = useQuery(queries.aiCosts())
  const [rules, setRules] = useState(false)
  return (
    <Block title={t('aiCosts.title')} description={t('aiCosts.text')} action={costs.data?.enabled && <Button icon={<SlidersHorizontalIcon />} onClick={() => setRules(true)}>{t('aiCosts.limits')}</Button>}>
      <Loaded query={costs}>{(c) => (c.enabled ? <Everybody costs={c} /> : <p className="text-sm text-ink-2">{t('aiUse.off')}. {t('aiUse.offText')}</p>)}</Loaded>
      {rules && costs.data && <Rules costs={costs.data} onClose={() => setRules(false)} />}
    </Block>
  )
}

function Everybody({ costs: c }: { costs: Costs }) {
  const { t } = useTranslation('settings')
  const fmt = useFormat()
  const cost = useCost()
  const { user } = useMe()
  const { money } = fmt
  const fits = useAct(api.ai.limits, { refresh: REFRESH, done: t('saved') })
  const [editing, setEditing] = useState<string | null>(null)
  const edited = c.items.find((p) => p.userId !== null && p.userId === editing)
  const sub = (p: AiPerson) => (
    <>
      {t('aiCosts.personSub', { chat: cost(p.spent.chat), documents: cost(p.spent.documents) })}
      {p.lapsed && <span className="block">{t('aiCosts.lapsedText')}</span>}
      {p.waiting > 0 && <span className="block">{t('aiCosts.waits', { count: p.waiting })}</span>}
    </>
  )
  return (
    <>
      <Meter label={t('aiCosts.all', { month: fmt.month(c.month) })} spent={c.spent.total} cap={c.totalCap} />
      {!c.totalCapChosen && c.totalCap !== null && (
        <Banner tone="info" title={t('aiCosts.firstCap', { cap: money(c.totalCap) })} action={<Button size="sm" busy={fits.isPending} onClick={() => fits.mutate({ totalCap: c.totalCap })}>{t('aiCosts.firstCapFits')}</Button>}>
          {t('aiCosts.firstCapText')}
        </Banner>
      )}
      {c.unpriced.length > 0 && <Banner tone="warn" title={t('aiCosts.unpriced', { models: fmt.list(c.unpriced.map((u) => u.model)) })}>{t('aiCosts.unpricedText')}</Banner>}
      <Rows label={t('aiCosts.title')}>
        {c.items.map((p) =>
          p.userId === null ? (
            <Row key="nobody" title={t('aiCosts.nobody')} sub={t('aiCosts.nobodyText')} trail={<span className="num text-sm font-semibold">{cost(p.spent.total)}</span>} />
          ) : (
            <RowButton key={p.userId} title={p.userId === user.id ? t('member.you', { name: p.name }) : p.name} sub={sub(p)} trail={<Standing person={p} />} onClick={() => setEditing(p.userId)} />
          ),
        )}
      </Rows>
      <div className="max-w-[62ch] text-sm text-ink-2"><Estimate rate={c.eurPerUsd} /></div>
      {edited && <Person key={edited.userId} person={edited} userCap={c.userCap} onClose={() => setEditing(null)} />}
    </>
  )
}

function Standing({ person: p }: { person: AiPerson }) {
  const { t } = useTranslation('settings')
  const { money } = useFormat()
  const cost = useCost()
  const badge = !p.allowed ? <Badge>{t('aiCosts.blocked')}</Badge>
    : p.lapsed ? <Badge tone="warn">{t('aiCosts.lapsed')}</Badge>
    : p.cap === null ? null
      : p.spent.total >= p.cap ? <Badge tone="danger">{t('aiCosts.reached')}</Badge>
        : p.spent.total >= NEAR * p.cap && <Badge tone="warn">{t('aiCosts.near')}</Badge>
  return (
    <span className="flex shrink-0 flex-col items-end gap-1">
      <span className="num text-right text-sm"><span className="font-semibold">{cost(p.spent.total)}</span>{p.allowed && p.cap !== null && <span className="block text-ink-2 sm:ml-1 sm:inline">{t('aiCosts.ofCap', { cap: money(p.cap) })}</span>}</span>
      {badge}
    </span>
  )
}

function Rules({ costs: c, onClose }: { costs: Costs; onClose: () => void }) {
  const { t } = useTranslation('settings')
  const id = useId()
  const decimal = useDecimal()
  const [user, setUser] = useState(capText(c.userCap, decimal))
  const [total, setTotal] = useState(capText(c.totalCap, decimal))
  const [fresh, setFresh] = useState(c.newUsersAllowed)
  const [own, setOwn] = useState(c.ownAllowed)
  const [tried, setTried] = useState(false)
  const userCap = parseCap(user)
  const totalCap = parseCap(total)
  const save = useAct(api.ai.limits, { refresh: REFRESH, done: t('saved'), onDone: onClose })
  const wrong = (v: number | null | undefined) => (tried && v === undefined ? t('aiCosts.invalid') : undefined)
  const submit = () => {
    setTried(true)
    if (userCap !== undefined && totalCap !== undefined && !save.isPending) save.mutate({ userCap, totalCap, newUsersAllowed: fresh, ownAllowed: own })
  }
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()} title={t('aiCosts.limits')} description={t('aiCosts.limitsText')} footer={<Button type="submit" form={id} variant="primary" busy={save.isPending}>{t('save')}</Button>}>
      <form id={id} noValidate className="flex flex-col gap-5" onSubmit={(e) => { e.preventDefault(); submit() }}>
        <Field label={t('aiCosts.userCap')} hint={t('aiCosts.capHint')} error={wrong(userCap)}><Amount value={user} onChange={setUser} /></Field>
        <Field label={t('aiCosts.totalCap')} hint={t('aiCosts.capHint')} error={wrong(totalCap)}><Amount value={total} onChange={setTotal} /></Field>
        <Switch label={t('aiCosts.newUsers')} hint={t(c.items.some((p) => p.managed) ? 'aiCosts.newUsersManaged' : 'aiCosts.newUsersHint')} checked={fresh} onCheckedChange={setFresh} />
        <Switch label={t('aiCosts.ownAllowed')} hint={t('aiCosts.ownAllowedHint')} checked={own} onCheckedChange={setOwn} />
        <p className="text-sm text-ink-2">{t('aiCosts.overshoot')}</p>
      </form>
    </Dialog>
  )
}

function Person({ person: p, userCap, onClose }: { person: AiPerson; userCap: number | null; onClose: () => void }) {
  const { t } = useTranslation('settings')
  const { money } = useFormat()
  const decimal = useDecimal()
  const [mode, setMode] = useState(p.capMode)
  const [amount, setAmount] = useState(capText(p.ownCap, decimal))
  const [tried, setTried] = useState(false)
  const save = useAct((body: Parameters<typeof api.ai.person>[1]) => api.ai.person(p.userId ?? '', body), { refresh: REFRESH, done: t('saved') })
  const cap = parseCap(amount)
  const valid = typeof cap === 'number'
  const choose = (next: AiPerson['capMode']) => {
    setMode(next)
    setTried(false)
    // An own limit is saved with its amount.
    if (next !== 'own') save.mutate({ capMode: next })
  }
  return (
    <Sheet open onOpenChange={(open) => !open && onClose()} title={p.name} description={t('area.ai.title')}>
      <div className="flex flex-col gap-6">
        <Meter label={null} spent={p.spent.total} cap={p.cap} />
        <Parts spent={p.spent} />
        <Switch label={t('aiCosts.allowed')} hint={t(p.managed ? 'aiCosts.managed' : 'aiCosts.allowedHint')} checked={p.allowed} disabled={p.managed || save.isPending} onCheckedChange={(allowed) => save.mutate({ allowed })} />
        <Choices
          label={t('aiCosts.mode')}
          value={mode}
          onChange={choose}
          options={[
            { value: 'default', title: t('aiCosts.default'), hint: userCap === null ? t('aiCosts.defaultNone') : t('aiCosts.defaultCap', { cap: money(userCap) }) },
            { value: 'own', title: t('aiCosts.own') },
            { value: 'none', title: t('aiCosts.none') },
          ]}
        />
        {mode === 'own' && (
          <form noValidate className="flex flex-col gap-3" onSubmit={(e) => { e.preventDefault(); setTried(true); if (valid && !save.isPending) save.mutate({ capMode: 'own', cap }) }}>
            <Field label={t('aiCosts.ownLabel')} hint={t('aiCosts.ownHint')} error={tried && !valid ? t('aiCosts.invalid') : undefined}><Amount value={amount} onChange={setAmount} /></Field>
            <Button type="submit" variant="primary" className="self-start" busy={save.isPending && save.variables.capMode === 'own'}>{t('save')}</Button>
          </form>
        )}
      </div>
    </Sheet>
  )
}
