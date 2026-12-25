// 职责: 请求无需登录鉴权的公开模型可用性状态接口，并提供轮询刷新钩子。
// 关联文件:
//   frontend/src/features/public-status/data/summary.ts
//   frontend/src/features/public-status/index.tsx
//   frontend/src/lib/app-path.ts
//   internal/server/api/public_status.go
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   直接请求公开 REST 路径 /public/model-status，不经过需要登录 JWT 的 GraphQL 客户端。

import { useQuery } from '@tanstack/react-query';
import { appPath } from '@/lib/app-path';
import type { PublicModelStatusResponse } from './summary';

export async function fetchPublicModelStatus(signal?: AbortSignal): Promise<PublicModelStatusResponse> {
  const response = await fetch(appPath('/public/model-status'), {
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
  enabled?: boolean;
  refetchInterval?: number | false;
  staleTime?: number;
}

export function usePublicModelStatus(options?: UsePublicModelStatusOptions) {
  return useQuery({
    queryKey: ['publicModelStatus'],
    queryFn: ({ signal }) => fetchPublicModelStatus(signal),
    enabled: options?.enabled ?? true,
    refetchInterval: options?.refetchInterval === undefined ? 30_000 : options.refetchInterval,
    staleTime: options?.staleTime ?? 10_000,
    retry: 1,
  });
}
