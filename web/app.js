// 蓝信关注看板前端（ES module）。纯函数导出给 node --test。
const TOKEN_KEY = 'lanxin-board-token';
const ATTENTION_PAGE = 60;
const ACTIVITY_PAGE = 80;
// 动态搜索固定查最近 30 天（daemon 默认保留期）的前 100 条；服务端仍会按
// 自身边界再夹一次。输入防抖避免每敲一个字都打一次 /api/search。
const ACTIVITY_SEARCH_DAYS = 30;
const ACTIVITY_SEARCH_LIMIT = 100;
const ACTIVITY_SEARCH_DEBOUNCE_MS = 300;
const REVOKE_WINDOW_MS = 2 * 60 * 1000;
const SSE_REPLAY_WINDOW_MS = 800;
const SSE_DEBOUNCE_MS = 150;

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

export function kindLabel(kind) {
  if (kind === 'alert') return '告警';
  if (kind === 'mention') return '@我';
  if (kind === 'follow') return '关注';
  if (kind === 'app') return '应用';
  if (kind === 'pending') return '待回复';
  return kind || '';
}

export function verdictLabel(verdict) {
  if (verdict === 'needs_reply') return '需回复';
  if (verdict === 'fyi') return '知会';
  if (verdict === 'closed') return '已结束';
  return '未分诊';
}

export function filterPendingByVerdict(items, verdict) {
  const list = Array.isArray(items) ? items : [];
  if (!verdict || verdict === 'all') return list.slice();
  if (verdict === 'none') return list.filter(i => !i.llmVerdict);
  return list.filter(i => i.llmVerdict === verdict);
}

// 重点：@我、关注对象、应用、私聊消息；用于从海量群告警中先看真正需要人的。
export function isImportantAttention(it) {
  if (!it) return false;
  return it.kind === 'mention' || it.kind === 'follow' || it.kind === 'app' || !it.isGroup;
}

// 关注列表筛选：kind 为 all/important/alert/mention/follow/app；q 匹配会话名、标题、摘要。
export function filterAttention(items, kind, q) {
  const keyword = String(q || '').trim().toLowerCase();
  return (Array.isArray(items) ? items : []).filter(it => {
    if (kind === 'important') {
      if (!isImportantAttention(it)) return false;
    } else if (kind && kind !== 'all' && it.kind !== kind) return false;
    if (!keyword) return true;
    return [it.chatName, it.title, it.snippet].some(v => String(v || '').toLowerCase().includes(keyword));
  });
}

// 关注列表排序：newest/oldest/chat。返回新数组，不改原数据。
export function sortAttention(items, mode) {
  const list = (Array.isArray(items) ? items : []).slice();
  const ts = it => Date.parse(it.lastSeen) || 0;
  if (mode === 'oldest') return list.sort((a, b) => ts(a) - ts(b));
  if (mode === 'chat') return list.sort((a, b) => String(a.chatName || '').localeCompare(String(b.chatName || ''), 'zh') || ts(b) - ts(a));
  if (mode === 'priority') {
    const rank = it => (it.kind === 'mention' ? 4 : it.kind === 'follow' ? 3 : it.kind === 'app' ? 2 : 0) + (it.severity === 'high' ? 1 : 0);
    return list.sort((a, b) => rank(b) - rank(a) || ts(b) - ts(a));
  }
  return list.sort((a, b) => ts(b) - ts(a));
}

// 动态按自然日分组；输入须为消息数组（可乱序）。返回 [{label, items}]，
// 组内消息按 sendTime 倒序，组间按该组最新一条消息的 sendTime 倒序（最接近
// 现在的自然日在前）。不能按“首次出现顺序”排——乱序输入会把旧日期顶到前面。
export function groupByDay(messages, now = Date.now()) {
  const dayKey = t => {
    const d = new Date(t);
    return `${d.getFullYear()}-${d.getMonth() + 1}-${d.getDate()}`;
  };
  const today = new Date(now);
  const yest = new Date(now);
  yest.setDate(yest.getDate() - 1);
  const groups = new Map();
  for (const m of (Array.isArray(messages) ? messages : [])) {
    const t = Date.parse(m.sendTime);
    const d = new Date(t);
    let label = `${d.getMonth() + 1} 月 ${d.getDate()} 日`;
    if (Number.isNaN(t)) label = '未知日期';
    else if (dayKey(t) === dayKey(today.getTime())) label = '今天';
    else if (dayKey(t) === dayKey(yest.getTime())) label = '昨天';
    if (!groups.has(label)) groups.set(label, []);
    groups.get(label).push(m);
  }
  const maxTs = items => items.reduce((max, m) => {
    const t = Date.parse(m.sendTime);
    return Number.isNaN(t) ? max : Math.max(max, t);
  }, Number.NEGATIVE_INFINITY);
  return [...groups.entries()]
    .map(([label, items]) => ({
      label,
      items: items.slice().sort((a, b) => (Date.parse(b.sendTime) || 0) - (Date.parse(a.sendTime) || 0)),
      maxTs: maxTs(items),
    }))
    .sort((a, b) => (a.maxTs === b.maxTs ? 0 : a.maxTs > b.maxTs ? -1 : 1))
    .map(({ label, items }) => ({ label, items }));
}

// 动态搜索关键词：只 trim。大小写折叠交给服务端（instr lower 只折叠 ASCII），
// 前端不做二次过滤，保证“搜索全部保留期”语义不被本地 2 天缓存限制。
export function searchQueryText(q) {
  return String(q || '').trim();
}

// 全保留期搜索路径；q 必须 URL 编码（中文、%、_ 等按字面传输）。
export function searchPath(q, days = ACTIVITY_SEARCH_DAYS, limit = ACTIVITY_SEARCH_LIMIT) {
  return `/api/search?q=${encodeURIComponent(searchQueryText(q))}&days=${days}&limit=${limit}`;
}

// 搜索结果标题：搜索“q”：N 条（最近 30 天）。
export function searchHeader(q, count, days = ACTIVITY_SEARCH_DAYS) {
  return `搜索“${searchQueryText(q)}”：${count} 条（最近 ${days} 天）`;
}

// 今日总结状态行：AI 成功显示“AI 已启用”，降级按原因显示规则摘要。
export function digestStatusText(res) {
  if (!res) return '尚未生成';
  if (res.llm_used) return res.cached ? 'AI 已启用（缓存）' : 'AI 已启用';
  switch (res.llm_status) {
    case 'disabled': return '规则摘要：AI 未开启';
    case 'budget': return '规则摘要：预算已用完';
    case 'error': return '规则摘要：调用失败';
    default: return '规则摘要';
  }
}

// 按钮文案：生成过一次后变为“重新生成”（force=true 跳过服务端缓存）。
export function digestButtonText(hasResult) {
  return hasResult ? '重新生成' : '生成总结';
}

// MCP 客户端配置片段：command/args 来自 /api/mcp/info（daemon 可执行文件）。
export function mcpConfigSnippet(info) {
  const command = String((info && info.command) || 'lanxin-board');
  const args = Array.isArray(info && info.args) && info.args.length ? info.args.map(String) : ['mcp'];
  return JSON.stringify({ mcpServers: { 'lanxin-board': { command, args } } }, null, 2);
}

