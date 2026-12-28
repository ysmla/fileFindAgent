<script setup lang="ts">
import { computed, ref, watch, nextTick, onMounted } from 'vue'
import { ArrowUp, Square, SquarePen, FileText, Images, FolderSearch, FolderClosed, ChevronRight, Cpu, Copy, FolderOpen, ExternalLink, LoaderCircle, Route, Check, CircleAlert } from 'lucide-vue-next'
import { page, perform, pending, bytes, confirmAction, type State } from './bridge'
import Mark from './Mark.vue'

const props = defineProps<{s:State}>()
const input = ref<HTMLTextAreaElement>()
const stream = ref<HTMLElement>()
const draft = ref('')
const examples = [
  {icon:FileText, text:'帮我找上个月修改过的论文 PDF'},
  {icon:Images, text:'列出最近一周保存的截图'},
  {icon:FolderSearch, text:'哪一份简历是最新的？'},
]
const needs = computed(() => !props.s.roots.length ? 'files' : !props.s.model.name ? 'model' : null)
const active = computed(() => props.s.busy || pending.value==='ask')
function setExample(text:string) {
  draft.value=text
  input.value?.focus()
}
function bottom() {
  if (stream.value) stream.value.scrollTop=stream.value.scrollHeight
}
watch(() => props.s.chat.length+'-'+props.s.chat.at(-1)?.steps.length+'-'+props.s.chat.at(-1)?.text.length+'-'+props.s.chat.at(-1)?.files.length, () => {
  const el=stream.value
  if (!el || el.scrollTop+el.clientHeight >= el.scrollHeight-100) void nextTick(bottom)
})
onMounted(bottom)
async function send() {
  const text = draft.value.trim()
  if (!text || active.value || pending.value || needs.value) return
  if (await perform('ask', {text})) {
    if (draft.value.trim()===text) draft.value=''
    await nextTick()
    bottom()
  }
}
async function reset() {
  if (props.s.chat.length && !await confirmAction('新建对话？','当前对话和结果会从本机清除。','新建对话')) return
  if (await perform('newChat')) setExample('')
}
function formatted(raw:string) {
  try { return JSON.stringify(JSON.parse(raw),null,2) } catch { return raw }
}
function dateTime(raw:string) {
  const date = new Date(raw)
  return isNaN(+date) ? raw : date.toLocaleString('zh-CN', {dateStyle:'medium', timeStyle:'short',hour12:false})
}
function enter(event:KeyboardEvent) {
  if (!event.isComposing && !event.shiftKey && event.keyCode!==229) {
    event.preventDefault()
    void send()
  }
}
</script>
<template>
  <section class="chat">
    <header class="chat-head">
      <h2>智能查找</h2>
      <button class="plain" :disabled="active||!!pending" @click="reset"><SquarePen/>新建对话</button>
    </header>
    <div class="stream" ref="stream">
      <div class="welcome" v-if="!s.chat.length">
        <Mark hero/>
        <h1>想找什么文件？</h1>
        <p>告诉我记得的线索，文件名、时间或用途都可以。</p>
        <div class="examples" v-if="!needs">
          <button v-for="item in examples" :key="item.text" @click="setExample(item.text)">
            <component :is="item.icon"/>{{item.text}}<ChevronRight class="push"/>
          </button>
        </div>
        <button v-else class="primary start" @click="page=needs">
          <template v-if="needs==='files'"><FolderClosed/>先选择要查找的文件夹</template>
          <template v-else><Cpu/>配置查找模型</template>
          <ChevronRight/>
        </button>
      </div>
      <div v-else class="thread">
        <article v-for="(turn,i) in s.chat" :key="i+'-'+turn.role" :class="turn.role">
          <template v-if="turn.role==='assistant'">
            <Mark/>
            <div class="reply">
              <details v-if="turn.steps.length" class="steps">
                <summary>
                  <Route/>处理过程 · {{turn.steps.length}} 步
                  <ChevronRight class="chev"/>
                </summary>
                <ol>
                  <li v-for="(step,j) in turn.steps" :key="j">
                    <CircleAlert v-if="step.result==='未执行成功' || step.title==='拒绝未知工具'" class="danger"/>
                    <Check v-else-if="step.result || !s.busy || i!==s.chat.length-1"/>
                    <LoaderCircle v-else class="spin"/>
                    <details v-if="step.tool || step.args || step.result">
                      <summary>{{step.title}} <code v-if="step.tool">{{step.tool}}</code><ChevronRight class="chev"/>
                        <small class="push" v-if="step.elapsedMs!=null" title="自发起请求起的累计用时">+{{(step.elapsedMs/1000).toFixed(2)}} 秒</small>
                      </summary>
                      <template v-if="step.args"><small>调用参数</small><pre>{{formatted(step.args)}}</pre></template>
                      <template v-if="step.result"><small>执行结果</small><pre>{{formatted(step.result)}}</pre></template>
                    </details>
                    <span v-else>{{step.title}}</span>
                  </li>
                </ol>
              </details>
              <div v-if="active && i===s.chat.length-1" class="in-progress" role="status">
                <LoaderCircle class="spin"/>{{turn.steps.length>1?'正在整理检索结果…':'正在分析请求…'}}
              </div>
              <div class="message" v-if="turn.text">{{turn.text}}</div>
              <div class="found" v-for="(file,idx) in turn.files" :key="file.id">
                <FileText class="doc"/>
                <div class="file-info">
                  <strong>{{idx+1}}. {{file.name}}</strong>
                  <small>{{bytes(file.size)}} · {{dateTime(file.modifiedAt)}}</small>
                  <small class="path" :title="file.path">{{file.path}}</small>
                </div>
                <div class="file-buttons">
                  <button class="icon" title="打开文件（文档、图片和媒体）" aria-label="打开文件" :disabled="!!pending" @click="perform('open',{id:file.id})"><ExternalLink/></button>
                  <button class="icon" title="打开所在文件夹" aria-label="打开所在文件夹" :disabled="!!pending" @click="perform('reveal',{id:file.id})"><FolderOpen/></button>
                  <button class="icon" title="复制路径" aria-label="复制路径" :disabled="!!pending" @click="perform('copy',{id:file.id},'已复制文件路径')"><Copy/></button>
                </div>
              </div>
            </div>
          </template>
          <div class="message" v-else>{{turn.text}}</div>
        </article>
        <div v-if="active && s.chat.at(-1)?.role!=='assistant'" class="in-progress" role="status"><LoaderCircle class="spin"/>正在处理请求…</div>
      </div>
    </div>
    <div class="composer">
      <div class="box">
        <textarea ref="input" v-model="draft" aria-label="描述要找的文件" :disabled="!!needs" rows="2" maxlength="4096" @keydown.enter="enter" placeholder="描述你要找的文件，按 Enter 发送，Shift + Enter 换行"></textarea>
        <div class="tools">
          <button class="plain" @click="page='files'" :title="s.roots.map(r=>r.path).join('\n')"><FolderClosed/>{{s.roots.length}} 个文件夹</button>
          <button class="plain active-model" @click="page='model'" :title="s.model.name"><Cpu/><span>{{s.model.name || '未配置模型'}}</span></button>
          <button v-if="active" class="push round" :disabled="!!pending" aria-label="停止查找" title="停止查找" @click="perform('stop')"><Square fill="currentColor"/></button>
          <button v-else class="push round" :disabled="!!needs || !draft.trim() || !!pending" aria-label="发送" title="发送" @click="send"><ArrowUp/></button>
        </div>
      </div>
      <small>本机查找不会发送到微信。模型将收到问题、候选文件信息{{s.model.allowPreview?'和按需读取的正文片段':''}}。</small>
    </div>
  </section>
</template>
