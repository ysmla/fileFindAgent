<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { MessagesSquare, QrCode, LoaderCircle, RefreshCw, ArrowRight, FolderClosed } from 'lucide-vue-next'
import { page, perform, pending, confirmAction, connections, type State } from './bridge'
const {s}=defineProps<{s:State}>()
defineEmits(['finish'])
const w = computed(()=>s.wechat)
const code=ref('')
const canSend=computed(()=>s.roots.filter(r=>r.send))
watch(()=>w.value.needPIN, needed=>{if (!needed) code.value=''})
async function logout() {
  if (await confirmAction('解除本机绑定？','将移除本机微信凭据和待处理请求。微信侧的绑定请在手机上管理。','解除绑定')) await perform('logout')
}
async function pin() {
  if (await perform('pin',{pin:code.value})) code.value=''
}
</script>
<template>
  <header>
    <h1>{{s.onboarded?'微信连接':'绑定微信（可选）'}}</h1>
    <p>绑定后，可通过手机微信向 ClawBot 描述需要的文件。电脑需保持唤醒、联网，并运行本程序。</p>
  </header>
  <section class="panel wechat">
    <img v-if="w.qr && !w.bound && !w.needPIN" :src="w.qr" alt="微信绑定二维码">
    <LoaderCircle class="spin" v-else-if="!w.bound && w.scanning && !w.needPIN"/>
    <MessagesSquare v-else/>
    <h2>{{w.bound ? '微信'+(s.paused?'已暂停':connections[w.connection]) : w.needPIN ? '输入配对码' : w.qr ? '使用微信扫码并在手机上确认' : w.scanning ? '正在获取二维码…' : '绑定个人微信'}}</h2>
    <p v-if="w.error || w.connection==='expired'" role="alert" class="danger">{{w.error || '请先解除本机绑定，再重新扫码。'}}</p>
    <p v-else-if="s.paused">微信服务已暂停，可在运行概览中恢复。</p>
    <p v-else-if="w.bound">仅处理绑定账号发来的文字请求。</p>
    <p v-else-if="!w.scanning">无需在电脑上登录微信。只用本机查找时可跳过绑定。</p>
    <small v-if="w.bound && w.ownerHint">绑定标识 {{w.ownerHint}}</small>
    <button class="danger" v-if="w.bound" :disabled="!!pending" @click="logout">解除本机绑定</button>
    <template v-else-if="!s.paused">
      <form v-if="w.needPIN" @submit.prevent="pin" class="pin">
        <input required v-model.trim="code" autocomplete="one-time-code" placeholder="手机显示的配对码" maxlength="64" aria-label="微信配对码">
        <button class="primary" :disabled="!!pending">确认</button>
      </form>
      <button v-else :class="{primary:!w.scanning}" :disabled="!!pending" @click="perform('login')">
        <RefreshCw v-if="w.scanning"/><QrCode v-else/>{{w.scanning?'刷新二维码':'获取二维码'}}
      </button>
      <button v-if="w.scanning" class="plain" :disabled="!!pending" @click="perform('cancelLogin')">取消登录</button>
    </template>
  </section>
  <div class="row">
    <FolderClosed/>
    <p class="grow">{{canSend.length ? '已授权 '+canSend.length+' 个文件夹。取件时自动发送首选文件。' : '尚未开启微信取件。请在文件管理中授权。'}}</p>
    <button class="plain" @click="page='files'">管理权限</button>
  </div>
  <div class="actions" v-if="!s.onboarded">
    <button class="primary" :disabled="!!pending" @click="$emit('finish')">{{w.bound?'完成设置':'暂不绑定，开始查找'}}<ArrowRight/></button>
  </div>
</template>