export function shellQuote(value) {
  const s = String(value || '');
  if (/^[A-Za-z0-9_./:@%+=,-]+$/.test(s)) return s;
  return `'${s.replace(/'/g, `'\\''`)}'`;
}

export function mcpClaudeCommand(info) {
  const command = String((info && info.command) || 'lanxin-board');
  const args = Array.isArray(info && info.args) && info.args.length ? info.args.map(String) : ['mcp'];
  return `claude mcp add lanxin-board -- ${shellQuote(command)} ${args.map(shellQuote).join(' ')}`;
}

// 告警标题取自正文首行；展示摘要时去掉重复的标题前缀，避免同一句话出现两次。
export function snippetWithoutTitle(title, snippet) {
  const t = String(title || '').trim();
  const s = String(snippet || '').trim();
  if (!t || !s || s === t) return s === t ? '' : s;
  if (s.startsWith(t)) return s.slice(t.length).replace(/^[\s:：\-–—·|]+/, '').trim();
  return s;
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

function hasStoredToken() {
  try {
    return Boolean(localStorage.getItem(TOKEN_KEY));
  } catch {
    return false;
  }
}

let boardUnauthorized = false;
let refreshRetryTimer = 0;

async function api(path, opts = {}) {
  const { timeoutMs = 15000, ...fetchOpts } = opts;
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    const res = await fetch(path, {
      ...fetchOpts,
      signal: controller.signal,
      headers: { 'Content-Type': 'application/json', 'X-Board-Token': token(), ...(fetchOpts.headers || {}) },
    });
    let body = {};
    try {
      body = await res.json();
    } catch {
      body = {};
    }
    if (res.status === 401) {
      boardUnauthorized = true;
      if (typeof document !== 'undefined') renderBanners();
    } else if (res.ok && body.code === 0) {
      boardUnauthorized = false;
    }
    if (!res.ok || body.code !== 0) throw new Error(body.message || `HTTP ${res.status}`);
    return body.data;
  } catch (e) {
    if (e && e.name === 'AbortError') throw new Error('请求超时');
    if (e instanceof TypeError) throw new Error('无法连接看板后台服务，请确认看板程序正在运行后刷新页面');
    throw e;
  } finally {
    clearTimeout(timer);
  }
}

const el = (tag, cls, text) => {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text !== undefined) n.textContent = text;
  return n;
};

// 轻量 toast：替代阻塞式 alert，错误/成功都在右下角短暂停留。
function toast(text, type = 'info') {
  const bar = document.getElementById('toast-bar');
  if (!bar) return;
  const box = el('div', `toast ${type}`.trim(), String(text));
  box.onclick = () => box.remove();
  bar.appendChild(box);
  setTimeout(() => box.remove(), type === 'error' ? 6000 : 3500);
}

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
    llmVerdict: String(pick(it, ['llm_verdict', 'llmVerdict', 'LLMVerdict']) || ''),
    llmReason: String(pick(it, ['llm_reason', 'llmReason', 'LLMReason']) || ''),
    llmSuggestions: Array.isArray(pick(it, ['llm_suggestions', 'llmSuggestions', 'LLMSuggestions']))
      ? pick(it, ['llm_suggestions', 'llmSuggestions', 'LLMSuggestions']).map(String)
      : [],
  };
}

function normAuth(raw) {
  const a = raw || {};
  return {
    staffID: String(pick(a, ['staff_id', 'staffID', 'StaffID']) || ''),
    name: String(pick(a, ['name', 'Name']) || ''),
    userTokenExpiry: pick(a, ['user_token_expiry', 'userTokenExpiry', 'UserTokenExpiry']) || '',
    refreshExpiry: pick(a, ['refresh_token_expiry', 'refreshTokenExpiry', 'RefreshTokenExpiry']) || '',
    needsAuth: Boolean(pick(a, ['needs_auth', 'needsAuth', 'NeedsAuth'])),
  };
}

function normMessage(raw) {
  const m = raw || {};
  return {
    chatID: String(pick(m, ['chat_id', 'chatID', 'ChatID']) || ''),
    key: String(pick(m, ['key', 'Key']) || ''),
    chatName: String(pick(m, ['chat_name', 'chatName', 'ChatName']) || ''),
    isGroup: Boolean(pick(m, ['is_group', 'isGroup', 'IsGroup'])),
    sender: String(pick(m, ['sender', 'Sender']) || ''),
    senderIsMe: Boolean(pick(m, ['sender_is_me', 'senderIsMe', 'SenderIsMe'])),
    sendTime: pick(m, ['send_time', 'sendTime', 'SendTime']) || '',
    type: String(pick(m, ['type', 'Type']) || ''),
    text: String(pick(m, ['text', 'Text']) || ''),
  };
}

function normState(raw) {
  const s = raw || {};
  const counts = s.counts || s.Counts || {};
  const sync = s.sync || s.Sync || {};
  return {
    counts: {
      attention: Number(pick(counts, ['attention', 'Attention']) || 0) || 0,
      pending: Number(pick(counts, ['pending', 'Pending']) || 0) || 0,
      alert: Number(pick(counts, ['alert', 'Alert']) || 0) || 0,
      mention: Number(pick(counts, ['mention', 'Mention']) || 0) || 0,
      follow: Number(pick(counts, ['follow', 'Follow']) || 0) || 0,
      app: Number(pick(counts, ['app', 'App']) || 0) || 0,
      chats: Number(pick(counts, ['chats', 'Chats']) || 0) || 0,
    },
    auth: normAuth(s.auth || s.Auth),
    sync: {
      lastTick: pick(sync, ['lastTick', 'LastTick']) || '',
      lastErr: String(pick(sync, ['lastErr', 'LastErr']) || ''),
    },
    activityFiltered: Boolean(pick(s, ['activity_filtered', 'ActivityFiltered'])),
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

function fmtTime(iso) {
  if (!iso) return '';
  const t = Date.parse(iso);
  if (!t) return '';
  const d = new Date(t);
  if (d.getUTCFullYear() <= 1) return '';
  const pad = n => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function daysLeft(iso) {
  const t = Date.parse(iso);
  if (!t) return null;
  return Math.ceil((t - Date.now()) / 86400000);
}

function textBlock(text, cls = 'card-snippet', limit = 3) {
  const box = el('div', cls);
  appendRichText(box, text || '');
  const raw = String(text || '');
  if (raw.length < 160 || raw.split('\n').length <= limit) return box;
  box.classList.add('clamp');
  const btn = el('button', 'link-btn expand', '展开');
  btn.onclick = () => {
    const collapsed = box.classList.toggle('clamp');
    btn.textContent = collapsed ? '展开' : '收起';
  };
  const wrap = el('div');
  wrap.appendChild(box);
  wrap.appendChild(btn);
  return wrap;
}

function tag(text, cls) {
  return el('span', `tag ${cls || ''}`.trim(), text);
}

let state = { counts: {}, auth: null, sync: null };
let attentionItems = [];
let pendingItems = [];
let health = null;
let pageVersion = '';
let activity = null;
let activityError = '';
// 搜索态与 2 天缓存分离：搜索请求带序号，过期响应直接丢弃；q 清空后立即
// 回到缓存视图，不等待任何未完成请求。
let activitySearch = null; // {q, items}：最近一次成功结果
let activitySearchLoading = false;
let activitySearchError = '';
let activitySearchSeq = 0;
let activitySearchTimer = 0;
let mcpInfo = null;
let mcpLoading = false;
let mcpLoadSeq = 0;
// 日报只在用户点击时生成；digestResult 为最近一次成功结果，digestError 保留
// 失败提示（不因页面刷新被“尚未生成”覆盖）。
let digestResult = null;
let digestLoading = false;
let digestError = '';
let digestLatest = false;
let digestLLMEnabled = false;
let llmStatus = null;
let authPollTimer = 0;
let rulePresets = null;
let ruleFormValues = null;

// 可视化表单只暴露最常用字段，并按使用场景分组；高级字段通过「高级 YAML」编辑。
const RULE_FORM_GROUPS = [
  {
    title: '静音（不提醒）',
    hint: '命中后不再新建关注/待回复',
    fields: [
      { path: ['mute_chats'], label: '静音会话', hint: '从最近会话选择，或输入会话名/正则', chat: true },
      { path: ['mute_senders'], label: '静音发送人', hint: '匹配发送人显示名' },
      { path: ['mute_patterns'], label: '静音关键词', hint: '正文包含即静音，如：广告、心跳' },
    ],
  },
  {
    title: '关注对象',
    hint: '命中后进入关注列表，与告警/@我 并列',
    fields: [
      { path: ['follow_senders'], label: '关注的人', hint: '这些发送人的消息进入关注列表（任何会话）', placeholder: '输入发送人名称，如：张总' },
      { path: ['follow_chats'], label: '关注的群', hint: '这些群的全部发言进入关注列表；量大时建议用下方的群内成员', chat: true },
      { path: ['follow_apps'], label: '关注的应用', hint: '应用/机器人名称，匹配会话名或发送人；如：统一安全认证平台、流水线机器人', placeholder: '输入应用或机器人名称' },
      { path: ['follow_chat_members'], label: '群内关注成员', hint: '只在指定群里关注指定人的发言', type: 'member-rules', wide: true },
    ],
  },
  {
    title: '告警',
    hint: '哪些消息进入「需要关注」',
    fields: [
      { path: ['alert_senders'], label: '告警发送人', hint: '这些发送人的消息直接算告警' },
      { path: ['alert_patterns'], label: '告警关键词', hint: '正文命中任一项算告警' },
      { path: ['alert_chat_allow'], label: '只看这些会话', hint: '非空时只有这些会话产生告警', chat: true },
      { path: ['alert_chat_deny'], label: '忽略这些会话', hint: '这些会话永不产生告警', chat: true },
    ],
  },
  {
    title: '@我',
    hint: '群聊里哪些 @ 需要提醒',
    fields: [
      { path: ['mention_chat_allow'], label: '只看这些会话', hint: '非空时只有这些会话产生 @我', chat: true },
      { path: ['mention_chat_deny'], label: '忽略这些会话', hint: '这些会话永不产生 @我', chat: true },
    ],
  },
  {
    title: '待回复',
    hint: '哪些私聊不进入待回复',
    fields: [
      { path: ['pending', 'sender_deny'], label: '忽略发送人', hint: '这些发送人的私聊不生成待回复' },
      { path: ['pending', 'text_deny'], label: '忽略关键词', hint: '正文包含则不生成待回复' },
    ],
  },
  {
    title: '消息流',
    hint: '只影响「全部消息」页显示，不影响搜索',
    fields: [
      { path: ['activity', 'exclude_chats'], label: '隐藏会话', hint: '从最近会话选择，或输入会话名/正则', chat: true },
      { path: ['activity', 'exclude_senders'], label: '隐藏发送人', hint: '匹配发送人显示名' },
      { path: ['activity', 'exclude_patterns'], label: '隐藏关键词', hint: '正文包含则从「全部消息」隐藏' },
    ],
  },
];
const RULE_FORM_FIELDS = RULE_FORM_GROUPS.flatMap(g => g.fields);

// 系统配置：config.yaml 的全部字段（LLM key 只显示环境变量名/是否已设置）。
// 保存后统一提示重启 daemon，因为监听、数据库、同步器和 LLM 客户端都在启动时装配。
const CONFIG_GROUPS = [
  {
    title: '服务与同步',
    hint: '修改后重启看板程序生效',
    fields: [
      { key: 'listen', label: '监听地址', hint: 'host:port；默认 127.0.0.1:8787，只建议监听本机；改动后需用新地址打开看板', placeholder: '127.0.0.1:8787' },
      { key: 'sync_interval_seconds', label: '同步间隔（秒）', hint: '30-600 秒；默认 120', type: 'number', min: 30, max: 600 },
      { key: 'sync_overlap_seconds', label: '重叠窗口（秒）', hint: '0-300 秒；防止边界消息漏拉', type: 'number', min: 0, max: 300 },
      { key: 'sync_concurrency', label: '同步并发', hint: '1-8；默认 4', type: 'number', min: 1, max: 8 },
      { key: 'bootstrap_days', label: '首次回看天数', hint: '1-90 天；首次启动建立基线用', type: 'number', min: 1, max: 90 },
    ],
  },
  {
    title: '存储与生命周期',
    hint: '数据库位置改动后需重启',
    fields: [
      { key: 'dsn', label: '数据库文件', hint: '绝对路径或 ~/ 开头；默认 ~/.lanxin-board/data/board.db；改动后 board-token 位置也会变', wide: true },
      { key: 'retention_days', label: '消息保留天数', hint: '1-365 天；默认 30', type: 'number', min: 1, max: 365 },
      { key: 'pending_max_age_hours', label: '待回复有效期（小时）', hint: '1-720 小时；超时自动过期', type: 'number', min: 1, max: 720 },
    ],
  },
  {
    title: 'AI 总结（LLM）',
    hint: 'key 只从环境变量读取，不写入配置',
    fields: [
      { key: 'llm_base_url', label: 'AI 接口地址', hint: 'OpenAI 兼容网关，如 https://api.openai.com/v1 / 自建网关；留空 = 关闭 AI 功能', wide: true },
      { key: 'llm_model', label: '模型名', hint: '网关的模型名，如 gpt-4o-mini / deepseek-chat 等；配置地址后必填' },
      { key: 'llm_api_key_env', label: 'API key 环境变量名', hint: '默认 LANXIN_BOARD_LLM_KEY；改动后重启并确保该变量已设置' },
      { key: 'llm_key_status', label: 'API key 状态', hint: '密钥不会显示在页面上', type: 'key-status' },
      { key: 'llm_include_private', label: 'AI 可分析私聊', hint: '关闭后只送群聊候选；隐私更保守', type: 'checkbox' },
      { key: 'llm_daily_call_budget', label: '每日调用预算', hint: '0-10000；0 表示禁止调用', type: 'number', min: 0, max: 10000 },
      { key: 'llm_allow_domains', label: '允许的 AI 域名', hint: '逗号分隔；留空 = 自动放行接口地址的域名；内网 IP 网关才需要显式列出', type: 'list', wide: true },
    ],
  },
  {
    title: 'MCP',
    hint: '代发默认关闭；改动后 AI 客户端需重连',
    fields: [
      { key: 'mcp_allow_send', label: '允许 MCP 代发消息', hint: '开启后还必须配置发送白名单', type: 'checkbox' },
      { key: 'mcp_send_allowlist', label: 'MCP 发送白名单', hint: '逗号分隔 chatID；为空时不允许任何会话', type: 'list', wide: true },
    ],
  },
  {
    title: '蓝信凭证',
    hint: '一般保持默认',
    fields: [
      { key: 'lanxin_state_path', label: '凭证库路径', hint: '留空使用 SDK 默认；绝对路径或 ~/ 开头', wide: true },
      { key: 'lanxin_callback_addr', label: '授权回调地址', hint: 'host:port；默认 127.0.0.1:8765；需与蓝信开放平台登记的 redirect 一致' },
      { key: 'lanxin_profile', label: 'profile', hint: '多账号/多环境时区分；默认 default' },
    ],
  },
];
let configValues = null;
const configInputs = new Map();
let ruleChats = [];
const ruleFormLabels = new Map();
let prevPending = null;
let notifyInitialized = false;
const NOTIFY_KEY = 'lb.notify';
const DIGEST_HINT = '点击「生成总结」让 AI 汇总当前待办；未开启 AI 时自动使用规则摘要。';
const TABS = ['overview', 'attention', 'pending', 'contacts', 'activity', 'mcp', 'settings'];
const PREF = {
  kind: 'lb.attention.kind',
  sort: 'lb.attention.sort',
  grouped: 'lb.attention.grouped.v2',
  pendingVerdict: 'lb.pending.verdict',
  pendingGrouped: 'lb.pending.grouped.v1',
  tab: 'lb.tab',
  activityChat: 'lb.activity.chat',
  attentionGuide: 'lb.attention.guide.v1',
};
const groupState = new Map();
let attentionGuideClosed = false;
try {
  attentionGuideClosed = sessionStorage.getItem(PREF.attentionGuide) === '1';
} catch {
  // 隐私模式不可用时每次显示建议。
}
let contactChats = [];
let contactKind = 'all';
let contactQuery = '';
let activeContact = null;
let contactMessages = [];
let contactHistorySeq = 0;
let contactsSeq = 0;
let contactRemote = [];
let contactSearchSeq = 0;
let contactSearchTimer = 0;
let contactSearchLoading = false;
let contactSearchError = '';
let contactLiveLoading = false;
const contactDrafts = new Map();

let attentionGroups = [];
// 跨刷新/筛选保留快捷回复草稿；键含 lastSeen，会话来了新消息后旧草稿不
// 会自动套到新内容上。
const pendingDrafts = new Map();
const view = {
  tab: 'overview',
  kind: 'important',
  q: '',
  sort: 'newest',
  grouped: true,
  pendingVerdict: 'all',
  pendingGrouped: true,
  attentionLimit: ATTENTION_PAGE,
  activityQ: '',
  activityChat: '',
  activityLimit: ACTIVITY_PAGE,
};

function loadPrefs() {
  try {
    const kind = localStorage.getItem(PREF.kind);
    if (['all', 'important', 'alert', 'mention', 'follow', 'app'].includes(kind)) view.kind = kind;
    const sort = localStorage.getItem(PREF.sort);
    if (sort === 'newest' || sort === 'oldest' || sort === 'chat' || sort === 'priority') view.sort = sort;
    view.grouped = localStorage.getItem(PREF.grouped) !== '0';
    view.pendingGrouped = localStorage.getItem(PREF.pendingGrouped) !== '0';
    const verdict = localStorage.getItem(PREF.pendingVerdict);
    if (verdict === 'all' || verdict === 'needs_reply' || verdict === 'fyi' || verdict === 'closed' || verdict === 'none') view.pendingVerdict = verdict;
    view.activityChat = localStorage.getItem(PREF.activityChat) || '';
    const tab = localStorage.getItem(PREF.tab);
    if (TABS.includes(tab)) view.tab = tab;
  } catch {
    // localStorage 不可用时使用默认值。
  }
  const fromURL = new URLSearchParams(location.search).get('tab');
  if (TABS.includes(fromURL)) view.tab = fromURL;
}

function savePrefs() {
  try {
    localStorage.setItem(PREF.kind, view.kind);
    localStorage.setItem(PREF.sort, view.sort);
    localStorage.setItem(PREF.grouped, view.grouped ? '1' : '0');
    localStorage.setItem(PREF.pendingVerdict, view.pendingVerdict);
    localStorage.setItem(PREF.pendingGrouped, view.pendingGrouped ? '1' : '0');
    localStorage.setItem(PREF.tab, view.tab);
    localStorage.setItem(PREF.activityChat, view.activityChat);
  } catch {
    // 忽略隐私模式/配额错误。
  }
}

async function refresh() {
  if (refreshRetryTimer) {
    clearTimeout(refreshRetryTimer);
    refreshRetryTimer = 0;
  }
  try {
    const [st, alerts, mentions, follows, apps, pending] = await Promise.all([
      api('/api/state'),
      api('/api/items?kind=alert&state=new'),
      api('/api/items?kind=mention&state=new'),
      api('/api/items?kind=follow&state=new'),
      api('/api/items?kind=app&state=new'),
      api('/api/items?kind=pending&state=new'),
    ]);
    state = normState(st);
    const toItems = data => (Array.isArray(data) ? data.map(normItem) : []);
    attentionItems = [...toItems(mentions), ...toItems(follows), ...toItems(apps), ...toItems(alerts)];
    pendingItems = toItems(pending);
    renderAll();
    loadCodes();
    if (view.tab === 'overview') loadAppMessages();
    if (view.tab === 'contacts') loadContacts();
    maybeNotifyPending();
    if (view.tab === 'pending' || view.tab === 'settings') loadLLMStatus();
    if (view.tab === 'activity') loadActivity();
    if (view.tab === 'mcp') loadMcp();
  } catch (e) {
    if (boardUnauthorized) {
      setStatus('未授权：请在设置中粘贴访问令牌');
      return;
    }
    setStatus(`连接后台服务失败：${e.message}（3 秒后重试）`);
    if (!refreshRetryTimer) {
      refreshRetryTimer = setTimeout(() => {
        refreshRetryTimer = 0;
        refresh();
      }, 3000);
    }
  }
}

async function loadHealth() {
  try {
    health = await api('/api/health');
    if (health && health.version) {
      if (!pageVersion) pageVersion = health.version;
      else if (pageVersion !== health.version) {
        const banner = document.getElementById('update-banner');
        if (banner) {
          banner.classList.remove('hidden');
          const text = document.getElementById('update-text');
          if (text) text.textContent = `看板已更新（${pageVersion} → ${health.version}），刷新页面以加载新功能`;
        }
      }
    }
    if (view.tab === 'settings') renderSettings();
  } catch {
    health = null;
  }
}

async function loadLLMStatus() {
  try {
    llmStatus = await api('/api/llm/status');
  } catch {
    llmStatus = null;
  }
  updateLLMControls();
  renderOnboarding();
  if (view.tab === 'settings') renderSettings();
}

// 把 LLM 可用性同步到待回复页：未配置时禁用 AI 按钮并给出原因；
// 已配置时展示模型与今日预算用量。
function updateLLMControls() {
  if (typeof document === 'undefined') return;
  const hint = document.getElementById('pending-llm-hint');
  const unavailable = Boolean(llmStatus && llmStatus.enabled === false);
  if (hint) {
    if (llmStatus && llmStatus.enabled) {
      hint.textContent = `AI：${llmStatus.model || '-'} · 今日 ${llmStatus.used_today || 0}/${llmStatus.daily_call_budget || 0} 次`;
      hint.classList.remove('hidden');
    } else {
      hint.textContent = '';
      hint.classList.add('hidden');
    }
  }
  // AI 可选：未配置时直接收起分诊与单条建议，避免页面上出现一排不可点的按钮。
  const triage = document.getElementById('triage-run');
  if (triage) {
    triage.disabled = unavailable;
    triage.classList.toggle('hidden', unavailable);
    triage.title = '对最近 20 条待回复做 AI 分诊（消耗一次预算）';
  }
  document.querySelectorAll('#pending-list .suggest-btn').forEach(btn => {
    btn.disabled = unavailable;
    btn.classList.toggle('hidden', unavailable);
    btn.title = '基于最近消息生成候选回复（仅填入输入框）';
  });
}

function notificationsEnabled() {
  try {
    return localStorage.getItem(NOTIFY_KEY) === '1';
  } catch {
    return false;
  }
}

function setNotificationsEnabled(on) {
  try {
    localStorage.setItem(NOTIFY_KEY, on ? '1' : '0');
  } catch {
    // 忽略隐私模式错误。
  }
  const toggle = document.getElementById('notify-toggle');
  const status = document.getElementById('notify-status');
  if (toggle) toggle.checked = on;
  if (status) status.textContent = on ? '已开启：新待回复或新验证码时提示' : '未开启';
}

async function toggleNotifications() {
  const toggle = document.getElementById('notify-toggle');
  const want = Boolean(toggle && toggle.checked);
  if (!want) {
    setNotificationsEnabled(false);
    return;
  }
  if (!('Notification' in window)) {
    toast('当前浏览器不支持桌面通知', 'error');
    setNotificationsEnabled(false);
    return;
  }
  let permission = Notification.permission;
  if (permission === 'default') permission = await Notification.requestPermission();
  if (permission !== 'granted') {
    toast('通知权限未授予，请在浏览器设置里允许', 'error');
    setNotificationsEnabled(false);
    return;
  }
  setNotificationsEnabled(true);
  toast('已开启新待回复 / 验证码桌面通知', 'ok');
}

function maybeNotifyPending() {
  const pending = state.counts.pending || 0;
  if (!notifyInitialized) {
    prevPending = pending;
    notifyInitialized = true;
    return;
  }
  const increased = prevPending !== null && pending > prevPending;
  prevPending = pending;
  if (!increased || !notificationsEnabled()) return;
  if (!('Notification' in window) || Notification.permission !== 'granted') return;
  const n = new Notification('蓝信看板：新的待回复', {
    body: `当前共 ${pending} 条待回复，点击查看`,
    tag: 'lanxin-board-pending',
  });
  n.onclick = () => {
    window.focus();
    switchTab('pending');
    n.close();
  };
}

async function loadMcp() {
  const seq = ++mcpLoadSeq;
  mcpLoading = true;
  updateMcpCopy();
  if (view.tab === 'mcp' && !mcpInfo) renderMcp();
  try {
    const info = await api('/api/mcp/info');
    if (seq === mcpLoadSeq) mcpInfo = info;
  } catch (e) {
    if (seq === mcpLoadSeq) mcpInfo = { error: e.message };
  } finally {
    // 并发加载时只让最后一次请求清除 loading/重渲染，避免旧响应覆盖新配置。
    if (seq === mcpLoadSeq) {
      mcpLoading = false;
      updateMcpCopy();
      if (view.tab === 'mcp') renderMcp();
    }
  }
}

// 复制按钮只在配置可用时启用：加载中/出错时禁用，避免点了没有任何反应。
function updateMcpCopy() {
  const disabled = mcpLoading || !mcpInfo || Boolean(mcpInfo.error);
  for (const id of ['mcp-copy', 'mcp-cli-copy']) {
    const btn = document.getElementById(id);
    if (btn) btn.disabled = disabled;
  }
}

const MCP_TOOL_GROUPS = [
  { title: '看板读取', names: ['lanxin_state', 'lanxin_attention', 'lanxin_pending', 'lanxin_activity', 'lanxin_search', 'lanxin_chats', 'lanxin_chat_history', 'lanxin_item_context', 'lanxin_health'] },
  { title: '总结与分诊', names: ['lanxin_digest', 'lanxin_llm_digest', 'lanxin_triage', 'lanxin_suggest_reply'] },
  { title: '标记与操作', names: ['lanxin_refresh', 'lanxin_dismiss', 'lanxin_dismiss_chat', 'lanxin_item_action'] },
  { title: '发送', names: ['lanxin_reply'] },
];

function renderMcp() {
  updateMcpCopy();
  const status = document.getElementById('mcp-status');
  const config = document.getElementById('mcp-config');
  const cli = document.getElementById('mcp-cli');
  const tools = document.getElementById('mcp-tools');
  const prompts = document.getElementById('mcp-prompts');
  const resources = document.getElementById('mcp-resources');
  const info = mcpInfo;
  if (!info) {
    status.replaceChildren(kv('状态', '加载中…'));
    config.textContent = '加载中…';
    cli.textContent = '-';
    tools.replaceChildren();
    prompts.replaceChildren();
    if (resources) resources.replaceChildren();
    document.getElementById('mcp-prompt-count').textContent = '';
    return;
  }
  if (info.error) {
    status.replaceChildren(kv('状态', `不可用：${info.error}`));
    config.textContent = 'daemon 未运行或 /api/mcp/info 不可用';
    cli.textContent = '-';
    tools.replaceChildren();
    prompts.replaceChildren();
    if (resources) resources.replaceChildren();
    document.getElementById('mcp-tool-count').textContent = '';
    document.getElementById('mcp-prompt-count').textContent = '';
    return;
  }
  const allowlist = Array.isArray(info.send_allowlist) ? info.send_allowlist : [];
  status.replaceChildren(
    kv('服务端', info.command || 'lanxin-board'),
    kv('启动参数', (info.args || ['mcp']).join(' ')),
    kv('board-token', info.token_path || '—'),
    kv('代发消息', info.allow_send ? `已开启（白名单 ${allowlist.length} 个会话）` : '未开启（默认）'),
    kv('发送白名单', info.allow_send ? (allowlist.length ? allowlist.join('、') : '空（不会发送）') : '—'),
  );
  config.textContent = mcpConfigSnippet(info);
  cli.textContent = mcpClaudeCommand(info);
  const list = Array.isArray(info.tools) ? info.tools : [];
  document.getElementById('mcp-tool-count').textContent = `${list.length} 个工具`;
  tools.replaceChildren();
  const byName = new Map(list.map(t => [t.name, t]));
  const used = new Set();
  const appendToolGroup = (title, items) => {
    const show = items.filter(Boolean);
    if (!show.length) return;
    show.forEach(t => used.add(t.name));
    const group = el('section', 'tool-group');
    const head = el('div', 'tool-group-head');
    head.appendChild(el('strong', 'tool-group-title', title));
    head.appendChild(el('span', 'muted', `${show.length} 个`));
    group.appendChild(head);
    const grid = el('div', 'tool-list');
    for (const t of show) {
      const card = el('div', 'tool-card');
      const cardHead = el('div', 'tool-head');
      cardHead.appendChild(el('code', 'tool-name', t.name || ''));
      cardHead.appendChild(tag(t.read_only ? '只读' : t.destructive ? '危险' : '低危', t.read_only ? 'tag-readonly' : t.destructive ? 'tag-danger' : 'tag-write'));
      card.appendChild(cardHead);
      card.appendChild(el('p', 'tool-desc', t.description || ''));
      grid.appendChild(card);
    }
    group.appendChild(grid);
    tools.appendChild(group);
  };
  for (const group of MCP_TOOL_GROUPS) {
    appendToolGroup(group.title, group.names.map(name => byName.get(name)));
  }
  const rest = list.filter(t => !used.has(t.name));
  if (rest.length) appendToolGroup('其他', rest);
  const promptList = Array.isArray(info.prompts) ? info.prompts : [];
  document.getElementById('mcp-prompt-count').textContent = `${promptList.length} 个提示词`;
  prompts.replaceChildren();
  for (const p of promptList) {
    const card = el('div', 'tool-card');
    const head = el('div', 'tool-head');
    head.appendChild(el('code', 'tool-name', p.name || ''));
    head.appendChild(tag('提示词', 'tag-readonly'));
    card.appendChild(head);
    card.appendChild(el('p', 'tool-title', p.title || ''));
    card.appendChild(el('p', 'tool-desc', p.description || ''));
    prompts.appendChild(card);
  }
  const resourceList = Array.isArray(info.resources) ? info.resources : [];
  const resourceCount = document.getElementById('mcp-resource-count');
  if (resourceCount) resourceCount.textContent = `${resourceList.length} 个资源`;
  if (resources) {
    resources.replaceChildren();
    for (const r of resourceList) {
      const card = el('div', 'tool-card');
      const head = el('div', 'tool-head');
      head.appendChild(el('code', 'tool-name', r.uri || r.name || ''));
      head.appendChild(tag('只读', 'tag-readonly'));
      card.appendChild(head);
      if (r.name) card.appendChild(el('p', 'tool-title', r.name));
      card.appendChild(el('p', 'tool-desc', r.description || ''));
      resources.appendChild(card);
    }
  }
}

let otpCodes = [];
let otpTimer = 0;
let otpNoticeReady = false;
let lastOTPNotice = '';
let appMessages = [];
let appApps = [];

// 只展示未过期、格式合法的验证码；按接收时间倒序，最新的在最前。
export function activeOTP(codes, now = Date.now()) {
  if (!Array.isArray(codes)) return [];
  return codes.filter(c => {
    if (!c || !/^[0-9]{4,8}$/.test(String(c.code || ''))) return false;
    const end = Date.parse(c.expires_at);
    return Number.isFinite(end) && end > now;
  }).sort((a, b) => (Date.parse(b.received_at) || 0) - (Date.parse(a.received_at) || 0));
}

export function otpRemaining(iso, now = Date.now()) {
  const end = Date.parse(iso);
  if (!Number.isFinite(end)) return '--';
  const sec = Math.max(0, Math.ceil((end - now) / 1000));
  return `${Math.floor(sec / 60)}:${String(sec % 60).padStart(2, '0')}`;
}

function stopOTPTimer() {
  if (otpTimer) {
    clearInterval(otpTimer);
    otpTimer = 0;
  }
}

function maybeNotifyOTP(current) {
  if (!notificationsEnabled()) return;
  if (!('Notification' in window) || Notification.permission !== 'granted') return;
  try {
    const n = new Notification('蓝信看板：新的登录验证码', {
      body: `${current.chat_name || '关注的应用'} 有新验证码，点击打开看板复制（不在通知里显示数字）`,
      tag: 'lanxin-board-otp',
    });
    n.onclick = () => {
      window.focus();
      window.scrollTo({ top: 0, behavior: 'smooth' });
      n.close();
    };
  } catch {
    // 浏览器不允许通知时不阻塞验证码条。
  }
}

function renderOTP() {
  const bar = document.getElementById('otp-bar');
  if (!bar) return;
  const active = activeOTP(otpCodes);
  if (!active.length) {
    bar.classList.add('hidden');
    document.documentElement.style.setProperty('--otp-bar-h', '0px');
    stopOTPTimer();
    return;
  }
  const current = active[0];
  if (!otpNoticeReady) {
    otpNoticeReady = true;
    lastOTPNotice = current.code;
  } else if (current.code !== lastOTPNotice) {
    lastOTPNotice = current.code;
    maybeNotifyOTP(current);
  }
  const code = document.getElementById('otp-code');
  const source = document.getElementById('otp-source');
  const remaining = document.getElementById('otp-remaining');
  if (code) code.textContent = current.code;
  if (source) {
    const kind = current.source === 'notification' ? '本机通知' : '消息';
    source.textContent = current.chat_name ? `${current.chat_name} · ${kind}` : kind;
  }
  if (remaining) remaining.textContent = `剩余 ${otpRemaining(current.expires_at)}`;
  bar.classList.remove('hidden');
  document.documentElement.style.setProperty('--otp-bar-h', `${bar.offsetHeight}px`);
  if (!otpTimer) {
    otpTimer = setInterval(() => {
      const live = activeOTP(otpCodes);
      if (!live.length) {
        renderOTP();
        loadCodes();
        return;
      }
      const left = document.getElementById('otp-remaining');
      if (left) left.textContent = `剩余 ${otpRemaining(live[0].expires_at)}`;
    }, 1000);
  }
}

async function loadCodes() {
  try {
    const data = await api('/api/codes', { timeoutMs: 10000 });
    otpCodes = Array.isArray(data && data.codes) ? data.codes : [];
  } catch {
    // 旧版 daemon 没有 /api/codes 时静默隐藏，不影响看板其他功能。
  }
  renderOTP();
}

function copyOTPCode() {
  const active = activeOTP(otpCodes);
  if (!active.length) {
    loadCodes();
    toast('验证码已过期，请等待新验证码', 'info');
    return;
  }
  const btn = document.getElementById('otp-copy');
  copyText(active[0].code, btn).then(() => toast('验证码已复制', 'ok')).catch(() => toast('复制失败', 'error'));
}

function syncTopbarHeight() {
  const bar = document.querySelector('.topbar');
  if (bar) document.documentElement.style.setProperty('--topbar-h', `${bar.offsetHeight}px`);
  const otp = document.getElementById('otp-bar');
  if (otp) {
    document.documentElement.style.setProperty('--otp-bar-h', otp.classList.contains('hidden') ? '0px' : `${otp.offsetHeight}px`);
  }
}

async function loadAppMessages() {
  try {
    const data = await api('/api/app-messages', { timeoutMs: 15000 });
    appMessages = Array.isArray(data && data.messages) ? data.messages : [];
    appApps = Array.isArray(data && data.apps) ? data.apps : [];
  } catch {
    appMessages = [];
    appApps = [];
  }
  renderAppMessages();
}

function renderAppMessages() {
  const panel = document.getElementById('app-messages-panel');
  const list = document.getElementById('app-messages-list');
  const count = document.getElementById('app-messages-count');
  if (!panel || !list) return;
  if (!appApps.length) {
    panel.classList.add('hidden');
    return;
  }
  panel.classList.remove('hidden');
  if (count) {
    count.textContent = appMessages.length
      ? `${appMessages.length} 条 · 已关注 ${appApps.length} 个应用`
      : `已关注 ${appApps.length} 个应用 · 近 24 小时暂无通知`;
  }
  list.replaceChildren();
  if (!appMessages.length) {
    list.appendChild(el('div', 'app-message-empty', '暂无应用通知；验证码仍显示在顶部验证码条。'));
    return;
  }
  for (const m of appMessages) {
    const row = el('div', 'app-message');
    const head = el('div', 'app-message-head');
    head.appendChild(el('strong', 'app-message-title', m.title || '蓝信通知'));
    const time = el('span', 'app-message-time', timeAgo(m.received_at));
    time.title = fmtTime(m.received_at);
    head.appendChild(time);
    row.appendChild(head);
    row.appendChild(textBlock(m.body || '', 'app-message-body', 4));
    list.appendChild(row);
  }
}

async function copyText(text, btn) {
  try {
    await navigator.clipboard.writeText(text);
  } catch {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    document.execCommand('copy');
    ta.remove();
  }
  const old = btn.textContent;
  btn.textContent = '已复制';
  setTimeout(() => { btn.textContent = old; }, 1500);
}

function renderAll() {
  renderNav();
  renderHeader();
  renderBanners();
  renderOnboarding();
  if (view.tab === 'overview') renderOverview();
  else if (view.tab === 'attention') renderAttention();
  else if (view.tab === 'pending') renderPending();
  else if (view.tab === 'settings') renderSettings();
}

function renderNav() {
  const attention = state.counts.attention || 0;
  const pending = state.counts.pending || 0;
  document.getElementById('badge-attention').textContent = attention;
  document.getElementById('badge-pending').textContent = pending;
  document.title = attention || pending ? `(${attention}/${pending}) 蓝信关注看板` : '蓝信关注看板';
}

function renderHeader() {
  const dot = document.getElementById('sync-dot');
  const auth = state.auth || {};
  const sync = state.sync || {};
  dot.className = 'dot';
  if (sync.lastErr) {
    dot.classList.add('bad');
    setStatus('同步异常');
  } else if (auth.needsAuth) {
    dot.classList.add('warn');
    setStatus('授权待更新');
  } else if (sync.lastTick) {
    dot.classList.add('ok');
    setStatus(`已同步 ${timeAgo(sync.lastTick)}`);
  } else {
    setStatus('');
  }
}

function renderBanners() {
  const auth = state.auth || {};
  const banner = document.getElementById('auth-banner');
  if (boardUnauthorized) {
    banner.textContent = '未授权：请使用看板启动时打印的带 #k= 的链接打开看板，或在「设置 → 本机访问令牌」粘贴访问令牌。';
    banner.classList.remove('hidden');
  } else if (auth.needsAuth) {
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

// 渲染日报面板。markdown 一律走 textContent（禁止 HTML 注入），保留换行
// 交给 CSS white-space: pre-wrap；按钮/状态在加载与失败时都有明确反馈。
// 把 LLM/规则日报的轻量 Markdown 渲染成 DOM。只创建文本节点和 http/https
// 链接，不使用 HTML 注入；复制按钮仍复制原始 Markdown。
function renderDigestMarkdown(container, markdown) {
  container.replaceChildren();
  const lines = String(markdown || '').split('\n');
  let skippedTitle = false;
  for (const raw of lines) {
    const line = raw.replace(/\s+$/, '');
    if (!line.trim()) continue;
    const heading = line.match(/^(#{1,4})\s+(.*)$/);
    if (heading) {
      if (!skippedTitle && heading[2].trim() === '今日总结') {
        skippedTitle = true;
        continue;
      }
      const h = document.createElement(heading[1].length <= 2 ? 'h3' : 'h4');
      appendRichText(h, heading[2]);
      container.appendChild(h);
      continue;
    }
    const bullet = line.match(/^\s*[-*]\s+(.*)$/);
    if (bullet) {
      const row = el('div', 'digest-item');
      row.appendChild(el('span', 'digest-dot', '•'));
      appendRichText(row, bullet[1]);
      container.appendChild(row);
      continue;
    }
    const numbered = line.match(/^\s*(\d+)[.)]\s+(.*)$/);
    if (numbered) {
      const row = el('div', 'digest-item');
      row.appendChild(el('span', 'digest-dot', `${numbered[1]}.`));
      appendRichText(row, numbered[2]);
      container.appendChild(row);
      continue;
    }
    const p = el('p', 'digest-line');
    appendRichText(p, line);
    container.appendChild(p);
  }
}

function renderDigest() {
  const content = document.getElementById('digest-content');
  const status = document.getElementById('digest-status');
  const btn = document.getElementById('digest-generate');
  const copy = document.getElementById('digest-copy');
  if (!content || !status || !btn) return;
  if (copy) copy.disabled = !(digestResult && digestResult.markdown);
  if (digestResult) {
    renderDigestMarkdown(content, digestResult.markdown);
  } else if (!digestLoading) {
    content.textContent = DIGEST_HINT;
  }
  if (digestLoading) status.textContent = '正在生成…';
  else if (digestError) status.textContent = digestError;
  else if (digestLatest) status.textContent = `上次生成：${fmtTime(digestResult.generated_at) || '—'}${digestLLMEnabled ? ' · AI 已启用' : ' · 规则摘要'}`;
  else if (digestResult) status.textContent = digestStatusText(digestResult);
  else status.textContent = digestLLMEnabled ? '尚未生成' : '尚未生成 · AI 未开启';
  btn.textContent = digestLoading ? '生成中…' : digestButtonText(Boolean(digestResult));
  btn.disabled = digestLoading;
}

// 点击生成：首次 force=false（允许命中服务端缓存），已有结果后“重新生成”
// 传 force=true。生成不会自动发生，避免每次开页消耗 LLM 预算。
async function generateDigest(force) {
  if (digestLoading) return;
  digestLoading = true;
  digestError = '';
  const content = document.getElementById('digest-content');
  if (!digestResult && content) content.textContent = '正在生成总结，请稍候…';
  renderDigest();
  try {
    const res = await api('/api/digest', {
      method: 'POST',
      body: JSON.stringify({ force: Boolean(force) }),
      timeoutMs: 120000,
    });
    digestResult = res || null;
    digestLatest = false;
  } catch (e) {
    digestError = `生成失败：${e.message}`;
  } finally {
    digestLoading = false;
    renderDigest();
  }
}

// 打开页面时只取已落库的最近一次日报，不触发 LLM（不消耗预算）。
async function loadLatestDigest() {
  try {
    const res = await api('/api/digest/latest');
    digestLLMEnabled = Boolean(res && res.llm_enabled);
    if (res && res.found && res.digest && res.digest.markdown) {
      digestResult = {
        markdown: res.digest.markdown,
        model: res.digest.model,
        generated_at: res.digest.generated_at,
      };
      digestLatest = true;
    }
  } catch {
    // daemon 暂不可用时保留“尚未生成”提示。
  }
  renderDigest();
}

// 首次使用清单：只在核心三步（令牌/授权/首次同步）未完成时出现。
// 全部完成后自动隐藏；LLM/MCP 作为可选步骤展示。
function renderOnboarding() {
  const panel = document.getElementById('onboarding');
  const list = document.getElementById('onboarding-steps');
  const progress = document.getElementById('onboarding-progress');
  if (!panel || !list || !progress) return;
  const tokenOK = hasStoredToken() && !boardUnauthorized;
  const authOK = !boardUnauthorized && Boolean(state.auth && !state.auth.needsAuth);
  const syncOK = Boolean(state.sync && state.sync.lastTick && !state.sync.lastErr);
  const core = [tokenOK, authOK, syncOK];
  if (core.every(Boolean)) {
    panel.classList.add('hidden');
    return;
  }
  panel.classList.remove('hidden');
  progress.textContent = `已就绪 ${core.filter(Boolean).length}/3 项核心检查`;

  const step = (title, ok, hint, actionText, onClick, optional = false) => {
    const box = el('div', `onboarding-step ${optional ? '' : ok ? 'ok' : 'todo'}`.trim());
    box.appendChild(el('div', 'step-title', `${ok ? '✓' : '○'} ${title}`));
    box.appendChild(el('div', 'step-hint', hint));
    const btn = el('button', 'btn', actionText);
    btn.type = 'button';
    btn.onclick = onClick;
    box.appendChild(btn);
    return box;
  };

  list.replaceChildren(
    step('打开看板', tokenOK,
      tokenOK ? '已保存访问令牌，页面可以正常读取数据' : '用安装完成时打印的带 #k= 链接打开；页面提示未授权时到设置粘贴访问令牌',
      '去设置', () => switchTab('settings')),
    step('蓝信授权', authOK,
      authOK ? '授权正常' : '在设置页点「浏览器授权」，按提示登录蓝信（约 30 天续一次）',
      '去设置', () => switchTab('settings')),
    step('首次同步', syncOK,
      syncOK ? `最近同步：${fmtTime(state.sync.lastTick)}` : '会自动回看最近 7 天；也可以点「立即同步」',
      '立即同步', () => syncFromOnboarding()),
    step('AI 能力（可选）', Boolean(llmStatus && llmStatus.enabled),
      llmStatus && llmStatus.enabled ? `已启用 ${llmStatus.model || ''}` : '配置 AI 密钥后可生成摘要和回复建议；不配置也能正常用',
      '去设置', () => switchTab('settings'), true),
    step('接入 MCP（可选）', false,
      '给 AI 客户端接入看板时使用；需要看板后台服务运行',
      '查看 MCP', () => switchTab('mcp'), true),
  );
}

async function syncFromOnboarding() {
  const btn = [...document.querySelectorAll('#onboarding-steps button')].find(b => b.textContent === '立即同步');
  if (btn) {
    btn.disabled = true;
    btn.textContent = '同步中…';
  }
  try {
    await api('/api/scan', { method: 'POST', body: '{}', timeoutMs: 75000 });
    toast('同步完成', 'ok');
    await refresh();
  } catch (e) {
    toast('同步失败：' + e.message, 'error');
  } finally {
    if (btn) {
      btn.disabled = false;
      btn.textContent = '立即同步';
    }
  }
}

function renderOverviewHero() {
  const hero = document.getElementById('overview-hero');
  if (!hero) return;
  if (boardUnauthorized || !hasStoredToken()) {
    hero.classList.add('hidden');
    return;
  }
  hero.classList.remove('hidden');
  const attention = Number(state.counts && state.counts.attention) || attentionItems.length || 0;
  const pending = Number(state.counts && state.counts.pending) || pendingItems.length || 0;
  const totalChats = Number(state.counts && state.counts.chats);
  const groups = Number.isFinite(totalChats) && totalChats > 0
    ? totalChats
    : new Set(attentionItems.map(i => i.chatID || i.chatName).filter(Boolean)).size;
  const countOf = (kind) => {
    const n = Number(state.counts && state.counts[kind]);
    return Number.isFinite(n) && n >= 0 ? n : attentionItems.filter(i => i.kind === kind).length;
  };
  const mentions = countOf('mention');
  const follows = countOf('follow');
  const apps = countOf('app');
  const alerts = countOf('alert');
  const actionable = mentions + follows + apps;
  const parts = [];
  if (mentions) parts.push(`${mentions} 条 @我`);
  if (follows) parts.push(`${follows} 条关注`);
  if (apps) parts.push(`${apps} 条应用消息`);
  const hour = new Date().getHours();
  const greeting = hour < 11 ? '早上好' : hour < 13 ? '中午好' : hour < 18 ? '下午好' : '晚上好';
  const who = state.auth && state.auth.name ? `，${state.auth.name}` : '';
  let title;
  if (!attention && !pending) title = `${greeting}${who}，暂时没有需要处理的事`;
  else if (actionable) {
    const pendingText = pending ? `、${pending} 条待回复` : '';
    const alertText = alerts > 0 ? `；其余 ${alerts} 条群告警可稍后看。` : '。';
    title = `${greeting}${who}，先看 ${parts.join('、')}${pendingText}${alertText}`;
  } else if (pending) {
    const alertText = alerts > 0 ? `；${alerts} 条群告警可稍后看` : '';
    title = `${greeting}${who}，有 ${pending} 条待回复${alertText}。`;
  } else if (attention) {
    title = `${greeting}${who}，有 ${alerts || attention} 条群告警，可稍后处理。`;
  } else {
    title = `${greeting}${who}，有 ${pending} 条待回复。`;
  }
  const sync = state.sync && state.sync.lastTick;
  const sub = sync
    ? `最近同步 ${timeAgo(sync)} · 具体消息已按群分好组，消息只在本机处理`
    : '正在建立首次同步，请稍候…';
  const dateText = new Intl.DateTimeFormat('zh-CN', {
    year: 'numeric', month: 'long', day: 'numeric', weekday: 'long',
  }).format(new Date());
  const kicker = document.getElementById('hero-kicker');
  if (kicker) kicker.textContent = `${dateText} · 本地运行 · 消息不离开这台电脑`;
  document.getElementById('hero-title').textContent = title;
  document.getElementById('hero-sub').textContent = sub;
}

function renderOverview() {
  renderOverviewHero();
  const stats = document.getElementById('overview-stats');
  const counts = state.counts || {};
  const sync = state.sync || {};
  const auth = state.auth || {};
  const countOf = (kind, fallback) => {
    const n = Number((state.counts || {})[kind]);
    return Number.isFinite(n) && n >= 0 ? n : fallback;
  };
  const alerts = countOf('alert', attentionItems.filter(i => i.kind === 'alert').length);
  const mentions = countOf('mention', attentionItems.filter(i => i.kind === 'mention').length);
  const follows = countOf('follow', attentionItems.filter(i => i.kind === 'follow').length);
  const apps = countOf('app', attentionItems.filter(i => i.kind === 'app').length);
  const left = daysLeft(auth.refreshExpiry);
  stats.replaceChildren(
    statCard('需要关注', counts.attention ?? attentionItems.length,
      [
        `${alerts} 告警`, `${mentions} @我`,
        follows ? `${follows} 关注` : '', apps ? `${apps} 应用` : '',
        (counts.attention || 0) > attentionItems.length ? `已显示 ${attentionItems.length}/${counts.attention}` : '',
      ].filter(Boolean).join(' · '),
      'attention'),
    statCard('需要回复', counts.pending ?? pendingItems.length, '私聊待回复', 'pending'),
    statCard('上次同步', sync.lastTick ? timeAgo(sync.lastTick) : '—', sync.lastErr ? '同步异常' : '自动同步正常', 'sync'),
    statCard('授权剩余', left === null ? '—' : `${Math.max(0, left)} 天`, auth.needsAuth ? '需要重新授权' : '自动续期', 'auth'),
  );

  const pendingBox = document.getElementById('overview-pending');
  pendingBox.replaceChildren();
  const recentPending = sortAttention(pendingItems, 'newest').slice(0, 3);
  if (!recentPending.length) pendingBox.appendChild(emptyBox('没有待回复', '私聊需要你回复时会出现在这里。'));
  recentPending.forEach(it => pendingBox.appendChild(miniCard(it, 'pending')));

  const attentionBox = document.getElementById('overview-attention');
  attentionBox.replaceChildren();
  const recentAttention = sortAttention(attentionItems, 'priority').slice(0, 5);
  if (!recentAttention.length) attentionBox.appendChild(emptyBox('暂无关注', '告警与 @我 会出现在这里。'));
  recentAttention.forEach(it => attentionBox.appendChild(miniCard(it, 'attention')));

  const healthBox = document.getElementById('overview-health');
  healthBox.replaceChildren(
    kv('最近一次同步', fmtTime(sync.lastTick) || '—'),
    kv('同步状态', sync.lastErr ? '异常' : '正常'),
    kv('授权状态', auth.needsAuth ? '需要重新授权' : '正常'),
    kv('自动续期至', fmtTime(auth.refreshExpiry) || '—'),
  );
  renderDigest();
}

function statCard(label, value, sub, cls) {
  const box = el('div', `stat ${cls}`.trim());
  const icons = { attention: '!', pending: '↩', sync: '↻', auth: '◎' };
  const icon = el('span', 'stat-icon', icons[cls] || '·');
  icon.setAttribute('aria-hidden', 'true');
  box.appendChild(icon);
  box.appendChild(el('div', 'label', label));
  box.appendChild(el('div', 'value', String(value)));
  box.appendChild(el('div', 'sub', sub));
  const target = cls === 'attention' ? 'attention' : cls === 'pending' ? 'pending' : 'settings';
  box.classList.add('stat-link');
  box.tabIndex = 0;
  box.setAttribute('role', 'button');
  box.title = `打开${target === 'attention' ? '需要关注' : target === 'pending' ? '需要回复' : '设置'}`;
  box.onclick = () => switchTab(target);
  box.onkeydown = e => {
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault();
      switchTab(target);
    }
  };
  return box;
}

function miniCard(item, kind) {
  const card = el('div', 'card');
  const head = el('div', 'card-head');
  head.appendChild(tag(kindLabel(item.kind), item.kind === 'mention' ? 'tag-mention' : item.kind === 'follow' ? 'tag-follow' : item.kind === 'app' ? 'tag-app' : 'tag-alert'));
  head.appendChild(el('div', 'card-title', item.title || item.chatName));
  card.appendChild(head);
  card.appendChild(el('div', 'card-meta', `${item.chatName || ''} · ${timeAgo(item.lastSeen)}`));
  if (kind === 'pending' && item.snippet) card.appendChild(textBlock(item.snippet, 'muted', 2));
  const go = el('button', 'link-btn', kind === 'pending' ? '去回复 →' : '查看 →');
  go.onclick = () => switchTab(kind === 'pending' ? 'pending' : 'attention');
  card.appendChild(go);
  return card;
}

function kv(k, v) {
  const row = el('div', 'kv');
  row.appendChild(el('span', 'k', k));
  row.appendChild(el('span', 'v', String(v)));
  return row;
}

function emptyBox(title, sub) {
  const box = el('div', 'empty');
  box.appendChild(el('span', 'empty-mark'));
  box.appendChild(el('strong', null, title));
  box.appendChild(el('span', null, sub));
  return box;
}

const ATTENTION_KINDS = ['alert', 'mention', 'follow', 'app'];

function attentionKindLoaded(kind) {
  return attentionItems.filter(i => i.kind === kind).length;
}

// 服务端 counts 是 SQL 全量计数；旧 daemon 没有分类型字段时退回已加载数量。
function attentionKindTotal(kind) {
  const n = Number((state.counts || {})[kind]);
  return Number.isFinite(n) && n >= 0 ? n : attentionKindLoaded(kind);
}

function attentionMissingCount(kind = 'all') {
  const kinds = kind === 'all' || kind === 'important' ? ATTENTION_KINDS : [kind];
  return kinds.reduce((sum, k) => sum + Math.max(0, attentionKindTotal(k) - attentionKindLoaded(k)), 0);
}

function attentionGuideAction(kind) {
  view.kind = kind;
  view.q = '';
  view.attentionLimit = ATTENTION_PAGE;
  const search = document.getElementById('attention-search');
  if (search) search.value = '';
  savePrefs();
  renderAttention();
}

function renderAttentionGuide() {
  const box = document.getElementById('attention-guide');
  if (!box) return;
  const total = Number((state.counts || {}).attention) || attentionItems.length;
  const alerts = attentionKindTotal('alert');
  const mentions = attentionKindTotal('mention');
  const focus = attentionKindTotal('follow') + attentionKindTotal('app');
  const show = !attentionGuideClosed && !view.q && view.kind === 'all' && total > 0;
  box.classList.toggle('hidden', !show);
  if (!show) return;
  box.replaceChildren();
  box.appendChild(el('span', 'attention-guide-mark', '建议'));
  const copy = el('div', 'attention-guide-copy');
  if (mentions > 0) {
    copy.appendChild(el('strong', null, `先看 ${mentions} 条 @我；`));
    copy.appendChild(el('span', null, `另有 ${alerts} 条群告警，可以稍后再处理。`));
  } else if (focus > 0) {
    copy.appendChild(el('strong', null, `有 ${focus} 条关注/应用消息；`));
    copy.appendChild(el('span', null, `另有 ${alerts} 条群告警可稍后处理。`));
  } else {
    copy.appendChild(el('strong', null, `${alerts || total} 条群告警。`));
    copy.appendChild(el('span', null, '可以在群头点「免打扰」屏蔽噪音，或逐条点「已处理」。'));
  }
  box.appendChild(copy);
  const actions = el('div', 'attention-guide-actions');
  if (mentions > 0) {
    const focusBtn = el('button', 'btn btn-primary', `只看这 ${mentions} 条 @我`);
    focusBtn.type = 'button';
    focusBtn.onclick = () => attentionGuideAction('mention');
    actions.appendChild(focusBtn);
  } else if (focus > 0) {
    const focusBtn = el('button', 'btn btn-primary', '只看重点');
    focusBtn.type = 'button';
    focusBtn.onclick = () => attentionGuideAction('important');
    actions.appendChild(focusBtn);
  }
  if (alerts > 0) {
    const alertBtn = el('button', 'btn', '只看群告警');
    alertBtn.type = 'button';
    alertBtn.onclick = () => attentionGuideAction('alert');
    actions.appendChild(alertBtn);
  }
  box.appendChild(actions);
  const close = el('button', 'attention-guide-close', '×');
  close.type = 'button';
  close.title = '本次不再提示';
  close.setAttribute('aria-label', '本次不再显示使用建议');
  close.onclick = () => {
    attentionGuideClosed = true;
    try { sessionStorage.setItem(PREF.attentionGuide, '1'); } catch { /* ignore */ }
    renderAttentionGuide();
  };
  box.appendChild(close);
}

function attentionEmptyBox() {
  const importantEmpty = !view.q && view.kind === 'important';
  const box = emptyBox(
    view.q ? '没有匹配的关注条目' : importantEmpty ? '重点里暂时没有需要你处理的消息' : '暂时没有需要关注的内容',
    view.q ? '换个关键词试试。' : importantEmpty ? '群告警仍可在「全部」里查看，不会漏掉。' : '暂时没有告警、关注、应用或 @我。',
  );
  if (!view.q && (view.kind === 'important' || view.kind === 'mention' || view.kind === 'follow' || view.kind === 'app')) {
    const actions = el('div', 'empty-actions');
    const btn = el('button', 'btn btn-primary', '查看全部关注');
    btn.type = 'button';
    btn.onclick = () => attentionGuideAction('all');
    actions.appendChild(btn);
    box.appendChild(actions);
  }
  return box;
}

function renderAttention() {
  renderAttentionGuide();
  const attention = filterAttention(attentionItems, view.kind, view.q);
  const sorted = sortAttention(attention, view.sort);

  const totalAttention = Number((state.counts || {}).attention) || attentionItems.length;
  document.getElementById('count-all').textContent = totalAttention || '';
  document.getElementById('count-important').textContent = attentionItems.filter(isImportantAttention).length || '';
  document.getElementById('count-mention').textContent = attentionKindTotal('mention') || '';
  document.getElementById('count-follow').textContent = attentionKindTotal('follow') || '';
  document.getElementById('count-app').textContent = attentionKindTotal('app') || '';
  document.getElementById('count-alert').textContent = attentionKindTotal('alert') || '';
  document.querySelectorAll('#tab-attention .chips .chip').forEach(chip => {
    if (!chip.dataset.kind) return;
    const on = chip.dataset.kind === view.kind;
    chip.classList.toggle('active', on);
    chip.setAttribute('aria-pressed', on ? 'true' : 'false');
  });
  const groupBtn = document.getElementById('attention-group-toggle');
  if (groupBtn) {
    groupBtn.classList.toggle('active', view.grouped);
    groupBtn.setAttribute('aria-pressed', view.grouped ? 'true' : 'false');
  }

  const list = document.getElementById('attention-list');
  const hint = document.getElementById('attention-hint');
  const more = document.getElementById('attention-more');
  list.replaceChildren();

  const expandAll = document.getElementById('attention-expand-all');
  if (view.grouped) {
    const groups = groupAttentionByChat(sorted);
    // @我 的群优先，其次按最新活跃；避免超大告警群把人工 @ 顶到下面。
    groups.sort((a, b) => {
      const am = a.items.filter(i => i.kind === 'mention').length;
      const bm = b.items.filter(i => i.kind === 'mention').length;
      if (am !== bm) return bm - am;
      const af = a.items.filter(i => i.kind === 'follow').length;
      const bf = b.items.filter(i => i.kind === 'follow').length;
      if (af !== bf) return bf - af;
      const aa = a.items.filter(i => i.kind === 'app').length;
      const ba = b.items.filter(i => i.kind === 'app').length;
      if (aa !== ba) return ba - aa;
      return (Date.parse(b.latest) || 0) - (Date.parse(a.latest) || 0);
    });
    attentionGroups = groups;
    const allExpanded = groups.length > 0 && groups.every(g => groupState.has(g.key) ? groupState.get(g.key) : g.items.length <= 3);
    if (expandAll) {
      expandAll.classList.remove('hidden');
      expandAll.textContent = allExpanded ? '全部收起' : '全部展开';
      expandAll.classList.toggle('active', allExpanded);
      expandAll.setAttribute('aria-pressed', allExpanded ? 'true' : 'false');
    }
    const kindLoaded = view.kind === 'all' ? attentionItems.length : sorted.length;
    const kindTotal = view.kind === 'all'
      ? totalAttention
      : view.kind === 'important' ? sorted.length : attentionKindTotal(view.kind);
    const countText = kindTotal > kindLoaded
      ? `共 ${kindTotal} 条，已显示 ${kindLoaded} 条`
      : `共 ${kindTotal} 条`;
    const allChats = Number((state.counts || {}).chats) || 0;
    const groupText = view.kind === 'all' && allChats > groups.length
      ? `${groups.length}/${allChats} 个会话`
      : `${groups.length} 个会话`;
    hint.textContent = view.kind === 'important'
      ? `重点 ${sorted.length} 条 · ${groupText}（@我/关注/应用/私聊）`
      : `${countText} · ${groupText}（按群分组，@我/关注/应用优先）`;
    const missing = attentionMissingCount(view.kind);
    more.classList.toggle('hidden', missing <= 0);
    if (missing > 0) more.textContent = `加载更多（还有 ${missing} 条）`;
    if (!groups.length) {
      list.appendChild(attentionEmptyBox());
      return;
    }
    groups.forEach(g => list.appendChild(attentionGroupCard(g)));
    return;
  }

  attentionGroups = [];
  if (expandAll) expandAll.classList.add('hidden');
  const shown = sorted.slice(0, view.attentionLimit);
  const total = Number((state.counts || {}).attention) || attentionItems.length;
  if (view.q || view.kind !== 'all') hint.textContent = `匹配 ${sorted.length} 条 · 显示 ${shown.length} 条`;
  else if (total > attentionItems.length) hint.textContent = `共 ${total} 条，已显示 ${attentionItems.length} 条 · 显示 ${shown.length} 条`;
  else hint.textContent = `共 ${sorted.length} 条 · 显示 ${shown.length} 条`;
  if (!shown.length) {
    list.appendChild(attentionEmptyBox());
  } else {
    shown.forEach(it => list.appendChild(attentionCard(it)));
  }
  const missing = attentionMissingCount(view.kind);
  more.classList.toggle('hidden', missing <= 0 && shown.length >= sorted.length);
  more.textContent = missing > 0 ? `加载更多（还有 ${missing} 条）` : '显示更多';
}

export function groupAttentionByChat(items) {
  const map = new Map();
  for (const it of items) {
    const key = it.chatID || it.chatName || 'unknown';
    let g = map.get(key);
    if (!g) {
      g = { key, chatID: it.chatID, chatName: it.chatName || it.chatID, isGroup: it.isGroup, items: [], latest: it.lastSeen };
      map.set(key, g);
    }
    g.items.push(it);
    if (it.isGroup) g.isGroup = true;
    if ((Date.parse(it.lastSeen) || 0) > (Date.parse(g.latest) || 0)) g.latest = it.lastSeen;
  }
  return [...map.values()].sort((a, b) => (Date.parse(b.latest) || 0) - (Date.parse(a.latest) || 0));
}

function groupAvatar(name) {
  const avatar = el('span', 'group-avatar', contactInitial(name));
  avatar.style.setProperty('--avatar-hue', String(contactHue(name)));
  return avatar;
}

function attentionGroupCard(g) {
  const wrap = el('section', 'group-card');
  const head = el('div', 'group-head');
  head.appendChild(groupAvatar(g.chatName));
  head.appendChild(el('div', 'group-title', g.chatName));
  head.appendChild(tag(g.isGroup ? '群聊' : '私聊', 'tag-group'));
  const alerts = g.items.filter(i => i.kind === 'alert').length;
  const mentions = g.items.filter(i => i.kind === 'mention').length;
  const follows = g.items.filter(i => i.kind === 'follow').length;
  const apps = g.items.filter(i => i.kind === 'app').length;
  if (follows) head.appendChild(tag(`${follows} 关注`, 'tag-follow'));
  if (apps) head.appendChild(tag(`${apps} 应用`, 'tag-app'));
  if (alerts) head.appendChild(tag(`${alerts} 告警`, 'tag-alert'));
  if (mentions) head.appendChild(tag(`${mentions} @我`, 'tag-mention'));
  head.appendChild(tag(`${g.items.length} 条`, 'tag-count'));
  head.appendChild(el('span', 'muted', `最新 ${timeAgo(g.latest)}`));
  const actions = el('div', 'group-actions');
  const expanded = groupState.has(g.key) ? groupState.get(g.key) : g.items.length <= 3;
  const toggle = el('button', 'btn btn-ghost', expanded ? '收起' : '展开');
  toggle.onclick = () => {
    groupState.set(g.key, !expanded);
    renderAttention();
  };
  actions.appendChild(toggle);
  const mute = el('button', 'btn btn-ghost', '免打扰');
  mute.title = '以后不再提醒这个会话（写入关注规则，可在设置中取消）';
  mute.onclick = () => muteGroup(g);
  actions.appendChild(mute);
  const dismiss = el('button', 'btn', '全部已处理');
  dismiss.title = '把当前列表里的这些关注标记为已处理，不退群、不删除蓝信消息';
  dismiss.onclick = () => dismissGroup(g);
  actions.appendChild(dismiss);
  head.appendChild(actions);
  wrap.appendChild(head);

  const body = el('div', 'group-items');
  const visible = expanded ? g.items : g.items.slice(0, 2);
  visible.forEach(it => body.appendChild(attentionCard(it)));
  if (!expanded && g.items.length > visible.length) {
    const more = el('button', 'link-btn', `还有 ${g.items.length - visible.length} 条，展开`);
    more.onclick = () => {
      groupState.set(g.key, true);
      renderAttention();
    };
    body.appendChild(more);
  }
  wrap.appendChild(body);
  return wrap;
}

// 把会话 ID 写成锚定的正则，避免同名会话被误静音；chatID 里的正则
// 元字符必须先转义。
export function regexpEscape(s) {
  return String(s).replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

async function muteGroup(g) {
  if (!g.chatID) {
    toast('该会话信息不完整，无法设置免打扰', 'error');
    return;
  }
  if (!confirm(`以后不再提醒「${g.chatName}」？\n\n将写入关注规则：该会话以后不再产生告警、@我 或待回复；当前 ${g.items.length} 条也会标记为已处理。可在「设置 → 关注规则」取消。`)) return;
  try {
    const form = await api('/api/rules/form', { timeoutMs: 30000 });
    const next = { ...(form || {}) };
    const chats = Array.isArray(next.mute_chats) ? [...next.mute_chats] : [];
    const exact = `^${regexpEscape(g.chatID)}$`;
    if (!chats.includes(exact) && !chats.includes(g.chatID) && !chats.includes(g.chatName)) chats.push(exact);
    next.mute_chats = chats;
    await api('/api/rules/form', {
      method: 'PUT',
      body: JSON.stringify(next),
      timeoutMs: 30000,
    });
    let dismissed = true;
    try {
      const kinds = [...new Set(g.items.map(i => i.kind))];
      await api('/api/items/dismiss-batch', {
        method: 'POST',
        body: JSON.stringify({ chatID: g.chatID, kinds }),
      });
    } catch {
      dismissed = false;
    }
    groupState.delete(g.key);
    if (dismissed) toast('已设为免打扰，后续不再提醒', 'ok');
    else toast('已设为免打扰；当前条目处理失败，可稍后重试', 'info');
    refresh();
  } catch (e) {
    toast('设置免打扰失败（规则未保存）：' + e.message, 'error');
  }
}

function dismissGroup(g) {
  if (!g.chatID) {
    toast('该会话信息不完整，无法批量处理', 'error');
    return;
  }
  if (!confirm(`把「${g.chatName}」当前 ${g.items.length} 条关注都标记为已处理？\n\n不会退群，也不会删除蓝信消息。`)) return;
  const kinds = [...new Set(g.items.map(i => i.kind))];
  api('/api/items/dismiss-batch', {
    method: 'POST',
    body: JSON.stringify({ chatID: g.chatID, kinds }),
  }).then(res => {
    if (res && res.dismissed === 0) toast('没有可处理的条目', 'info');
    else toast(`已处理 ${res && res.dismissed ? res.dismissed : g.items.length} 条`, 'ok');
    groupState.delete(g.key);
    refresh();
  }).catch(e => toast(e.message, 'error'));
}

async function openItemContext(item) {
  const dialog = document.getElementById('context-dialog');
  const title = document.getElementById('context-title');
  const meta = document.getElementById('context-meta');
  const box = document.getElementById('context-messages');
  if (!dialog || !title || !meta || !box) return;
  title.textContent = `${item.chatName || item.chatID} · 对话上下文`;
  meta.textContent = `${item.title || ''} · ${timeAgo(item.lastSeen)}`;
  box.replaceChildren(el('div', 'muted', '加载中…'));
  if (!dialog.open) {
    if (typeof dialog.showModal === 'function') dialog.showModal();
    else dialog.setAttribute('open', '');
  }
  try {
    const data = await api(`/api/items/${encodeURIComponent(item.id)}/context?limit=30`, { timeoutMs: 30000 });
    const messages = (Array.isArray(data && data.messages) ? data.messages : []).map(normMessage);
    box.replaceChildren();
    if (!messages.length) {
      box.appendChild(emptyBox('暂无更早的消息', '该条目之前没有可显示的上下文。'));
      return;
    }
    for (const m of messages) {
      const wrap = el('div', 'context-msg' + (m.senderIsMe ? ' self' : ''));
      wrap.appendChild(el('div', 'context-msg-meta', `${m.senderIsMe ? '我' : (m.sender || '对方')} · ${fmtTime(m.sendTime)}`));
      const body = el('div', 'context-msg-body');
      appendRichText(body, m.text || '[非文本消息]');
      wrap.appendChild(body);
      box.appendChild(wrap);
    }
    box.scrollTop = box.scrollHeight;
  } catch (e) {
    box.replaceChildren(emptyBox('上下文加载失败', e.message));
  }
}

function attentionCard(item) {
  const card = el('article', 'card' + (item.severity === 'high' ? ' sev-high' : ''));
  const head = el('div', 'card-head');
  head.appendChild(tag(kindLabel(item.kind), item.kind === 'mention' ? 'tag-mention' : item.kind === 'follow' ? 'tag-follow' : item.kind === 'app' ? 'tag-app' : 'tag-alert'));
  head.appendChild(el('div', 'card-title', item.title || item.chatName));
  card.appendChild(head);
  const meta = el('div', 'card-meta');
  meta.appendChild(el('span', null, item.chatName || ''));
  if (item.isGroup) meta.appendChild(tag('群', 'tag-group'));
  meta.appendChild(el('span', null, timeAgo(item.lastSeen)));
  meta.appendChild(el('span', null, fmtTime(item.lastSeen)));
  if (item.count > 1) meta.appendChild(tag(`×${item.count}`, 'tag-count'));
  card.appendChild(meta);
  if (item.snippet) {
    const body = snippetWithoutTitle(item.title, item.snippet);
    if (body) card.appendChild(textBlock(body));
  }
  const actions = el('div', 'actions');
  const context = actionBtn('上下文', () => openItemContext(item));
  context.title = '查看这条消息前后的聊天记录';
  actions.appendChild(context);
  const dismiss = actionBtn('不相关', () => act(item, 'dismiss'));
  dismiss.title = '这条不需要处理，从列表移除；不会影响以后的消息';
  actions.appendChild(dismiss);
  const done = actionBtn('已处理', () => act(item, 'done'));
  done.title = '这件事已经处理完';
  done.classList.add('btn-done');
  done.classList.add('btn-done');
  actions.appendChild(done);
  card.appendChild(actions);
  return card;
}

function actionBtn(text, fn) {
  const b = el('button', 'btn', text);
  b.onclick = fn;
  return b;
}

let attentionLoadingMore = false;

async function loadMoreAttention() {
  if (attentionLoadingMore) return;
  const btn = document.getElementById('attention-more');
  const missingKinds = (view.kind === 'all' || view.kind === 'important' ? ATTENTION_KINDS : [view.kind])
    .map(kind => ({ kind, missing: Math.max(0, attentionKindTotal(kind) - attentionKindLoaded(kind)) }))
    .filter(x => x.missing > 0);
  if (!missingKinds.length) {
    view.attentionLimit += ATTENTION_PAGE;
    renderAttention();
    return;
  }
  attentionLoadingMore = true;
  if (btn) {
    btn.disabled = true;
    btn.textContent = '加载中…';
  }
  try {
    const pages = await Promise.all(missingKinds.map(x =>
      api(`/api/items?kind=${x.kind}&state=new&limit=500&offset=${attentionKindLoaded(x.kind)}`, { timeoutMs: 30000 })
    ));
    const known = new Set(attentionItems.map(i => i.id));
    let added = 0;
    pages.flat().forEach(raw => {
      const item = normItem(raw);
      if (!item.id || known.has(item.id)) return;
      known.add(item.id);
      attentionItems.push(item);
      added++;
    });
    if (added) toast(`已显示 ${added} 条关注`, 'ok');
    else toast('暂时没有更多可加载的条目', 'info');
  } catch (e) {
    toast('加载更多失败：' + e.message, 'error');
  } finally {
    attentionLoadingMore = false;
    if (btn) btn.disabled = false;
    renderAttention();
  }
}

function act(item, action) {
  return api(`/api/items/${encodeURIComponent(item.id)}/${action}`, { method: 'POST', body: '{}' })
    .then(() => refresh())
    .catch(e => toast(e.message, 'error'));
}

function renderPending() {
  const hasVerdicts = pendingItems.some(i => i.llmVerdict);
  if (!hasVerdicts && view.pendingVerdict !== 'all') {
    view.pendingVerdict = 'all';
    savePrefs();
  }
  const filtered = filterPendingByVerdict(pendingItems, view.pendingVerdict);
  const counts = {
    all: pendingItems.length,
    needs_reply: pendingItems.filter(i => i.llmVerdict === 'needs_reply').length,
    fyi: pendingItems.filter(i => i.llmVerdict === 'fyi').length,
    closed: pendingItems.filter(i => i.llmVerdict === 'closed').length,
    none: pendingItems.filter(i => !i.llmVerdict).length,
  };
  document.getElementById('count-pending-all').textContent = counts.all || '';
  document.getElementById('count-pending-needs').textContent = counts.needs_reply || '';
  document.getElementById('count-pending-fyi').textContent = counts.fyi || '';
  document.getElementById('count-pending-closed').textContent = counts.closed || '';
  document.getElementById('count-pending-none').textContent = counts.none || '';
  document.querySelectorAll('#pending-filters .chip').forEach(chip => {
    const verdict = chip.dataset.verdict;
    if (verdict && verdict !== 'all') chip.classList.toggle('hidden', !hasVerdicts);
    const on = verdict === view.pendingVerdict;
    chip.classList.toggle('active', on);
    chip.setAttribute('aria-pressed', on ? 'true' : 'false');
  });
  const groupBtn = document.getElementById('pending-group-toggle');
  if (groupBtn) {
    groupBtn.classList.toggle('active', view.pendingGrouped);
    groupBtn.setAttribute('aria-pressed', view.pendingGrouped ? 'true' : 'false');
  }
  const groups = view.pendingGrouped ? groupAttentionByChat(filtered) : [];
  const hint = document.getElementById('pending-hint');
  hint.textContent = pendingItems.length
    ? (view.pendingGrouped
      ? `${filtered.length}/${pendingItems.length} 条 · ${groups.length} 个会话（按群分组）`
      : `${filtered.length}/${pendingItems.length} 条待回复${view.pendingVerdict === 'all' ? '' : '（已筛选）'}`)
    : '';

  const list = document.getElementById('pending-list');
  const drafts = new Map();
  list.querySelectorAll('textarea[data-item-id]').forEach(t => {
    if (t.disabled || !t.dataset.itemId || !t.value) return;
    drafts.set(t.dataset.itemId, t.value);
  });
  list.replaceChildren();
  if (!pendingItems.length) {
    list.appendChild(emptyBox('没有待回复的私聊', '私聊里最后一条需要你回应时，会出现在这里。'));
    updateLLMControls();
    return;
  }
  if (!filtered.length) {
    list.appendChild(emptyBox('没有符合筛选的待回复', '换一个筛选条件试试。'));
    updateLLMControls();
    return;
  }
  if (view.pendingGrouped) {
    groups.forEach(g => list.appendChild(pendingGroupCard(g)));
  } else {
    sortAttention(filtered, 'newest').forEach(it => list.appendChild(pendingCard(it)));
  }
  if (drafts.size) {
    list.querySelectorAll('textarea[data-item-id]').forEach(t => {
      const v = drafts.get(t.dataset.itemId);
      if (v === undefined) return;
      t.value = v;
      const send = t.parentElement && t.parentElement.querySelector('.pending-actions .btn-primary');
      if (send) send.disabled = !t.value.trim();
      const counter = t.parentElement && t.parentElement.querySelector('.char-count');
      if (counter) counter.textContent = `${t.value.length} 字`;
    });
  }
  updateLLMControls();
}

function pendingGroupCard(g) {
  const wrap = el('section', 'group-card pending-group');
  const head = el('div', 'group-head');
  head.appendChild(groupAvatar(g.chatName));
  head.appendChild(el('div', 'group-title', g.chatName));
  head.appendChild(tag(g.isGroup ? '群聊' : '私聊', 'tag-group'));
  head.appendChild(tag(`${g.items.length} 条`, 'tag-count'));
  head.appendChild(el('span', 'muted', `最新 ${timeAgo(g.latest)}`));
  const spacer = el('span', 'spacer');
  head.appendChild(spacer);
  if (g.items.length > 1) {
    const done = el('button', 'btn btn-ghost', '全部已处理');
    done.onclick = () => donePendingGroup(g, done);
    head.appendChild(done);
  }
  wrap.appendChild(head);
  const body = el('div', 'group-items');
  g.items.forEach(it => body.appendChild(pendingCard(it, true)));
  wrap.appendChild(body);
  return wrap;
}

async function donePendingGroup(g, btn) {
  if (!confirm(`把「${g.chatName}」的 ${g.items.length} 条待回复全部标记已处理？`)) return;
  if (btn) btn.disabled = true;
  let ok = 0;
  try {
    for (const it of g.items) {
      await api(`/api/items/${encodeURIComponent(it.id)}/done`, { method: 'POST', body: '{}' });
      ok++;
    }
    toast(`已处理 ${ok} 条`, 'ok');
  } catch (e) {
    toast(`已处理 ${ok} 条，后续失败：${e.message}`, 'error');
  } finally {
    await refresh();
  }
}

function pendingCard(item, grouped = false) {
  const card = el('article', 'card');
  const head = el('div', 'card-head');
  head.appendChild(tag('待回复', 'tag-pending'));
  if (item.llmVerdict) head.appendChild(tag(verdictLabel(item.llmVerdict), `tag-verdict tag-${item.llmVerdict}`));
  if (!grouped) {
    head.appendChild(el('div', 'card-title', item.chatName || item.chatID));
    head.appendChild(tag(item.isGroup ? '群聊' : '私聊', 'tag-group'));
  }
  card.appendChild(head);
  card.appendChild(el('div', 'card-meta', `${timeAgo(item.lastSeen)} · ${fmtTime(item.lastSeen)}`));
  card.appendChild(textBlock(item.snippet || '[非文本消息]', 'card-snippet pending-snippet', 4));
  if (item.llmReason) card.appendChild(el('div', 'verdict-reason', `AI：${item.llmReason}`));

  const input = el('textarea', 'pending-reply');
  input.dataset.itemId = item.id; // 供 render() 刷新前后按条目标识找回草稿
  const draftKey = `${item.id}|${item.lastSeen || ''}`;
  const savedDraft = pendingDrafts.get(draftKey) || '';
  input.value = savedDraft;
  input.placeholder = item.isGroup ? '快捷回复（群聊发送前会二次确认）' : '快捷回复…';
  if (item.llmSuggestions.length) {
    const box = el('div', 'suggestions');
    box.appendChild(el('span', 'suggestions-label', 'AI 建议'));
    item.llmSuggestions.forEach(text => {
      const chip = el('button', 'suggestion', text);
      chip.type = 'button';
      chip.title = '填入输入框，不会自动发送';
      chip.onclick = () => {
        input.value = text;
        input.dispatchEvent(new Event('input'));
        input.focus();
      };
      box.appendChild(chip);
    });
    card.appendChild(box);
  }
  const actions = el('div', 'pending-actions');
  const counter = el('span', 'char-count', savedDraft ? `${savedDraft.length} 字` : '0 字');
  const send = el('button', 'btn btn-primary', '发送');
  send.disabled = !input.value.trim();
  const suggest = el('button', 'btn suggest-btn', 'AI 建议');
  suggest.type = 'button';
  suggest.title = '基于最近消息生成候选回复（仅填入输入框）';
  suggest.onclick = () => suggestFor(item, suggest);
  const dismiss = actionBtn('不相关', () => act(item, 'dismiss'));
  dismiss.title = '这条不需要回复，从列表移除；不会影响以后的消息';
  const done = actionBtn('已处理', () => act(item, 'done'));
  done.title = '这件事已经处理完';
  const spacer = el('span', 'spacer');
  actions.appendChild(counter);
  actions.appendChild(spacer);
  const context = actionBtn('上下文', () => openItemContext(item));
  context.title = '查看这条消息之前的对话';
  actions.appendChild(context);
  actions.appendChild(suggest);
  actions.appendChild(send);
  const metaActions = el('div', 'pending-meta-actions');
  metaActions.appendChild(el('span', 'muted', '不需要回复？'));
  dismiss.classList.add('link-btn');
  done.classList.add('link-btn');
  metaActions.appendChild(dismiss);
  metaActions.appendChild(done);
  input.addEventListener('input', () => {
    counter.textContent = `${input.value.length} 字`;
    send.disabled = !input.value.trim();
    if (input.value) pendingDrafts.set(draftKey, input.value);
    else pendingDrafts.delete(draftKey);
  });
  input.addEventListener('keydown', e => {
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
      e.preventDefault();
      send.click();
    }
  });
  send.onclick = async () => {
    if (!input.value.trim()) return;
    if (item.isGroup && !confirm(`发送到群「${item.chatName}」？\n\n${input.value}`)) return;
    send.disabled = true;
    try {
      const data = await api('/api/reply', {
        method: 'POST',
        timeoutMs: 30000,
        body: JSON.stringify({
          chatID: item.chatID,
          chatName: item.chatName,
          isGroup: item.isGroup,
          text: input.value,
          confirm: true,
        }),
      });
      send.textContent = '已发送';
      pendingDrafts.delete(draftKey);
      input.disabled = true;
      toast('已发送', 'ok');
      if (data && data.msgID) {
        addRevokeNotice({ msgID: data.msgID, chatID: item.chatID, chatName: item.chatName, isGroup: item.isGroup });
      }
      refresh();
    } catch (e) {
      send.disabled = !input.value.trim();
      toast('发送失败：' + e.message, 'error');
    }
  };
  card.appendChild(input);
  card.appendChild(actions);
  card.appendChild(metaActions);
  return card;
}

// 单条 AI 建议：只生成候选文本，填入输入框由用户确认后手动发送；
// 不会自动发送，也不改变条目状态。
async function suggestFor(item, btn) {
  if (btn.disabled) return;
  if (llmStatus && llmStatus.enabled === false) {
    toast('AI 功能未开启，无法生成建议（在设置里查看开启方法）', 'error');
    return;
  }
  const old = btn.textContent;
  btn.disabled = true;
  btn.textContent = '生成中…';
  try {
    const data = await api(`/api/items/${encodeURIComponent(item.id)}/suggest`, { method: 'POST', body: '{}', timeoutMs: 120000 });
    item.llmSuggestions = Array.isArray(data && data.suggestions) ? data.suggestions.map(String) : [];
    if (!item.llmSuggestions.length) {
      toast('没有生成可用建议', 'info');
      btn.disabled = false;
      btn.textContent = old;
      return;
    }
    toast('已生成建议，点击候选填入输入框', 'ok');
    renderPending();
    loadLLMStatus();
  } catch (e) {
    btn.disabled = false;
    btn.textContent = old;
    toast('生成建议失败：' + e.message, 'error');
  }
}

// 批量分诊最近待回复条目；结果只写 advisory 字段，不改变条目状态。
async function runTriage() {
  const btn = document.getElementById('triage-run');
  if (!btn || btn.disabled) return;
  if (llmStatus && llmStatus.enabled === false) {
    toast('AI 功能未开启，分诊暂不可用（在设置里查看开启方法）', 'error');
    return;
  }
  const old = btn.textContent;
  btn.disabled = true;
  btn.textContent = '分诊中…';
  try {
    const data = await api('/api/triage', { method: 'POST', body: '{}', timeoutMs: 120000 });
    const n = Number(data && data.triaged) || 0;
    if (!n) {
      toast('没有待分诊的条目', 'info');
    } else {
      toast(`已分诊 ${n} 条：需回复 ${Number(data.needs_reply) || 0} / 知会 ${Number(data.fyi) || 0} / 已结束 ${Number(data.closed) || 0}`, 'ok');
    }
    await refresh();
    if (view.tab === 'pending') renderPending();
    loadLLMStatus();
  } catch (e) {
    toast('AI 分诊失败：' + e.message, 'error');
  } finally {
    btn.disabled = false;
    btn.textContent = old || 'AI 分诊';
  }
}

// R22：快捷回复成功后 2 分钟内可撤回。提示挂在常驻容器上，短于一次状态
// 刷新周期也不会被卡片重渲染冲掉；到时或撤回成功后自行移除。
function addRevokeNotice(info) {
  const bar = document.getElementById('revoke-bar');
  if (!bar) return;
  const box = el('div', 'revoke-notice');
  box.appendChild(el('span', null, `已回复「${info.chatName || info.chatID}」`));
  const btn = el('button', 'btn', '撤回 (120)');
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
      toast('已撤回', 'ok');
      finish();
    } catch (e) {
      btn.disabled = false;
      toast('撤回失败：' + e.message, 'error');
    }
  };
}

// 2 天缓存只服务“非搜索”视图；搜索态失败/为空不覆盖缓存，清空关键词即可恢复。
async function loadActivity() {
  try {
    const msgs = await api('/api/activity?days=2');
    activity = (Array.isArray(msgs) ? msgs : []).map(normMessage);
    activityError = '';
  } catch (e) {
    activity = [];
    activityError = e.message;
  }
  if (view.tab === 'activity') renderActivity();
}

function activityAllMessages() {
  return [...(Array.isArray(activity) ? activity : []), ...((activitySearch && activitySearch.items) || [])];
}

function activityChatLabel() {
  const m = activityAllMessages().find(x => x.chatID === view.activityChat);
  return m ? (m.chatName || m.chatID) : '';
}

function renderActivityChatOptions() {
  const select = document.getElementById('activity-chat');
  if (!select) return;
  const seen = new Map();
  for (const m of activityAllMessages()) {
    if (!m.chatID || seen.has(m.chatID)) continue;
    seen.set(m.chatID, `${m.chatName || m.chatID}${m.isGroup ? '（群）' : ''}`);
  }
  select.replaceChildren();
  const all = document.createElement('option');
  all.value = '';
  all.textContent = '全部会话';
  select.appendChild(all);
  for (const [id, label] of seen) {
    const opt = document.createElement('option');
    opt.value = id;
    opt.textContent = label;
    select.appendChild(opt);
  }
  if (view.activityChat && !seen.has(view.activityChat)) {
    const opt = document.createElement('option');
    opt.value = view.activityChat;
    opt.textContent = '已选会话';
    select.appendChild(opt);
  }
  select.value = view.activityChat;
}

function filterActivityChat(msgs) {
  const list = Array.isArray(msgs) ? msgs : [];
  if (!view.activityChat) return list;
  return list.filter(m => m.chatID === view.activityChat);
}

function activityChatHint() {
  const name = activityChatLabel();
  return view.activityChat ? `仅看：${name || view.activityChat}` : '';
}

function renderActivity() {
  const list = document.getElementById('activity-list');
  const hint = document.getElementById('activity-hint');
  const more = document.getElementById('activity-more');
  renderActivityChatOptions();
  const q = searchQueryText(view.activityQ);
  if (q) {
    renderActivitySearch(list, hint, more, q);
    return;
  }
  if (activity === null) {
    hint.textContent = '最近 2 天消息';
    list.replaceChildren(el('div', 'muted', '加载中…'));
    return;
  }
  if (activityError) {
    list.replaceChildren(emptyBox('加载失败', activityError));
    return;
  }
  const filtered = filterActivityChat(activity);
  hint.textContent = [
    state.activityFiltered ? '部分消息已按规则隐藏' : '',
    activityChatHint(),
    `最近 2 天 · ${filtered.length} 条消息`,
  ].filter(Boolean).join(' · ');
  const shown = filtered.slice(0, view.activityLimit);
  list.replaceChildren();
  if (!shown.length) {
    list.appendChild(emptyBox(view.activityChat ? '该会话最近 2 天没有消息' : '最近 2 天没有消息', '搜索框可检索最近 30 天的消息。'));
    return;
  }
  const groups = groupByDay(shown);
  for (const group of groups) {
    const head = el('div', 'day-head');
    head.appendChild(el('span', null, group.label));
    head.appendChild(el('span', 'muted', `${group.items.length} 条`));
    list.appendChild(head);
    for (const m of group.items) list.appendChild(messageCard(m));
  }
  more.classList.toggle('hidden', shown.length >= filtered.length);
}

// 搜索态渲染：同一份 messageCard（textContent + linkify），按自然日分组。
// 标题展示命中数；加载中/错误都内联在列表区域，不弹窗。
function renderActivitySearch(list, hint, more, q) {
  renderActivityChatOptions();
  more.classList.add('hidden');
  const matched = activitySearch && activitySearch.q === q;
  const matchedItems = matched ? filterActivityChat(activitySearch.items) : [];
  const chatSuffix = activityChatHint() ? ` · ${activityChatHint()}` : '';
  if (activitySearchLoading || (!matched && !activitySearchError)) hint.textContent = '搜索中…';
  else if (matched) hint.textContent = searchHeader(q, matchedItems.length) + chatSuffix;
  else hint.textContent = '';
  if (activitySearchError) {
    list.replaceChildren(emptyBox('搜索失败', activitySearchError));
    return;
  }
  if (!matched) {
    // 保留上一轮结果直到新响应到达，避免输入时列表反复闪空。
    if (!activitySearchLoading) list.replaceChildren(el('div', 'muted', '搜索中…'));
    return;
  }
  list.replaceChildren();
  if (!matchedItems.length) {
    list.appendChild(emptyBox('没有匹配的消息', view.activityChat ? '当前筛选会话内没有命中，换关键词或切回全部会话。' : '换个关键词，或放宽时间范围（当前 30 天）。'));
    return;
  }
  for (const group of groupByDay(matchedItems)) {
    const head = el('div', 'day-head');
    head.appendChild(el('span', null, group.label));
    head.appendChild(el('span', 'muted', `${group.items.length} 条`));
    list.appendChild(head);
    for (const m of group.items) list.appendChild(messageCard(m));
  }
}

function scheduleActivitySearch() {
  clearTimeout(activitySearchTimer);
  // 任何输入变化都立即让在途响应失效：旧关键词的结果不得回填到新关键词下。
  activitySearchSeq++;
  activitySearchLoading = false;
  activitySearchError = '';
  const q = searchQueryText(view.activityQ);
  if (!q) {
    // 退出搜索：立即恢复 2 天缓存；缓存缺失时重新加载。
    activitySearch = null;
    renderActivity();
    if (activity === null) loadActivity();
    return;
  }
  renderActivity();
  activitySearchTimer = setTimeout(() => runActivitySearch(q), ACTIVITY_SEARCH_DEBOUNCE_MS);
}

async function runActivitySearch(q) {
  const seq = ++activitySearchSeq;
  activitySearchLoading = true;
  activitySearchError = '';
  if (view.tab === 'activity') renderActivity();
  try {
    const msgs = await api(searchPath(q));
    if (seq !== activitySearchSeq) return; // 过期响应：用户已改词/清空
    activitySearch = { q, items: (Array.isArray(msgs) ? msgs : []).map(normMessage) };
  } catch (e) {
    if (seq !== activitySearchSeq) return;
    activitySearch = null;
    activitySearchError = e.message || '搜索失败';
  } finally {
    if (seq === activitySearchSeq) {
      activitySearchLoading = false;
      if (view.tab === 'activity') renderActivity();
    }
  }
}

function openActivityChat(m) {
  switchTab('contacts');
  openContact({
    chatID: m.chatID,
    chatName: m.chatName,
    isGroup: m.isGroup,
    messageCount: 0,
    lastMessage: m.sendTime,
    lastText: m.text || '',
  });
}

function messageCard(m) {
  const card = el('article', 'activity-card');
  const who = m.sender || m.chatName || '?';
  const avatar = el('span', 'activity-avatar', contactInitial(who));
  avatar.style.setProperty('--avatar-hue', String(contactHue(who)));
  card.appendChild(avatar);
  const body = el('div', 'activity-body');
  const head = el('div', 'activity-head');
  head.appendChild(el('span', 'activity-sender', m.sender || '未知发送人'));
  if (m.chatName) {
    head.appendChild(el('span', 'activity-chat', m.chatName));
    if (m.isGroup) head.appendChild(tag('群', 'tag-group'));
  }
  const time = el('span', 'activity-time', timeAgo(m.sendTime));
  time.title = fmtTime(m.sendTime);
  head.appendChild(time);
  body.appendChild(head);
  body.appendChild(textBlock(m.text || '[非文本消息]', 'activity-text', 6));
  if (m.chatID) {
    const actions = el('div', 'activity-actions');
    const open = el('button', 'activity-open', '在通讯录打开 →');
    open.type = 'button';
    open.onclick = () => openActivityChat(m);
    actions.appendChild(open);
    body.appendChild(actions);
  }
  card.appendChild(body);
  return card;
}

function setAuthFlowLink(url) {
  const link = document.getElementById('auth-link');
  if (!link) return;
  if (url && /^https?:\/\//i.test(url)) {
    link.href = url;
    link.textContent = url;
    link.classList.remove('hidden');
  } else {
    link.removeAttribute('href');
    link.textContent = '';
    link.classList.add('hidden');
  }
}

function updateAuthFlow(flow) {
  const box = document.getElementById('auth-flow');
  const title = document.getElementById('auth-flow-state');
  const cancel = document.getElementById('auth-cancel');
  const start = document.getElementById('reauth');
  if (!box || !title || !cancel || !start) return;
  const state = flow && flow.state || 'idle';
  if (state === 'idle' || state === 'ok') {
    box.classList.add('hidden');
    cancel.classList.add('hidden');
    start.disabled = false;
    return;
  }
  box.classList.remove('hidden');
  setAuthFlowLink(flow.auth_url || '');
  if (state === 'pending') {
    title.textContent = '等待浏览器完成授权…';
    cancel.classList.remove('hidden');
    start.disabled = true;
  } else if (state === 'error') {
    title.textContent = '授权失败：' + (flow.error || '未知错误');
    cancel.classList.add('hidden');
    start.disabled = false;
  } else if (state === 'cancelled') {
    box.classList.add('hidden');
    cancel.classList.add('hidden');
    start.disabled = false;
  }
}

function stopAuthPolling() {
  if (authPollTimer) {
    clearInterval(authPollTimer);
    authPollTimer = 0;
  }
}

async function checkAuthFlowStatus() {
  try {
    const flow = await api('/api/auth/login/status');
    updateAuthFlow(flow);
    if (flow.state === 'ok') {
      stopAuthPolling();
      toast('蓝信授权成功', 'ok');
      await refresh();
    } else if (flow.state === 'error' || flow.state === 'cancelled') {
      stopAuthPolling();
      if (flow.state === 'error') toast('授权失败：' + (flow.error || '未知错误'), 'error');
    }
  } catch {
    // 轮询失败保留当前 UI，下一轮再试。
  }
}

function startAuthPolling() {
  stopAuthPolling();
  authPollTimer = setInterval(checkAuthFlowStatus, 1500);
  checkAuthFlowStatus();
}

async function startAuthFlow() {
  const btn = document.getElementById('reauth');
  if (!btn) return;
  const old = btn.textContent;
  let pending = false;
  btn.disabled = true;
  btn.textContent = '启动中…';
  // 在用户点击的同步阶段先开一个空白页，避免 await 后被弹窗拦截。
  const popup = window.open('', '_blank');
  try {
    const data = await api('/api/auth/login/start', { method: 'POST', body: '{}' });
    const url = data && data.auth_url;
    if (url) {
      updateAuthFlow({ state: 'pending', auth_url: url });
      pending = true;
      if (popup) {
        popup.opener = null;
        popup.location.replace(url);
      }
      startAuthPolling();
    } else {
      if (popup) popup.close();
      throw new Error('daemon 未返回授权链接');
    }
  } catch (e) {
    if (popup) popup.close();
    btn.disabled = false;
    toast('启动授权失败：' + e.message, 'error');
  } finally {
    btn.textContent = old || '浏览器授权';
    btn.disabled = pending;
  }
}

async function resumeAuthFlow() {
  try {
    const flow = await api('/api/auth/login/status');
    updateAuthFlow(flow);
    if (flow.state === 'pending') startAuthPolling();
  } catch {
    // 未授权/daemon 不可用时保持静态状态。
  }
}

async function cancelAuthFlow() {
  const btn = document.getElementById('auth-cancel');
  if (btn) btn.disabled = true;
  try {
    await api('/api/auth/login/cancel', { method: 'POST', body: '{}' });
    stopAuthPolling();
    updateAuthFlow({ state: 'cancelled' });
    toast('已取消等待', 'info');
  } catch (e) {
    toast('取消失败：' + e.message, 'error');
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function submitAuthCode() {
  const input = document.getElementById('auth-code-input');
  const btn = document.getElementById('auth-code-submit');
  const code = input ? input.value.trim() : '';
  if (!code) {
    toast('请输入授权码', 'error');
    if (input) input.focus();
    return;
  }
  const old = btn ? btn.textContent : '';
  if (btn) {
    btn.disabled = true;
    btn.textContent = '兑换中…';
  }
  try {
    await api('/api/auth/login/code', { method: 'POST', body: JSON.stringify({ code }), timeoutMs: 30000 });
    stopAuthPolling();
    if (input) input.value = '';
    const box = document.getElementById('auth-code-box');
    if (box) box.classList.add('hidden');
    updateAuthFlow({ state: 'ok' });
    toast('蓝信授权成功', 'ok');
    await refresh();
  } catch (e) {
    toast('兑换失败：' + e.message, 'error');
  } finally {
    if (btn) {
      btn.disabled = false;
      btn.textContent = old || '兑换授权码';
    }
  }
}

function toggleAuthCodeBox() {
  const box = document.getElementById('auth-code-box');
  if (!box) return;
  box.classList.toggle('hidden');
  if (!box.classList.contains('hidden')) document.getElementById('auth-code-input')?.focus();
}

function renderSettings() {
  const auth = state.auth || {};
  const left = daysLeft(auth.refreshExpiry);
  const badge = document.getElementById('auth-badge');
  const authStatus = document.getElementById('auth-status');
  const authExpiry = document.getElementById('auth-expiry');
  if (badge) {
    badge.className = `tag ${boardUnauthorized || auth.needsAuth ? 'tag-warn' : 'tag-ok'}`;
    badge.textContent = boardUnauthorized ? '未授权' : auth.needsAuth ? '需授权' : '正常';
  }
  if (authStatus) {
    if (boardUnauthorized) {
      authStatus.textContent = '未授权，无法读取蓝信授权状态';
    } else if (auth.needsAuth) {
      authStatus.textContent = '需要重新授权';
    } else {
      const who = auth.name || (auth.staffID ? `工号 ${auth.staffID.slice(0, 8)}…` : '');
      authStatus.textContent = who ? `已授权 · ${who}` : '已授权';
    }
  }
  if (authExpiry) {
    authExpiry.textContent = boardUnauthorized
      ? '未授权，无法读取授权状态'
      : `自动续期至 ${fmtTime(auth.refreshExpiry) || '-'}${left === null ? '' : `（剩余 ${Math.max(0, left)} 天）`} · 短期登录凭证会自动刷新`;
  }
  const sync = state.sync || {};
  document.getElementById('sync-status').textContent = boardUnauthorized
    ? '未授权，无法读取同步状态'
    : `最近同步：${fmtTime(sync.lastTick) || '-'}${sync.lastErr ? ` · 异常：${sync.lastErr}` : ' · 正常'}`;
  const info = document.getElementById('version-info');
  if (health) {
    const modules = Array.isArray(health.oekit_versions) ? health.oekit_versions.length : (health.oekit_modules || 0);
    info.textContent = `版本 ${health.version || 'dev'} · oekit 模块 ${modules} 个`;
  } else {
    info.textContent = boardUnauthorized ? '未授权，无法加载版本信息' : '版本信息加载中…';
  }
  const llmLine = document.getElementById('llm-status');
  if (llmLine) {
    if (!llmStatus) llmLine.textContent = boardUnauthorized ? '未授权，无法加载 AI 状态' : '状态加载中…';
    else if (!llmStatus.enabled) llmLine.textContent = '未配置 AI 密钥（设置环境变量后重启看板程序）';
    else llmLine.textContent = `已启用 · ${llmStatus.model || '-'} · 今日 ${llmStatus.used_today || 0}/${llmStatus.daily_call_budget || 0} 次`;
  }
  const meter = document.getElementById('llm-meter');
  const fill = document.getElementById('llm-meter-fill');
  if (meter && fill) {
    const enabled = Boolean(llmStatus && llmStatus.enabled);
    const budget = Number(llmStatus && llmStatus.daily_call_budget) || 0;
    const used = Number(llmStatus && llmStatus.used_today) || 0;
    const pct = budget > 0 ? Math.min(100, Math.round(used * 100 / budget)) : 0;
    meter.classList.toggle('hidden', !enabled);
    fill.style.width = `${pct}%`;
  }
  const notifyToggle = document.getElementById('notify-toggle');
  if (notifyToggle) notifyToggle.checked = notificationsEnabled();
  const notifyStatus = document.getElementById('notify-status');
  if (notifyStatus) notifyStatus.textContent = notificationsEnabled() ? '已开启：仅在有新待回复时提示' : '未开启';
  const tokenLine = document.getElementById('token-status');
  if (tokenLine) {
    tokenLine.textContent = hasStoredToken()
      ? '已保存本机令牌'
      : '未保存：看板 API 需要令牌，请从 daemon 启动输出获取';
  }
}

// 关注规则编辑器：读取/保存 rules.yaml。保存后由用户重启 daemon 生效，
// 避免在后台偷偷替换运行中的规则。
function renderRulePresets() {
  const box = document.getElementById('rules-presets');
  if (!box || !rulePresets) return;
  box.replaceChildren();
  for (const p of rulePresets) {
    const card = el('button', 'rules-preset');
    card.type = 'button';
    card.appendChild(el('div', 'rules-preset-title', p.title || p.id || ''));
    card.appendChild(el('div', 'rules-preset-desc', p.description || ''));
    card.appendChild(el('div', 'rules-preset-apply', '点击应用'));
    card.title = '点击应用预设（会覆盖当前规则）';
    card.onclick = () => applyPresetNow(p);
    box.appendChild(card);
  }
}

async function applyPresetNow(preset) {
  if (!preset || !confirm(`应用「${preset.title || preset.id}」预设？会覆盖当前规则。`)) return;
  try {
    const data = await api('/api/rules', {
      method: 'PUT',
      body: JSON.stringify({ content: String(preset.content || '') }),
    });
    toast(data && data.restart_required ? '预设已保存，重启看板程序后生效' : '预设已应用并生效', 'ok');
    await loadRules();
  } catch (e) {
    toast('应用预设失败：' + e.message, 'error');
  }
}

async function loadRulePresets() {
  if (rulePresets) {
    renderRulePresets();
    return;
  }
  const data = await api('/api/rules/presets');
  rulePresets = Array.isArray(data) ? data : [];
  const select = document.getElementById('rules-preset');
  if (!select) return;
  for (const p of rulePresets) {
    const opt = document.createElement('option');
    opt.value = String(p.id || '');
    opt.textContent = `${p.title || p.id || ''}${p.description ? ` — ${p.description}` : ''}`;
    select.appendChild(opt);
  }
  renderRulePresets();
}

function applyRulePreset(id) {
  const preset = (rulePresets || []).find(p => p.id === id);
  const editor = document.getElementById('rules-editor');
  const status = document.getElementById('rules-status');
  if (!preset || !editor) return;
  editor.value = String(preset.content || '');
  if (status) status.textContent = `已载入预设：${preset.title || preset.id}；点击「保存」后生效`;
}

function ruleFormGet(path) {
  let cur = ruleFormValues || {};
  for (const key of path) {
    cur = cur && typeof cur === 'object' ? cur[key] : undefined;
  }
  return Array.isArray(cur) ? cur.filter(v => typeof v === 'string') : [];
}

function ruleFormSet(path, values) {
  if (!ruleFormValues) ruleFormValues = {};
  let cur = ruleFormValues;
  for (let i = 0; i < path.length - 1; i++) {
    const key = path[i];
    if (!cur[key] || typeof cur[key] !== 'object' || Array.isArray(cur[key])) cur[key] = {};
    cur = cur[key];
  }
  cur[path[path.length - 1]] = values;
}

function escapeRegex(value) {
  return String(value).replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

function decorateRuleChatLabels() {
  for (const chat of ruleChats) {
    if (!chat.chatID) continue;
    ruleFormLabels.set(`^${escapeRegex(chat.chatID)}$`, chat.chatName || chat.chatID);
  }
}

async function loadRuleChats() {
  if (ruleChats.length) return;
  try {
    const data = await api('/api/chats?days=30&limit=100');
    ruleChats = (Array.isArray(data) ? data : []).map(c => ({
      chatID: String(pick(c, ['chat_id', 'chatID', 'ChatID']) || ''),
      chatName: String(pick(c, ['chat_name', 'chatName', 'ChatName']) || ''),
      isGroup: Boolean(pick(c, ['is_group', 'isGroup', 'IsGroup'])),
    })).filter(c => c.chatID);
    decorateRuleChatLabels();
  } catch {
    ruleChats = [];
  }
}

function renderFollowMemberField(card) {
  const rules = Array.isArray(ruleFormValues && ruleFormValues.follow_chat_members)
    ? ruleFormValues.follow_chat_members : [];
  const box = el('div', 'follow-rule-list');
  rules.forEach((rule, idx) => {
    const row = el('div', 'follow-rule');
    const main = el('div', 'follow-rule-main');
    const chat = String(rule.chat || '');
    const members = Array.isArray(rule.members) ? rule.members.map(String) : [];
    main.textContent = `${ruleFormLabels.get(chat) || chat} → ${members.join('、') || '（未设置成员）'}`;
    row.appendChild(main);
    const del = el('button', 'rule-chip-remove', '×');
    del.type = 'button';
    del.title = '移除这条群内关注';
    del.onclick = () => {
      const next = rules.slice();
      next.splice(idx, 1);
      ruleFormValues.follow_chat_members = next;
      renderRuleForm();
    };
    row.appendChild(del);
    box.appendChild(row);
  });
  card.appendChild(box);
  const addRow = el('div', 'follow-rule-add');
  const chatInput = el('input', 'search');
  chatInput.placeholder = '群名或群 ID';
  chatInput.setAttribute('list', 'rule-chat-options');
  chatInput.setAttribute('aria-label', '群内关注：群');
  const memberInput = el('input', 'search');
  memberInput.placeholder = '成员，用逗号分隔';
  memberInput.setAttribute('aria-label', '群内关注：成员');
  const add = el('button', 'btn', '添加');
  add.type = 'button';
  const addValue = () => {
    let chat = chatInput.value.trim();
    const members = memberInput.value.split(/[,，、\n]/).map(v => v.trim()).filter(Boolean);
    if (!chat || !members.length) return;
    const hit = ruleChats.find(c => c.isGroup && (c.chatName === chat || c.chatID === chat));
    if (hit) {
      chat = `^${escapeRegex(hit.chatID)}$`;
      ruleFormLabels.set(chat, hit.chatName || hit.chatID);
    }
    if (!ruleFormValues) ruleFormValues = {};
    const next = Array.isArray(ruleFormValues.follow_chat_members)
      ? ruleFormValues.follow_chat_members.slice() : [];
    const same = next.find(r => r && r.chat === chat);
    if (same) {
      const merged = [...new Set([...(same.members || []), ...members])];
      same.members = merged;
    } else {
      next.push({ chat, members: [...new Set(members)] });
    }
    ruleFormValues.follow_chat_members = next;
    renderRuleForm();
  };
  add.onclick = addValue;
  for (const input of [chatInput, memberInput]) {
    input.addEventListener('keydown', e => {
      if (e.key === 'Enter') {
        e.preventDefault();
        addValue();
      }
    });
  }
  addRow.appendChild(chatInput);
  addRow.appendChild(memberInput);
  addRow.appendChild(add);
  card.appendChild(addRow);
}

function renderRuleForm() {
  const box = document.getElementById('rules-form');
  if (!box) return;
  if (!ruleFormValues) {
    box.replaceChildren(el('div', 'muted', '表单加载中…'));
    return;
  }
  box.replaceChildren();
  const datalist = document.createElement('datalist');
  datalist.id = 'rule-chat-options';
  for (const chat of ruleChats) {
    const opt = document.createElement('option');
    opt.value = chat.chatName || chat.chatID;
    opt.label = `${chat.chatName || chat.chatID}${chat.isGroup ? '（群聊）' : '（私聊）'}`;
    datalist.appendChild(opt);
  }
  box.appendChild(datalist);

  for (const group of RULE_FORM_GROUPS) {
    const section = el('section', 'rule-group');
    const head = el('div', 'rule-group-head');
    head.appendChild(el('strong', 'rule-group-title', group.title));
    head.appendChild(el('span', 'rule-group-hint', group.hint));
    section.appendChild(head);
    const grid = el('div', 'rule-group-fields');
    for (const field of group.fields) {
      const card = el('div', 'rule-field' + (field.wide ? ' config-wide' : ''));
      card.appendChild(el('div', 'rule-field-label', field.label));
      card.appendChild(el('div', 'rule-field-hint', field.hint));
      if (field.type === 'member-rules') {
        renderFollowMemberField(card);
        grid.appendChild(card);
        continue;
      }
      const values = ruleFormGet(field.path);
      const chips = el('div', 'rule-chips');
      if (values.length) values.forEach((value, idx) => {
        const chip = el('span', 'rule-chip');
        chip.appendChild(el('span', null, ruleFormLabels.get(value) || value));
        chip.title = value;
        const del = el('button', null, '×');
        del.type = 'button';
        del.title = '移除';
        del.onclick = () => {
          const next = values.slice();
          next.splice(idx, 1);
          ruleFormSet(field.path, next);
          renderRuleForm();
        };
        chip.appendChild(del);
        chips.appendChild(chip);
      });
      if (values.length) card.appendChild(chips);
      const addRow = el('div', 'rule-field-add');
      const input = el('input', 'search');
      input.placeholder = field.placeholder || (field.chat
        ? '选择最近会话，或输入会话名/正则'
        : (field.label.includes('发送人') ? '输入发送人名称，如：CI 机器人' : '输入关键词，如：广告、心跳'));
      if (field.chat) input.setAttribute('list', 'rule-chat-options');
      input.setAttribute('aria-label', `${field.label}规则`);
      const add = el('button', 'btn', '添加');
      add.type = 'button';
      const addValue = () => {
        let value = input.value.trim();
        if (!value) return;
        if (field.chat) {
          const chat = ruleChats.find(c => c.chatName === value || c.chatID === value);
          if (chat) {
            value = `^${escapeRegex(chat.chatID)}$`;
            ruleFormLabels.set(value, chat.chatName || chat.chatID);
          }
        }
        const next = ruleFormGet(field.path);
        if (!next.includes(value)) next.push(value);
        ruleFormSet(field.path, next);
        renderRuleForm();
      };
      add.onclick = addValue;
      input.addEventListener('keydown', e => {
        if (e.key === 'Enter') {
          e.preventDefault();
          addValue();
        }
      });
      addRow.appendChild(input);
      addRow.appendChild(add);
      card.appendChild(addRow);
      grid.appendChild(card);
    }
    section.appendChild(grid);
    box.appendChild(section);
  }
}

function configFieldValue(key) {
  return configValues && Object.prototype.hasOwnProperty.call(configValues, key) ? configValues[key] : '';
}

function markConfigDirty() {
  const status = document.getElementById('config-save-status');
  if (status) status.textContent = '有未保存修改';
}

function renderConfigForm() {
  const box = document.getElementById('config-form');
  if (!box) return;
  box.replaceChildren();
  configInputs.clear();
  const pathEl = document.getElementById('config-path');
  if (pathEl) {
    const path = configValues && configValues.config_path ? String(configValues.config_path) : '';
    pathEl.textContent = path ? `配置文件：${path}` : '';
  }
  if (!configValues) {
    box.appendChild(el('div', 'muted', '配置加载中…'));
    return;
  }
  for (const group of CONFIG_GROUPS) {
    const section = el('section', 'rule-group');
    const head = el('div', 'rule-group-head');
    head.appendChild(el('strong', 'rule-group-title', group.title));
    head.appendChild(el('span', 'rule-group-hint', group.hint));
    section.appendChild(head);
    const grid = el('div', 'rule-group-fields');
    for (const field of group.fields) {
      const card = el('div', 'rule-field' + (field.wide ? ' config-wide' : ''));
      card.appendChild(el('div', 'rule-field-label', field.label));
      card.appendChild(el('div', 'rule-field-hint', field.hint));
      if (field.type === 'key-status') {
        const state = el('div', 'config-key-state');
        const configured = Boolean(configFieldValue('llm_api_key_configured'));
        state.appendChild(tag(configured ? '已设置' : '未设置', configured ? 'tag-ok' : 'tag-warn'));
        state.appendChild(el('span', 'muted', ` 环境变量：${configFieldValue('llm_api_key_env') || '-'}`));
        card.appendChild(state);
        grid.appendChild(card);
        continue;
      }
      if (field.type === 'checkbox') {
        const label = el('label', 'config-check');
        const input = document.createElement('input');
        input.type = 'checkbox';
        input.checked = Boolean(configFieldValue(field.key));
        input.dataset.configKind = 'checkbox';
        input.onchange = markConfigDirty;
        label.appendChild(input);
        label.appendChild(el('span', null, '开启'));
        card.appendChild(label);
        configInputs.set(field.key, input);
        grid.appendChild(card);
        continue;
      }
      const input = document.createElement('input');
      input.className = 'search';
      input.type = field.type === 'number' ? 'number' : 'text';
      input.dataset.configKind = field.type || 'text';
      if (field.min !== undefined) input.min = String(field.min);
      if (field.max !== undefined) input.max = String(field.max);
      if (field.placeholder) input.placeholder = field.placeholder;
      const raw = configFieldValue(field.key);
      if (field.type === 'list') input.value = Array.isArray(raw) ? raw.join(', ') : String(raw || '');
      else input.value = raw === null || raw === undefined ? '' : String(raw);
      input.oninput = markConfigDirty;
      card.appendChild(input);
      configInputs.set(field.key, input);
      grid.appendChild(card);
    }
    section.appendChild(grid);
    box.appendChild(section);
  }
}

function collectConfigValues() {
  const out = {};
  for (const [key, input] of configInputs) {
    const kind = input.dataset.configKind;
    if (kind === 'checkbox') out[key] = input.checked;
    else if (kind === 'number') out[key] = input.value.trim() === '' ? NaN : Number(input.value);
    else if (kind === 'list') {
      out[key] = input.value.split(/[,，\n]/).map(v => v.trim()).filter(Boolean);
    } else out[key] = input.value.trim();
  }
  return out;
}

export function validateConfigValues(v) {
  const numbers = [
    ['sync_interval_seconds', '同步间隔', 30, 600],
    ['sync_overlap_seconds', '重叠窗口', 0, 300],
    ['sync_concurrency', '同步并发', 1, 8],
    ['bootstrap_days', '首次回看天数', 1, 90],
    ['retention_days', '消息保留天数', 1, 365],
    ['pending_max_age_hours', '待回复有效期', 1, 720],
    ['llm_daily_call_budget', '每日调用预算', 0, 10000],
  ];
  for (const [key, label, min, max] of numbers) {
    const n = Number(v[key]);
    if (!Number.isInteger(n) || n < min || n > max) return `${label}必须是 ${min}-${max} 的整数`;
    v[key] = n;
  }
  if (!v.listen) return '监听地址不能为空';
  if (!v.dsn) return '数据库路径不能为空';
  if (v.llm_base_url && !/^https?:\/\/\S+$/i.test(v.llm_base_url)) return 'AI 接口地址必须是 http(s) URL';
  if (v.llm_base_url && !v.llm_model) return '配置了 AI 接口地址时必须填写模型名';
  if (v.lanxin_callback_addr && !/^\d{1,3}(\.\d{1,3}){3}:\d{1,5}$/.test(v.lanxin_callback_addr) && !/^[A-Za-z0-9-]+:\d{1,5}$/.test(v.lanxin_callback_addr)) return '授权回调地址必须是 host:port';
  if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(v.llm_api_key_env || '')) return 'API key 环境变量名不合法';
  if (!v.lanxin_profile) return '蓝信 profile 不能为空';
  return '';
}

async function loadConfig() {
  const status = document.getElementById('config-status');
  const saveStatus = document.getElementById('config-save-status');
  const note = document.getElementById('config-restart-note');
  if (status) status.textContent = '加载中…';
  if (saveStatus) saveStatus.textContent = '';
  if (note) note.classList.add('hidden');
  try {
    const data = await api('/api/config', { timeoutMs: 30000 });
    configValues = data && typeof data === 'object' ? data : {};
    renderConfigForm();
    if (status) status.textContent = '已加载';
  } catch (e) {
    configValues = null;
    renderConfigForm();
    if (status) status.textContent = '加载失败：' + e.message;
  }
}

async function saveConfig() {
  const btn = document.getElementById('config-save');
  const status = document.getElementById('config-save-status');
  if (!configValues || !btn) return;
  const payload = collectConfigValues();
  const invalid = validateConfigValues(payload);
  if (invalid) {
    if (status) status.textContent = invalid;
    return;
  }
  const old = btn.textContent;
  btn.disabled = true;
  btn.textContent = '保存中…';
  try {
    await api('/api/config', {
      method: 'PUT',
      body: JSON.stringify(payload),
      timeoutMs: 30000,
    });
    toast('配置已保存，重启看板程序后生效', 'ok');
    await loadConfig();
    const note = document.getElementById('config-restart-note');
    if (note) note.classList.remove('hidden');
    const saveStatus = document.getElementById('config-save-status');
    if (saveStatus) saveStatus.textContent = '已保存，待重启';
  } catch (e) {
    if (status) status.textContent = '保存失败：' + e.message;
    toast('保存配置失败：' + e.message, 'error');
  } finally {
    btn.disabled = false;
    btn.textContent = old || '保存配置';
  }
}

async function loadRulesForm() {
  const status = document.getElementById('rules-form-status');
  if (status) status.textContent = '加载中…';
  try {
    const data = await api('/api/rules/form');
    await loadRuleChats();
    ruleFormValues = data && typeof data === 'object' ? data : {};
    renderRuleForm();
    if (status) status.textContent = '';
  } catch (e) {
    if (status) status.textContent = '加载失败：' + e.message;
  }
}

async function saveRulesForm() {
  const btn = document.getElementById('rules-form-save');
  const status = document.getElementById('rules-form-status');
  if (!ruleFormValues || !btn) return;
  const old = btn.textContent;
  btn.disabled = true;
  btn.textContent = '校验中…';
  try {
    const data = await api('/api/rules/form', {
      method: 'PUT',
      body: JSON.stringify(ruleFormValues),
    });
    toast(data && data.restart_required ? '已保存，重启看板程序后生效' : '规则已保存并生效', 'ok');
    if (status) status.textContent = '已保存';
    await loadRules();
    await loadRulesForm();
  } catch (e) {
    toast('保存失败：' + e.message, 'error');
    if (status) status.textContent = '未保存：' + e.message;
  } finally {
    btn.disabled = false;
    btn.textContent = old || '保存可视化规则';
  }
}

async function loadRules() {
  const editor = document.getElementById('rules-editor');
  const status = document.getElementById('rules-status');
  if (!editor || !status) return;
  status.textContent = '加载中…';
  loadRulePresets().catch(() => {});
  loadRulesForm().catch(() => {});
  try {
    const data = await api('/api/rules');
    editor.value = String(data && data.content || '');
    status.textContent = data && data.exists ? '已加载规则文件' : '当前使用默认规则';
    status.title = data && data.path ? data.path : '';
  } catch (e) {
    status.textContent = '加载失败：' + e.message;
  }
}

async function saveRules(reset) {
  const editor = document.getElementById('rules-editor');
  const status = document.getElementById('rules-status');
  const save = document.getElementById('rules-save');
  if (!editor || !status) return;
  if (reset && !confirm('恢复默认规则？将删除自定义 rules.yaml，重启看板程序后生效。')) return;
  const old = save ? save.textContent : '';
  if (save) {
    save.disabled = true;
    save.textContent = '校验中…';
  }
  try {
    const data = await api('/api/rules', {
      method: 'PUT',
      body: JSON.stringify({ content: reset ? '' : editor.value }),
    });
    toast(reset ? '已恢复默认规则' : (data && data.restart_required ? '已保存，重启看板程序后生效' : '规则已保存并生效'), 'ok');
    const select = document.getElementById('rules-preset');
    if (select) select.value = '';
    await loadRules();
  } catch (e) {
    toast('保存失败：' + e.message, 'error');
    if (status) status.textContent = '未保存：' + e.message;
  } finally {
    if (save) {
      save.disabled = false;
      save.textContent = old || '保存';
    }
  }
}

// 本机访问令牌恢复：令牌只写 localStorage，不发往任何第三方；保存前先
// 用 /api/state 校验，避免把错误值存下来后反复 401。
async function saveBoardToken() {
  const input = document.getElementById('token-input');
  const btn = document.getElementById('token-save');
  const value = input ? input.value.trim() : '';
  if (!value) {
    toast('请输入 board-token', 'error');
    if (input) input.focus();
    return;
  }
  const old = btn ? btn.textContent : '';
  if (btn) {
    btn.disabled = true;
    btn.textContent = '校验中…';
  }
  try {
    const res = await fetch('/api/state', { headers: { 'X-Board-Token': value } });
    if (!res.ok) {
      toast('访问令牌无效，或看板后台服务未运行', 'error');
      return;
    }
    localStorage.setItem(TOKEN_KEY, value);
    if (input) input.value = '';
    toast('令牌已保存，正在重载', 'ok');
    setTimeout(() => location.reload(), 300);
  } catch (e) {
    toast('校验失败：' + e.message, 'error');
  } finally {
    if (btn) {
      btn.disabled = false;
      btn.textContent = old || '保存并重载';
    }
  }
}

function clearBoardToken() {
  try {
    localStorage.removeItem(TOKEN_KEY);
  } catch {
    // 隐私模式下忽略。
  }
  toast('已清除本机令牌', 'info');
  setTimeout(() => location.reload(), 200);
}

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

function normChat(raw) {
  const c = raw || {};
  return {
    chatID: String(pick(c, ['chat_id', 'chatID', 'ChatID']) || ''),
    chatName: String(pick(c, ['chat_name', 'chatName', 'ChatName']) || ''),
    isGroup: Boolean(pick(c, ['is_group', 'isGroup', 'IsGroup'])),
    messageCount: Number(pick(c, ['message_count', 'messageCount', 'MessageCount']) || 0) || 0,
    lastMessage: pick(c, ['last_message', 'lastMessage', 'LastMessage']) || '',
    lastText: String(pick(c, ['last_text', 'lastText', 'LastText']) || ''),
  };
}

export function filterContacts(chats, kind = 'all', q = '') {
  const query = String(q || '').trim().toLowerCase();
  return (Array.isArray(chats) ? chats : []).filter(c => {
    if (!c || !c.chatID) return false;
    if (kind === 'group' && !c.isGroup) return false;
    if (kind === 'private' && c.isGroup) return false;
    if (!query) return true;
    return `${c.chatName || ''} ${c.lastText || ''}`.toLowerCase().includes(query);
  });
}

function contactInitial(name) {
  const chars = Array.from(String(name || '').trim()).filter(ch => /[0-9A-Za-z\u4e00-\u9fff]/.test(ch));
  return chars[0] || '?';
}

function contactHue(name) {
  let h = 0;
  for (const ch of String(name || '')) h = (h * 31 + (ch.codePointAt(0) || 0)) % 360;
  return h;
}

function contactClock(iso) {
  const t = Date.parse(iso);
  if (!t) return '';
  const d = new Date(t);
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`;
}

