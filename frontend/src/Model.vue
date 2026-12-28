<script setup lang="ts">
import { computed, reactive } from 'vue'
import { ArrowRight, LoaderCircle, Unplug, FileSearch } from 'lucide-vue-next'
import { page, perform, pending, confirmAction, type State } from './bridge'
const {s}=defineProps<{s:State}>()
const fields = () => ({baseURL:s.model.baseURL, name:s.model.name, allowPreview:s.model.allowPreview, apiKey:''})
const draft = reactive(fields())
const dirty = computed(()=>JSON.stringify(draft)!==JSON.stringify(fields()))
const hint = computed(()=>s.model.hasKey ?
  (draft.baseURL.trim()===s.model.baseURL?'已加密保存，留空沿用':'地址已更改，请重新填写密钥') : '服务无需密钥时可留空')
async function save() {
  if (dirty.value) {
    if (s.model.name && !await confirmAction('更新模型配置？','保存后会清除本地对话和微信旧任务。','确认保存')) return
    if (!await perform('saveModel',draft,'模型配置已保存')) return
    Object.assign(draft,fields())
  }
  if (!s.onboarded) page.value='wechat'
}
async function clear() {
  if (await confirmAction('清除配置和密钥？','重新配置模型前将无法使用智能查找和微信取件。当前对话和微信旧任务也会清除。','清除配置')
    && await perform('clearModel',{},'已清除模型配置')) Object.assign(draft,fields())
}
</script>
<template>
  <header>
    <h1>{{s.onboarded?'模型配置':'连接模型'}}</h1>
    <p>选择支持工具调用的 OpenAI 兼容服务。模型将收到用户问题、近期对话和候选文件信息。</p>
  </header>
  <form autocomplete="off" @submit.prevent="save">
    <fieldset class="panel fields" :disabled="!!pending">
      <label>API 地址
        <input type="url" v-model.trim="draft.baseURL" required placeholder="https://api.example.com/v1" spellcheck="false"
          @input="draft.apiKey='';draft.allowPreview=false">
      </label>
      <label>模型名称<input v-model.trim="draft.name" required placeholder="请输入模型 ID" spellcheck="false"></label>
      <label>API 密钥<input type="password" v-model="draft.apiKey" autocomplete="off" :placeholder="hint"></label>
      <label class="row check">
        <FileSearch/>
        <span class="grow">允许按需读取正文<small>开启后，模型可获取授权范围内 PDF、DOCX 及文本文件的正文片段。</small></span>
        <input type="checkbox" role="switch" v-model="draft.allowPreview">
      </label>
    </fieldset>
    <div class="actions">
      <button type="button" v-if="s.model.name" class="plain danger left" :disabled="!!pending" @click="clear">清除配置</button>
      <button type="button" @click="perform('testModel',draft,'连接成功，模型支持工具调用。')" :disabled="!!pending || !draft.name || !draft.baseURL">
        <LoaderCircle v-if="pending==='testModel'" class="spin"/><Unplug v-else/>{{pending==='testModel'?'测试中…':'测试连接'}}
      </button>
      <button type="submit" class="primary" :disabled="!!pending || (s.onboarded && !dirty)">{{s.onboarded?'保存模型':dirty?'保存并继续':'下一步'}}<ArrowRight v-if="!s.onboarded"/></button>
    </div>
  </form>
</template>
