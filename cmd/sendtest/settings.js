"use strict";
const $ = id => document.getElementById(id);
const headers = {"X-Panel-Key": location.hash.slice(1)};
const connections = {
  unbound: "未绑定", connecting: "连接中", online: "微信已连接", reconnecting: "正在重连",
  expired: "绑定失效", error: "连接异常", stopped: "已停止"
};
const stages = {idle: "等待任务", working: "正在查找", uploading: "正在上传", submitting: "提交附件中", reporting: "正在汇报结果"};
let dirty = false, busy = false, disconnected = false, revision = 0;
let modelDirty = false, savedModel = {};

function updateKeyHint() {
  const same = savedModel.BaseURL === $("baseURL").value.trim();
  $("apiKey").placeholder = savedModel.HasKey ?
    (same ? "已加密保存，留空沿用" : "地址已变更，不沿用原密钥") :
    "服务无需密钥时留空";
}

function renderModel(m) {
  savedModel = m;
  $("mode").textContent = modelDirty ? "尚未保存" :
    m.Name ? (m.AllowPreview ? "已启用 · 可读正文" : "已启用 · 仅文件信息") : "未配置";
  $("lookup").textContent = m.Name ?
    "向 ClawBot 描述文件，默认发送首选附件。说“只列出”可先看列表，再按编号取件。" :
    "请先配置并保存模型，未配置时不会查找或发送文件。";
  $("clearModel").hidden = !m.Name;
  if (!modelDirty) {
    $("baseURL").value = m.BaseURL;
    $("model").value = m.Name;
    $("preview").checked = m.AllowPreview;
  }
  updateKeyHint();
}

function render(s) {
  renderModel(s.Model);
  $("scope").textContent = s.Root;
  $("connection").textContent = connections[s.Connection] || "未连接";
  $("connection").classList.toggle("online", s.Connection === "online");
  $("login").hidden = s.Bound;
  $("logout").hidden = !s.Bound;
  $("login").textContent = s.Scanning ? "刷新二维码" : "获取二维码";
  $("scanError").textContent = s.Error;
  $("scanError").hidden = !s.Error;
  $("pair").hidden = !s.NeedPIN;
  if (!s.NeedPIN) $("pin").value = "";
  $("art").hidden = Boolean(s.QR);
  $("qr").hidden = !s.QR;
  if (!s.QR) $("qr").removeAttribute("src");
  else if ($("qr").src !== s.QR) $("qr").src = s.QR;
  $("bindTitle").textContent = s.Bound ? "已绑定微信" : s.Scanning ? "等待确认" : "绑定微信";
  $("bindHint").textContent =
    s.Connection === "expired" ? "请先解除本机绑定，再重新扫码。" :
    s.Bound ? "仅处理绑定账号发来的文字消息。关闭此页不会中断发送。" :
    s.NeedPIN ? "微信要求配对，请输入手机显示的配对码。" :
    s.QR ? "请用自己的微信扫码，并在手机上确认绑定。" :
    s.Scanning ? "正在获取二维码…" : "请先确认授权目录中的文件可以外发。";
  if (!dirty) $("limit").value = s.MaxMiB;
  $("stage").textContent = stages[s.Stage] || stages.idle;
  $("waiting").textContent = s.Waiting;
  $("transfer").hidden = !s.Name;
  $("name").textContent = s.Name;
  const pct = s.Size > 0 ? Math.min(100, Math.floor(100 * s.Bytes / s.Size)) : 0;
  $("bar").value = pct;
  $("bytes").textContent = (s.Bytes / 1048576).toFixed(2) + " / " + (s.Size / 1048576).toFixed(2) + " MiB · " + pct + "%";
  $("last").textContent = s.Last ? "最近结果　" + s.Last : "还没有发送记录";
}

async function refresh() {
  const current = revision;
  try {
    const res = await fetch("/status", {headers, signal: AbortSignal.timeout(5000)});
    if (!res.ok) throw new Error();
    const state = await res.json();
    if (current !== revision) return;
    if (disconnected) $("notice").textContent = "";
    disconnected = false;
    render(state);
    $("save").disabled = $("saveModel").disabled = $("testModel").disabled = $("clearModel").disabled = false;
  } catch {
    if (current !== revision) return;
    disconnected = true;
    $("connection").classList.remove("online");
    $("connection").textContent = "本机连接中断";
    $("notice").textContent = "请确认联调程序正在运行，并从终端重新打开完整链接。";
    $("save").disabled = $("saveModel").disabled = $("testModel").disabled = $("clearModel").disabled = true;
    $("qr").hidden = true;
    $("qr").removeAttribute("src");
    $("pin").value = "";
    $("login").hidden = $("logout").hidden = $("pair").hidden = true;
  }
}

async function update(path, params = {}) {
  if (busy) return;
  busy = true;
  revision++;
  const controls = document.querySelectorAll("button,input");
  controls.forEach(el => el.disabled = true);
  const isModel = path.startsWith("/model");
  const feedback = isModel ? $("modelNote") : $("notice");
  feedback.textContent = path === "/model/test" ? "正在测试模型的工具调用能力…" : "";
  feedback.classList.remove("error");
  try {
    const res = await fetch(path, {
      method: "POST", headers, body: new URLSearchParams(params), signal: AbortSignal.timeout(15000)
    });
    if (!res.ok) {
      feedback.classList.add("error");
      feedback.textContent = await res.text() || "操作失败，请刷新页面重试。";
    } else if (path === "/model/test") {
      feedback.textContent = "连接成功，模型支持工具调用。" + (modelDirty ? "请保存以应用更改。" : "");
    } else if (isModel) {
      $("apiKey").value = "";
      modelDirty = false;
      feedback.textContent = path === "/model/clear" ? "已清除模型配置，取件已暂停。" : "已保存，新请求将使用此模型。";
    } else if (path === "/limit") {
      dirty = false;
      $("saved").textContent = "已保存";
    }
  } catch {
    feedback.classList.add("error");
    feedback.textContent = "未收到操作结果，请检查本机服务状态。";
  } finally {
    controls.forEach(el => el.disabled = false);
    await refresh();
    busy = false;
  }
}

$("modelForm").oninput = e => {
  modelDirty = true;
  $("mode").textContent = "尚未保存";
  $("modelNote").textContent = "";
  if (e.target === $("baseURL")) {
    $("apiKey").value = "";
    $("preview").checked = false;
    updateKeyHint();
  }
};
$("modelForm").onsubmit = e => {
  e.preventDefault();
  const test = e.submitter === $("testModel");
  update(test ? "/model/test" : "/model", {
    baseURL: $("baseURL").value, model: $("model").value,
    apiKey: $("apiKey").value, allowPreview: $("preview").checked ? "yes" : "no"
  });
};
$("clearModel").onclick = () => {
  if (confirm("确认删除此目录的模型配置和密钥？重新配置前将暂停取件。")) {
    update("/model/clear", {confirm: "yes"});
  }
};
$("login").onclick = () => update("/login");
$("logout").onclick = () => {
  if (confirm("将清除本机微信凭据和待处理请求，保留模型设置。微信端的绑定关系不会自动删除。确认继续吗？")) {
    update("/logout", {confirm: "yes"});
  }
};
$("pair").onsubmit = e => {
  e.preventDefault();
  update("/pin", {pin: $("pin").value});
  $("pin").value = "";
};
$("limit").oninput = () => {
  dirty = true;
  $("saved").textContent = "";
};
$("settings").onsubmit = e => {
  e.preventDefault();
  update("/limit", {limit: $("limit").value});
};
(async function poll() {
  if (!busy) await refresh();
  setTimeout(poll, 1000);
})();