function contactRow(c) {
  const row = el('div', 'contact-row' + (c.isGroup ? ' group' : '') +
    (activeContact && activeContact.chatID === c.chatID ? ' active' : ''));
  row.tabIndex = 0;
  row.setAttribute('role', 'button');
  row.setAttribute('aria-label', `${c.chatName || c.chatID}${c.isGroup ? '（群聊）' : '（私聊）'}`);
  const avatar = el('span', 'contact-avatar', contactInitial(c.chatName || (c.isGroup ? '群' : '?')));
  avatar.style.setProperty('--avatar-hue', String(contactHue(c.chatName || c.chatID)));
  row.appendChild(avatar);
  const main = el('div', 'contact-main');
  const line = el('div', 'contact-line');
  line.appendChild(el('span', 'contact-name', c.chatName || c.chatID));
  line.appendChild(el('span', 'contact-time', c.lastMessage ? timeAgo(c.lastMessage) : ''));
  main.appendChild(line);
  const preview = c.remote
    ? (Array.isArray(c.sectors) && c.sectors.length ? `全公司 · ${c.sectors.join(' / ')}` : '全公司联系人')
    : (c.lastText || (c.messageCount ? '（暂无文本预览）' : ''));
  main.appendChild(el('div', 'contact-preview', preview));
  row.appendChild(main);
  row.onclick = () => openContact(c);
  row.onkeydown = e => {
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault();
      openContact(c);
    }
  };
  return row;
}

