import test from 'node:test';
import assert from 'node:assert/strict';
import { splitLinks, timeAgo } from './app.js';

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