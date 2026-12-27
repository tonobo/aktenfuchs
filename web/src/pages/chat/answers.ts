import type { QueryClient } from '@tanstack/react-query'
import { useMemo } from 'react'
import { api, errorCode, keys, queries, type ChatAction, type ChatDetail, type ChatMessage, type ChatMode, type ChatStreamHandlers, type Citation } from '@/api'
import { flashFox, setFoxActivity } from '@/app/fox'
import { onSessionEnd } from '@/app/session'
import { createStore } from '@/lib/store'

/** An answer on its way. It lives outside React, so it goes on while the user looks at another page. */
export type Answer = {
  question: string
  /** How many stored messages came before the question. */
  before: number
  text: string
  tools: ChatMessage['toolCalls']
  citations: Citation[]
  actions: ChatAction[]
  controller: AbortController
}
/** An answer that was stopped or failed, shown until the server has stored its own version. It may know nothing of it, or only the question. */
export type Broken = { at: number; question: string; message: ChatMessage }

export const answers = createStore<ReadonlyMap<string, Answer>>(new Map())
const broken = createStore<ReadonlyMap<string, readonly Broken[]>>(new Map())

const put = (id: string, answer: Answer | null) => {
  const next = new Map(answers.get())
  if (answer) next.set(id, answer)
  else next.delete(id)
  answers.set(next)
}

// Neither the question nor the answer is for the person who signs in next.
onSessionEnd(() => {
  for (const { controller } of answers.get().values()) controller.abort()
  answers.set(new Map())
  broken.set(new Map())
})

export const useAnswer = (chatId: string | undefined) => answers.use().get(chatId ?? '')
export const useRunning = () => answers.use()
export const stopAnswer = (chatId: string) => answers.get().get(chatId)?.controller.abort()

const message = (role: ChatMessage['role'], content: string, more: Partial<ChatMessage> = {}): ChatMessage => ({
  id: `local-${role}-${Date.now()}`, role, content, citations: [], toolCalls: [], actions: [], excludedNoAi: 0, createdAt: new Date().toISOString(), ...more,
})

/** Whatever Fips can change: documents and all that is made from them. */
export function refreshChanged(client: QueryClient) {
  const touched = [
    keys.documents(), keys.search(), keys.deadlines(), keys.tags(), keys.correspondents(), keys.categories(), keys.shares(), keys.handovers(),
    keys.duplicates(), keys.stacks(), keys.tips(), keys.stats(), keys.jobs(), keys.fireflySuggestions(), keys.me(),
  ]
  for (const queryKey of touched) void client.invalidateQueries({ queryKey })
}

const has = (list: readonly ChatAction[], a: ChatAction) => list.some((x) => x.id === a.id)
/** The list with the newer state of these actions. */
const withNewer = (list: readonly ChatAction[], newer: readonly ChatAction[]) => list.map((a) => newer.find((x) => x.id === a.id) ?? a)

/** Shows the new state of actions wherever they stand: in what the server stored, below the answer that is still coming, or below one that broke off. */
export function replaceActions(client: QueryClient, chatId: string, newer: readonly ChatAction[]) {
  const inMessage = (m: ChatMessage): ChatMessage => (m.actions.some((a) => has(newer, a)) ? { ...m, actions: withNewer(m.actions, newer) } : m)
  client.setQueryData<ChatDetail>(keys.chat(chatId), (chat) => chat && { ...chat, messages: chat.messages.map(inMessage) })
  const answer = answers.get().get(chatId)
  if (answer) put(chatId, { ...answer, actions: withNewer(answer.actions, newer) })
  const lost = broken.get().get(chatId)
  if (lost) broken.set(new Map(broken.get()).set(chatId, lost.map((b) => ({ ...b, message: inMessage(b.message) }))))
}

/** An action as it is known at this moment, perhaps newer than what is drawn. */
export const actionNow = (client: QueryClient, chatId: string, id: string): ChatAction | undefined =>
  [
    ...(client.getQueryData<ChatDetail>(keys.chat(chatId))?.messages.flatMap((m) => m.actions) ?? []),
    ...(answers.get().get(chatId)?.actions ?? []),
    ...(broken.get().get(chatId)?.flatMap((b) => b.message.actions) ?? []),
  ].find((a) => a.id === id)

/** Puts broken answers behind their questions, unless the server stored an answer itself. */
export function withBroken(stored: readonly ChatMessage[], list: readonly Broken[]): ChatMessage[] {
  const out = [...stored]
  // From the back, so that the positions in front stay right.
  for (const b of [...list].sort((x, y) => y.at - x.at)) {
    const asked = out[b.at]?.role === 'user' && out[b.at]?.content === b.question
    if (!asked) out.splice(Math.min(b.at, out.length), 0, message('user', b.question, { id: `${b.message.id}-q`, createdAt: b.message.createdAt }), b.message)
    else if (out[b.at + 1]?.role !== 'assistant') {
      // Without an answer of its own the server lets the actions stand at the question. Each is shown once.
      const question = out[b.at]
      const more = b.message.actions.filter((a) => !has(question.actions, a))
      out.splice(b.at, 1, { ...question, actions: [] }, { ...b.message, actions: [...question.actions, ...more] })
    }
  }
  return out
}

