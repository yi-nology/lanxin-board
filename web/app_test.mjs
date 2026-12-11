import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { splitLinks, timeAgo, syncErrorText, kindLabel, filterAttention, sortAttention, groupByDay, snippetWithoutTitle, mcpConfigSnippet, mcpClaudeCommand, shellQuote, searchQueryText, searchPath, searchHeader, digestStatusText, digestButtonText, groupAttentionByChat, verdictLabel, filterPendingByVerdict, regexpEscape, validateConfigValues, activeOTP, otpRemaining, filterContacts, isImportantAttention, messageSearchSnippet } from './app.js';

test('splitLinks marks http links only', () => {
  const segs = splitLinks('看这个 https://gitlab.example.com/x 和 http://192.0.2.10:1/y 以及 ftp://z');
  assert.equal(segs[0].type, 'text');
  const links = segs.filter(s => s.type === 'link').map(s => s.value);
  assert.deepEqual(links, ['https://gitlab.example.com/x', 'http://192.0.2.10:1/y']);
});

test('splitLinks returns single text when no link', () => {
  assert.deepEqual(splitLinks('纯文本'), [{ type: 'text', value: '纯文本' }]);
});

test('timeAgo buckets', () => {
  const now = Date.parse('2026-12-05T16:00:00Z');
  assert.equal(timeAgo('2026-12-05T15:59:30Z', now), '刚刚');
  assert.equal(timeAgo('2026-12-05T15:30:00Z', now), '30 分钟前');
  assert.equal(timeAgo('2026-12-05T10:00:00Z', now), '6 小时前');
  assert.equal(timeAgo('2026-12-03T16:00:00Z', now), '2 天前');
});

test('messageSearchSnippet keeps the first match visible', () => {
  const text = `${'前缀'.repeat(30)}服务器${'后缀'.repeat(30)}`;
  const snippet = messageSearchSnippet(text, '服务器', 50);
  assert.ok(snippet.includes('服务器'), 'match must be preserved');
  assert.ok(snippet.startsWith('…'), 'long prefix should be elided');
  assert.ok(snippet.endsWith('…'), 'long suffix should be elided');
  assert.ok(snippet.length <= 52);
  assert.equal(messageSearchSnippet('  a\n b  ', 'a'), 'a b');
  assert.equal(messageSearchSnippet('短消息', '不存在'), '短消息');
});

// 同步失败横幅：空/空白不显示；有错误时保留原文并加固定前缀。
test('syncErrorText prefixes real errors only', () => {
  assert.equal(syncErrorText(''), '');
  assert.equal(syncErrorText(undefined), '');
  assert.equal(syncErrorText(null), '');
  assert.equal(syncErrorText('   '), '');
  assert.equal(syncErrorText(' 网关超时 '), '同步失败：网关超时');
});

// 回归护栏：服务端 hub.Emit("state", …) 写出命名事件，onmessage 收不到；
// 源码必须显式订阅 'state'，且注释把事件名钉在服务端发射点上。
test('app.js subscribes to the named state SSE event', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  assert.ok(src.includes("addEventListener('state'"), "missing es.addEventListener('state', ...)");
  assert.ok(src.includes('hub.Emit("state"'), 'missing comment pinning hub.Emit("state", ...)');
});

// 回归护栏：状态刷新不得冲掉正在输入的快捷回复；SSE 重连必须有回放窗口与
// 防抖合并，避免重连后整圈重放各触发一次 /api/state。
test('app.js preserves reply drafts and collapses SSE replay bursts', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  assert.ok(src.includes('data-item-id'), 'missing draft textarea data-item-id marker');
  assert.ok(src.includes('pendingDrafts'), 'drafts must survive filter/full re-render');
  assert.ok(src.includes('.pending-actions .btn-primary'), 'draft restore must target the send button, not AI suggest');
  assert.ok(src.includes('refreshDebounced'), 'missing debounced refresh helper');
  assert.ok(src.includes('replaying'), 'missing SSE replay window marker');
});

// MCP 页信息必须随 tab 切换/全局刷新重新拉取，且加载/错误时复制按钮禁用
// （避免展示过期 allow_send/白名单，或点击后静默无响应）。
test('MCP tab reloads info and gates the copy button', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  assert.ok(src.includes("if (view.tab === 'mcp') loadMcp();"), 'missing reload on global refresh');
  assert.ok(src.includes('loadMcp();'), 'missing reload on tab switch');
  assert.ok(src.includes('mcpLoading'), 'missing loading state');
  assert.ok(src.includes('const disabled = mcpLoading'), 'copy button not gated by loading');
});

// 提示词元数据来自 /api/mcp/info.prompts；渲染必须用 textContent（禁止 innerHTML），
// 并在加载/错误分支清空，避免展示上一份配置。
test('MCP tab renders prompt metadata with textContent only', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  assert.ok(src.includes('info.prompts'), 'missing prompts from /api/mcp/info');
  assert.ok(src.includes("getElementById('mcp-prompts')"), 'missing prompts container');
  assert.ok(src.includes("getElementById('mcp-prompt-count')"), 'missing prompt count');
  assert.ok(!src.includes('innerHTML'), 'prompt rendering must not use innerHTML');
});