function renderContacts() {
  const list = document.getElementById('contacts-list');
  if (!list) return;
  const total = document.getElementById('contacts-total');
  if (total) total.textContent = contactChats.length ? String(contactChats.length) : '';
  document.querySelectorAll('#contacts-filters .chip').forEach(chip => {
    const on = chip.dataset.contactKind === contactKind;
    chip.classList.toggle('active', on);
    chip.setAttribute('aria-pressed', on ? 'true' : 'false');
  });
  const filtered = filterContacts(contactChats, contactKind, contactQuery)
    .sort((a, b) => (Date.parse(b.lastMessage) || 0) - (Date.parse(a.lastMessage) || 0));
  list.replaceChildren();
  if (!contactChats.length && contactQuery.trim().length < 2) {
    list.appendChild(emptyBox('还没有最近会话', '最近 30 天没有同步到联系人或群消息。'));
    return;
  }
  if (!filtered.length && contactQuery.trim().length < 2) {
    list.appendChild(emptyBox('没有匹配的会话', '换一个关键词或筛选条件试试。'));
    return;
  }
  filtered.forEach(c => list.appendChild(contactRow(c)));

  if (contactQuery.trim().length >= 2) {
    list.appendChild(el('div', 'contacts-section-label', '全公司联系人'));
    if (contactSearchLoading) {
      list.appendChild(el('div', 'muted contacts-loading', '搜索全公司通讯录…'));
    } else if (contactSearchError) {
      list.appendChild(el('div', 'muted contacts-loading', `全公司搜索不可用：${contactSearchError}`));
    } else {
      const known = new Set(contactChats.map(c => c.chatID));
      const remote = contactRemote.filter(c => !known.has(c.chatID));
      if (!remote.length) list.appendChild(el('div', 'muted contacts-loading', '没有其他匹配的全公司联系人'));
      remote.forEach(c => list.appendChild(contactRow(c)));
    }
  }
}

