<script setup>
import { computed, nextTick, onMounted, onUnmounted, reactive, ref, shallowRef, watch } from 'vue'
import { marked } from 'marked'
import DOMPurify from 'dompurify'
import {
  Archive, ArrowUp, Check, ChevronDown, CircleAlert, Command, Folder,
  Gauge, LoaderCircle, Menu, MessageSquare, PanelLeftClose, Paperclip, Plus, RefreshCw, Search, Shield, Square,
  Terminal, X,
} from '@lucide/vue'

const rpc = async (method, params = {}) => {
  let response
  try {
    response = await fetch('/api/rpc', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ method, params }),
    })
  } catch {
    throw new Error('Нет связи с локальным сервером Codex Web. Повторите действие через несколько секунд.')
  }
  if (!response.ok) {
    const body = await response.text()
    let data
    try { data = JSON.parse(body) } catch { /* Older app-server errors are plain text. */ }
    const error = new Error(data?.message || body.trim())
    error.code = data?.code
    throw error
  }
  return response.json()
}
const render = value => DOMPurify.sanitize(marked.parse(value || '', { breaks: true }))
const itemText = item => item.text ?? item.content?.map(part => part.text || '').join('') ?? ''
const threadTitle = thread => (thread.name || thread.preview || 'Новый чат').split('\n')[0]
const projectName = path => path?.split('/').filter(Boolean).pop() || 'Без проекта'
const timeLabel = seconds => seconds ? new Intl.DateTimeFormat('ru', { day: 'numeric', month: 'short' }).format(new Date(seconds * 1000)) : ''
const readStoredMap = key => {
  try {
    const value = JSON.parse(localStorage.getItem(key) || '{}')
    return value && typeof value === 'object' && !Array.isArray(value) ? value : {}
  } catch { return {} }
}
const drafts = readStoredMap('codex-web-drafts')
const pendingSettings = readStoredMap('codex-web-pending-settings')
const savedPermissions = readStoredMap('codex-web-permissions')
const attachmentDrafts = new Map()
const permissionModes = {
  full: { approvalPolicy: 'never', sandbox: 'danger-full-access', sandboxPolicy: { type: 'dangerFullAccess' } },
  workspace: { approvalPolicy: 'on-request', sandbox: 'workspace-write', sandboxPolicy: { type: 'workspaceWrite' } },
  readOnly: { approvalPolicy: 'on-request', sandbox: 'read-only', sandboxPolicy: { type: 'readOnly' } },
}
let newChatPermission = 'full'

const threads = ref([])
const selected = ref('')
const detail = shallowRef(null)
const models = ref([])
const prompt = ref(typeof drafts.new === 'string' ? drafts.new : '')
const cwd = ref(localStorage.getItem('codex-web-cwd') || '')
const model = ref(localStorage.getItem('codex-web-model') || '')
const effort = ref(localStorage.getItem('codex-web-effort') || '')
const permission = ref('full')
const attachments = ref([])
const status = ref('Подключение')
const error = ref('')
const busy = ref(false)
const sending = ref(false)
const currentTurn = ref('')
const approvals = ref([])
const live = ref([])
const archivedThread = ref('')
const writerConflict = ref(false)
const query = ref('')
const sidebar = ref(!matchMedia('(max-width: 760px)').matches)
const conversation = ref(null)
const followsBottom = ref(true)
const visibleMessageCount = ref(80)
const composer = ref(null)
const composerHeight = ref(Math.max(54, Math.min(640, Number(localStorage.getItem('codex-web-composer-height')) || 54)))
const fileInput = ref(null)
let events
let errorTimer
let archiveTimer
let resizeStart
const ownedThreads = new Set()
const activeTurns = new Map()
const progressByThread = reactive(new Map())
const expandedActivityGroups = reactive(new Set())
const expandedActivities = reactive(new Set())
const rateLimits = ref(null)
const rateLimitsError = ref(false)
const now = ref(Date.now())
let clockTimer
let rateLimitsTimer
let rateLimitsRefreshTimer
let rateLimitsRequest