test('kindLabel maps known kinds to Chinese labels', () => {
  assert.equal(kindLabel('alert'), '告警');
  assert.equal(kindLabel('mention'), '@我');
  assert.equal(kindLabel('follow'), '关注');
  assert.equal(kindLabel('app'), '应用');
  assert.equal(kindLabel('pending'), '待回复');
  assert.equal(kindLabel('other'), 'other');
});

const items = [
  { kind: 'alert', chatName: '告警群', title: '磁盘不足', snippet: 'disk low', lastSeen: '2026-12-06T02:00:00+08:00' },
  { kind: 'mention', chatName: '项目群', title: '@测试用户 看下', snippet: '审批', lastSeen: '2026-12-06T03:00:00+08:00' },
  { kind: 'alert', chatName: '项目群', title: '部署失败', snippet: 'pipeline', lastSeen: '2026-12-06T01:00:00+08:00' },
];

test('filterAttention filters by kind and keyword', () => {
  assert.equal(filterAttention(items, 'all', '').length, 3);
  assert.equal(filterAttention(items, 'mention', '').length, 1);
  assert.equal(filterAttention(items, 'alert', '').length, 2);
  assert.equal(filterAttention(items, 'all', '项目').length, 2);
  assert.equal(filterAttention(items, 'all', '磁盘').length, 1);
  assert.equal(filterAttention(items, 'alert', '审批').length, 0);
});

test('filterAttention supports follow items', () => {
  const list = [...items, { kind: 'follow', chatName: '客户群', title: '王总：合同确认', snippet: '合同', lastSeen: '2026-12-06T05:00:00+08:00', severity: 'normal' }];
  assert.equal(filterAttention(list, 'follow', '').length, 1);
  assert.equal(filterAttention(list, 'all', '').length, 4);
  assert.equal(filterAttention(list, 'all', '合同').length, 1);
  assert.equal(sortAttention(list, 'priority')[0].kind, 'mention');
});

test('important focus keeps human/followed/app/private items', () => {
  const list = [
    { kind: 'alert', isGroup: true, chatName: '大告警群' },
    { kind: 'alert', isGroup: false, chatName: '同事' },
    { kind: 'mention', isGroup: true, chatName: '项目群' },
    { kind: 'follow', isGroup: true, chatName: '客户群' },
    { kind: 'app', isGroup: true, chatName: '构建机器人' },
  ];
  assert.deepEqual(list.map(isImportantAttention), [false, true, true, true, true]);
  assert.equal(filterAttention(list, 'important', '').length, 4);
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  assert.ok(html.includes('data-kind="important"'), 'missing important filter chip');
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  assert.ok(src.includes("'important', 'alert', 'mention', 'follow', 'app'"), 'attention filters must persist');
});

test('sortAttention respects priority/newest/oldest/chat', () => {
  assert.deepEqual(sortAttention(items, 'newest').map(i => i.title), ['@测试用户 看下', '磁盘不足', '部署失败']);
  assert.equal(sortAttention(items, 'priority')[0].kind, 'mention');
  assert.deepEqual(sortAttention(items, 'oldest').map(i => i.title), ['部署失败', '磁盘不足', '@测试用户 看下']);
  const byChat = sortAttention(items, 'chat').map(i => i.chatName);
  assert.deepEqual(byChat, ['告警群', '项目群', '项目群']);
  assert.notEqual(sortAttention(items, 'newest'), items, 'must return a copy');
});

test('groupByDay groups today/yesterday by local date', () => {
  const now = new Date(2026, 11, 6, 12, 0, 0).getTime();
  const msgs = [
    { sendTime: '2026-12-06T09:00:00+08:00', text: 'today' },
    { sendTime: '2026-12-05T09:00:00+08:00', text: 'yesterday' },
    { sendTime: '2026-12-03T09:00:00+08:00', text: 'older' },
  ];
  const groups = groupByDay(msgs, now);
  assert.deepEqual(groups.map(g => g.label), ['今天', '昨天', '12 月 3 日']);
  assert.equal(groups[0].items[0].text, 'today');
});

// 乱序输入：分组顺序必须按每组最新一条消息的时间倒序，而不是首次出现顺序
// （旧实现按 Map 插入顺序排名，旧日期会顶到最前面）。
test('groupByDay orders groups by newest message when input is unordered', () => {
  const now = new Date(2026, 11, 6, 12, 0, 0).getTime();
  const msgs = [
    { sendTime: '2026-12-03T09:00:00+08:00', text: 'older-first' },
    { sendTime: '2026-12-04T18:00:00+08:00', text: 'middle-late' },
    { sendTime: '2026-12-06T09:00:00+08:00', text: 'today' },
    { sendTime: '2026-12-05T09:00:00+08:00', text: 'yesterday' },
  ];
  const groups = groupByDay(msgs, now);
  assert.deepEqual(groups.map(g => g.label), ['今天', '昨天', '12 月 4 日', '12 月 3 日']);
  // 组内也按 sendTime 倒序，与输入顺序无关。
  assert.deepEqual(groups[2].items.map(m => m.text), ['middle-late']);
  assert.equal(groups[0].items[0].text, 'today');
});

// 动态搜索：关键词只 trim；URL 用 encodeURIComponent（中文/%/_ 按字面传输）；
// 标题展示命中数与 30 天窗口。
test('searchQueryText trims but keeps case for server-side matching', () => {
  assert.equal(searchQueryText('  告警  '), '告警');
  assert.equal(searchQueryText(null), '');
  assert.equal(searchQueryText(undefined), '');
  assert.equal(searchQueryText('Deploy FAILED'), 'Deploy FAILED');
});

