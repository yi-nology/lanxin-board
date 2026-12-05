// 蓝信关注看板前端（ES module）。纯函数导出给 node --test。
const TOKEN_KEY = 'lanxin-board-token';

export function splitLinks(text) {
  const re = /https?:\/\/[^\s]+/g;
  const out = [];
  let last = 0;
  let m;
  while ((m = re.exec(text)) !== null) {
    if (m.index > last) out.push({ type: 'text', value: text.slice(last, m.index) });
    out.push({ type: 'link', value: m[0] });
    last = m.index + m[0].length;
  }
  if (last < text.length) out.push({ type: 'text', value: text.slice(last) });
  return out.length ? out : [{ type: 'text', value: '' }];
}

export function timeAgo(iso, now = Date.now()) {
  const t = Date.parse(iso);
  if (!t) return '';
  const diff = Math.max(0, now - t);
  const min = Math.floor(diff / 60000);
  if (min < 1) return '刚刚';
  if (min < 60) return `${min} 分钟前`;
  const hours = Math.floor(min / 60);
  if (hours < 24) return `${hours} 小时前`;
  return `${Math.floor(hours / 24)} 天前`;
}

// 同步失败横幅文案：空/空白输入不显示；其余只拼接前缀，保留原文（仅 trim）。
export function syncErrorText(lastErr) {
  if (!lastErr) return '';
  const text = String(lastErr).trim();
  if (!text) return '';
  return `同步失败：${text}`;
}

function token() {
  const fromHash = new URLSearchParams(location.hash.slice(1)).get('k');
  if (fromHash) {
    localStorage.setItem(TOKEN_KEY, fromHash);
    history.replaceState(null, '', location.pathname + location.search);
    return fromHash;
  }
  return localStorage.getItem(TOKEN_KEY) || '';
}

async function api(path, opts = {}) {
  const res = await fetch(path, {
    ...opts,
    headers: { 'Content-Type': 'application/json', 'X-Board-Token': token(), ...(opts.headers || {}) },
  });
  let body = {};
  try {
    body = await res.json();
  } catch {
    body = {};
  }
  if (!res.ok || body.code !== 0) throw new Error(body.message || `HTTP ${res.status}`);
  return body.data;
}

const el = (tag, cls, text) => {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text !== undefined) n.textContent = text;
  return n;
};

// 服务端 store.Item/AuthStatus 已有 snake_case json tag；这里的双形态读取是
// 防御性兼容（旧构建/其他消费者可能仍输出 PascalCase），以 snake_case 优先。
function pick(obj, keys) {
  if (!obj || typeof obj !== 'object') return undefined;
  for (const k of keys) {
    const v = obj[k];
    if (v !== undefined && v !== null) return v;
  }
  return undefined;
}

function normItem(raw) {
  const it = raw || {};
  return {
    id: String(pick(it, ['id', 'ID']) || ''),
    kind: String(pick(it, ['kind', 'Kind']) || ''),
    chatID: String(pick(it, ['chat_id', 'chatID', 'ChatID']) || ''),
    chatName: String(pick(it, ['chat_name', 'chatName', 'ChatName']) || ''),
    isGroup: Boolean(pick(it, ['is_group', 'isGroup', 'IsGroup'])),
    title: String(pick(it, ['title', 'Title']) || ''),
    snippet: String(pick(it, ['snippet', 'Snippet']) || ''),
    severity: String(pick(it, ['severity', 'Severity']) || ''),
    count: Number(pick(it, ['count', 'Count']) || 0) || 0,
    lastSeen: pick(it, ['last_seen', 'lastSeen', 'LastSeen']) || '',
  };
}

function normAuth(raw) {
  const a = raw || {};
  return {
    staffID: String(pick(a, ['staff_id', 'staffID', 'StaffID']) || ''),
    refreshExpiry: pick(a, ['refresh_token_expiry', 'refreshTokenExpiry', 'RefreshTokenExpiry']) || '',
    needsAuth: Boolean(pick(a, ['needs_auth', 'needsAuth', 'NeedsAuth'])),
  };
}

