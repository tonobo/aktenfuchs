import type * as T from '../src/api/types'
import { newId } from './seed.ts'

type Mail = Omit<T.ListedMail, 'choice' | 'reason' | 'ordered'> & { sign: T.ListedMail['choice']; decision: 'take' | 'leave' | null; batch: string | null }

const FROM: [name: string, address: string, sign: Mail['sign'], verdict: T.MailVerdict | null, subjects: string[], file: string | null][] = [
  ['Stadtwerke Falkenbrück', 'service@stadtwerke.example.org', 'take', null, ['Ihre Rechnung für November', 'Ihre Rechnung für Oktober', 'Ihre Rechnung für September', 'Preisanpassung zum Vertrag'], 'Rechnung.pdf'],
  ['Hausverwaltung Lindner', 'buero@lindner.example.org', 'take', null, ['Nachtrag zum Mietvertrag', 'Nebenkostenabrechnung 2025'], 'Nachtrag.pdf'],
  ['Buchladen am Markt', 'laden@buch.example.org', 'unsure', 'bill', ['Deine Bestellung ist bezahlt', 'Quittung für deine Bestellung'], null],
  ['Fahrradwelt', 'news@fahrrad.example.org', 'unsure', 'nothing', ['Winterschlussverkauf: Kauf auf Rechnung', 'Neue Helme eingetroffen'], null],
  ['Oma Hilde', 'hilde@example.org', 'leave', null, ['Fotos vom Sonntag', 'Rezept für Apfelkuchen'], null],
]

const company = (sender: string) => sender

/** The list of one mailbox, with the same rules as the server. */
export function mailList() {
  const rules = new Map<string, T.MailRule>()
  const mails: (Mail & { from: string })[] = FROM.flatMap(([senderName, sender, sign, verdict, subjects, file], i) =>
    subjects.map((subject, j) => ({ key: newId(), from: sender, sender, senderName, subject, sentAt: new Date(Date.UTC(2025, 11, 20 - i * 3 - j, 9)).toISOString(), files: file ? [file] : [], sign, verdict, decision: null, batch: null, takenAt: null, problem: null })))
  const batches: T.MailChoices['batches'] = []
  let judging = false
  let sifting = false
  let since: string | null = null

  const shown = ({ sign, decision, batch, from: _f, ...m }: (typeof mails)[number]): T.ListedMail => {
    const rule = rules.get(m.sender)
    const verdict = judging ? m.verdict : null
    const [choice, reason]: [T.ListedMail['choice'], T.ListedMail['reason']] = decision ? [decision, 'you'] : rule ? [rule === 'always' ? 'take' : 'leave', 'sender'] : sign !== 'unsure' ? [sign, 'sign'] : verdict ? [verdict === 'unsure' ? 'unsure' : verdict === 'nothing' ? 'leave' : 'take', 'model'] : ['unsure', 'open']
    return { ...m, verdict, choice, reason, ordered: batch !== null }
  }
  const all = () => mails.map(shown)
  const filter = (q: URLSearchParams) => {
    const choice = q.get('choice') ?? ''
    const words = (q.get('q') ?? '').toLowerCase().split(' ').filter(Boolean)
    return all().filter((m) => (choice === '' || (choice === 'taken' ? m.takenAt : !m.takenAt && m.choice === choice)) && (!q.get('sender') || m.sender === q.get('sender')) && words.every((w) => `${m.sender} ${m.senderName} ${m.subject} ${m.files.join(' ')}`.toLowerCase().includes(w)))
  }
  const count = (list: T.ListedMail[], choice: T.ListedMail['choice']) => list.filter((m) => m.choice === choice && !m.takenAt).length
  return {
    choices(noAi: boolean): T.MailChoices {
      const list = all()
      return { mine: true, total: list.length, take: count(list, 'take'), unsure: count(list, 'unsure'), leave: count(list, 'leave'), waiting: 0, taken: list.filter((m) => m.takenAt).length, failed: 0, senders: new Set(list.filter((m) => m.choice === 'take' && !m.takenAt).map((m) => company(m.sender))).size, listedTo: list[list.length - 1]?.sentAt ?? null, listed: true, since, open: list.filter((m) => m.reason === 'open').length, judging, sifting, unsifted: sifting ? 0 : new Set(list.filter((x) => x.choice === 'leave' && x.reason === 'sign').map((x) => x.sender)).size, noAi, waits: null, unsearched: 0, batches }
    },
    mails: (q: URLSearchParams): T.List<T.ListedMail> => ({ items: filter(q), nextCursor: null, total: filter(q).length }),
    senders(q: URLSearchParams): T.List<T.ListedSender> {
      const fit = filter(q)
      const items = [...new Set(fit.map((m) => company(m.sender)))].map((sender) => {
        const of = all().filter((m) => company(m.sender) === sender)
        const names = new Set(of.map((m) => m.senderName))
        return { sender, senderName: names.size === 1 ? [...names][0] : '', address: of[0]?.sender ?? '', addresses: new Set(of.map((m) => m.sender)).size, rule: rules.get(sender) ?? null, take: count(of, 'take'), unsure: count(of, 'unsure'), leave: count(of, 'leave'), taken: of.filter((m) => m.takenAt).length, latest: of[0]?.sentAt ?? '', subjects: fit.filter((m) => company(m.sender) === sender).slice(0, 3).map((m) => m.subject) }
      })
      return { items, nextCursor: null, total: items.length }
    },
    look(key: string | null): T.MailLook {
      const m = mails.find((x) => x.key === key)
      return { from: m?.from ?? '', to: 'mara@example.org', text: 'Guten Tag,\n\nanbei finden Sie die Unterlagen.', files: (m?.files ?? []).map((name) => ({ name, size: 40_000, show: 'pdf' })) }
    },
    decide: (b: { keys: string[]; decision: Mail['decision'] }) => mails.filter((m) => b.keys.includes(m.key)).forEach((m) => { m.decision = b.decision }),
    rule(b: { sender: string; action: T.MailRule | null }) {
      const before = count(all().filter((m) => m.sender === b.sender || company(m.sender) === b.sender), 'take')
      if (b.action) rules.set(b.sender, b.action)
      else rules.delete(b.sender)
      const after = count(all().filter((m) => m.sender === b.sender || company(m.sender) === b.sender), 'take')
      return { more: Math.max(0, after - before), fewer: Math.max(0, before - after) }
    },
    judge: (on: boolean, senders = false) => { judging = on; sifting = on && (sifting || senders) },
    take(latest = Infinity) {
      since ??= new Date().toISOString()
      const fit = new Set(all().filter((m) => m.choice === 'take' && !m.takenAt).sort((a, b) => b.sentAt.localeCompare(a.sentAt)).slice(0, latest).map((m) => m.key))
      const batch = newId()
      for (const m of mails) if (fit.has(m.key)) Object.assign(m, { batch, takenAt: new Date().toISOString() })
      if (fit.size) batches.unshift({ id: batch, mails: fit.size, last: new Date().toISOString() })
      return { batch, mails: fit.size }
    },
    undo(batch: string) {
      const back = mails.filter((m) => m.batch === batch)
      for (const m of back) Object.assign(m, { batch: null, takenAt: null })
      batches.splice(0, batches.length, ...batches.filter((b) => b.id !== batch))
      return { documents: back.length }
    },
  }
}