test('searchPath encodes query and fixes the 30-day window', () => {
  assert.equal(searchPath(' 告警 '), '/api/search?q=%E5%91%8A%E8%AD%A6&days=30&limit=100');
  assert.equal(searchPath('100% & a_b'), '/api/search?q=100%25%20%26%20a_b&days=30&limit=100');
  assert.equal(searchPath('a/b?c=d'), '/api/search?q=a%2Fb%3Fc%3Dd&days=30&limit=100');
});

test('searchHeader shows query and hit count', () => {
  assert.equal(searchHeader('告警', 3), '搜索“告警”：3 条（最近 30 天）');
  assert.equal(searchHeader('  告警 ', 0), '搜索“告警”：0 条（最近 30 天）');
});

// 源码护栏：搜索必须走后端 /api/search（不能继续只过滤 2 天缓存），并且有
// 防抖、过期响应序号与“搜索中…”提示。
test('app.js searches via /api/search with debounce and stale guard', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  assert.ok(src.includes('api(searchPath(q))'), 'missing /api/search call');
  assert.ok(src.includes('activitySearchSeq'), 'missing stale-response sequence guard');
  assert.ok(src.includes('ACTIVITY_SEARCH_DEBOUNCE_MS'), 'missing debounce window');
  assert.ok(src.includes('scheduleActivitySearch'), 'input handler must schedule search');
  assert.ok(src.includes('搜索中…'), 'missing pending state');
  assert.ok(src.includes('groupByDay(matchedItems)'), 'search results must keep day grouping');
  assert.ok(src.includes('activityFiltered'), 'missing activity filter hint');
  assert.ok(!src.includes('innerHTML'), 'search rendering must not use innerHTML');
});

test('snippetWithoutTitle drops the duplicated headline', () => {
  assert.equal(snippetWithoutTitle('[警告] 磁盘 1 处触发', '[警告] 磁盘 1 处触发 详情：剩余 9%'), '详情：剩余 9%');
  assert.equal(snippetWithoutTitle('标题', '标题'), '');
  assert.equal(snippetWithoutTitle('标题', '另一段正文'), '另一段正文');
  assert.equal(snippetWithoutTitle('', '正文'), '正文');
});

test('mcpConfigSnippet builds a valid client config', () => {
  const cfg = JSON.parse(mcpConfigSnippet({ command: '/opt/my board/lanxin-board', args: ['mcp'] }));
  assert.deepEqual(cfg, { mcpServers: { 'lanxin-board': { command: '/opt/my board/lanxin-board', args: ['mcp'] } } });
  const fallback = JSON.parse(mcpConfigSnippet({}));
  assert.equal(fallback.mcpServers['lanxin-board'].command, 'lanxin-board');
  assert.deepEqual(fallback.mcpServers['lanxin-board'].args, ['mcp']);
});

test('mcpClaudeCommand quotes paths with spaces', () => {
  assert.equal(shellQuote('/tmp/lanxin-board'), '/tmp/lanxin-board');
  assert.equal(shellQuote('/opt/my board/lanxin-board'), `'/opt/my board/lanxin-board'`);
  assert.equal(
    mcpClaudeCommand({ command: '/opt/my board/lanxin-board', args: ['mcp'] }),
    `claude mcp add lanxin-board -- '/opt/my board/lanxin-board' mcp`,
  );
});

// 今日总结状态行：成功/缓存/三种降级原因各自有明确文案。
test('digestStatusText labels LLM and fallback states', () => {
  assert.equal(digestStatusText(null), '尚未生成');
  assert.equal(digestStatusText({ llm_used: true, llm_status: 'ok', cached: false }), 'AI 已启用');
  assert.equal(digestStatusText({ llm_used: true, llm_status: 'ok', cached: true }), 'AI 已启用（缓存）');
  assert.equal(digestStatusText({ llm_used: false, llm_status: 'disabled' }), '规则摘要：AI 未开启');
  assert.equal(digestStatusText({ llm_used: false, llm_status: 'budget' }), '规则摘要：预算已用完');
  assert.equal(digestStatusText({ llm_used: false, llm_status: 'error' }), '规则摘要：调用失败');
  assert.equal(digestStatusText({ llm_used: false, llm_status: 'other' }), '规则摘要');
});

test('digestButtonText switches to regenerate after a result', () => {
  assert.equal(digestButtonText(false), '生成总结');
  assert.equal(digestButtonText(true), '重新生成');
});

// 源码护栏：日报面板存在、点击才请求 /api/digest、渲染只用 textContent，
// 且首屏 boot 只 renderDigest（不发请求），避免自动消耗 LLM 预算。
test('overview digest panel renders plain text and never auto-calls', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  const css = readFileSync(new URL('./style.css', import.meta.url), 'utf8');
  assert.ok(html.includes('id="digest-content"'), 'missing digest content panel');
  assert.ok(html.includes('id="digest-generate"'), 'missing digest button');
  assert.ok(html.includes('id="digest-copy"'), 'missing digest copy button');
  assert.ok(html.includes('id="digest-status"'), 'missing digest status line');
  assert.ok(css.includes('.digest-content'), 'missing digest styles');
  assert.ok(src.includes('function renderDigestMarkdown'), 'digest must render structured markdown safely');
  assert.ok(src.includes("api('/api/digest'"), 'missing /api/digest call');
  assert.ok(src.includes('body: JSON.stringify({ force: Boolean(force) })'), 'missing force body');
  assert.ok(src.includes("document.getElementById('digest-generate').onclick"), 'button not wired');
  assert.ok(src.includes('digestResult.markdown'), 'markdown not rendered from result');
  assert.ok(!src.includes('innerHTML'), 'digest rendering must not use innerHTML');
  const bootSrc = src.slice(src.indexOf('function boot()'));
  assert.ok(bootSrc.includes('onclick = () => generateDigest'), 'digest button not wired in boot');
  assert.ok(!/\n\s+generateDigest\(/.test(bootSrc), 'boot must not call generateDigest directly');
});