function scheduleContactSearch() {
  if (contactSearchTimer) clearTimeout(contactSearchTimer);
  const q = contactQuery.trim();
  if (q.length < 2) {
    contactSearchLoading = false;
    contactSearchError = '';
    contactRemote = [];
    renderContacts();
    return;
  }
  contactSearchLoading = true;
  contactSearchError = '';
  renderContacts();
  contactSearchTimer = setTimeout(() => searchContactsRemote(q), 350);
}

async function searchContactsRemote(q) {
  const seq = ++contactSearchSeq;
  try {
    const data = await api(`/api/contacts/search?q=${encodeURIComponent(q)}`, { timeoutMs: 30000 });
    if (seq !== contactSearchSeq) return;
    contactRemote = (Array.isArray(data && data.contacts) ? data.contacts : []).map(c => ({
      chatID: String(c.staff_id || c.staffID || ''),
      chatName: String(c.name || ''),
      isGroup: false,
      messageCount: 0,
      lastMessage: '',
      lastText: '',
      remote: true,
      sectors: Array.isArray(c.sectors) ? c.sectors.map(String) : [],
    })).filter(c => c.chatID && c.chatName);
  } catch (e) {
    if (seq !== contactSearchSeq) return;
    contactRemote = [];
    const msg = String(e.message || '');
    contactSearchError = /10005|无权限|权限/.test(msg) ? '需要通讯录读取权限' : msg;
  } finally {
    if (seq === contactSearchSeq) {
      contactSearchLoading = false;
      renderContacts();
    }
  }
}

