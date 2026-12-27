import { api, isAway } from '@/api'

/** Messages belong to a person, but the browser has only one subscription for all who use it. */
async function subscription(): Promise<PushSubscription | null> {
  if (!('serviceWorker' in navigator) || !('PushManager' in window)) return null
  return (await (await navigator.serviceWorker.getRegistration())?.pushManager.getSubscription()) ?? null
}

/** Whether the server sends the messages of the signed-in user to this subscription. */
export const isMine = async (sub: PushSubscription) => (await api.push.list()).items.some((s) => s.endpoint === sub.endpoint)

/** After signing in: a subscription that somebody else left behind would show their reminders. */
export async function dropForeignPush() {
  const sub = await subscription()
  if (sub && !(await isMine(sub))) await sub.unsubscribe()
}

/** Signs out, and this device gets no more messages. The server forgets it first, while the session still counts. */
export async function signOutPush(signOut: () => Promise<unknown>) {
  const sub = await subscription().catch(() => null)
  if (!sub) return void (await signOut())
  await api.push.unsubscribe(sub.toJSON()).catch((err: unknown) => {
    if (isAway(err)) throw err
  })
  try {
    await signOut()
  } catch (err) {
    void api.push.subscribe(sub.toJSON()).catch(() => undefined)
    throw err
  }
  await sub.unsubscribe().catch(() => false)
}