test('groupAttentionByChat groups by chat and orders by latest', () => {
  const items = [
    { chatID: 'g1', chatName: '告警群', kind: 'alert', lastSeen: '2026-12-06T02:00:00+08:00' },
    { chatID: 'u1', chatName: '同事A', kind: 'pending', lastSeen: '2026-12-06T03:00:00+08:00' },
    { chatID: 'g1', chatName: '告警群', kind: 'alert', lastSeen: '2026-12-06T04:00:00+08:00' },
  ];
  const groups = groupAttentionByChat(items);
  assert.equal(groups.length, 2);
  assert.equal(groups[0].chatID, 'g1');
  assert.equal(groups[0].items.length, 2);
  assert.equal(groups[0].latest, '2026-12-06T04:00:00+08:00');
  assert.equal(groups[1].chatID, 'u1');
});


test('validateConfigValues covers ranges and formats', () => {
  const base = {
    listen: '127.0.0.1:8787',
    sync_interval_seconds: 120,
    sync_overlap_seconds: 90,
    sync_concurrency: 4,
    bootstrap_days: 7,
    dsn: '~/.lanxin-board/data/board.db',
    retention_days: 30,
    pending_max_age_hours: 72,
    llm_base_url: 'https://api.openai.com/v1',
    llm_model: 'gpt-4o-mini',
    llm_api_key_env: 'LANXIN_BOARD_LLM_KEY',
    llm_daily_call_budget: 200,
    lanxin_profile: 'default',
  };
  assert.equal(validateConfigValues({ ...base }), '');
  const bad = (patch) => validateConfigValues({ ...base, ...patch });
  assert.match(bad({ sync_interval_seconds: 5 }), /同步间隔/);
  assert.match(bad({ sync_interval_seconds: 120.5 }), /同步间隔/);
  assert.match(bad({ sync_concurrency: 0 }), /同步并发/);
  assert.match(bad({ listen: '' }), /监听地址/);
  assert.match(bad({ dsn: '' }), /数据库/);
  assert.match(bad({ llm_base_url: 'ftp://x/y' }), /http/);
  assert.match(bad({ llm_model: '' }), /模型/); // base_url 同时清空才合法
  assert.equal(validateConfigValues({ ...base, llm_base_url: '', llm_model: '' }), '');
  assert.match(bad({ llm_api_key_env: '1-BAD' }), /环境变量/);
  assert.match(bad({ lanxin_profile: '' }), /profile/);
});

test('settings exposes every config.yaml field and a restart notice', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  for (const key of [
    'listen', 'sync_interval_seconds', 'sync_overlap_seconds', 'sync_concurrency', 'bootstrap_days',
    'dsn', 'retention_days', 'pending_max_age_hours',
    'llm_base_url', 'llm_model', 'llm_api_key_env', 'llm_include_private',
    'llm_daily_call_budget', 'llm_allow_domains',
    'mcp_allow_send', 'mcp_send_allowlist',
    'lanxin_state_path', 'lanxin_profile', 'lanxin_callback_addr',
  ]) {
    assert.ok(src.includes(`key: '${key}'`), `missing config field ${key}`);
  }
  assert.ok(src.includes("api('/api/config'"), 'missing config API call');
  assert.ok(src.includes("method: 'PUT'"), 'missing config save');
  assert.ok(src.includes('config-restart-note'), 'missing restart notice');
  assert.ok(src.includes('llm_api_key_configured'), 'missing api key configured flag');
  assert.ok(!src.includes('innerHTML'), 'config rendering must not use innerHTML');
});

test('activeOTP keeps fresh codes only and sorts newest first', () => {
  const now = Date.parse('2026-12-07T12:42:00+08:00');
  const codes = [
    { code: '111111', expires_at: '2026-12-07T12:44:00+08:00', received_at: '2026-12-07T12:40:00+08:00', chat_name: 'A' },
    { code: '222222', expires_at: '2026-12-07T12:46:00+08:00', received_at: '2026-12-07T12:41:00+08:00', chat_name: 'B' },
    { code: '333333', expires_at: '2026-12-07T12:41:00+08:00', received_at: '2026-12-07T12:39:00+08:00', chat_name: 'C' },
    { code: 'bad', expires_at: '2026-12-07T12:46:00+08:00', received_at: '2026-12-07T12:41:00+08:00' },
  ];
  const active = activeOTP(codes, now);
  assert.deepEqual(active.map(c => c.code), ['222222', '111111']);
  assert.equal(otpRemaining('2026-12-07T12:46:32+08:00', now), '4:32');
  assert.equal(otpRemaining('invalid', now), '--');
});

