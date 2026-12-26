// 职责: 验证前端指纹检测 SSE 帧解析与置信度格式化。
// 关联文件:
//   frontend/src/features/playground/fingerprint/protocol.ts
// 遵循的 Rules:
//   .agents/rules/frontend-general.md

import assert from 'node:assert/strict';
import { test } from 'node:test';
import { formatConfidence, parseSSEFrames } from './protocol.ts';

test('parseSSEFrames handles split chunks, CRLF, and comments', () => {
  const r1 = parseSSEFrames(': keepalive\r\n\r\nevent: sample\r\ndata: {"index":0}\r\n\r\nevent: result\ndata: {"built_at"');
  assert.deepEqual(r1.events, [{ event: 'sample', data: '{"index":0}' }]);

  const r2 = parseSSEFrames(`${r1.remainder}:"2026-12-19"}\n\n`);
  assert.deepEqual(r2.events, [{ event: 'result', data: '{"built_at":"2026-12-19"}' }]);
  assert.equal(r2.remainder, '');
});

test('formatConfidence formats edge probabilities', () => {
  assert.equal(formatConfidence(null), '—');
  assert.equal(formatConfidence(0.964), '96.4%');
  assert.equal(formatConfidence(0.9999), '99.9%');
  assert.equal(formatConfidence(0.0002), '<0.1%');
});