const active = computed(() => threads.value.find(thread => thread.id === selected.value) || detail.value)
const currentModel = computed(() => models.value.find(entry => entry.id === (model.value || active.value?.model)) || models.value.find(entry => entry.isDefault))
const supportedEfforts = computed(() => currentModel.value?.supportedReasoningEfforts?.map(entry => entry.reasoningEffort) || [])
const imageSupported = computed(() => !currentModel.value?.inputModalities || currentModel.value.inputModalities.includes('image'))
const canSend = computed(() => !!prompt.value.trim() || attachments.value.length > 0)
const workingProgress = computed(() => progressByThread.get(selected.value || 'new'))
const workingSeconds = computed(() => Math.max(0, Math.floor((now.value - (workingProgress.value?.startedAt || now.value)) / 1000)))
const quietSeconds = computed(() => Math.max(0, Math.floor((now.value - (workingProgress.value?.lastEventAt || now.value)) / 1000)))
const weeklyLimits = computed(() => {
  const buckets = rateLimits.value?.rateLimitsByLimitId
  const entries = buckets && Object.keys(buckets).length
    ? Object.entries(buckets)
    : [['codex', rateLimits.value?.rateLimits]]
  return entries.flatMap(([id, snapshot]) => [snapshot?.primary, snapshot?.secondary]
    .map((window, index) => ({ window, index }))
    .filter(({ window }) => window?.windowDurationMins === 7 * 24 * 60 && Number.isFinite(window.usedPercent))
    .map(({ window, index }) => ({
      id: `${id}-${index}`,
      name: snapshot?.limitName || (id === 'codex' ? 'Codex' : id),
      remaining: Math.max(0, Math.min(100, 100 - window.usedPercent)),
      resetsAt: window.resetsAt,
    })))
})
const resetLabel = seconds => Number.isFinite(seconds)
  ? new Intl.DateTimeFormat('ru', { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' }).format(new Date(seconds * 1000))
  : ''
async function refreshRateLimits() {
  if (rateLimitsRequest) return rateLimitsRequest
  rateLimitsRequest = rpc('account/rateLimits/read')
    .then(snapshot => { rateLimits.value = snapshot; rateLimitsError.value = false })
    .catch(() => { rateLimits.value = null; rateLimitsError.value = true })
    .finally(() => { rateLimitsRequest = null })
  return rateLimitsRequest
}
function scheduleRateLimitsRefresh() {
  clearTimeout(rateLimitsRefreshTimer)
  rateLimitsRefreshTimer = setTimeout(refreshRateLimits, 300)
}
const durationLabel = seconds => {
  const hours = Math.floor(seconds / 3600)
  const minutes = Math.floor(seconds / 60) % 60
  const rest = String(seconds % 60).padStart(2, '0')
  return hours ? `${hours}:${String(minutes).padStart(2, '0')}:${rest}` : `${minutes}:${rest}`
}
const effortLabels = { low: 'Низкий', medium: 'Средний', high: 'Высокий', xhigh: 'Очень высокий', max: 'Максимальный', ultra: 'Ультра' }
watch(prompt, value => {
  const key = selected.value || 'new'
  if (value) drafts[key] = value
  else delete drafts[key]
  localStorage.setItem('codex-web-drafts', JSON.stringify(drafts))
}, { flush: 'sync' })
watch(selected, id => {
  if (id) sessionStorage.setItem('codex-web-selected-thread', id)
  else sessionStorage.removeItem('codex-web-selected-thread')
}, { flush: 'sync' })
watch(currentModel, () => {
  if (currentModel.value && effort.value && !supportedEfforts.value.includes(effort.value)) {
    effort.value = ''
    saveEffort()
  }
})
const savedItems = computed(() => (detail.value?.turns || []).flatMap(turn => turn.items || []))
const shown = computed(() => {
  const saved = savedItems.value
  const savedIds = new Set(saved.map(item => item.id))
  return [...saved, ...live.value.filter(item => !savedIds.has(item.id))]
})
const timeline = computed(() => {
  const result = []
  for (const item of shown.value) {
    if (item.type === 'reasoning' && !item.summary?.length) continue
    if (item.type === 'userMessage' || item.type === 'agentMessage') {
      result.push(item)
      continue
    }
    let group = result[result.length - 1]
    if (group?.type !== 'activityGroup') {
      group = { id: `group-${item.id}`, type: 'activityGroup', entries: [] }
      result.push(group)
    }
    group.entries.push(item)
  }
  return result
})
const hiddenMessageCount = computed(() => Math.max(0, timeline.value.length - visibleMessageCount.value))
const visibleTimeline = computed(() => timeline.value.slice(-visibleMessageCount.value))
async function showEarlierMessages() {
  const element = conversation.value
  const oldHeight = element?.scrollHeight || 0
  const oldTop = element?.scrollTop || 0
  visibleMessageCount.value += 80
  await nextTick()
  if (element) element.scrollTop = oldTop + element.scrollHeight - oldHeight
}
const groups = computed(() => {
  const result = []
  const byPath = new Map()
  for (const thread of threads.value) {
    if (!`${threadTitle(thread)} ${thread.cwd || ''}`.toLocaleLowerCase('ru').includes(query.value.toLocaleLowerCase('ru'))) continue
    const path = thread.cwd || ''
    if (!byPath.has(path)) {
      const group = { path, name: projectName(path), threads: [] }
      byPath.set(path, group)
      result.push(group)
    }
    byPath.get(path).threads.push(thread)
  }
  return result
})

const onConversationScroll = () => {
  const element = conversation.value
  if (element) followsBottom.value = element.scrollHeight - element.scrollTop - element.clientHeight <= 8
}
const scrollDown = (force = false) => {
  if (!force && !followsBottom.value) return
  if (force) followsBottom.value = true
  nextTick(() => {
    if (conversation.value && followsBottom.value) conversation.value.scrollTop = conversation.value.scrollHeight
  })
}
function startComposerResize(event) {
  if (event.pointerType === 'mouse' && event.button !== 0) return
  resizeStart = { y: event.clientY, height: composerHeight.value }
  event.currentTarget.setPointerCapture(event.pointerId)
  event.preventDefault()
}
function moveComposerResize(event) {
  if (!resizeStart) return
  const maxHeight = Math.max(54, Math.min(640, window.innerHeight * 0.6))
  composerHeight.value = Math.max(54, Math.min(maxHeight, resizeStart.height + resizeStart.y - event.clientY))
}
function adjustComposerHeight(delta) {
  const maxHeight = Math.max(54, Math.min(640, window.innerHeight * 0.6))
  composerHeight.value = Math.max(54, Math.min(maxHeight, composerHeight.value + delta))
  localStorage.setItem('codex-web-composer-height', String(Math.round(composerHeight.value)))
}
function endComposerResize() {
  if (!resizeStart) return
  resizeStart = null
  localStorage.setItem('codex-web-composer-height', String(Math.round(composerHeight.value)))
}
const showError = cause => {
  error.value = `Не удалось выполнить действие. ${String(cause.message || cause)}`
  clearTimeout(errorTimer)
  errorTimer = setTimeout(() => { error.value = '' }, 10000)
}
function beginWork(threadId, startedAt) {
  const previous = progressByThread.get(threadId)
  progressByThread.set(threadId, {
    startedAt: startedAt ? startedAt * 1000 : previous?.startedAt || Date.now(),
    lastEventAt: Date.now(),
  })
}
function noteWorkEvent(threadId) {
  const progress = progressByThread.get(threadId)
  if (progress && Date.now() - progress.lastEventAt >= 1000) progressByThread.set(threadId, { ...progress, lastEventAt: Date.now() })
}
function syncThreadActivity(thread) {
  const turn = thread?.turns?.at(-1)
  if (turn?.status === 'inProgress') {
    activeTurns.set(thread.id, turn.id)
    beginWork(thread.id, turn.startedAt)
    currentTurn.value = turn.id
    busy.value = true
  } else if (turn?.id && activeTurns.get(thread.id) === turn.id) {
    activeTurns.delete(thread.id)
    progressByThread.delete(thread.id)
    currentTurn.value = ''
    busy.value = false
  }
}
async function refresh() {
  try { threads.value = (await rpc('thread/list', { limit: 100 })).data || [] }
  catch (cause) { showError(cause) }
}
async function openThread(id) {
  const summary = threads.value.find(thread => thread.id === id)
  switchComposer(id, summary)
  visibleMessageCount.value = 80
  expandedActivityGroups.clear()
  expandedActivities.clear()
  detail.value = summary ? { ...summary, turns: [] } : null
  live.value = []
  approvals.value = []
  writerConflict.value = false
  if (matchMedia('(max-width: 760px)').matches) sidebar.value = false
  try {
    const thread = (await rpc('thread/read', { threadId: id, includeTurns: true })).thread
    if (selected.value !== id) return
    detail.value = thread
    cwd.value = detail.value?.cwd || cwd.value
    loadSettings(thread)
    syncThreadActivity(thread)
    scrollDown(true)
  } catch (cause) { if (selected.value === id) showError(cause) }
  finally { if (selected.value === id) connectEvents(id) }
}
function newChat() {
  switchComposer('', null)
  visibleMessageCount.value = 80
  expandedActivityGroups.clear()
  expandedActivities.clear()
  detail.value = null
  live.value = []
  approvals.value = []
  busy.value = false
  currentTurn.value = ''
  if (events?.readyState === EventSource.OPEN) status.value = 'Подключено'
  writerConflict.value = false
  if (matchMedia('(max-width: 760px)').matches) sidebar.value = false
  nextTick(() => composer.value?.focus())
}
function loadSettings(thread) {
  const saved = selected.value ? pendingSettings[selected.value] : null
  model.value = saved && Object.hasOwn(saved, 'model') ? saved.model : selected.value ? thread?.model || '' : localStorage.getItem('codex-web-model') || ''
  effort.value = saved && Object.hasOwn(saved, 'effort') ? saved.effort : selected.value ? thread?.reasoningEffort || '' : localStorage.getItem('codex-web-effort') || ''
  const mode = selected.value ? savedPermissions[selected.value] : newChatPermission
  permission.value = Object.hasOwn(permissionModes, mode) ? mode : ''
}
function switchComposer(id, thread) {
  attachmentDrafts.set(selected.value || 'new', attachments.value)
  selected.value = id
  prompt.value = typeof drafts[id || 'new'] === 'string' ? drafts[id || 'new'] : ''
  attachments.value = attachmentDrafts.get(id || 'new') || []
  currentTurn.value = activeTurns.get(id) || ''
  busy.value = !!currentTurn.value
  loadSettings(thread)
}
function clearAttachments() {
  for (const attachment of attachments.value) URL.revokeObjectURL(attachment.preview)
  attachments.value = []
  attachmentDrafts.delete(selected.value || 'new')
}
function removeAttachment(id) {
  const attachment = attachments.value.find(item => item.id === id)
  if (attachment) URL.revokeObjectURL(attachment.preview)
  attachments.value = attachments.value.filter(item => item.id !== id)
}
function onFiles(event) {
  for (const file of event.target.files || []) {
    if (attachments.value.length >= 5) { showError(new Error('Можно прикрепить не более пяти изображений.')); break }
    if (!['image/png', 'image/jpeg', 'image/webp'].includes(file.type)) { showError(new Error('Поддерживаются PNG, JPEG и WebP.')); continue }
    if (file.size > 20 * 1024 * 1024) { showError(new Error('Изображение слишком большое (максимум 20 МБ).')); continue }
    attachments.value.push({ id: crypto.randomUUID(), file, name: file.name, preview: URL.createObjectURL(file), path: '' })
  }
  event.target.value = ''
}
async function uploadAttachment(attachment) {
  if (attachment.path) return attachment.path
  const body = new FormData()
  body.append('image', attachment.file)
  let response
  try { response = await fetch('/api/upload', { method: 'POST', body }) }
  catch { throw new Error('Нет связи с локальным сервером Codex Web. Повторите действие через несколько секунд.') }
  if (!response.ok) throw new Error((await response.text()).trim())
  attachment.path = (await response.json()).path
  return attachment.path
}
async function send() {
  const value = prompt.value.trim()
  if ((!value && !attachments.value.length) || sending.value || (busy.value && !currentTurn.value)) return
  if (attachments.value.length && !imageSupported.value) { showError(new Error('Выбранная модель не поддерживает изображения.')); return }
  const pending = [...attachments.value]
  const chosenCwd = cwd.value
  const chosenModel = model.value
  const chosenEffort = effort.value
  const chosenPermission = permission.value
  const activeTurnId = currentTurn.value
  let id = selected.value
  let targetKey = id || 'new'
  sending.value = true
  if (!activeTurnId) { busy.value = true; beginWork(targetKey) }
  writerConflict.value = false
  prompt.value = ''
  let localId = ''
  try {
    if (!id) {
      const result = await rpc('thread/start', {
        cwd: chosenCwd || undefined,
        model: chosenModel || undefined,
        approvalPolicy: permissionModes[chosenPermission].approvalPolicy,
        sandbox: permissionModes[chosenPermission].sandbox,
      })
      id = result.thread.id
      savedPermissions[id] = chosenPermission
      localStorage.setItem('codex-web-permissions', JSON.stringify(savedPermissions))
      newChatPermission = 'full'
      targetKey = id
      attachmentDrafts.delete('new')
      if (progressByThread.has('new')) { progressByThread.set(id, progressByThread.get('new')); progressByThread.delete('new') }
      if (!selected.value) {
        selected.value = id
        detail.value = { ...result.thread, turns: [] }
        connectEvents(id)
      }
      ownedThreads.add(id)
      refresh()
    } else if (!ownedThreads.has(id)) {
      await rpc('thread/resume', { threadId: id })
      ownedThreads.add(id)
    }
    const paths = []
    for (const attachment of pending) paths.push(await uploadAttachment(attachment))
    const pathsText = paths.length ? `Изображения:\n${paths.map(path => `- ${path}`).join('\n')}` : ''
    const messageText = [value, pathsText].filter(Boolean).join('\n\n')
    localId = `local-${Date.now()}`
    if (selected.value === id) live.value.push({ id: localId, type: 'userMessage', text: messageText })
    const input = [{ type: 'text', text: messageText }, ...paths.map(path => ({ type: 'localImage', path }))]
    if (activeTurnId && activeTurns.get(id) === activeTurnId) {
      await rpc('turn/steer', { threadId: id, expectedTurnId: activeTurnId, input })
      noteWorkEvent(id)
    } else {
      const result = await rpc('turn/start', {
        threadId: id,
        input,
        model: chosenModel || undefined,
        effort: chosenEffort || undefined,
        approvalPolicy: permissionModes[chosenPermission]?.approvalPolicy,
        sandboxPolicy: permissionModes[chosenPermission]?.sandboxPolicy,
      })
      delete pendingSettings[id]
      localStorage.setItem('codex-web-pending-settings', JSON.stringify(pendingSettings))
      if (result.turn?.id) activeTurns.set(id, result.turn.id)
      beginWork(id, result.turn?.startedAt)
      if (selected.value === id) {
        currentTurn.value = result.turn?.id || ''
        busy.value = true
        status.value = 'Codex работает'
      }
    }
    if (selected.value === id) { clearAttachments(); scrollDown(true) }
    else {
      for (const attachment of pending) URL.revokeObjectURL(attachment.preview)
      attachmentDrafts.delete(targetKey)
    }
  } catch (cause) {
    if (!activeTurnId && selected.value === id) busy.value = false
    if (!activeTurnId && !activeTurns.has(id)) progressByThread.delete(targetKey)
    const restored = [value, selected.value === targetKey ? prompt.value.trim() : drafts[targetKey] || ''].filter(Boolean).join('\n\n')
    if (selected.value === targetKey || (!id && !selected.value)) prompt.value = restored
    else { drafts[targetKey] = restored; localStorage.setItem('codex-web-drafts', JSON.stringify(drafts)) }
    if (localId) live.value = live.value.filter(item => item.id !== localId)
    if (cause.code === 'thread_in_use' && selected.value === id) writerConflict.value = true
    else showError(cause)
  } finally {
    sending.value = false
  }
}
async function forkAndSend() {
  if (!selected.value || !canSend.value || busy.value) return
  busy.value = true
  try {
    const sourceId = selected.value
    const draft = prompt.value
    const images = attachments.value
    const selectedModel = model.value
    const selectedEffort = effort.value
    const result = await rpc('thread/fork', { threadId: selected.value })
    const id = result.thread.id
    ownedThreads.add(id)
    switchComposer(id, result.thread)
    prompt.value = draft
    attachments.value = images
    model.value = selectedModel
    effort.value = selectedEffort
    saveModel()
    saveEffort()
    delete drafts[sourceId]
    attachmentDrafts.delete(sourceId)
    localStorage.setItem('codex-web-drafts', JSON.stringify(drafts))
    detail.value = (await rpc('thread/read', { threadId: id, includeTurns: true })).thread
    live.value = []
    writerConflict.value = false
    await refresh()
  } catch (cause) {
    showError(cause)
    return
  } finally {
    busy.value = false
  }
  await send()
}
async function stop() {
  if (!currentTurn.value) return
  try { await rpc('turn/interrupt', { threadId: selected.value, turnId: currentTurn.value }) }
  catch (cause) { showError(cause) }
}
async function archive() {
  if (!selected.value) return
  try {
    const id = selected.value
    await rpc('thread/archive', { threadId: id })
    ownedThreads.delete(id)
    newChat()
    archivedThread.value = id
    clearTimeout(archiveTimer)
    archiveTimer = setTimeout(() => { archivedThread.value = '' }, 8000)
    refresh()
  } catch (cause) { showError(cause) }
}
async function restore() {
  if (!archivedThread.value) return
  try {
    const id = archivedThread.value
    await rpc('thread/unarchive', { threadId: id })
    archivedThread.value = ''
    clearTimeout(archiveTimer)
    await refresh()
    await openThread(id)
  } catch (cause) { showError(cause) }
}
async function decide(request, decision) {
  try {
    const response = await fetch('/api/respond', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ id: request.id, decision }),
    })
    if (!response.ok) throw new Error((await response.text()).trim())
    approvals.value = approvals.value.filter(item => item.id !== request.id)
  } catch (cause) { showError(cause) }
}
function replaceLocalUserMessage() {
  const index = live.value.findIndex(item => item.type === 'userMessage' && item.id?.startsWith('local-'))
  if (index >= 0) live.value.splice(index, 1)
}
function onEvent(event) {
  let message
  try { message = JSON.parse(event.data) } catch { return }
  const params = message.params || {}
  if (message.method === 'account/rateLimits/updated' || message.method === 'account/updated') scheduleRateLimitsRefresh()
  if (message.method === 'bridge/disconnected') { status.value = 'Нет связи с Codex'; busy.value = false; currentTurn.value = ''; activeTurns.clear(); progressByThread.clear(); ownedThreads.clear(); return }
  if (message.method === 'turn/started' && params.threadId && params.turn?.id) { activeTurns.set(params.threadId, params.turn.id); beginWork(params.threadId, params.turn.startedAt) }
  if (message.method === 'turn/completed' && params.threadId) { activeTurns.delete(params.threadId); progressByThread.delete(params.threadId) }
  else if (message.method.startsWith('item/') && params.threadId) noteWorkEvent(params.threadId)
  if (params.threadId && params.threadId !== selected.value) return
  if (message.id !== undefined && message.method) { approvals.value.push(message); return }
  if (message.method === 'item/agentMessage/delta') {
    let item = live.value.find(entry => entry.id === params.itemId)
    if (!item) { item = { id: params.itemId, type: 'agentMessage', text: '' }; live.value.push(item) }
    item.text += params.delta || ''
    scrollDown()
  } else if (message.method === 'item/started' && params.item) {
    if (params.item.type === 'userMessage' && !live.value.some(item => item.id === params.item.id)) replaceLocalUserMessage()
    if (!live.value.some(item => item.id === params.item.id)) live.value.push(params.item)
    scrollDown()
  } else if (message.method === 'item/completed' && params.item) {
    if (params.item.type === 'userMessage' && !live.value.some(item => item.id === params.item.id)) replaceLocalUserMessage()
    const index = live.value.findIndex(item => item.id === params.item.id)
    if (index >= 0) live.value[index] = params.item
    else live.value.push(params.item)
    scrollDown()
  } else if (message.method === 'turn/started') {
    busy.value = true
    currentTurn.value = params.turn?.id
    status.value = 'Codex работает'
  } else if (message.method === 'turn/completed') {
    busy.value = false
    currentTurn.value = ''
    status.value = params.turn?.status === 'completed' ? 'Готово' : `Ход: ${params.turn?.status || 'завершён'}`
    if (selected.value) {
      const id = selected.value
      rpc('thread/read', { threadId: id, includeTurns: true })
        .then(result => { if (selected.value === id) { detail.value = result.thread; live.value = []; scrollDown() } })
        .catch(cause => { if (selected.value === id) showError(cause) })
      refresh()
    }
  }
}
function keydown(event) {
  if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k') {
    event.preventDefault()
    newChat()
  }
  if (event.key === 'Escape' && matchMedia('(max-width: 760px)').matches) sidebar.value = false
}
const saveCwd = () => localStorage.setItem('codex-web-cwd', cwd.value)
const saveModel = () => {
  if (!selected.value) { localStorage.setItem('codex-web-model', model.value); return }
  pendingSettings[selected.value] = { ...pendingSettings[selected.value], model: model.value }
  localStorage.setItem('codex-web-pending-settings', JSON.stringify(pendingSettings))
}
const saveEffort = () => {
  if (!selected.value) { localStorage.setItem('codex-web-effort', effort.value); return }
  pendingSettings[selected.value] = { ...pendingSettings[selected.value], effort: effort.value }
  localStorage.setItem('codex-web-pending-settings', JSON.stringify(pendingSettings))
}
const savePermission = () => {
  if (!Object.hasOwn(permissionModes, permission.value)) return
  if (!selected.value) { newChatPermission = permission.value; return }
  savedPermissions[selected.value] = permission.value
  localStorage.setItem('codex-web-permissions', JSON.stringify(savedPermissions))
}
const itemLabel = item => ({ reasoning: 'Размышление', commandExecution: 'Команда', fileChange: 'Изменения файлов', webSearch: 'Поиск', mcpToolCall: 'Инструмент' })[item.type] || 'Действие'
const activitySummary = item => item.command || item.title || item.path || item.query || (item.tool && `${item.server} / ${item.tool}`) || itemLabel(item)
const activityOutput = item => {
  const value = item.aggregatedOutput || item.output || item.result || item.summary || item.error
  if (!value) return ''
  return typeof value === 'string' ? value : JSON.stringify(value, null, 2)
}
function toggleExpanded(set, id, event) {
  if (event.currentTarget.open) set.add(id)
  else set.delete(id)
}
const breakpoint = matchMedia('(max-width: 760px)')
const onBreakpoint = event => { sidebar.value = !event.matches }