test('OTP bar is wired to /api/codes with countdown and copy', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  assert.ok(src.includes("api('/api/codes'"), 'missing codes API');
  assert.ok(src.includes('otp-bar'), 'missing OTP bar render');
  assert.ok(src.includes('otpRemaining'), 'missing countdown');
  assert.ok(src.includes('copyOTPCode'), 'missing copy handler');
  assert.ok(src.includes('loadCodes()'), 'codes must refresh with dashboard state');
  assert.ok(!src.includes('innerHTML'), 'OTP rendering must not use innerHTML');
});

test('filterContacts filters by kind and keyword', () => {
  const chats = [
    { chatID: 'c1', chatName: '产品群', isGroup: true, lastText: '今晚发布' },
    { chatID: 'u1', chatName: '梁常委', isGroup: false, lastText: '材料收到了吗' },
    { chatID: 'c2', chatName: '运维群', isGroup: true, lastText: '磁盘告警' },
  ];
  assert.equal(filterContacts(chats, 'all', '').length, 3);
  assert.deepEqual(filterContacts(chats, 'group', '').map(c => c.chatID), ['c1', 'c2']);
  assert.deepEqual(filterContacts(chats, 'private', '').map(c => c.chatID), ['u1']);
  assert.deepEqual(filterContacts(chats, 'all', '发布').map(c => c.chatID), ['c1']);
  assert.deepEqual(filterContacts(chats, 'all', '材料').map(c => c.chatID), ['u1']);
  assert.deepEqual(filterContacts(chats, 'all', '不存在'), []);
});

test('contacts tab is wired to chat history and reply API', () => {
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  assert.ok(html.includes('data-tab="contacts"'), 'missing contacts tab');
  assert.ok(html.includes('id="contacts-list"'), 'missing contacts list');
  assert.ok(html.includes('id="contact-reply"'), 'missing contact composer');
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  assert.ok(src.includes("api('/api/chats?days=30&limit=100'"), 'missing chat list call');
  assert.ok(src.includes('/messages?days=30&limit=200'), 'missing chat history call');
  assert.ok(src.includes("api('/api/reply'"), 'missing contact reply call');
  assert.ok(src.includes('contacts-back'), 'missing mobile back button');
  assert.ok(src.includes('/live?days=7'), 'missing live chat history call');
  assert.ok(src.includes('loadLiveContactHistory'), 'live history handler missing');
  assert.ok(html.includes('id="contact-live"'), 'missing live history button');
  assert.ok(src.includes("api(`/api/contacts/search?q=${encodeURIComponent(q)}`"), 'missing full-company contact search');
  assert.ok(src.includes('scheduleContactSearch'), 'missing debounced contact search');
  assert.ok(!src.includes('innerHTML'), 'contacts rendering must not use innerHTML');
});

test('follow objects are configurable from the rules form', () => {
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  assert.ok(html.includes('data-kind="follow"'), 'missing follow attention filter');
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  for (const field of ['follow_senders', 'follow_chats', 'follow_chat_members', 'follow_apps']) {
    assert.ok(src.includes(`['${field}']`), `missing rule field ${field}`);
  }
  assert.ok(src.includes('renderFollowMemberField'), 'missing group-member editor');
  assert.ok(src.includes("api('/api/items?kind=follow&state=new')"), 'follow items not loaded');
  assert.ok(src.includes("api('/api/items?kind=app&state=new')"), 'app items not loaded');
  assert.ok(src.includes("api('/api/app-messages'"), 'missing app messages API');
  assert.ok(src.includes('app-messages-panel'), 'missing app messages panel');
  assert.ok(src.includes('tag-follow'), 'missing follow tag');
  assert.ok(src.includes('tag-app'), 'missing app tag');
});

test('regexpEscape anchors chat IDs safely', () => {
  assert.equal(regexpEscape('g-1'), 'g-1');
  assert.equal(regexpEscape('a.b+c'), 'a\\.b\\+c');
  assert.equal(regexpEscape('x[y]'), 'x\\[y\\]');
  const escaped = regexpEscape('team(prod)|urgent');
  assert.ok(new RegExp(`^${escaped}$`).test('team(prod)|urgent'));
  assert.ok(!new RegExp(`^${escaped}$`).test('teamXprodXurgent'));
});

test('app.js wires one-click group mute through the rules form', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  assert.ok(src.includes('async function muteGroup('), 'missing muteGroup');
  assert.ok(src.includes("mute.onclick = () => muteGroup(g)"), 'mute button not wired');
  assert.ok(src.includes("api('/api/rules/form'"), 'mute must read rules form');
  assert.ok(src.includes('next.mute_chats = chats'), 'mute must persist mute_chats');
  assert.ok(src.includes("method: 'PUT'"), 'mute must PUT rules form');
  assert.ok(src.includes("'/api/items/dismiss-batch'"), 'mute must dismiss current items');
});

