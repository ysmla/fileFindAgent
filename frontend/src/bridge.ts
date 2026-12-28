import { Call } from '@wailsio/runtime'
import { ref, shallowRef } from 'vue'

export type Page = 'chat' | 'overview' | 'wechat' | 'files' | 'model' | 'activity' | 'settings'
export type Root = { path: string, send: boolean }
type Volume = {
  drive: string, state: string, files: number, errors: number, pending: number, skipped: number,
  gapCount: number, gaps: {path: string, reason: string}[],
  canSupplement: boolean, supplemented: number,
}
type Wechat = {
  connection: string, bound: boolean, ownerHint?: string, maxMiB: number, waiting: number, stage: string,
  name: string, bytes: number, size: number, last: string, lastFile?: string, qr: string, scanning: boolean,
  needPIN: boolean, error: string,
}
type Preferences = {
  theme: 'system' | 'light' | 'dark', autoStart: boolean, startHidden: boolean,
  notifications: boolean, maxMiB: number,
}
type Model = { baseURL: string, name: string, hasKey: boolean, allowPreview: boolean }
type Step = { title: string, tool: string, args: string, result: string, elapsedMs?: number }
type Found = { id: string, name: string, path: string, size: number, modifiedAt: string }
type Chat = { role: 'user' | 'assistant', text: string, steps: Step[], files: Found[] }
export type State = {
  adminIndex: {drive: string, busy: boolean, message: string, failed: boolean},
  onboarded: boolean, paused: boolean, preferences: Preferences,
  model: Model, roots: Root[], deny: string[], volumes: Volume[],
  wechat: Wechat, activity: {time: string, text: string}[], chat: Chat[], chatRevision?: number, busy: boolean,
}
type Method = 'ask' | 'stop' | 'newChat' | 'open' | 'reveal' | 'copy' | 'saveRoots' | 'rebuild'
  | 'saveModel' | 'clearModel' | 'testModel' | 'savePreferences' | 'finishSetup'
  | 'togglePause' | 'login' | 'cancelLogin' | 'pin' | 'logout' | 'clearActivity' | 'pickFolder' | 'adminIndex'

export const page = ref<Page>('chat')
export const state = shallowRef<State>()
export const pending = ref<Method>()
export const disconnected = ref('')
export const notice = ref({ text: '', error: false })
export const connections: Record<string,string> = {
  unbound: '未绑定', connecting: '正在连接', online: '已连接', reconnecting: '正在重连',
  expired: '绑定已失效', error: '连接异常', stopped: '已停止', paused: '已暂停',
}
export const stages: Record<string,string> = {
  idle: '等待请求', working: '查找文件', uploading: '上传中', submitting: '正在提交附件', reporting: '正在回复',
}
export const indexing: Record<string,string> = {
  ready: '已就绪', building: '正在索引', partial: '可检索', offline: '已离线', catching_up: '正在同步',
  unavailable: '目录不可用',
}

export function bytes(n: number) {
  if (n < 1024) return n + ' B'
  if (n < 1048576) return (n / 1024).toFixed(1) + ' KiB'
  if (n < 1073741824) return (n / 1048576).toFixed(1) + ' MiB'
  return (n / 1073741824).toFixed(1) + ' GiB'
}

let noticeTimer: number
export function notify(text: string, error = false) {
  clearTimeout(noticeTimer)
  notice.value = { text, error }
  noticeTimer = window.setTimeout(() => notice.value.text = '', error ? 7500 : 3200)
}

async function call(method: Method | 'state', payload: unknown = {}) {
  const result = await Call.ByName('filefindagent/internal/app.Bridge.Dispatch', method, JSON.stringify(payload))
  return result ? JSON.parse(result) : null
}

// Ignore snapshots that predate a newer command or poll.
let seq = 0
export async function refresh() {
  const id = ++seq
  try {
    const current = state.value
    const data: State = await call('state', {chatRevision: current?.chatRevision})
    if (seq !== id) return
    if (current && data.chatRevision && data.chatRevision===current.chatRevision) data.chat=current.chat
    for (const key of ['roots', 'deny', 'volumes', 'activity', 'chat'] as const) data[key] ??= []
    for (const turn of data.chat) {
      turn.steps ??= []
      turn.files ??= []
    }
    if (!state.value && !data.onboarded) {
      page.value = !data.roots.length ? 'files' : !data.model.name ? 'model' : 'wechat'
    }
    state.value = data
    disconnected.value = ''
  } catch (e) {
    if (seq === id) disconnected.value = e instanceof Error ? e.message : '无法连接桌面服务'
  }
}

export async function perform(method: Method, payload?: unknown, success?: string) {
  if (pending.value || disconnected.value) return false
  pending.value = method
  seq++
  try {
    const result = await call(method, payload)
    if (method === 'pickFolder') return result as string
    await refresh()
    if (success) notify(success)
    return true
  } catch (e) {
    notify(e instanceof Error ? e.message : '操作失败，请稍后重试。', true)
    return false
  } finally {
    pending.value = undefined
  }
}

export const dialog = ref<{ title: string, detail: string, action: string, done: (ok: boolean) => void }>()
export function confirmAction(title: string, detail: string, action: string): Promise<boolean> {
  return new Promise(done => dialog.value = { title, detail, action, done })
}
export function choose(ok: boolean) {
  dialog.value?.done(ok)
  dialog.value = undefined
}
