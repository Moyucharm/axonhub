// 职责: 请求无需登录鉴权的公开模型可用性状态接口，支持按时间窗口切换与轮询刷新。
// 关联文件:
//   frontend/src/features/public-status/data/summary.ts
//   frontend/src/features/public-status/index.tsx
//   frontend/src/lib/app-path.ts
//   internal/server/api/public_status.go
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   直接请求公开 REST 路径 /public/model-status，不经过需要登录 JWT 的 GraphQL 客户端。

import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { appPath } from '@/lib/app-path';
import type { PublicModelStatusResponse, PublicStatusRange } from './summary';

export async function fetchPublicModelStatus(
  signal?: AbortSignal,
  range?: PublicStatusRange
): Promise<PublicModelStatusResponse> {
  const path = range ? `/public/model-status?range=${encodeURIComponent(range)}` : '/public/model-status';
  const response = await fetch(appPath(path), {
    method: 'GET',
    headers: {
      Accept: 'application/json',
    },
    signal,
  });

  if (!response.ok) {
    throw new Error(`HTTP ${response.status}: ${response.statusText || 'Request failed'}`);
  }

  return (await response.json()) as PublicModelStatusResponse;
}

export interface UsePublicModelStatusOptions {
  range?: PublicStatusRange;
  enabled?: boolean;
  refetchInterval?: number | false;
  staleTime?: number;
}

export function usePublicModelStatus(options?: UsePublicModelStatusOptions) {
  const range = options?.range;
  return useQuery({
    queryKey: ['publicModelStatus', range ?? 'default'],
    queryFn: ({ signal }) => fetchPublicModelStatus(signal, range),
    enabled: options?.enabled ?? true,
    refetchInterval: options?.refetchInterval === undefined ? 30_000 : options.refetchInterval,
    staleTime: options?.staleTime ?? 10_000,
    placeholderData: keepPreviousData,
    retry: 1,
  });
}