function normMessage(raw) {
  const m = raw || {};
  return {
    chatName: String(pick(m, ['chat_name', 'chatName', 'ChatName']) || ''),
    sender: String(pick(m, ['sender', 'Sender']) || ''),
    sendTime: pick(m, ['send_time', 'sendTime', 'SendTime']) || '',
    text: String(pick(m, ['text', 'Text']) || ''),
  };
}

function normState(raw) {
  const s = raw || {};
  const counts = s.counts || s.Counts || {};
  const sync = s.sync || s.Sync || {};
  const items = s.items || s.Items;
  return {
    counts: {
      attention: Number(pick(counts, ['attention', 'Attention']) || 0) || 0,
      pending: Number(pick(counts, ['pending', 'Pending']) || 0) || 0,
    },
    items: Array.isArray(items) ? items.map(normItem) : [],
    auth: normAuth(s.auth || s.Auth),
    sync: {
      lastTick: pick(sync, ['lastTick', 'LastTick']) || '',
      lastErr: String(pick(sync, ['lastErr', 'LastErr']) || ''),
    },
  };
}

// 一切动态文本经 textContent / createTextNode；链接仅来自 splitLinks 白名单。
function appendRichText(container, text) {
  for (const seg of splitLinks(text || '')) {
    if (seg.type === 'link') {
      const a = document.createElement('a');
      a.textContent = seg.value;
      a.href = seg.value;
      a.rel = 'noopener noreferrer';
      a.target = '_blank';
      container.appendChild(a);
    } else if (seg.value) {
      container.appendChild(document.createTextNode(seg.value));
    }
  }
}

function renderMessageText(container, text) {
  const div = el('div', 'snippet');
  appendRichText(div, text || '[非文本消息]');
  container.appendChild(div);
}