function connectEvents(threadId) {
  events?.close()
  events = new EventSource(threadId ? `/api/events?threadId=${encodeURIComponent(threadId)}` : '/api/events')
  events.onmessage = onEvent
  events.onopen = () => {
    status.value = 'Подключено'
    if (selected.value) {
      const id = selected.value
      rpc('thread/read', { threadId: id, includeTurns: true })
        .then(result => { if (selected.value === id) { detail.value = result.thread; syncThreadActivity(result.thread) } })
        .catch(() => {})
    }
  }
  events.onerror = () => { status.value = 'Переподключение'; ownedThreads.clear() }
}
onMounted(async () => {
  clockTimer = setInterval(() => { now.value = Date.now() }, 1000)
  rateLimitsTimer = setInterval(refreshRateLimits, 60_000)
  window.addEventListener('keydown', keydown)
  breakpoint.addEventListener('change', onBreakpoint)
  refreshRateLimits()
  await refresh()
  const remembered = sessionStorage.getItem('codex-web-selected-thread')
  if (remembered) await openThread(remembered)
  else connectEvents('')
  try { models.value = (await rpc('model/list')).data || [] } catch { /* Optional model list. */ }
})
onUnmounted(() => { events?.close(); clearInterval(clockTimer); clearInterval(rateLimitsTimer); clearTimeout(rateLimitsRefreshTimer); for (const images of attachmentDrafts.values()) for (const image of images) URL.revokeObjectURL(image.preview); clearAttachments(); clearTimeout(errorTimer); clearTimeout(archiveTimer); window.removeEventListener('keydown', keydown); breakpoint.removeEventListener('change', onBreakpoint) })
</script>

