// 职责: 定义指纹检测 SSE 数据结构与纯函数帧解析/格式化工具。
// 关联文件:
//   frontend/src/features/playground/fingerprint/client.ts
//   frontend/src/features/playground/fingerprint/fingerprint-dialog.tsx
//   internal/server/orchestrator/fingerprint.go
// 遵循的 Rules:
//   .agents/rules/frontend-general.md

export type FingerprintSampleStatus =
  | 'queued'
  | 'waiting'
  | 'streaming'
  | 'retrying'
  | 'complete'
  | 'truncated'
  | 'failed'
  | 'cancelled';

export interface FingerprintSample {
  index: number;
  state: FingerprintSampleStatus;
  count: number;
  expected_count: number;
  response_model?: string;
  channel_id?: number;
  channel_name?: string;
  error?: string;
}

export interface FingerprintCandidate {
  model: string;
  display_name: string;
  family_name: string;
  score: number;
  probability: number | null;
}

export interface FingerprintAnalysis {
  decision: string;
  prediction: string;
  prediction_name: string;
  family_prediction_name: string;
  probability: number | null;
  used_outputs: number;
  results: FingerprintCandidate[];
}

export interface FingerprintResult {
  built_at: string;
  effective_parallel: number;
  samples: FingerprintSample[];
  analysis: FingerprintAnalysis | null;
  distribution_warning?: boolean;
  mixed_channels_warning?: boolean;
  error?: string;
}

export function parseSSEFrames(buffer: string): { events: Array<{ event: string; data: string }>; remainder: string } {
  const parts = buffer.replace(/\r\n/g, '\n').split('\n\n');
  const remainder = parts.pop() ?? '';
  const events: Array<{ event: string; data: string }> = [];

  for (const frame of parts) {
    let event = 'message';
    const data: string[] = [];
    for (const line of frame.split('\n')) {
      if (!line || line.startsWith(':')) continue;
      if (line.startsWith('event:')) event = line.slice(6).trim();
      else if (line.startsWith('data:')) data.push(line.slice(5).replace(/^ /, ''));
    }
    if (data.length > 0) events.push({ event, data: data.join('\n') });
  }
  return { events, remainder };
}

export function formatConfidence(prob: number | null | undefined): string {
  if (prob == null || Number.isNaN(prob)) return '—';
  const pct = prob * 100;
  if (pct >= 99.95) return '99.9%';
  if (pct > 0 && pct < 0.1) return '<0.1%';
  return `${pct.toFixed(1)}%`;
}
