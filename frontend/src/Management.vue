<script setup lang="ts">
import { computed, reactive } from 'vue'
import { Pause, Play, Cpu, MessagesSquare, ChevronRight, HardDrive, History, Bell, Power, PanelBottomClose, Palette, FileUp, Info } from 'lucide-vue-next'
import { page, perform, pending, connections, stages, indexing, bytes, type State, confirmAction } from './bridge'
const {s}=defineProps<{s:State}>()
const w = computed(()=>s.wechat)
const settings = reactive({...s.preferences})
const dirty = computed(()=>JSON.stringify(s.preferences)!==JSON.stringify(settings))
const indexState = computed(()=>{
  if (!s.volumes.length) return '未索引'
  const available = s.volumes.filter(v=>v.state==='ready' || v.state==='partial' || (v.state==='catching_up' && v.files>0))
  const files = available.reduce((sum,v)=>sum+v.files,0)
  const gaps = available.reduce((sum,v)=>sum+v.gapCount,0)
  const status = available.length ? [`可检索 ${files.toLocaleString()} 个文件`] : []
  if (gaps) status.push(`跳过 ${gaps.toLocaleString()} 个目录`)
  for (const v of s.volumes) {
    if (v.state!=='ready' && v.state!=='partial') status.push(v.drive+' '+(indexing[v.state] || '未就绪'))
  }
  return status.join(' · ')
})
const activity = computed(()=>page.value==='overview'?s.activity.slice(0,4):s.activity)
async function clear() {
  if (await confirmAction('清空近期活动？','将清除当前列表里的全部活动记录。','清空记录')) await perform('clearActivity')
}
</script>
<template>
  <template v-if="page==='overview'">
    <header>
      <h1>运行概览</h1>
      <button :disabled="!!pending" @click="perform('togglePause')">
        <Play v-if="s.paused"/><Pause v-else/>{{s.paused?'恢复':'暂停'}}微信服务
      </button>
    </header>
    <section class="panel">
      <button class="row" @click="page='wechat'"><MessagesSquare/>微信连接<span class="push">{{s.paused?'已暂停':connections[w.connection]}}</span><ChevronRight/></button>
      <button class="row" @click="page='model'"><Cpu/>查找模型<span class="push">{{s.model.name||'未配置'}}</span><ChevronRight/></button>
      <button class="row" @click="page='files'"><HardDrive/>文件索引<span class="push">{{indexState}}</span><ChevronRight/></button>
    </section>
    <div class="section-head"><h2>微信任务</h2><small>排队 {{w.waiting}} 个</small></div>
    <section class="panel transfer">
      <strong>{{s.paused?'已暂停':stages[w.stage]||'空闲'}} {{w.name}}</strong>
      <template v-if="w.size>0 && w.name">
        <progress :value="w.bytes" :max="w.size" aria-label="微信传输进度"/>
        <small>{{bytes(w.bytes)}} / {{bytes(w.size)}} · {{Math.min(100,Math.floor(w.bytes/w.size*100))}}%</small>
      </template>
      <p v-if="w.lastFile">{{w.lastFile}}</p>
      <p v-if="w.last || !w.lastFile">{{w.last || '暂无发送记录'}}</p>
    </section>
  </template>
  <template v-if="page==='activity' || page==='overview'">
    <div class="section-head" v-if="page==='overview'">
      <h2>近期活动</h2><button class="plain" @click="page='activity'">查看全部<ChevronRight/></button>
    </div>
    <header v-else>
      <h1>近期活动</h1>
      <button @click="clear" :disabled="!activity.length||!!pending">清空记录</button>
      <p>活动记录仅保留在本机内存中，退出程序后清除。</p>
    </header>
    <section class="panel">
      <div v-if="!activity.length" class="empty"><History/>暂无活动记录</div>
      <div class="row event" v-for="(event,i) in activity" :key="i"><time>{{event.time}}</time>{{event.text}}</div>
    </section>
  </template>
  <template v-if="page==='settings'">
    <header><h1>设置</h1><p>关闭窗口后程序会继续运行。如需退出，请右键单击任务栏通知区域中的图标。</p></header>
    <form @submit.prevent="perform('savePreferences',settings,'设置已保存')">
      <fieldset class="panel" :disabled="!!pending">
        <label class="row"><Palette/>外观<select class="push" v-model="settings.theme">
          <option value="system">跟随系统</option><option value="light">浅色</option><option value="dark">深色</option>
        </select></label>
        <label class="row"><Power/>登录 Windows 时自动启动<input class="push" type="checkbox" role="switch" v-model="settings.autoStart"></label>
        <label class="row"><PanelBottomClose/>启动时隐藏到托盘<input class="push" type="checkbox" role="switch" v-model="settings.startHidden"></label>
        <label class="row"><Bell/>桌面通知<input class="push" type="checkbox" role="switch" v-model="settings.notifications"></label>
        <label class="row"><FileUp/>微信单文件发送上限<input class="push" type="number" v-model.number="settings.maxMiB" min="1" required step="1">MiB</label>
      </fieldset>
      <div class="actions"><button class="primary" :disabled="!dirty||!!pending">保存设置</button></div>
    </form>
    <div class="section-head"><h2>关于</h2></div>
    <div class="panel row"><Info/>FileFindAgent <small class="push">Windows x64 · v0.1.1</small></div>
  </template>
</template>
