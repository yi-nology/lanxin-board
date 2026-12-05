import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { splitLinks, timeAgo, syncErrorText } from './app.js';

test('splitLinks marks http links only', () => {
  const segs = splitLinks('看这个 https://om-gitlab.kylinos.cn/x 和 http://10.60.226.43:1/y 以及 ftp://z');
  assert.equal(segs[0].type, 'text');
  const links = segs.filter(s => s.type === 'link').map(s => s.value);
  assert.deepEqual(links, ['https://om-gitlab.kylinos.cn/x', 'http://10.60.226.43:1/y']);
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
  assert.ok(src.includes('refreshDebounced'), 'missing debounced refresh helper');
  assert.ok(src.includes('replaying'), 'missing SSE replay window marker');
});