function fmtTime(iso) {
  if (!iso) return '';
  const t = Date.parse(iso);
  if (!t) return '';
  const d = new Date(t);
  if (d.getUTCFullYear() <= 1) return '';
  const pad = n => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

const REVOKE_WINDOW_MS = 2 * 60 * 1000;

// R22：快捷回复成功后 2 分钟内可撤回。提示挂在常驻容器上，短于一次状态
// 刷新周期也不会被卡片重渲染冲掉；到时或撤回成功后自行移除。
function addRevokeNotice(info) {
  const bar = document.getElementById('revoke-bar');
  if (!bar) return;
  const box = el('div', 'revoke-notice');
  box.appendChild(el('span', null, `已回复「${info.chatName || info.chatID}」`));
  const btn = el('button', null, '撤回 (120)');
  box.appendChild(btn);
  bar.appendChild(box);
  const deadline = Date.now() + REVOKE_WINDOW_MS;
  let done = false;
  const finish = () => {
    if (done) return;
    done = true;
    clearInterval(timer);
    box.remove();
  };
  const timer = setInterval(() => {
    const left = Math.ceil((deadline - Date.now()) / 1000);
    if (left <= 0) {
      finish();
      return;
    }
    btn.textContent = `撤回 (${left})`;
  }, 1000);
  btn.onclick = async () => {
    if (done) return;
    btn.disabled = true;
    try {
      await api('/api/revoke', {
        method: 'POST',
        body: JSON.stringify({ msgID: info.msgID, chatID: info.chatID, isGroup: info.isGroup }),
      });
      finish();
    } catch (e) {
      btn.disabled = false;
      alert('撤回失败：' + e.message);
    }
  };
}

function appendCard(parent, item, opts = {}) {
  const card = el('div', 'card' + (item.severity === 'high' ? ' high' : ''));
  card.appendChild(el('div', 'title', item.title || item.chatName));
  card.appendChild(el('div', 'meta', `${item.chatName || ''} · ${timeAgo(item.lastSeen)} · ${item.kind}${item.count > 1 ? ' ×' + item.count : ''}`));
  if (item.snippet) {
    const snip = el('div', 'snippet');
    appendRichText(snip, item.snippet);
    card.appendChild(snip);
  }
  const actions = el('div', 'actions');
  if (item.kind === 'pending' && opts.quickReply) {
    const input = el('textarea');
    input.dataset.itemId = item.id; // 供 render() 刷新前后按条目标识找回草稿
    input.placeholder = '快捷回复（群聊需再确认）';
    const send = el('button', null, '发送');
    send.onclick = async () => {
      if (!input.value.trim()) return;
      if (item.isGroup && !confirm(`发送到群「${item.chatName}」？\n\n${input.value}`)) return;
      send.disabled = true;
      try {
        const data = await api('/api/reply', {
          method: 'POST',
          body: JSON.stringify({
            chatID: item.chatID,
            chatName: item.chatName,
            isGroup: item.isGroup,
            text: input.value,
            confirm: true,
          }),
        });
        send.textContent = '已发送';
        input.disabled = true;
        if (data && data.msgID) {
          addRevokeNotice({ msgID: data.msgID, chatID: item.chatID, chatName: item.chatName, isGroup: item.isGroup });
        }
      } catch (e) {
        send.disabled = false;
        alert('发送失败：' + e.message);
      }
    };
    actions.appendChild(input);
    actions.appendChild(send);
  }
  const dismiss = el('button', null, '忽略');
  dismiss.onclick = () => api(`/api/items/${encodeURIComponent(item.id)}/dismiss`, { method: 'POST', body: '{}' })
    .then(() => refresh()).catch(e => alert(e.message));
  const done = el('button', null, '已处理');
  done.onclick = () => api(`/api/items/${encodeURIComponent(item.id)}/done`, { method: 'POST', body: '{}' })
    .then(() => refresh()).catch(e => alert(e.message));
  actions.appendChild(dismiss);
  actions.appendChild(done);
  card.appendChild(actions);
  parent.appendChild(card);
}

let state = { counts: {}, items: [], auth: null, sync: null };

async function refresh() {
  try {
    state = normState(await api('/api/state'));
    render();
    setStatus('');
  } catch (e) {
    setStatus('加载失败：' + e.message);
  }
}

function render() {
  const counts = document.getElementById('counts');
  counts.replaceChildren(
    el('div', 'card', `需要关注 ${state.counts.attention || 0} · 需要回复 ${state.counts.pending || 0}`),
  );
  const attention = document.getElementById('attention-list');
  attention.replaceChildren();
  state.items.filter(i => i.kind === 'alert' || i.kind === 'mention').forEach(i => appendCard(attention, i));
  const pending = document.getElementById('pending-list');
  // 刷新会 replaceChildren 重建卡片；先按条目 id 记住未发送的输入，重建后
  // 原样填回（仅内存，不写 localStorage）。已发送/禁用的 textarea 不算草稿。
  const drafts = new Map();
  pending.querySelectorAll('textarea[data-item-id]').forEach(t => {
    if (t.disabled || !t.dataset.itemId || !t.value) return;
    drafts.set(t.dataset.itemId, t.value);
  });
  pending.replaceChildren();
  state.items.filter(i => i.kind === 'pending').forEach(i => appendCard(pending, i, { quickReply: true }));
  if (drafts.size) {
    pending.querySelectorAll('textarea[data-item-id]').forEach(t => {
      const v = drafts.get(t.dataset.itemId);
      if (v === undefined) return;
      t.value = v;
      const send = t.parentElement && t.parentElement.querySelector('button');
      if (send) send.disabled = false; // 恢复的草稿必须仍可发送
    });
  }
  const auth = state.auth || {};
  document.getElementById('auth-status').textContent =
    `refresh 到期：${fmtTime(auth.refreshExpiry) || '-'}；${auth.needsAuth ? '需要重新授权' : '正常'}`;
  const banner = document.getElementById('auth-banner');
  if (auth.needsAuth) {
    banner.textContent = '蓝信授权即将/已经过期，请到「设置」重新授权。';
    banner.classList.remove('hidden');
  } else {
    banner.classList.add('hidden');
  }
  const syncBanner = document.getElementById('sync-banner');
  const syncText = syncErrorText(state.sync && state.sync.lastErr);
  syncBanner.textContent = syncText;
  syncBanner.classList.toggle('hidden', !syncText);
}

function setStatus(text) {
  document.getElementById('status').textContent = text;
}

async function loadActivity() {
  const list = document.getElementById('activity-list');
  list.replaceChildren();
  try {
    const msgs = await api('/api/activity?days=2');
    (Array.isArray(msgs) ? msgs : []).map(normMessage).forEach(m => {
      const card = el('div', 'card');
      card.appendChild(el('div', 'meta', `${m.chatName} · ${m.sender} · ${timeAgo(m.sendTime)}`));
      renderMessageText(card, m.text);
      list.appendChild(card);
    });
  } catch (e) {
    list.replaceChildren(el('div', 'muted', '加载失败：' + e.message));
  }
}

const SSE_REPLAY_WINDOW_MS = 800;
const SSE_DEBOUNCE_MS = 150;
let refreshTimer = 0;
let replayTimer = 0;
let replaying = false;

// 状态刷新合并：一次回放/突发里的多条事件只落一次 /api/state。
function refreshDebounced() {
  clearTimeout(refreshTimer);
  refreshTimer = setTimeout(refresh, SSE_DEBOUNCE_MS);
}

function connectSSE() {
  const es = new EventSource(`/api/events?k=${encodeURIComponent(token())}`);
  // 重连后的 EventSource 没有 Last-Event-ID，服务端会重放整圈 ring（最多
  // 256 条）。窗口期内不逐条 refresh，窗口结束统一刷新一次；窗口内到达的
  // 实时事件也被这次 refresh 覆盖。
  replaying = true;
  clearTimeout(replayTimer);
  replayTimer = setTimeout(() => {
    replaying = false;
    refresh();
  }, SSE_REPLAY_WINDOW_MS);
  const onState = () => {
    if (replaying) return;
    refreshDebounced();
  };
  // 事件名与 internal/events 的 hub.Emit("state", …) 绑定：服务端写出
  // `event: state`，浏览器只把无事件名的帧派发给 onmessage。
  es.addEventListener('state', onState);
  es.onmessage = onState; // fallback：兼容无 event 名的帧
  es.onerror = () => {
    es.close();
    clearTimeout(replayTimer);
    replaying = false;
    setTimeout(connectSSE, 5000);
  };
}

function boot() {
  document.querySelectorAll('nav button').forEach(btn => {
    btn.onclick = () => {
      document.querySelectorAll('nav button').forEach(b => b.classList.toggle('active', b === btn));
      document.querySelectorAll('.tab').forEach(t => t.classList.add('hidden'));
      document.getElementById('tab-' + btn.dataset.tab).classList.remove('hidden');
      if (btn.dataset.tab === 'activity') loadActivity();
    };
  });
  document.getElementById('reauth').onclick = () => api('/api/auth/reauthorize', { method: 'POST', body: '{}' })
    .then(data => alert(data && data.started ? '已发起授权，请在弹出的浏览器里完成' : 'daemon 未装配重授权流程'))
    .catch(e => alert(e.message));
  document.getElementById('scan-now').onclick = () => api('/api/scan', { method: 'POST', body: '{}' })
    .then(() => refresh()).catch(e => alert(e.message));
  document.getElementById('scan-full').onclick = () => api('/api/scan', { method: 'POST', body: JSON.stringify({ fullDays: 7 }) })
    .then(() => refresh()).catch(e => alert(e.message));
  refresh();
  connectSSE();
  setInterval(refresh, 30000);
}

if (typeof document !== 'undefined') boot();