async function loadContacts() {
  const seq = ++contactsSeq;
  const list = document.getElementById('contacts-list');
  if (list && !contactChats.length) list.replaceChildren(el('div', 'muted contacts-loading', '加载中…'));
  try {
    const data = await api('/api/chats?days=30&limit=100', { timeoutMs: 30000 });
    if (seq !== contactsSeq) return;
    contactChats = (Array.isArray(data) ? data : []).map(normChat)
      .sort((a, b) => (Date.parse(b.lastMessage) || 0) - (Date.parse(a.lastMessage) || 0));
    if (activeContact) {
      const updated = contactChats.find(c => c.chatID === activeContact.chatID);
      if (updated) activeContact = updated;
    }
    renderContacts();
    if (activeContact) renderConversation();
  } catch (e) {
    if (seq !== contactsSeq) return;
    if (list && !contactChats.length) {
      list.replaceChildren(emptyBox('通讯录加载失败', e.message));
    }
  }
}

function openContact(chat) {
  activeContact = chat;
  contactMessages = [];
  contactLiveLoading = false;
  const layout = document.getElementById('contacts-layout');
  if (layout) layout.classList.add('show-detail');
  renderContacts();
  renderConversation();
  loadContactHistory(chat);
}

function renderConversation() {
  const empty = document.getElementById('contacts-empty');
  const conv = document.getElementById('contacts-conversation');
  if (!empty || !conv) return;
  if (!activeContact) {
    empty.classList.remove('hidden');
    conv.classList.add('hidden');
    return;
  }
  empty.classList.add('hidden');
  conv.classList.remove('hidden');
  document.getElementById('contact-name').textContent = activeContact.chatName || activeContact.chatID;
  document.getElementById('contact-meta').textContent = activeContact.remote
    ? (Array.isArray(activeContact.sectors) && activeContact.sectors.length
      ? `全公司联系人 · ${activeContact.sectors.join(' / ')}`
      : '全公司联系人 · 暂无本地消息，可直接发送')
    : `${activeContact.isGroup ? '群聊' : '私聊'} · 最近 30 天 · 共 ${activeContact.messageCount || 0} 条`;
  document.getElementById('contact-count').textContent = `${activeContact.messageCount || 0} 条`;
  const input = document.getElementById('contact-reply');
  const draft = contactDrafts.get(activeContact.chatID) || '';
  if (input && input.value !== draft && document.activeElement !== input) input.value = draft;
  updateContactComposer();
}

