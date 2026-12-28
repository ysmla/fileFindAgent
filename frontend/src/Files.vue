<script setup lang="ts">
import { computed, ref } from 'vue'
import { FolderPlus, FolderClosed, FolderMinus, Trash2, RefreshCw, HardDrive, Plus, ArrowRight, ChevronRight, FolderLock, Shield, LoaderCircle, CircleCheck, CircleAlert } from 'lucide-vue-next'
import { page, perform, pending, confirmAction, notify, indexing, type State } from './bridge'
import Mark from './Mark.vue'

const {s} = defineProps<{s:State}>()
const roots = ref(s.roots.map(r=>({...r})))
const deny = ref([...s.deny])
const dirty = computed(()=>JSON.stringify([roots.value,deny.value])!==JSON.stringify([s.roots,s.deny]))
const admin = computed(()=>s.adminIndex ?? {drive:'',busy:false,message:'',failed:false})
const requesting = ref('')
function canSupplement(v: State['volumes'][number]) {
  return v.canSupplement && (v.state==='partial' || v.state==='catching_up') && v.gapCount>0
}
async function supplement(drive:string) {
  const confirmed = await confirmAction(
    '为 '+drive[0]+' 盘获取管理员权限？',
    'Windows 将请求管理员批准。仅本次补查授权范围内的目录和文件元数据，不读取正文，也不提升微信取件权限。文件仍按普通账户权限复核，部分受保护目录仍可能无法访问。',
    '继续授权'
  )
  if (!confirmed) return
  if (dirty.value || admin.value.busy || !s.volumes.some(v=>v.drive===drive && canSupplement(v))) {
    notify('磁盘状态已变化，请检查索引状态。',true)
    return
  }
  requesting.value=drive
  try { await perform('adminIndex',{drive}) }
  finally { requesting.value='' }
}
async function add(excluded=false) {
  const path = await perform('pickFolder')
  if (typeof path!=='string' || !path) return
  if ([...roots.value.map(r=>r.path),...deny.value].some(p=>p.toLowerCase()===path.toLowerCase())) {
    notify('这个文件夹已经在列表里。',true)
    return
  }
  if (excluded) deny.value.push(path)
  else roots.value.push({path,send:false})
}
function removeRoot(i:number) {
  const prefix = roots.value[i].path.toLowerCase().replace(/\\$/, '') + '\\'
  roots.value.splice(i,1)
  deny.value = deny.value.filter(path=>!path.toLowerCase().startsWith(prefix))
}
async function save() {
  if (dirty.value) {
    if (s.roots.length && !await confirmAction('更新文件权限？','保存将重建索引，并清除本地对话和微信旧任务。微信可访问已勾选的文件夹，取件时会自动发送首选文件。','确认保存')) return
    if (!await perform('saveRoots',{roots:roots.value,deny:deny.value},'文件权限已更新')) return
  }
  if (!s.onboarded) page.value='model'
}
</script>
<template>
  <header>
    <h1>{{s.onboarded?'文件管理':'选择文件夹'}}</h1>
    <p>选择允许查找的文件夹。开启「微信取件」后，绑定的微信也能查询该目录并自动收取首选文件。</p>
  </header>
  <div class="section-head">
    <h2>查找范围</h2>
    <button v-if="roots.length" @click="add()" :disabled="!!pending"><FolderPlus/>添加文件夹</button>
  </div>
  <section class="panel">
    <div v-if="!roots.length" class="empty select-folder">
      <Mark hero/>
      <button class="primary" @click="add()" :disabled="!!pending"><FolderPlus/>添加文件夹</button>
      <small>可选择本机文件夹或磁盘，保存后开始索引。</small>
    </div>
    <div class="row" v-for="(root,i) in roots" :key="root.path">
      <FolderClosed/>
      <span class="grow mono">{{root.path}}</span>
      <label class="check"><input type="checkbox" role="switch" v-model="root.send" :disabled="!!pending">微信取件</label>
      <button class="icon danger" title="移除文件夹" aria-label="移除文件夹" :disabled="!!pending" @click="removeRoot(i)"><Trash2/></button>
    </div>
  </section>
  <div v-if="roots.length || deny.length" class="section-head">
    <h2>排除子目录</h2>
    <button class="plain" @click="add(true)" :disabled="!!pending||!roots.length"><Plus/>添加排除项</button>
  </div>
  <section v-if="roots.length || deny.length" class="panel">
    <p v-if="!deny.length" class="row">排除的文件夹不会被查找或发送。</p>
    <div class="row" v-for="(path,i) in deny" :key="path">
      <FolderMinus/><span class="grow mono">{{path}}</span>
      <button class="icon danger" title="移除排除项" aria-label="移除排除项" @click="deny.splice(i,1)" :disabled="!!pending"><Trash2/></button>
    </div>
  </section>
  <div v-if="roots.length || dirty" class="actions">
    <small v-if="dirty">尚未保存</small>
    <button class="primary" :disabled="!!pending || admin.busy || (s.onboarded ? !dirty : !roots.length)" @click="save">
      {{s.onboarded?'保存文件权限':dirty?'保存并继续':'下一步'}}<ArrowRight v-if="!s.onboarded"/>
    </button>
  </div>
  <template v-if="s.volumes.length && s.onboarded">
    <div class="section-head"><h2>磁盘索引</h2></div>
    <section class="panel">
      <div class="volume" v-for="v in s.volumes" :key="v.drive">
        <div class="row">
          <HardDrive/>
          <div class="grow">
            <strong>{{v.drive}}　{{indexing[v.state] || '未就绪'}} · {{v.files.toLocaleString()}} 个文件</strong>
            <small v-if="v.state==='offline'" class="danger">请重新连接磁盘，当前无法检索此盘。</small>
            <small v-else-if="v.state==='unavailable'" class="danger">所选根目录无法读取。请检查路径和访问权限，或改选可读的文件夹。</small>
            <small v-else-if="v.state==='partial'">已跳过 {{v.gapCount.toLocaleString()}} 个目录，其余已索引文件仍可查找。</small>
            <small v-else>待处理 {{v.pending}}　跳过条目 {{v.skipped}}　错误 {{v.errors}}</small>
            <small v-if="v.supplemented">另补充了 {{v.supplemented.toLocaleString()}} 个文件的元数据，检索时仍会复核普通账户的读取权限。</small>
          </div>
          <button v-if="canSupplement(v)" :disabled="!!pending||dirty||admin.busy" @click="supplement(v.drive)"
            :title="dirty?'请先保存文件权限':'仅本次补查受限子目录的元数据'"><Shield/>获取管理员权限</button>
          <button class="plain" @click="perform('rebuild',{drive:v.drive},'已开始重建索引')" :disabled="!!pending||dirty||admin.busy||v.state==='building'||v.state==='offline'"><RefreshCw/>重建索引</button>
        </div>
        <p v-if="requesting===v.drive || (admin.drive===v.drive && (admin.busy || admin.message))"
           class="admin-result" :class="{danger:!requesting && admin.failed}" role="status">
          <LoaderCircle v-if="requesting || admin.busy" class="spin"/>
          <CircleAlert v-else-if="admin.failed"/><CircleCheck v-else/>
          {{requesting?'正在请求管理员权限…':admin.message || '正在补充索引…'}}
        </p>
        <details v-if="v.gapCount" class="gaps">
          <summary><FolderLock/>未索引目录（{{v.gapCount.toLocaleString()}}）<ChevronRight class="chev"/></summary>
          <small v-if="v.gaps.length < v.gapCount">仅显示前 {{v.gaps.length}} 个目录</small>
          <ul :aria-label="v.drive+' 未索引目录'">
            <li v-for="gap in v.gaps" :key="gap.path">
              <bdi class="mono">{{gap.path}}</bdi><small>{{gap.reason}}</small>
            </li>
          </ul>
        </details>
      </div>
    </section>
  </template>
</template>