test('app.js wires grouped attention, batch dismiss, prefs and shortcuts', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  assert.ok(src.includes("'/api/items/dismiss-batch'"), 'missing batch dismiss call');
  assert.ok(src.includes('attention-group-toggle'), 'missing group toggle wiring');
  assert.ok(src.includes('loadPrefs'), 'missing filter/tab persistence');
  assert.ok(src.includes("e.metaKey || e.ctrlKey"), 'missing keyboard shortcut handling');
  assert.ok(src.includes('loadLatestDigest'), 'missing latest digest load');
  assert.ok(src.includes("grouped: 'lb.attention.grouped.v2'"), 'grouped view must default on with migrated pref key');
  assert.ok(src.includes('grouped: true'), 'grouped default missing');
  assert.ok(src.includes('${alerts} 告警'), 'group header missing alert count');
  assert.ok(src.includes('${mentions} @我'), 'group header missing mention count');
  assert.ok(src.includes('@我/关注/应用优先'), 'grouped attention must prioritize mentions/follows/apps');
});

test('app.js wires toasts, notifications, LLM status and MCP resources', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  assert.ok(src.includes('function toast('), 'missing toast helper');
  assert.ok(src.includes("api('/api/llm/status')"), 'missing LLM status call');
  assert.ok(src.includes('notify-toggle'), 'missing notification toggle wiring');
  assert.ok(src.includes('maybeNotifyPending'), 'missing pending notification check');
  assert.ok(src.includes('mcp-resources'), 'missing MCP resources render');
  assert.ok(!src.includes('alert('), 'use toast instead of blocking alert');
});

// 令牌缺失/失效时不能只留一行 "加载失败"：必须给出可操作的恢复入口，
// 且令牌只能写本机 localStorage，保存前先校验。
test('app.js recovers from a missing or invalid board token', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  assert.ok(html.includes('id="token-input"'), 'missing token input');
  assert.ok(html.includes('id="token-save"'), 'missing token save button');
  assert.ok(src.includes('res.status === 401'), '401 must be detected');
  assert.ok(src.includes('boardUnauthorized'), 'missing unauthorized banner state');
  assert.ok(src.includes('saveBoardToken'), 'missing token save flow');
  assert.ok(src.includes('hasStoredToken'), 'missing token presence check');
  assert.ok(src.includes("fetch('/api/state'"), 'token must be validated before saving');
  assert.ok(!src.includes('innerHTML'), 'token UI must not use innerHTML');
});

// 首次使用清单：核心三步未完成时展示，全部完成后隐藏；不能使用 innerHTML。
test('app.js renders a first-run onboarding checklist', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  assert.ok(html.includes('id="onboarding"'), 'missing onboarding panel');
  assert.ok(html.includes('id="onboarding-steps"'), 'missing onboarding steps container');
  assert.ok(src.includes('function renderOnboarding'), 'missing onboarding renderer');
  assert.ok(src.includes('core.every(Boolean)'), 'onboarding must hide once core checks pass');
  assert.ok(src.includes('syncFromOnboarding'), 'missing first-sync action');
  assert.ok(!src.includes('innerHTML'), 'onboarding must not use innerHTML');
});

test('verdictLabel maps triage verdicts', () => {
  assert.equal(verdictLabel('needs_reply'), '需回复');
  assert.equal(verdictLabel('fyi'), '知会');
  assert.equal(verdictLabel('closed'), '已结束');
  assert.equal(verdictLabel(''), '未分诊');
  assert.equal(verdictLabel(undefined), '未分诊');
  assert.equal(verdictLabel('other'), '未分诊');
});

test('filterPendingByVerdict filters and keeps all for unknown verdicts', () => {
  const pending = [
    { id: 1, llmVerdict: 'needs_reply' },
    { id: 2, llmVerdict: 'fyi' },
    { id: 3, llmVerdict: 'closed' },
    { id: 4, llmVerdict: '' },
  ];
  assert.deepEqual(filterPendingByVerdict(pending, 'all').map(i => i.id), [1, 2, 3, 4]);
  assert.deepEqual(filterPendingByVerdict(pending, 'needs_reply').map(i => i.id), [1]);
  assert.deepEqual(filterPendingByVerdict(pending, 'fyi').map(i => i.id), [2]);
  assert.deepEqual(filterPendingByVerdict(pending, 'closed').map(i => i.id), [3]);
  assert.deepEqual(filterPendingByVerdict(pending, 'none').map(i => i.id), [4]);
  assert.deepEqual(filterPendingByVerdict(null, 'all'), []);
  assert.notEqual(filterPendingByVerdict(pending, 'all'), pending, 'must return a copy');
});

// 源码护栏：分诊/建议必须走本地 API，建议只填入输入框，绝不自动发送；
// 分诊筛选与 AI 按钮都要在 boot 里接线，且不得重新引入 innerHTML。
test('app.js wires triage filter, AI suggestions and manual-send guard', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  assert.ok(src.includes("api('/api/triage'"), 'missing triage call');
  assert.ok(src.includes('/suggest`'), 'missing per-item suggest call');
  assert.ok(src.includes('filterPendingByVerdict'), 'pending list not filtered by verdict');
  assert.ok(src.includes("getElementById('triage-run').onclick"), 'triage button not wired');
  assert.ok(html.includes('data-verdict="needs_reply"'), 'missing pending verdict chips');
  assert.ok(html.includes('id="pending-llm-hint"'), 'missing LLM availability hint');
  assert.ok(src.includes('updateLLMControls'), 'LLM availability not reflected in pending controls');
  assert.ok(src.includes('suggest-btn'), 'AI suggest buttons need a stable selector');
  assert.ok(src.includes('chip.dataset.verdict'), 'missing pending chip handler');
  assert.ok(src.includes('input.value = text'), 'suggestion click must fill textarea');
  const suggestFn = src.slice(src.indexOf('async function suggestFor'), src.indexOf('async function runTriage'));
  assert.ok(suggestFn && !suggestFn.includes("api('/api/reply'"), 'suggest must never send');
  assert.ok(!src.includes('innerHTML'), 'triage rendering must not use innerHTML');
});