function updateContactComposer() {
  const input = document.getElementById('contact-reply');
  const send = document.getElementById('contact-send');
  const counter = document.getElementById('contact-draft-count');
  if (!input || !send) return;
  if (counter) counter.textContent = `${input.value.length} 字`;
  send.disabled = !input.value.trim();
  if (!activeContact) return;
  if (input.value) contactDrafts.set(activeContact.chatID, input.value);
  else contactDrafts.delete(activeContact.chatID);
}

function contactMessageView(m) {
  const wrap = el('div', 'contact-msg' + (m.senderIsMe ? ' self' : ''));
  if (m.key) wrap.dataset.key = m.key;
  const who = m.senderIsMe ? '我' : (m.sender || (m.isGroup ? '群成员' : '对方'));
  wrap.appendChild(el('div', 'contact-msg-meta', `${who} · ${contactClock(m.sendTime)}`));
  const bubble = el('div', 'contact-bubble');
  appendRichText(bubble, m.text || '[非文本消息]');
  wrap.appendChild(bubble);
  return wrap;
}

function renderContactMessages() {
  const box = document.getElementById('contact-messages');
  if (!box) return;
  box.replaceChildren();
  if (!contactMessages.length) {
    box.appendChild(emptyBox('暂无消息', '最近 30 天没有可显示的文本消息。'));
    return;
  }
  const groups = groupByDay(contactMessages);
  for (const g of groups) {
    box.appendChild(el('div', 'day-head', g.label));
    g.items.slice().reverse().forEach(m => box.appendChild(contactMessageView(m)));
  }
  box.scrollTop = box.scrollHeight;
}

async function loadLiveContactHistory(chat, btn) {
  if (!chat || !chat.chatID || contactLiveLoading) return;
  if (!activeContact || activeContact.chatID !== chat.chatID) return;
  contactLiveLoading = true;
  const button = btn || document.getElementById('contact-live');
  const old = button ? button.textContent : '';
  if (button) {
    button.disabled = true;
    button.textContent = '拉取中…';
  }
  try {
    const path = `/api/chats/${encodeURIComponent(chat.chatID)}/live?days=7&limit=100&group=${chat.isGroup ? 1 : 0}&name=${encodeURIComponent(chat.chatName || '')}`;
    const data = await api(path, { timeoutMs: 60000 });
    if (!activeContact || activeContact.chatID !== chat.chatID) return;
    const live = (Array.isArray(data) ? data : []).map(normMessage);
    const merged = new Map();
    for (const m of [...contactMessages, ...live]) {
      const key = `${m.chatID}|${m.sendTime}|${m.sender}|${m.text}`;
      merged.set(key, m);
    }
    contactMessages = [...merged.values()];
    activeContact.messageCount = Math.max(activeContact.messageCount || 0, contactMessages.length);
    renderContactMessages();
    renderConversation();
    if (chat.jumpKey) jumpToContactMessage(chat.jumpKey);
    toast(`已拉取 ${live.length} 条蓝信消息`, 'ok');
  } catch (e) {
    toast('拉取失败：' + e.message, 'error');
  } finally {
    contactLiveLoading = false;
    if (button) {
      button.disabled = false;
      button.textContent = old || '拉取蓝信消息';
    }
  }
}

function jumpToContactMessage(key) {
  if (!key) return;
  const el = [...document.querySelectorAll('#contact-messages .contact-msg')]
    .find(node => node.dataset.key === key);
  if (!el) return;
  el.classList.add('message-highlight');
  el.scrollIntoView({ block: 'center', behavior: 'smooth' });
  setTimeout(() => el.classList.remove('message-highlight'), 2400);
}

async function loadContactHistory(chat) {
  if (!chat || !chat.chatID) return;
  const seq = ++contactHistorySeq;
  const box = document.getElementById('contact-messages');
  if (box) box.replaceChildren(el('div', 'muted contacts-loading', '加载消息…'));
  try {
    const data = await api(`/api/chats/${encodeURIComponent(chat.chatID)}/messages?days=30&limit=200`, { timeoutMs: 30000 });
    if (seq !== contactHistorySeq || !activeContact || activeContact.chatID !== chat.chatID) return;
    const fetched = (Array.isArray(data) ? data : []).map(normMessage);
    // 保留本次会话刚发出、服务器尚未同步回来的本地消息，避免发送后瞬间消失。
    const locals = contactMessages.filter(m => m.local);
    for (const local of locals) {
      if (!fetched.some(f => f.senderIsMe && f.text === local.text)) fetched.push(local);
    }
    contactMessages = fetched;
    renderContactMessages();
    if (chat.jumpKey) jumpToContactMessage(chat.jumpKey);
    if (!contactMessages.length && chat.remote) {
      loadLiveContactHistory(chat);
    }
  } catch (e) {
    if (seq !== contactHistorySeq || !activeContact || activeContact.chatID !== chat.chatID) return;
    if (box) box.replaceChildren(emptyBox('消息加载失败', e.message));
  }
}

async function sendContactReply() {
  const chat = activeContact;
  const input = document.getElementById('contact-reply');
  const btn = document.getElementById('contact-send');
  if (!chat || !input || !btn) return;
  const text = input.value.trim();
  if (!text) return;
  if (chat.isGroup && !confirm(`发送到群「${chat.chatName}」？\n\n${text}`)) return;
  const old = btn.textContent;
  btn.disabled = true;
  btn.textContent = '发送中…';
  try {
    const data = await api('/api/reply', {
      method: 'POST',
      timeoutMs: 30000,
      body: JSON.stringify({
        chatID: chat.chatID,
        chatName: chat.chatName,
        isGroup: chat.isGroup,
        text,
        confirm: true,
      }),
    });
    const local = {
      chatID: chat.chatID, chatName: chat.chatName, isGroup: chat.isGroup,
      sender: '我', senderIsMe: true, sendTime: new Date().toISOString(),
      type: 'text', text, local: true,
    };
    contactMessages.push(local);
    contactDrafts.delete(chat.chatID);
    input.value = '';
    chat.lastText = text;
    chat.lastMessage = local.sendTime;
    updateContactComposer();
    renderContactMessages();
    renderContacts();
    toast('已发送', 'ok');
    if (data && data.msgID) {
      addRevokeNotice({ msgID: data.msgID, chatID: chat.chatID, chatName: chat.chatName, isGroup: chat.isGroup });
    }
    setTimeout(() => loadContactHistory(chat), 2500);
  } catch (e) {
    toast('发送失败：' + e.message, 'error');
  } finally {
    btn.textContent = old || '发送';
    updateContactComposer();
  }
}

let settingsNavReady = false;
let settingsNavState = null;

// 设置页很长：侧边导航按「当前滚动位置上方最近的卡片」高亮，而不是按
// 可见面积最大的卡片（后者在首屏会把下面的系统配置误标为当前项）。
function updateSettingsNavActive() {
  const state = settingsNavState;
  if (!state) return;
  const y = window.scrollY + 140;
  // 同一行的卡片 top 相同：保留 DOM 中第一个（左起第一张），避免把右侧
  // 的「总结与 LLM」误判成当前项。
  let current = state.panels[0] && state.panels[0].id;
  let bestTop = -Infinity;
  for (const panel of state.panels) {
    const top = panel.getBoundingClientRect().top + window.scrollY;
    if (top <= y && top > bestTop + 1) {
      bestTop = top;
      current = panel.id || current;
    }
  }
  if (!current) return;
  state.links.forEach(a => a.classList.toggle('active', a.getAttribute('href') === `#${current}`));
}

const COMMAND_ACTIONS = [
  { label: '打开概览', hint: '今日摘要与统计', run: () => switchTab('overview') },
  { label: '打开需要关注', hint: '告警、@我、关注、应用', run: () => switchTab('attention') },
  { label: '打开需要回复', hint: '私聊待回复', run: () => switchTab('pending') },
  { label: '打开通讯录', hint: '联系人与在线拉取消息', run: () => switchTab('contacts') },
  { label: '打开全部消息', hint: '最近消息与搜索', run: () => switchTab('activity') },
  { label: '打开 MCP', hint: 'AI 客户端配置与工具', run: () => switchTab('mcp') },
  { label: '打开设置', hint: '授权、配置与规则', run: () => switchTab('settings') },
  { label: '生成今日总结', hint: '按当前关注生成摘要', run: () => {
    switchTab('overview');
    generateDigest(Boolean(digestResult));
  } },
  { label: '立即同步蓝信', hint: '触发一次增量同步', run: () => {
    api('/api/scan', { method: 'POST', body: '{}', timeoutMs: 75000 })
      .then(() => { toast('同步完成', 'ok'); refresh(); })
      .catch(e => toast(e.message, 'error'));
  } },
  { label: '刷新页面', hint: '加载最新前端资源', run: () => location.reload() },
];

let commandItems = [];
let commandIndex = 0;
let commandRemote = [];
let commandMessages = [];
let commandSearchTimer = 0;
let commandSearchSeq = 0;
let commandOpen = false;

function commandQuery() {
  const input = document.getElementById('command-input');
  return input ? input.value.trim() : '';
}

