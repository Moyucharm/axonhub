// 职责: 调用 /admin/playground/fingerprint SSE 接口并分发样本进度、结果与错误事件。
// 关联文件:
//   frontend/src/features/playground/fingerprint/protocol.ts
//   frontend/src/features/playground/fingerprint/fingerprint-dialog.tsx
//   internal/server/api/playground_fingerprint.go
// 遵循的 Rules:
//   .agents/rules/frontend-general.md

import { appPath } from '@/lib/app-path';
import { ensureFreshAccessToken } from '@/lib/auth-session';
import { parseSSEFrames, type FingerprintResult, type FingerprintSample } from './protocol';

export async function runFingerprintStream(
  params: { model: string; channelId?: string; projectId?: string | null; parallel: 1 | 3 },
  callbacks: {
    onSample: (sample: FingerprintSample) => void;
    onResult: (result: FingerprintResult) => void;
    onError: (message: string) => void;
  },
  signal: AbortSignal
): Promise<boolean> {
  const token = await ensureFreshAccessToken();
  const headers: Record<string, string> = { 'Content-Type': 'application/json', Accept: 'text/event-stream' };
  if (token) headers.Authorization = `Bearer ${token}`;
  if (params.projectId) headers['X-Project-ID'] = params.projectId;
  if (params.channelId) headers['X-Channel-ID'] = params.channelId;

  const res = await fetch(appPath('/admin/playground/fingerprint'), {
    method: 'POST',
    credentials: 'include',
    headers,
    body: JSON.stringify({
      model: params.model,
      ...(params.channelId ? { channel_id: params.channelId } : {}),
      parallel: params.parallel,
    }),
    signal,
  });

  if (!res.ok) {
    let msg = res.statusText || 'Request failed';
    try {
      const body = await res.json();
      msg = body?.error?.message || body?.message || msg;
    } catch {
      // ignore
    }
    throw new Error(msg);
  }
  if (!res.body) throw new Error('Empty response stream');

  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';
  let finished = false;

  const dispatch = (ev: string, data: string) => {
    try {
      if (ev === 'sample') callbacks.onSample(JSON.parse(data));
      else if (ev === 'result') {
        finished = true;
        callbacks.onResult(JSON.parse(data));
      } else if (ev === 'error') {
        finished = true;
        callbacks.onError(JSON.parse(data).message || 'Detection failed');
      }
    } catch {
      // ignore malformed frame
    }
  };

  try {
    while (true) {
      const { value, done } = await reader.read();
      if (done) {
        const { events } = parseSSEFrames(buffer + decoder.decode() + '\n\n');
        events.forEach((e) => dispatch(e.event, e.data));
        break;
      }
      buffer += decoder.decode(value, { stream: true });
      const { events, remainder } = parseSSEFrames(buffer);
      buffer = remainder;
      events.forEach((e) => dispatch(e.event, e.data));
    }
  } finally {
    reader.releaseLock();
  }
  return finished;
}
