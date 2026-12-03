<script setup>
import { computed, nextTick, onMounted, onUnmounted, ref } from 'vue'
import { marked } from 'marked'
import DOMPurify from 'dompurify'
import {
  Archive, ArrowUp, Check, ChevronDown, CircleAlert, Command, Folder,
  Menu, MessageSquare, PanelLeftClose, Plus, RefreshCw, Search, Square,
  Terminal, X,
} from '@lucide/vue'

const rpc = async (method, params = {}) => {
  const response = await fetch('/api/rpc', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ method, params }),
  })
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
const threadTitle = thread => thread.name || thread.preview || 'Новый чат'
const projectName = path => path?.split('/').filter(Boolean).pop() || 'Без проекта'
const timeLabel = seconds => seconds ? new Intl.DateTimeFormat('ru', { day: 'numeric', month: 'short' }).format(new Date(seconds * 1000)) : ''

const threads = ref([])
const selected = ref('')
const detail = ref(null)
const models = ref([])
const prompt = ref('')
const cwd = ref(localStorage.getItem('codex-web-cwd') || '')
const model = ref(localStorage.getItem('codex-web-model') || '')
const status = ref('Подключение')
const error = ref('')
const busy = ref(false)
const currentTurn = ref('')
const approvals = ref([])
const live = ref([])
const archivedThread = ref('')
const writerConflict = ref(false)
const query = ref('')
const sidebar = ref(!matchMedia('(max-width: 760px)').matches)
const conversation = ref(null)
const composer = ref(null)
let events
let errorTimer
let archiveTimer
const ownedThreads = new Set()

const active = computed(() => threads.value.find(thread => thread.id === selected.value) || detail.value)
const savedItems = computed(() => (detail.value?.turns || []).flatMap(turn => turn.items || []))
const shown = computed(() => [
  ...savedItems.value,
  ...live.value.filter(item => !savedItems.value.some(saved => saved.id === item.id)),
])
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