<template>
  <div class="app-shell">
    <div v-if="sidebar" class="mobile-scrim" @click="sidebar = false"></div>
    <aside class="sidebar" :class="{ 'sidebar-hidden': !sidebar }" aria-label="Навигация по чатам">
      <div class="sidebar-top">
        <div class="brand"><div class="brand-mark"><Command :size="19" :stroke-width="2.2" /></div><div><strong>Codex Web</strong><span>Локальная рабочая среда</span></div></div>
        <button class="new-button" type="button" @click="newChat"><Plus :size="17" /><span>Новый чат</span><kbd>⌘ K</kbd></button>
        <label class="search-field"><Search :size="16" /><input v-model="query" type="search" placeholder="Поиск по чатам" aria-label="Поиск по чатам"></label>
      </div>
      <nav class="thread-list" aria-label="История чатов">
        <div v-for="group in groups" :key="group.path" class="thread-group">
          <div class="group-title" :title="group.path"><Folder :size="14" /><span>{{ group.name }}</span><span class="group-count">{{ group.threads.length }}</span></div>
          <button v-for="thread in group.threads" :key="thread.id" type="button" class="thread-button" :class="{ active: selected === thread.id }" :title="threadTitle(thread)" @click="openThread(thread.id)">
            <MessageSquare :size="15" /><span class="thread-name">{{ threadTitle(thread) }}</span><span class="thread-date">{{ timeLabel(thread.updatedAt) }}</span>
          </button>
        </div>
        <div v-if="!groups.length" class="thread-empty">{{ query ? 'Ничего не найдено' : 'Здесь появятся ваши чаты' }}</div>
      </nav>
      <div class="weekly-limits" aria-label="Остаток недельных лимитов">
        <div class="weekly-limits-heading"><Gauge :size="15" /><span>Недельные лимиты</span><button class="small-icon" type="button" title="Обновить лимиты" aria-label="Обновить лимиты" @click="refreshRateLimits"><RefreshCw :size="14" /></button></div>
        <div v-for="limit in weeklyLimits" :key="limit.id" class="weekly-limit">
          <div class="weekly-limit-row"><span>{{ limit.name }}</span><strong>{{ limit.remaining }}% осталось</strong></div>
          <div class="weekly-limit-track" role="meter" :aria-label="`${limit.name}: остаток недельного лимита`" :aria-valuenow="limit.remaining" aria-valuemin="0" aria-valuemax="100"><span :style="{ width: `${limit.remaining}%` }"></span></div>
          <div v-if="resetLabel(limit.resetsAt)" class="weekly-limit-reset">Сброс {{ resetLabel(limit.resetsAt) }}</div>
        </div>
        <div v-if="!weeklyLimits.length" class="weekly-limit-empty">{{ rateLimitsError ? 'Не удалось получить лимиты' : rateLimits ? 'Недельные лимиты недоступны' : 'Загружаем лимиты…' }}</div>
      </div>
      <div class="sidebar-bottom"><span class="connection-dot" :class="{ inactive: status !== 'Подключено' && status !== 'Готово' }"></span><span>{{ status }}</span><button class="small-icon" type="button" title="Обновить список чатов" aria-label="Обновить список чатов" @click="refresh"><RefreshCw :size="15" /></button></div>
    </aside>

    <main class="workspace">
      <header class="topbar">
        <button class="icon-button menu-button" type="button" :aria-label="sidebar ? 'Скрыть навигацию' : 'Показать навигацию'" @click="sidebar = !sidebar"><PanelLeftClose v-if="sidebar" :size="19" /><Menu v-else :size="19" /></button>
        <div class="topbar-title"><span v-if="selected" class="topbar-project" :title="active?.cwd">{{ projectName(active?.cwd) }}</span><label v-else class="topbar-project-control" title="Абсолютный путь к папке проекта"><Folder :size="15" /><input v-model="cwd" aria-label="Папка проекта" placeholder="Папка проекта" @change="saveCwd"></label><span class="topbar-separator">/</span><strong>{{ active ? threadTitle(active) : 'Новый чат' }}</strong></div>
        <button v-if="selected" class="text-action" type="button" @click="archive"><Archive :size="16" /><span>Архивировать</span></button>
        <span v-if="weeklyLimits.length" class="topbar-limit" :title="`Недельный лимит ${weeklyLimits[0].name}${resetLabel(weeklyLimits[0].resetsAt) ? ` · Сброс ${resetLabel(weeklyLimits[0].resetsAt)}` : ''}`" :aria-label="`Недельный лимит ${weeklyLimits[0].name}: ${weeklyLimits[0].remaining}% осталось`"><Gauge :size="14" /><span>{{ weeklyLimits[0].remaining }}% осталось</span><span v-if="weeklyLimits.length > 1">+{{ weeklyLimits.length - 1 }}</span></span>
        <span class="local-badge"><span class="connection-dot"></span> На этом Mac</span>
      </header>
      <div v-if="error" class="error-banner" role="alert"><CircleAlert :size="18" /><span>{{ error }}</span><button type="button" aria-label="Закрыть сообщение об ошибке" @click="error = ''"><X :size="16" /></button></div>
      <div v-if="writerConflict" class="writer-banner" role="alert"><CircleAlert :size="19" /><div><strong>Этот чат открыт в другом клиенте Codex</strong><p>Закройте его в CLI и повторите отправку. Чтобы работать одновременно, создайте отдельную копию чата.</p></div><div class="writer-actions"><button type="button" @click="send">Повторить</button><button type="button" @click="forkAndSend">Создать копию и отправить</button></div></div>
      <div v-if="archivedThread" class="undo-banner" role="status"><Archive :size="16" /><span>Чат архивирован</span><button type="button" @click="restore">Вернуть</button><button type="button" aria-label="Закрыть уведомление" @click="archivedThread = ''"><X :size="15" /></button></div>

      <section ref="conversation" class="conversation" aria-label="Переписка" @scroll="onConversationScroll">
        <div v-if="!selected && !shown.length" class="welcome">
          <div class="welcome-symbol"><Terminal :size="24" :stroke-width="1.7" /></div>
          <h1>С чего начнём?</h1>
          <p>Выберите папку проекта и опишите задачу. Codex будет работать с файлами и инструментами на этом Mac.</p>
          <div class="suggestions" aria-label="Примеры задач">
            <button type="button" @click="prompt = 'Изучи проект и расскажи, как он устроен'; composer?.focus()"><span>Изучи структуру проекта</span><ArrowUp :size="15" /></button>
            <button type="button" @click="prompt = 'Найди и исправь ошибки в этом проекте'; composer?.focus()"><span>Найди и исправь ошибки</span><ArrowUp :size="15" /></button>
            <button type="button" @click="prompt = 'Предложи план улучшений для этого проекта'; composer?.focus()"><span>Предложи улучшения</span><ArrowUp :size="15" /></button>
          </div>
        </div>
        <div v-else class="messages">
          <button v-if="hiddenMessageCount" class="show-earlier" type="button" @click="showEarlierMessages">Показать предыдущие сообщения <span>{{ hiddenMessageCount }}</span></button>
          <div v-for="item in visibleTimeline" :key="item.id" class="message" :class="item.type">
            <template v-if="item.type === 'userMessage'"><div class="user-text markdown" v-html="render(itemText(item))"></div></template>
            <template v-else-if="item.type === 'agentMessage'"><div class="assistant-mark"><Command :size="16" :stroke-width="2.3" /></div><div class="assistant-content"><div class="message-author">Codex</div><div class="markdown" v-html="render(itemText(item))"></div></div></template>
            <details v-else class="activity-group" @toggle="toggleExpanded(expandedActivityGroups, item.id, $event)"><summary><Terminal :size="15" /><span>Действия Codex</span><span class="activity-count">{{ item.entries.length }}</span><ChevronDown :size="15" class="activity-chevron" /></summary><div v-if="expandedActivityGroups.has(item.id)" class="activity-group-content"><details v-for="entry in item.entries" :key="entry.id" class="activity" @toggle="toggleExpanded(expandedActivities, entry.id, $event)"><summary><Terminal v-if="entry.type === 'commandExecution'" :size="15" /><MessageSquare v-else :size="15" /><span class="activity-title">{{ itemLabel(entry) }}</span><span class="activity-description">{{ activitySummary(entry) }}</span><ChevronDown :size="15" class="activity-chevron" /></summary><div v-if="expandedActivities.has(entry.id)" class="activity-body"><pre v-if="activityOutput(entry)">{{ activityOutput(entry) }}</pre><p v-else>Подробности недоступны</p></div></details></div></details>
          </div>
          <div v-if="busy" class="working" role="status" aria-live="off"><span class="working-pulse" aria-hidden="true"></span><div class="working-copy"><strong>{{ status === 'Переподключение' ? 'Переподключаемся к Codex' : 'Codex работает' }}</strong><span>В работе {{ durationLabel(workingSeconds) }}<template v-if="quietSeconds >= 15"> · Нет новых событий {{ durationLabel(quietSeconds) }}</template></span></div></div>
        </div>
      </section>

      <div class="composer-area">
        <div v-for="request in approvals" :key="request.id" class="approval" role="alert"><div class="approval-copy"><strong>Подтвердите действие</strong><p>{{ request.params?.reason || request.params?.command || request.params?.message || request.method }}</p></div><div class="approval-actions"><button type="button" @click="decide(request, 'decline')">Отклонить</button><button type="button" class="approval-accept" @click="decide(request, 'accept')"><Check :size="15" /> Разрешить</button></div></div>
        <div class="composer">
          <button class="composer-resize-handle" type="button" aria-label="Изменить высоту поля ввода" title="Потяните вверх или вниз; клавиши ↑ и ↓" @pointerdown="startComposerResize" @pointermove="moveComposerResize" @pointerup="endComposerResize" @pointercancel="endComposerResize" @keydown.up.prevent="adjustComposerHeight(24)" @keydown.down.prevent="adjustComposerHeight(-24)"><span aria-hidden="true"></span></button>
          <div v-if="attachments.length" class="attachment-list" aria-label="Прикреплённые изображения"><div v-for="attachment in attachments" :key="attachment.id" class="attachment"><img :src="attachment.preview" alt=""><span :title="attachment.path || attachment.name">{{ attachment.name }}</span><button type="button" :aria-label="`Убрать ${attachment.name}`" @click="removeAttachment(attachment.id)"><X :size="14" /></button></div></div>
          <textarea ref="composer" v-model="prompt" rows="2" :style="{ height: `${composerHeight}px` }" aria-label="Сообщение Codex" placeholder="Опишите задачу для Codex" @keydown.enter.exact.prevent="send"></textarea>
          <div class="composer-controls" :class="{ 'has-active-turn': busy && currentTurn }">
            <div class="composer-settings">
              <label class="model-control"><span class="sr-only">Модель</span><select v-model="model" aria-label="Модель" @change="saveModel"><option value="">Модель по умолчанию</option><option v-for="entry in models" :key="entry.id" :value="entry.id">{{ entry.displayName || entry.id }}</option></select><ChevronDown :size="13" /></label>
              <label class="model-control effort-control"><span class="sr-only">Уровень рассуждения</span><select v-model="effort" aria-label="Уровень рассуждения" :disabled="!supportedEfforts.length" @change="saveEffort"><option value="">Уровень: авто</option><option v-for="level in supportedEfforts" :key="level" :value="level">{{ level }} · {{ effortLabels[level] || level }}</option></select><ChevronDown :size="13" /></label>
              <label class="model-control permission-control" :title="selected ? 'Изменение прав применится к следующему сообщению' : 'Права нового чата'"><Shield :size="14" /><span class="sr-only">Права Codex</span><select v-model="permission" aria-label="Права Codex" @change="savePermission"><option v-if="selected && !permission" value="" disabled>Права чата</option><option value="full">Полный доступ</option><option value="workspace">Рабочая папка</option><option value="readOnly">Только чтение</option></select><ChevronDown :size="13" /></label>
            </div>
            <div class="composer-actions"><input ref="fileInput" class="sr-only" type="file" accept="image/png,image/jpeg,image/webp" multiple tabindex="-1" @change="onFiles"><button class="attach-button" type="button" aria-label="Прикрепить изображения" title="Прикрепить изображения (PNG, JPEG, WebP)" :disabled="sending || !imageSupported" @click="fileInput?.click()"><Paperclip :size="18" /></button><button v-if="busy && currentTurn" class="send-button stop-button" type="button" aria-label="Остановить ответ" title="Остановить ответ" @click="stop"><Square :size="15" fill="currentColor" /></button><button v-if="sending" class="send-button" type="button" aria-label="Отправка" disabled><LoaderCircle :size="18" class="upload-spinner" /></button><button v-else class="send-button" type="button" aria-label="Отправить сообщение" title="Отправить сообщение" :disabled="!canSend || (busy && !currentTurn)" @click="send"><ArrowUp :size="18" :stroke-width="2.5" /></button></div>
          </div>
        </div>
        <p class="composer-hint">Enter — отправить · Shift+Enter — новая строка</p>
      </div>
    </main>
  </div>
</template>