// 关注规则编辑器：内容必须来自 /api/rules，保存走 PUT；只能是 textarea 纯文本。
test('settings exposes a rules.yaml editor with save and reset', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  assert.ok(html.includes('id="rules-editor"'), 'missing rules editor');
  assert.ok(html.includes('id="rules-save"'), 'missing rules save');
  assert.ok(html.includes('id="rules-reset"'), 'missing rules reset');
  assert.ok(html.includes('id="rules-preset"'), 'missing rules preset selector');
  assert.ok(src.includes("api('/api/rules')"), 'missing rules API call');
  assert.ok(src.includes('loadRulePresets'), 'missing preset loader');
  assert.ok(src.includes('applyRulePreset'), 'missing preset apply');
  assert.ok(src.includes("method: 'PUT'"), 'rules save must use PUT');
  assert.ok(src.includes('function loadRules'), 'missing loadRules');
  assert.ok(src.includes('saveRules(true)'), 'reset must go through saveRules');
  assert.ok(!src.includes('innerHTML'), 'rules editor must not use innerHTML');
});

// 可视化规则表单：字段由 RULE_FORM_FIELDS 渲染，保存走 /api/rules/form。
test('settings exposes a visual rules form', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  assert.ok(html.includes('id="rules-form"'), 'missing visual rules container');
  assert.ok(html.includes('id="rules-form-save"'), 'missing visual rules save');
  assert.ok(src.includes('RULE_FORM_FIELDS'), 'missing field schema');
  assert.ok(src.includes('RULE_FORM_GROUPS'), 'missing grouped field schema');
  assert.ok(src.includes('rule-chat-options'), 'missing chat picker datalist');
  assert.ok(html.includes('id="rules-presets"'), 'missing preset cards');
  assert.ok(src.includes('applyPresetNow'), 'missing one-click preset apply');
  assert.ok(src.includes('function renderRuleForm'), 'missing form renderer');
  assert.ok(src.includes('function saveRulesForm'), 'missing form saver');
  assert.ok(src.includes("api('/api/rules/form')"), 'missing form API call');
  assert.ok(!src.includes('innerHTML'), 'visual rules form must not use innerHTML');
});

// 蓝信授权：完整状态、授权链接、回调轮询与手动授权码。
test('settings exposes the full web auth flow', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  for (const id of ['auth-badge', 'auth-expiry', 'auth-flow', 'auth-link', 'auth-cancel', 'auth-code-box', 'auth-code-input', 'auth-code-submit']) {
    assert.ok(html.includes(`id="${id}"`), `missing auth element ${id}`);
  }
  assert.ok(src.includes('startAuthFlow'), 'missing startAuthFlow');
  assert.ok(src.includes('checkAuthFlowStatus'), 'missing auth status polling');
  assert.ok(src.includes('submitAuthCode'), 'missing manual code exchange');
  assert.ok(src.includes("api('/api/auth/login/start'"), 'missing auth start API');
  assert.ok(src.includes("api('/api/auth/login/code'"), 'missing auth code API');
  assert.ok(!src.includes('innerHTML'), 'auth flow must not use innerHTML');
});

// 待回复按群分组：默认开启，群头显示条数/最新时间，多条目可批量已处理。
test('pending items are grouped by chat by default', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  assert.ok(html.includes('id="pending-group-toggle"'), 'missing pending group toggle');
  assert.ok(src.includes("pendingGrouped: 'lb.pending.grouped.v1'"), 'missing pending grouping pref');
  assert.ok(src.includes('pendingGrouped: true'), 'pending grouping should default on');
  assert.ok(src.includes('function pendingGroupCard'), 'missing pending group renderer');
  assert.ok(src.includes('function donePendingGroup'), 'missing batch done');
  assert.ok(src.includes('view.pendingGrouped ? groupAttentionByChat'), 'pending list not grouped');
});

// 动态按会话筛选：只影响展示，搜索同样过滤；选择写回偏好。
test('activity can be filtered by chat', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  assert.ok(html.includes('id="activity-chat"'), 'missing activity chat selector');
  assert.ok(src.includes("activityChat: 'lb.activity.chat'"), 'missing activity chat pref');
  assert.ok(src.includes('function filterActivityChat'), 'missing chat filter');
  assert.ok(src.includes('function renderActivityChatOptions'), 'missing chat options');
  assert.ok(src.includes('filterActivityChat(activitySearch.items)'), 'search results must be filtered by chat');
});

// 三个列表的分组/筛选控件：关注可全部展开，待回复默认按群，动态按会话筛选。
test('grouping controls for attention, pending and activity', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  assert.ok(html.includes('id="attention-expand-all"'), 'missing attention expand-all');
  assert.ok(src.includes('attentionGroups'), 'missing attention group state');
  assert.ok(src.includes('function pendingGroupCard'), 'missing pending groups');
  assert.ok(html.includes('id="pending-group-toggle"'), 'missing pending group toggle');
  assert.ok(html.includes('id="activity-chat"'), 'missing activity chat filter');
  assert.ok(src.includes('function filterActivityChat'), 'missing activity chat filter helper');
});