const scrollDown = () => nextTick(() => { if (conversation.value) conversation.value.scrollTop = conversation.value.scrollHeight })
const showError = cause => {
  error.value = `Не удалось выполнить действие. ${String(cause.message || cause)}`
  clearTimeout(errorTimer)
  errorTimer = setTimeout(() => { error.value = '' }, 10000)
}
async function refresh() {
  try { threads.value = (await rpc('thread/list', { limit: 100 })).data || [] }
  catch (cause) { showError(cause) }
}
async function openThread(id) {
  selected.value = id
  live.value = []
  approvals.value = []
  writerConflict.value = false
  if (matchMedia('(max-width: 760px)').matches) sidebar.value = false
  try {
    detail.value = (await rpc('thread/read', { threadId: id, includeTurns: true })).thread
    cwd.value = detail.value?.cwd || cwd.value
    scrollDown()
  } catch (cause) { showError(cause) }
}
function newChat() {
  selected.value = ''
  detail.value = null
  live.value = []
  approvals.value = []
  busy.value = false
  currentTurn.value = ''
  writerConflict.value = false
  prompt.value = ''
  if (matchMedia('(max-width: 760px)').matches) sidebar.value = false
  nextTick(() => composer.value?.focus())
}
async function send() {
  const value = prompt.value.trim()
  if (!value || busy.value) return
  busy.value = true
  writerConflict.value = false
  prompt.value = ''
  let localId = ''
  try {
    let id = selected.value
    if (!id) {
      const result = await rpc('thread/start', { cwd: cwd.value || undefined, model: model.value || undefined })
      id = result.thread.id
      selected.value = id
      detail.value = { ...result.thread, turns: [] }
      ownedThreads.add(id)
      refresh()
    } else if (!ownedThreads.has(id)) {
      await rpc('thread/resume', { threadId: id })
      ownedThreads.add(id)
    }
    localId = `local-${Date.now()}`
    live.value.push({ id: localId, type: 'userMessage', text: value })
    const result = await rpc('turn/start', {
      threadId: id,
      input: [{ type: 'text', text: value }],
      model: model.value || undefined,
    })
    currentTurn.value = result.turn?.id
    status.value = 'Codex работает'
    scrollDown()
  } catch (cause) {
    busy.value = false
    prompt.value = value
    if (localId) live.value = live.value.filter(item => item.id !== localId)
    if (cause.code === 'thread_in_use') writerConflict.value = true
    else showError(cause)
  }
}
async function forkAndSend() {
  if (!selected.value || !prompt.value.trim() || busy.value) return
  busy.value = true
  try {
    const result = await rpc('thread/fork', { threadId: selected.value })
    const id = result.thread.id
    ownedThreads.add(id)
    selected.value = id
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
function onEvent(event) {
  let message
  try { message = JSON.parse(event.data) } catch { return }
  const params = message.params || {}
  if (message.method === 'bridge/disconnected') { status.value = 'Нет связи с Codex'; busy.value = false; ownedThreads.clear(); return }
  if (message.id !== undefined && message.method) { approvals.value.push(message); return }
  if (params.threadId && selected.value && params.threadId !== selected.value) return
  if (message.method === 'item/agentMessage/delta') {
    let item = live.value.find(entry => entry.id === params.itemId)
    if (!item) { item = { id: params.itemId, type: 'agentMessage', text: '' }; live.value.push(item) }
    item.text += params.delta || ''
    scrollDown()
  } else if (message.method === 'item/started' && params.item) {
    if (!live.value.some(item => item.id === params.item.id)) live.value.push(params.item)
    scrollDown()
  } else if (message.method === 'item/completed' && params.item) {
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
      rpc('thread/read', { threadId: selected.value, includeTurns: true })
        .then(result => { detail.value = result.thread; live.value = []; scrollDown() })
        .catch(showError)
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
const saveModel = () => localStorage.setItem('codex-web-model', model.value)
const itemLabel = item => ({ reasoning: 'Размышление', commandExecution: 'Команда', fileChange: 'Изменения файлов', webSearch: 'Поиск', mcpToolCall: 'Инструмент' })[item.type] || 'Действие'
const activitySummary = item => item.command || item.title || item.path || item.query || (item.tool && `${item.server} / ${item.tool}`) || itemLabel(item)
const activityOutput = item => {
  const value = item.aggregatedOutput || item.output || item.result || item.summary || item.error
  if (!value) return ''
  return typeof value === 'string' ? value : JSON.stringify(value, null, 2)
}
const breakpoint = matchMedia('(max-width: 760px)')
const onBreakpoint = event => { sidebar.value = !event.matches }

onMounted(async () => {
  events = new EventSource('/api/events')
  events.onmessage = onEvent
  events.onopen = () => { status.value = 'Подключено' }
  events.onerror = () => { status.value = 'Переподключение'; ownedThreads.clear() }
  window.addEventListener('keydown', keydown)
  breakpoint.addEventListener('change', onBreakpoint)
  await refresh()
  try { models.value = (await rpc('model/list')).data || [] } catch { /* Optional model list. */ }
})
onUnmounted(() => { events?.close(); clearTimeout(errorTimer); clearTimeout(archiveTimer); window.removeEventListener('keydown', keydown); breakpoint.removeEventListener('change', onBreakpoint) })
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
      <div class="sidebar-bottom"><span class="connection-dot" :class="{ inactive: status !== 'Подключено' && status !== 'Готово' }"></span><span>{{ status }}</span><button class="small-icon" type="button" title="Обновить список чатов" aria-label="Обновить список чатов" @click="refresh"><RefreshCw :size="15" /></button></div>
    </aside>

    <main class="workspace">
      <header class="topbar">
        <button class="icon-button menu-button" type="button" :aria-label="sidebar ? 'Скрыть навигацию' : 'Показать навигацию'" @click="sidebar = !sidebar"><PanelLeftClose v-if="sidebar" :size="19" /><Menu v-else :size="19" /></button>
        <div class="topbar-title"><span class="topbar-project">{{ projectName(active?.cwd || cwd) }}</span><span class="topbar-separator">/</span><strong>{{ active ? threadTitle(active) : 'Новый чат' }}</strong></div>
        <button v-if="selected" class="text-action" type="button" @click="archive"><Archive :size="16" /><span>Архивировать</span></button>
        <span class="local-badge"><span class="connection-dot"></span> На этом Mac</span>
      </header>
      <div v-if="error" class="error-banner" role="alert"><CircleAlert :size="18" /><span>{{ error }}</span><button type="button" aria-label="Закрыть сообщение об ошибке" @click="error = ''"><X :size="16" /></button></div>
      <div v-if="writerConflict" class="writer-banner" role="alert"><CircleAlert :size="19" /><div><strong>Этот чат открыт в другом клиенте Codex</strong><p>Закройте его в CLI и повторите отправку. Чтобы работать одновременно, создайте отдельную копию чата.</p></div><div class="writer-actions"><button type="button" @click="send">Повторить</button><button type="button" @click="forkAndSend">Создать копию и отправить</button></div></div>
      <div v-if="archivedThread" class="undo-banner" role="status"><Archive :size="16" /><span>Чат архивирован</span><button type="button" @click="restore">Вернуть</button><button type="button" aria-label="Закрыть уведомление" @click="archivedThread = ''"><X :size="15" /></button></div>

      <section ref="conversation" class="conversation" aria-label="Переписка">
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
          <div v-for="item in timeline" :key="item.id" class="message" :class="item.type">
            <template v-if="item.type === 'userMessage'"><div class="user-text markdown" v-html="render(itemText(item))"></div></template>
            <template v-else-if="item.type === 'agentMessage'"><div class="assistant-mark"><Command :size="16" :stroke-width="2.3" /></div><div class="assistant-content"><div class="message-author">Codex</div><div class="markdown" v-html="render(itemText(item))"></div></div></template>
            <details v-else class="activity-group"><summary><Terminal :size="15" /><span>Действия Codex</span><span class="activity-count">{{ item.entries.length }}</span><ChevronDown :size="15" class="activity-chevron" /></summary><div class="activity-group-content"><details v-for="entry in item.entries" :key="entry.id" class="activity"><summary><Terminal v-if="entry.type === 'commandExecution'" :size="15" /><MessageSquare v-else :size="15" /><span class="activity-title">{{ itemLabel(entry) }}</span><span class="activity-description">{{ activitySummary(entry) }}</span><ChevronDown :size="15" class="activity-chevron" /></summary><div class="activity-body"><pre v-if="activityOutput(entry)">{{ activityOutput(entry) }}</pre><p v-else>Подробности недоступны</p></div></details></div></details>
          </div>
          <div v-if="busy" class="working" role="status"><span class="working-pulse"></span> Codex работает над задачей…</div>
        </div>
      </section>

      <div class="composer-area">
        <div v-for="request in approvals" :key="request.id" class="approval" role="alert"><div class="approval-copy"><strong>Подтвердите действие</strong><p>{{ request.params?.reason || request.params?.command || request.params?.message || request.method }}</p></div><div class="approval-actions"><button type="button" @click="decide(request, 'decline')">Отклонить</button><button type="button" class="approval-accept" @click="decide(request, 'accept')"><Check :size="15" /> Разрешить</button></div></div>
        <div class="composer"><textarea ref="composer" v-model="prompt" rows="2" aria-label="Сообщение Codex" placeholder="Опишите задачу для Codex" @keydown.enter.exact.prevent="send"></textarea><div class="composer-controls"><div class="composer-settings"><label class="project-control" title="Абсолютный путь к папке проекта"><Folder :size="16" /><input v-model="cwd" aria-label="Папка проекта" placeholder="Папка проекта" :disabled="!!selected" @change="saveCwd"></label><label class="model-control"><span class="sr-only">Модель</span><select v-model="model" aria-label="Модель" @change="saveModel"><option value="">Модель по умолчанию</option><option v-for="entry in models" :key="entry.id" :value="entry.id">{{ entry.displayName || entry.id }}</option></select><ChevronDown :size="13" /></label></div><button v-if="busy" class="send-button stop-button" type="button" aria-label="Остановить ответ" title="Остановить ответ" @click="stop"><Square :size="15" fill="currentColor" /></button><button v-else class="send-button" type="button" aria-label="Отправить сообщение" title="Отправить сообщение" :disabled="!prompt.trim()" @click="send"><ArrowUp :size="18" :stroke-width="2.5" /></button></div></div>
        <p class="composer-hint">Enter — отправить · Shift+Enter — новая строка</p>
      </div>
    </main>
  </div>
</template>