function commandMatches(text, q) {
  return !q || String(text || '').toLowerCase().includes(q.toLowerCase());
}

function openCommand() {
  const dialog = document.getElementById('command-dialog');
  const input = document.getElementById('command-input');
  if (!dialog || !input) return;
  commandOpen = true;
  commandIndex = 0;
  commandRemote = [];
  commandMessages = [];
  input.value = '';
  if (!contactChats.length) loadContacts();
  renderCommand();
  if (!dialog.open) {
    if (typeof dialog.showModal === 'function') dialog.showModal();
    else dialog.setAttribute('open', '');
  }
  input.focus();
}

function closeCommand() {
  const dialog = document.getElementById('command-dialog');
  commandOpen = false;
  clearTimeout(commandSearchTimer);
  commandSearchSeq++;
  if (!dialog) return;
  if (typeof dialog.close === 'function') dialog.close();
  else dialog.removeAttribute('open');
}

function buildCommandItems() {
  const q = commandQuery();
  const items = [];
  for (const action of COMMAND_ACTIONS) {
    if (commandMatches(action.label, q) || commandMatches(action.hint, q)) {
      items.push({ type: 'action', section: '操作', label: action.label, hint: action.hint, run: action.run });
    }
  }
  const chats = (contactChats || []).filter(c => commandMatches(c.chatName, q) || commandMatches(c.lastText, q)).slice(0, 5);
  for (const chat of chats) {
    items.push({
      type: 'chat', section: '联系人 / 群', label: chat.chatName || chat.chatID,
      hint: chat.isGroup ? '群聊' : '私聊', chat,
    });
  }
  for (const m of commandMessages.slice(0, 5)) {
    items.push({
      type: 'message', section: '消息', label: messageSearchSnippet(m.text, q),
      hint: `${m.sender ? m.sender + ' · ' : ''}${m.chatName || ''} · ${timeAgo(m.sendTime)}`, message: m,
    });
  }
  const attention = (attentionItems || [])
    .filter(it => commandMatches(it.title, q) || commandMatches(it.chatName, q) || commandMatches(it.snippet, q))
    .slice(0, 5);
  for (const it of attention) {
    items.push({
      type: 'attention', section: '关注条目', label: it.title || it.chatName,
      hint: `${kindLabel(it.kind)} · ${it.chatName || ''}`, item: it,
    });
  }
  for (const remote of commandRemote) {
    if (chats.some(c => c.chatID === remote.chatID)) continue;
    items.push({
      type: 'chat', section: '全公司联系人', label: remote.chatName,
      hint: (remote.sectors || []).join(' / ') || '全公司', chat: remote,
    });
  }
  return items;
}

function renderCommand() {
  const box = document.getElementById('command-results');
  if (!box) return;
  commandItems = buildCommandItems();
  if (commandIndex >= commandItems.length) commandIndex = Math.max(0, commandItems.length - 1);
  box.replaceChildren();
  if (!commandItems.length) {
    box.appendChild(el('div', 'command-empty', commandQuery() ? '没有匹配结果' : '输入关键词搜索联系人、消息或关注条目'));
    return;
  }
  let section = '';
  commandItems.forEach((item, idx) => {
    if (item.section !== section) {
      section = item.section;
      box.appendChild(el('div', 'command-section', section));
    }
    const row = el('button', 'command-item' + (idx === commandIndex ? ' active' : ''));
    row.type = 'button';
    row.dataset.index = String(idx);
    row.appendChild(el('span', 'command-label', item.label));
    if (item.hint) row.appendChild(el('span', 'command-item-hint', item.hint));
    row.onclick = () => runCommand(item);
    box.appendChild(row);
  });
  const active = box.querySelector('.command-item.active');
  if (active && active.scrollIntoView) active.scrollIntoView({ block: 'nearest' });
}

function runCommand(item) {
  if (!item) return;
  closeCommand();
  if (item.type === 'action') {
    item.run();
    return;
  }
  if (item.type === 'chat') {
    switchTab('contacts');
    openContact(item.chat);
    return;
  }
  if (item.type === 'message') {
    switchTab('contacts');
    openContact({
      chatID: item.message.chatID,
      chatName: item.message.chatName,
      isGroup: item.message.isGroup,
      messageCount: 0,
      lastMessage: item.message.sendTime,
      lastText: item.message.text,
      jumpKey: item.message.key,
    });
    return;
  }
  if (item.type === 'attention') {
    view.kind = 'all';
    view.q = item.item.chatName || item.item.title || '';
    switchTab('attention');
    const search = document.getElementById('attention-search');
    if (search) search.value = view.q;
    renderAttention();
  }
}

// 搜索结果标题居中显示第一个命中词，避免长消息的前缀把真正命中的内容截掉。
export function messageSearchSnippet(text, query, maxLen = 70) {
  const compact = String(text || '').replace(/\s+/g, ' ').trim();
  if (!compact) return '[非文本消息]';
  const q = String(query || '').trim();
  const at = q ? compact.toLowerCase().indexOf(q.toLowerCase()) : -1;
  if (at < 0) {
    return compact.length > maxLen ? `${compact.slice(0, maxLen)}…` : compact;
  }
  const start = Math.max(0, at - 18);
  const end = Math.min(compact.length, start + maxLen);
  return `${start > 0 ? '…' : ''}${compact.slice(start, end)}${end < compact.length ? '…' : ''}`;
}

function scheduleCommandSearch() {
  clearTimeout(commandSearchTimer);
  const q = commandQuery();
  commandSearchSeq++;
  if (q.length < 2) {
    commandRemote = [];
    commandMessages = [];
    renderCommand();
    return;
  }
  commandSearchTimer = setTimeout(() => {
    const seq = ++commandSearchSeq;
    commandRemote = [];
    commandMessages = [];
    renderCommand();
    // 通讯录和消息各自渲染：上游通讯录慢/不可用时，消息结果仍能先出现。
    api(`/api/contacts/search?q=${encodeURIComponent(q)}`, { timeoutMs: 30000 })
      .then(data => {
        if (seq !== commandSearchSeq || !commandOpen) return;
        const contacts = Array.isArray(data && data.contacts) ? data.contacts : [];
        commandRemote = contacts.map(c => ({
          chatID: String(c.staff_id || c.staffID || ''),
          chatName: String(c.name || ''),
          isGroup: false,
          messageCount: 0,
          lastMessage: '',
          lastText: '',
          remote: true,
          sectors: Array.isArray(c.sectors) ? c.sectors.map(String) : [],
        })).filter(c => c.chatID && c.chatName);
        renderCommand();
      })
      .catch(() => {
        if (seq !== commandSearchSeq || !commandOpen) return;
        commandRemote = [];
        renderCommand();
      });
    api(`/api/search?q=${encodeURIComponent(q)}&days=30&limit=20`, { timeoutMs: 30000 })
      .then(data => {
        if (seq !== commandSearchSeq || !commandOpen) return;
        commandMessages = (Array.isArray(data) ? data : []).map(normMessage);
        renderCommand();
      })
      .catch(() => {
        if (seq !== commandSearchSeq || !commandOpen) return;
        commandMessages = [];
        renderCommand();
      });
  }, 300);
}

function initSettingsNav() {
  if (settingsNavReady) return;
  settingsNavReady = true;
  const nav = document.querySelector('.settings-nav');
  if (!nav) return;
  const links = [...nav.querySelectorAll('a[href^="#"]')];
  const panels = [...document.querySelectorAll('#tab-settings .settings-grid > .panel')];
  const setActive = id => links.forEach(a => a.classList.toggle('active', a.getAttribute('href') === `#${id}`));
  links.forEach(a => {
    a.onclick = e => {
      e.preventDefault();
      const id = String(a.getAttribute('href') || '').slice(1);
      const target = document.getElementById(id);
      if (!target) return;
      setActive(id);
      target.scrollIntoView({ behavior: 'smooth', block: 'start' });
    };
  });
  settingsNavState = { links, panels };
  window.addEventListener('scroll', updateSettingsNavActive, { passive: true });
  updateSettingsNavActive();
}

function switchTab(name, updateURL = true) {
  if (!TABS.includes(name)) name = 'overview';
  const changed = view.tab !== name;
  view.tab = name;
  if (changed) {
    try {
      window.scrollTo({ top: 0, behavior: 'auto' });
    } catch {
      // 非浏览器环境忽略。
    }
  }
  document.querySelectorAll('#tabs button').forEach(b => {
    const active = b.dataset.tab === name;
    b.classList.toggle('active', active);
    if (active) b.setAttribute('aria-current', 'page');
    else b.removeAttribute('aria-current');
  });
  document.querySelectorAll('.tab').forEach(t => t.classList.add('hidden'));
  document.getElementById('tab-' + name).classList.remove('hidden');
  if (updateURL) {
    try {
      const u = new URL(location.href);
      u.searchParams.set('tab', name);
      history.replaceState(null, '', u);
    } catch {
      // 非浏览器环境忽略。
    }
  }
  savePrefs();
  if (name === 'overview') {
    renderOverview();
    loadAppMessages();
  }
  else if (name === 'attention') renderAttention();
  else if (name === 'pending') renderPending();
  else if (name === 'contacts') {
    renderContacts();
    loadContacts();
  } else if (name === 'activity') {
    renderActivity();
    loadActivity();
  } else if (name === 'mcp') {
    renderMcp();
    // 每次切到 MCP 页都重新拉取：allow_send/白名单/工具清单可能已在
    // daemon 侧变化，缓存会展示过期配置。
    loadMcp();
  } else if (name === 'settings') {
    renderSettings();
    loadLLMStatus();
    loadRules();
    loadConfig();
    resumeAuthFlow();
    updateSettingsNavActive();
  }
}

function boot() {
  loadPrefs();
  syncTopbarHeight();
  window.addEventListener('resize', syncTopbarHeight);
  initSettingsNav();
  document.querySelectorAll('#tabs button').forEach(btn => {
    btn.onclick = () => switchTab(btn.dataset.tab);
  });
  document.querySelectorAll('[data-goto]').forEach(btn => {
    btn.onclick = () => switchTab(btn.dataset.goto);
  });
  document.getElementById('attention-sort').value = view.sort;
  // 只看关注页的筛选 chips，避免误绑到待回复页的分诊 chips。
  document.querySelectorAll('#tab-attention .chips .chip').forEach(chip => {
    chip.classList.toggle('active', chip.dataset.kind === view.kind);
    chip.setAttribute('aria-pressed', chip.dataset.kind === view.kind ? 'true' : 'false');
    chip.onclick = () => {
      view.kind = chip.dataset.kind;
      view.attentionLimit = ATTENTION_PAGE;
      savePrefs();
      renderAttention();
    };
  });
  document.querySelectorAll('#pending-filters .chip').forEach(chip => {
    chip.onclick = () => {
      view.pendingVerdict = chip.dataset.verdict || 'all';
      savePrefs();
      renderPending();
    };
  });
  const pendingGroupBtn = document.getElementById('pending-group-toggle');
  if (pendingGroupBtn) {
    pendingGroupBtn.classList.toggle('active', view.pendingGrouped);
    pendingGroupBtn.setAttribute('aria-pressed', view.pendingGrouped ? 'true' : 'false');
    pendingGroupBtn.onclick = () => {
      view.pendingGrouped = !view.pendingGrouped;
      savePrefs();
      renderPending();
    };
  }
  document.getElementById('triage-run').onclick = runTriage;
  const groupBtn = document.getElementById('attention-group-toggle');
  groupBtn.classList.toggle('active', view.grouped);
  groupBtn.setAttribute('aria-pressed', view.grouped ? 'true' : 'false');
  groupBtn.onclick = () => {
    view.grouped = !view.grouped;
    groupState.clear();
    savePrefs();
    renderAttention();
  };
  document.getElementById('attention-expand-all').onclick = () => {
    if (!attentionGroups.length) return;
    const allExpanded = attentionGroups.every(g => groupState.has(g.key) ? groupState.get(g.key) : g.items.length <= 3);
    attentionGroups.forEach(g => groupState.set(g.key, !allExpanded));
    renderAttention();
  };
  document.getElementById('attention-search').addEventListener('input', e => {
    view.q = e.target.value;
    view.attentionLimit = ATTENTION_PAGE;
    renderAttention();
  });
  document.getElementById('attention-sort').addEventListener('change', e => {
    view.sort = e.target.value;
    savePrefs();
    renderAttention();
  });
  document.getElementById('attention-more').onclick = loadMoreAttention;
  document.getElementById('activity-search').addEventListener('input', e => {
    view.activityQ = e.target.value;
    view.activityLimit = ACTIVITY_PAGE;
    // 防抖后走 /api/search 搜全部保留期；清空则立即恢复 2 天缓存视图。
    scheduleActivitySearch();
  });
  document.getElementById('activity-chat').addEventListener('change', e => {
    view.activityChat = e.target.value || '';
    view.activityLimit = ACTIVITY_PAGE;
    savePrefs();
    renderActivity();
  });
  document.getElementById('activity-more').onclick = () => {
    view.activityLimit += ACTIVITY_PAGE;
    renderActivity();
  };
  const helpDialog = document.getElementById('help-dialog');
  const llmConfigLink = document.getElementById('llm-config-link');
  if (llmConfigLink) llmConfigLink.onclick = () => {
    const target = document.getElementById('panel-config');
    if (target) target.scrollIntoView({ behavior: 'smooth', block: 'start' });
  };
  document.getElementById('contacts-search').addEventListener('input', e => {
    contactQuery = e.target.value;
    scheduleContactSearch();
  });
  document.querySelectorAll('#contacts-filters .chip').forEach(chip => {
    chip.onclick = () => {
      contactKind = chip.dataset.contactKind || 'all';
      renderContacts();
    };
  });
  document.getElementById('contacts-back').onclick = () => {
    const layout = document.getElementById('contacts-layout');
    if (layout) layout.classList.remove('show-detail');
  };
  document.getElementById('contact-reply').addEventListener('input', updateContactComposer);
  document.getElementById('contact-reply').addEventListener('keydown', e => {
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
      e.preventDefault();
      sendContactReply();
    }
  });
  document.getElementById('contact-send').onclick = sendContactReply;
  document.getElementById('contact-live').onclick = () => {
    if (activeContact) loadLiveContactHistory(activeContact);
  };
  const otpCopy = document.getElementById('otp-copy');
  if (otpCopy) otpCopy.onclick = copyOTPCode;
  const otpCode = document.getElementById('otp-code');
  if (otpCode) otpCode.onclick = copyOTPCode;
  // 认证平台通知不会进入 chats/fetch，因此不能只等同步 SSE；每 10 秒轻量
  // 轮询一次本机通知，保证新验证码能自动出现。
  setInterval(() => {
    loadCodes();
    if (view.tab === 'overview') loadAppMessages();
  }, 10000);
  document.getElementById('help-open').onclick = () => {
    if (helpDialog && typeof helpDialog.showModal === 'function') helpDialog.showModal();
    else if (helpDialog) helpDialog.setAttribute('open', '');
  };
  document.getElementById('help-close').onclick = () => helpDialog && helpDialog.close();
  if (helpDialog) {
    helpDialog.addEventListener('click', e => {
      if (e.target === helpDialog) helpDialog.close();
    });
  }
  const contextDialog = document.getElementById('context-dialog');
  if (contextDialog) {
    document.getElementById('context-close').onclick = () => contextDialog.close();
    contextDialog.addEventListener('click', e => {
      if (e.target === contextDialog) contextDialog.close();
    });
  }
  const commandOpenBtn = document.getElementById('command-open');
  if (commandOpenBtn) commandOpenBtn.onclick = openCommand;
  const commandDialog = document.getElementById('command-dialog');
  const commandInput = document.getElementById('command-input');
  if (commandDialog) {
    commandDialog.addEventListener('click', e => {
      if (e.target === commandDialog) closeCommand();
    });
    commandDialog.addEventListener('close', () => {
      commandOpen = false;
      clearTimeout(commandSearchTimer);
      commandSearchSeq++;
    });
  }
  if (commandInput) {
    commandInput.addEventListener('input', () => {
      commandIndex = 0;
      renderCommand();
      scheduleCommandSearch();
    });
    commandInput.addEventListener('keydown', e => {
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        commandIndex = Math.min(commandItems.length - 1, commandIndex + 1);
        renderCommand();
      } else if (e.key === 'ArrowUp') {
        e.preventDefault();
        commandIndex = Math.max(0, commandIndex - 1);
        renderCommand();
      } else if (e.key === 'Enter') {
        e.preventDefault();
        runCommand(commandItems[commandIndex]);
      }
    });
  }
  const updateReload = document.getElementById('update-reload');
  if (updateReload) updateReload.onclick = () => location.reload();
  document.getElementById('refresh-now').onclick = async () => {
    const btn = document.getElementById('refresh-now');
    if (btn.disabled) return;
    const old = btn.textContent;
    btn.disabled = true;
    btn.textContent = '刷新中…';
    btn.setAttribute('aria-busy', 'true');
    try {
      await refresh();
    } finally {
      btn.disabled = false;
      btn.textContent = old || '刷新';
      btn.removeAttribute('aria-busy');
    }
  };
  document.getElementById('mcp-copy').onclick = () => {
    if (mcpInfo && !mcpInfo.error) copyText(mcpConfigSnippet(mcpInfo), document.getElementById('mcp-copy'));
  };
  document.getElementById('mcp-cli-copy').onclick = () => {
    if (mcpInfo && !mcpInfo.error) copyText(mcpClaudeCommand(mcpInfo), document.getElementById('mcp-cli-copy'));
  };
  document.getElementById('reauth').onclick = startAuthFlow;
  document.getElementById('auth-cancel').onclick = cancelAuthFlow;
  document.getElementById('auth-code-toggle').onclick = toggleAuthCodeBox;
  document.getElementById('auth-code-submit').onclick = submitAuthCode;
  document.getElementById('auth-code-input').addEventListener('keydown', e => {
    if (e.key === 'Enter') {
      e.preventDefault();
      submitAuthCode();
    }
  });
  document.getElementById('auth-copy').onclick = () => {
    const link = document.getElementById('auth-link');
    if (link && link.href) copyText(link.href, document.getElementById('auth-copy'));
  };
  document.getElementById('auth-open').onclick = () => {
    const link = document.getElementById('auth-link');
    if (link && link.href) window.open(link.href, '_blank', 'noopener');
  };
  const mobileSettings = document.getElementById('settings-open');
  if (mobileSettings) mobileSettings.onclick = () => switchTab('settings');
  document.getElementById('token-save').onclick = saveBoardToken;
  document.getElementById('token-clear').onclick = clearBoardToken;
  const configSave = document.getElementById('config-save');
  if (configSave) configSave.onclick = saveConfig;
  const configReload = document.getElementById('config-reload');
  if (configReload) configReload.onclick = () => loadConfig();
  document.getElementById('rules-reload').onclick = () => loadRules();
  document.getElementById('rules-form-save').onclick = saveRulesForm;
  document.getElementById('rules-save').onclick = () => saveRules(false);
  document.getElementById('rules-reset').onclick = () => saveRules(true);
  document.getElementById('rules-preset').onchange = e => applyRulePreset(e.target.value);
  document.getElementById('scan-now').onclick = () => api('/api/scan', { method: 'POST', body: '{}', timeoutMs: 75000 })
    .then(() => { toast('同步完成', 'ok'); refresh(); }).catch(e => toast(e.message, 'error'));
  document.getElementById('scan-full').onclick = () => api('/api/scan', { method: 'POST', body: JSON.stringify({ fullDays: 7 }), timeoutMs: 75000 })
    .then(() => { toast('已重新同步最近 7 天', 'ok'); refresh(); }).catch(e => toast(e.message, 'error'));
  document.getElementById('digest-generate').onclick = () => generateDigest(Boolean(digestResult));
  document.getElementById('digest-copy').onclick = () => {
    if (!digestResult || !digestResult.markdown) return;
    copyText(String(digestResult.markdown), document.getElementById('digest-copy'))
      .then(() => toast('总结已复制', 'ok'))
      .catch(() => toast('复制失败', 'error'));
  };
  document.getElementById('notify-toggle').checked = notificationsEnabled();
  document.getElementById('notify-toggle').onchange = toggleNotifications;
  document.addEventListener('keydown', e => {
    const active = document.activeElement;
    const tag = active && active.tagName;
    const typing = tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || (active && active.isContentEditable);
    if ((e.metaKey || e.ctrlKey) && String(e.key).toLowerCase() === 'k') {
      e.preventDefault();
      openCommand();
      return;
    }
    if (!typing && !e.metaKey && !e.ctrlKey && !e.altKey && String(e.key).toLowerCase() === 'c' && activeOTP(otpCodes).length) {
      e.preventDefault();
      copyOTPCode();
    }
    if (!typing && !e.metaKey && !e.ctrlKey && !e.altKey && String(e.key).toLowerCase() === 'r') {
      e.preventDefault();
      refresh();
    }
    if (!typing && !e.metaKey && !e.ctrlKey && !e.altKey && e.key === '?') {
      e.preventDefault();
      if (helpDialog) helpDialog.showModal();
    }
  });
  switchTab(view.tab, false);
  renderDigest();
  refresh();
  loadLatestDigest();
  loadHealth();
  loadLLMStatus();
  setInterval(loadHealth, 30000);
  connectSSE();
  setInterval(refresh, 30000);
}

if (typeof document !== 'undefined') boot();