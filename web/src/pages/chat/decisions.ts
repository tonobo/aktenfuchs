import { useMutation, useMutationState, useQueryClient } from '@tanstack/react-query'
import { api, keys, type ChatAction } from '@/api'
import { flashFox } from '@/app/fox'
import { toastError } from '@/ui'
import { actionNow, refreshChanged, replaceActions } from './answers'

export type Decision = { ids: readonly string[]; what: 'confirm' | 'reject' | 'undo' }

const KEY = 'chat-action'

/**
 * Yes, no and undo for the actions of a chat, one at a time. What is on its way is
 * kept outside the cards: they are drawn anew when the answer above them is complete.
 */
export function useDecisions(chatId: string) {
  const client = useQueryClient()
  const mutationKey = [KEY, chatId]
  const [pending] = useMutationState({ filters: { mutationKey, status: 'pending' }, select: (m) => m.state.variables as Decision })
  const { mutate } = useMutation({
    mutationKey,
    mutationFn: async ({ ids, what }: Decision) => {
      const after: ChatAction[] = []
      for (const id of ids) {
        const { actions } = await (what === 'undo' ? api.chats.undo(chatId, id) : api.chats.action(chatId, id, what === 'confirm'))
        replaceActions(client, chatId, actions)
        after.push(...actions.filter((a) => a.id === id))
      }
      return after
    },
    onSuccess: (after, { what }) => {
      if (what === 'confirm') flashFox(after.some((a) => a.state === 'failed') ? 'confused' : 'joy')
    },
    onError: toastError,
    // A request that failed may still have changed something, and so may the ones before it.
    onSettled: (_after, _err, { what }) => {
      void client.invalidateQueries({ queryKey: keys.chat(chatId) })
      if (what !== 'reject') refreshChanged(client)
    },
  })
  return {
    pending,
    decide: (what: Decision['what'], ...wanted: string[]) => {
      // Asked directly, because the second of two quick clicks can come before the buttons are drawn anew.
      const ids = wanted.filter((id) => {
        const a = actionNow(client, chatId, id)
        return what === 'undo' ? a?.canUndo : a?.state === 'open'
      })
      if (ids.length && !client.isMutating({ mutationKey })) mutate({ ids, what })
    },
  }
}