// 稳定性：请求有超时，连接失败自动重试；首屏有执行摘要，帮助入口可用。
test('settings page has anchored sidebar navigation', () => {
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  assert.ok(html.includes('class="settings-nav"'), 'missing settings sidebar');
  for (const id of ['panel-auth', 'panel-sync', 'panel-llm', 'panel-config', 'panel-rules', 'panel-notify', 'panel-token', 'panel-about']) {
    assert.ok(html.includes(`id="${id}"`), `missing settings anchor ${id}`);
    assert.ok(html.includes(`href="#${id}"`), `missing settings nav link ${id}`);
  }
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  assert.ok(src.includes('initSettingsNav'), 'missing settings nav init');
  assert.ok(src.includes('updateSettingsNavActive'), 'missing active section tracking');
  assert.ok(src.includes('stat-icon'), 'missing decorative stat icons');
});

test('item context dialog is wired to the context API', () => {
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  assert.ok(html.includes('id="context-dialog"'), 'missing context dialog');
  assert.ok(html.includes('id="context-messages"'), 'missing context message area');
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  assert.ok(src.includes('openItemContext'), 'missing context opener');
  assert.ok(src.includes('/context?limit=30'), 'context API not used');
  assert.ok(src.includes("actionBtn('上下文'"), 'context action missing');
  assert.ok(!src.includes('innerHTML'), 'context must render with DOM APIs');
});

test('command palette searches pages, contacts and attention', () => {
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  assert.ok(html.includes('id="command-dialog"'), 'missing command dialog');
  assert.ok(html.includes('id="command-open"'), 'missing command button');
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  for (const token of ['openCommand', 'buildCommandItems', 'runCommand', 'command-input', '/api/contacts/search?q=', '/api/search?q=', "type: 'message'", 'jumpToContactMessage', 'jumpKey']) {
    assert.ok(src.includes(token), `missing command palette token ${token}`);
  }
  assert.ok(src.includes("String(e.key).toLowerCase() === 'k'"), '⌘K not wired');
  assert.ok(!src.includes('innerHTML'), 'command palette must not use innerHTML');
});

test('attention page guides beginners and uses safer bulk-action labels', () => {
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  assert.ok(html.includes('id="attention-guide"'), 'missing beginner guidance container');
  for (const token of [
    'renderAttentionGuide', 'attentionEmptyBox', '只看这 ${mentions} 条 @我',
    '免打扰', '全部已处理', '不相关', "kind: 'important'",
  ]) {
    assert.ok(src.includes(token), `missing beginner-friendly token ${token}`);
  }
  assert.ok(!src.includes("'忽略本会话'"), 'ambiguous bulk label should be gone');
  assert.ok(html.includes('「免打扰」会永久不再提醒'), 'help should explain mute');
  assert.ok(html.includes('「全部已处理」只处理当前列表'), 'help should explain bulk action');
});

test('attention page shows exact counts and can load beyond the first page', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  for (const token of [
    'attentionKindTotal', 'attentionMissingCount', 'loadMoreAttention',
    'count-alert', '/api/items?kind=${x.kind}&state=new&limit=500&offset=${attentionKindLoaded(x.kind)}',
    '共 ${kindTotal} 条，已显示 ${kindLoaded} 条',
  ]) {
    assert.ok(src.includes(token), `missing attention paging token ${token}`);
  }
  assert.ok(src.includes("document.getElementById('attention-more').onclick = loadMoreAttention"), 'load-more button not wired');
});

test('app.js notices daemon version changes and guides a refresh', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  assert.ok(src.includes('pageVersion'), 'missing page version tracking');
  assert.ok(src.includes('update-banner'), 'missing update banner');
  assert.ok(src.includes('setInterval(loadHealth'), 'health/version not polled');
  assert.ok(src.includes('无法连接看板后台服务'), 'network failures need a friendly message');
  assert.ok(!src.includes('\\p{L}'), 'avoid Unicode property escapes in the in-app browser');
});

test('app.js has request timeout, retry and executive hero/help', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  const html = readFileSync(new URL('./index.html', import.meta.url), 'utf8');
  assert.ok(src.includes('AbortController'), 'missing request timeout');
  assert.ok(src.includes("new Error('请求超时')"), 'missing timeout error');
  assert.ok(src.includes('refreshRetryTimer'), 'missing refresh retry');
  assert.ok(html.includes('id="overview-hero"'), 'missing overview hero');
  assert.ok(src.includes('function renderOverviewHero'), 'missing hero renderer');
  assert.ok(html.includes('id="help-dialog"'), 'missing help dialog');
  assert.ok(src.includes("e.key === '?'"), 'missing help shortcut');
});

// 回归：首屏直接打开概览时 state.sync/auth 还是 null，不能解引用崩溃。
test('overview render guards initial empty state', () => {
  const src = readFileSync(new URL('./app.js', import.meta.url), 'utf8');
  const fn = src.slice(src.indexOf('function renderOverview()'), src.indexOf('function statCard'));
  assert.ok(fn.includes('const sync = state.sync || {}'), 'overview must guard state.sync');
  assert.ok(fn.includes('const auth = state.auth || {}'), 'overview must guard state.auth');
  assert.ok(fn.includes('const counts = state.counts || {}'), 'overview must guard state.counts');
});
