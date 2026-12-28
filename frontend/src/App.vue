<script setup lang="ts">
import { ref, computed, watch, onMounted, onUnmounted } from 'vue'
import { MessageSquareText, LayoutDashboard, MessagesSquare, FolderClosed, Cpu, Activity, Settings2, Check, X, TriangleAlert, LoaderCircle, CircleCheck } from 'lucide-vue-next'
import { state, page, refresh, disconnected, notice, dialog, choose, connections, pending, perform, type Page } from './bridge'
import Chat from './Chat.vue'
import Files from './Files.vue'
import Model from './Model.vue'
import Wechat from './Wechat.vue'
import Management from './Management.vue'
import Mark from './Mark.vue'

const nav = [
  {key:'chat', icon:MessageSquareText, title:'智能查找'},
  {key:'overview', icon:LayoutDashboard, title:'运行概览'},
  {key:'wechat', icon:MessagesSquare, title:'微信连接'},
  {key:'files', icon:FolderClosed, title:'文件管理'},
  {key:'model', icon:Cpu, title:'模型配置'},
  {key:'activity', icon:Activity, title:'近期活动'},
  {key:'settings', icon:Settings2, title:'设置'},
] as const
const setup = [
  {key:'files', title:'选择文件夹'},
  {key:'model', title:'连接模型'},
  {key:'wechat', title:'绑定微信'},
] as const
const modal = ref<HTMLDialogElement>()
const wizard = computed(() => !!state.value && !state.value.onboarded)
const wcLabel = computed(() => {
  const s = state.value
  return s?.paused ? '已暂停' : connections[s?.wechat.connection || 'unbound']
})
const finished = (key: Page) => {
  const s = state.value
  return key === 'files' ? !!s?.roots.length : key === 'model' ? !!s?.model.name : s?.wechat.bound
}
watch(dialog, d => d ? modal.value?.showModal() : modal.value?.close(), {flush:'post'})
watch(() => state.value?.preferences.theme, t => document.documentElement.dataset.theme = t)
function openSettings() {
  page.value = 'settings'
}
let timer: number
async function poll() {
  if (!pending.value) await refresh()
  timer = window.setTimeout(poll, document.hidden ? 4000 : 800)
}
function onVisible() {
  if (!document.hidden && !pending.value) void refresh()
}
onMounted(() => {
  window.addEventListener('filefindagent:settings', openSettings)
  document.addEventListener('visibilitychange', onVisible)
  void poll()
})
onUnmounted(() => {
  clearTimeout(timer)
  window.removeEventListener('filefindagent:settings', openSettings)
  document.removeEventListener('visibilitychange', onVisible)
})
async function finish() {
  if (state.value?.wechat.scanning && !await perform('cancelLogin')) return
  if (await perform('finishSetup')) page.value = 'chat'
}
</script>
<template>
  <div v-if="!state" class="loading">
    <Mark hero/>
    <h1>FileFindAgent</h1>
    <p>{{ disconnected || '正在连接本机服务…' }}</p>
    <button v-if="disconnected" @click="refresh">重新连接</button>
  </div>
  <template v-else>
    <aside class="rail">
      <div class="brand"><Mark/><span>FileFindAgent</span></div>
      <nav v-if="wizard" aria-label="初始设置">
        <div class="group-label">首次设置</div>
        <button v-for="(item,i) in setup" :key="item.key" :aria-label="item.title" :title="item.title"
          :aria-current="page===item.key ? 'step' : undefined" @click="page=item.key">
          <span class="number"><Check v-if="finished(item.key)" :size="14"/><template v-else>{{ i+1 }}</template></span>
          <span class="nav-text">{{ item.title }}</span>
        </button>
      </nav>
      <nav v-else aria-label="主导航">
        <template v-for="item in nav.slice(0,-1)" :key="item.key">
          <div v-if="item.key==='overview'" class="group-label">服务管理</div>
          <button :aria-label="item.title" :title="item.title" :aria-current="page===item.key ? 'page' : undefined" @click="page=item.key">
            <component :is="item.icon"/><span class="nav-text">{{ item.title }}</span>
            <LoaderCircle v-if="item.key==='chat' && state.busy" class="spin push" :size="14"/>
          </button>
        </template>
      </nav>
      <div class="rail-foot">
        <button v-if="wizard" class="skip" @click="finish" :disabled="!!pending">跳过设置</button>
        <button v-else class="wc-state" @click="page='wechat'" :title="'微信'+wcLabel">
          <i class="dot" :class="{ green: wcLabel==='已连接', amber: !state.paused && state.wechat.bound && wcLabel!=='已连接' }"/>
          <span class="nav-text">微信{{ wcLabel }}</span>
        </button>
        <button :aria-current="page==='settings' ? 'page' : undefined" aria-label="设置" title="设置" @click="openSettings">
          <Settings2/><span class="nav-text">设置</span>
        </button>
      </div>
    </aside>
    <main :inert="!!disconnected">
      <Chat v-if="page==='chat'" :s="state"/>
      <div v-else class="scroll" :key="page">
        <div class="container">
          <div v-if="wizard && page!=='settings'" class="wizard-title">
            <span>欢迎使用 FileFindAgent</span>
            <small>第 {{ setup.findIndex(x=>x.key===page)+1 }} 步，共 3 步</small>
          </div>
          <Files v-if="page==='files'" :s="state"/>
          <Model v-else-if="page==='model'" :s="state"/>
          <Wechat v-else-if="page==='wechat'" :s="state" @finish="finish"/>
          <Management v-else :s="state"/>
        </div>
      </div>
    </main>
    <div v-if="disconnected" class="toast error" role="alert"><TriangleAlert/>本机服务连接中断，正在重试<button @click="refresh">重试</button></div>
    <div v-else-if="notice.text" class="toast" :class="{error:notice.error}" role="status">
      <TriangleAlert v-if="notice.error"/><CircleCheck v-else/>{{ notice.text }}
      <button class="icon" aria-label="关闭提示" @click="notice.text=''"><X/></button>
    </div>
    <dialog ref="modal" @cancel.prevent="choose(false)" aria-labelledby="confirm-title">
      <template v-if="dialog">
        <h2 id="confirm-title">{{dialog.title}}</h2>
        <p>{{dialog.detail}}</p>
        <div class="actions"><button autofocus @click="choose(false)">取消</button><button class="primary" @click="choose(true)">{{dialog.action}}</button></div>
      </template>
    </dialog>
  </template>
</template>