/** Everything to show for a chat, without the answer that is still coming. */
export function useMessages(chat: ChatDetail | undefined): ChatMessage[] {
  const answer = useAnswer(chat?.id)
  const lost = broken.use().get(chat?.id ?? '')
  return useMemo(() => {
    const stored = chat?.messages ?? []
    const known = withBroken(answer ? stored.slice(0, answer.before) : stored, lost ?? [])
    return answer ? [...known, message('user', answer.question, { id: 'question' })] : known
    // The text of the answer changes many times a second and does not matter here.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [chat?.messages, answer?.before, answer?.question, lost])
}

/**
 * Asks and follows the answer. Never throws: what goes wrong stands in the chat.
 * With `again` the last answer is replaced, unless the question never reached the server.
 */
export async function ask(client: QueryClient, chatId: string, question: string, again = false): Promise<void> {
  if (answers.get().has(chatId)) return
  const controller = new AbortController()
  const cached = client.getQueryData<ChatDetail>(keys.chat(chatId))
  let answer: Answer = { question, before: cached?.messages.length ?? 0, text: '', tools: [], citations: [], actions: [], controller }
  // The actions may have changed in the store meanwhile, by a click on one of them.
  const update = (patch: Partial<Answer>) => put(chatId, (answer = { ...answer, actions: answers.get().get(chatId)?.actions ?? answer.actions, ...patch }))
  const fox = `chat-${chatId}`
  put(chatId, answer)
  setFoxActivity(fox, 'search')
  let ending: string | null = null
  let regenerate = false
  let done: ChatMessage | undefined
  try {
    // After a stop the server may have stored more than this side knows.
    if (cached?.messages.length || broken.get().has(chatId)) {
      const { messages } = await client.fetchQuery({ ...queries.chat(chatId), staleTime: 0 })
      const last = messages.findLastIndex((m) => m.role === 'user')
      regenerate = again && messages[last]?.content === question
      // What has been decided already belongs to the question and stays. Open proposals go with the old answer.
      const kept = regenerate ? messages.slice(last).flatMap((m) => m.actions).filter((a) => a.state !== 'open') : []
      update({ before: regenerate ? last : messages.length, actions: kept })
    }
    controller.signal.throwIfAborted()
    // What comes from here on takes the place of earlier attempts.
    broken.set(new Map(broken.get()).set(chatId, (broken.get().get(chatId) ?? []).filter((b) => b.at < answer.before)))
    const on: ChatStreamHandlers = {
      onDelta: (text) => {
        if (!answer.text) setFoxActivity(fox, 'read')
        update({ text: answer.text + text })
      },
      onTool: (tool) => update({ tools: [...answer.tools, tool] }),
      onCitations: (citations) => update({ citations }),
      onAction: (action) => {
        const actions = answers.get().get(chatId)?.actions ?? []
        update({ actions: has(actions, action) ? withNewer(actions, [action]) : [...actions, action] })
        if (action.state !== 'open') refreshChanged(client)
      },
      onDone: (m) => (done = m),
      onError: (code) => (ending = code),
    }
    await (regenerate ? api.chats.regenerate(chatId, on, controller.signal) : api.chats.send(chatId, question, on, controller.signal))
  } catch (err) {
    ending = errorCode(err)
  }
  // The session has ended meanwhile.
  if (answers.get().get(chatId)?.controller !== controller) return
  const stopped = controller.signal.aborted
  if (done) {
    const last = done
    // A reload that began before the answer was stored must not take it away again.
    await client.cancelQueries({ queryKey: keys.chat(chatId) })
    client.setQueryData<ChatDetail>(keys.chat(chatId), (chat) => chat && { ...chat, messages: [...chat.messages.slice(0, answer.before), message('user', question), last] })
  } else {
    const { text, tools, citations } = answer
    const actions = answers.get().get(chatId)?.actions ?? []
    const lost: Broken = { at: answer.before, question, message: message('assistant', text, { toolCalls: tools, citations, actions, ...(stopped ? { stopped } : { error: ending ?? 'unknown' }) }) }
    broken.set(new Map(broken.get()).set(chatId, [...(broken.get().get(chatId) ?? []).filter((b) => b.at !== lost.at), lost]))
  }
  put(chatId, null)
  setFoxActivity(fox, null)
  if (done) flashFox(done.error ? 'confused' : 'joy')
  else if (!stopped) flashFox('confused')
  // The server names a new chat after its first question.
  void client.invalidateQueries({ queryKey: keys.chats() })
  void client.invalidateQueries({ queryKey: keys.ai() })
}

/** Creates a chat and asks the first question. Resolves with the id as soon as the chat exists. */
export async function startChat(client: QueryClient, question: string, about: { tenantScope: string | null; documentId?: string; mode: ChatMode }): Promise<string> {
  const chat = await api.chats.create({ tenantScope: about.documentId ? null : about.tenantScope, documentId: about.documentId ?? null, mode: about.mode })
  client.setQueryData<ChatDetail>(keys.chat(chat.id), { ...chat, messages: [] })
  void ask(client, chat.id, question)
  return chat.id
}
