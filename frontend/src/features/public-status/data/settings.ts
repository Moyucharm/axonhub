// 职责: 提供管理端读取与保存公开状态页统一配置（默认窗口、模型顺序、自动热门模型、隐藏与别名合并）的 GraphQL 钩子。
// 关联文件:
//   frontend/src/features/public-status/components/public-status-settings-dialog.tsx
//   frontend/src/features/public-status/data/summary.ts
//   internal/server/gql/model.graphql
//   frontend/src/locales/en/publicStatus.json
//   frontend/src/locales/zh-CN/publicStatus.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
// 注意事项:
//   仅在管理员打开状态页设置弹窗时调用，不得在公开状态页匿名渲染阶段触发。
//   修改默认展示窗口后先移除非活跃默认窗口缓存，避免切回默认窗口时短暂闪回旧值。

import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { graphqlRequest } from '@/gql/graphql';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import {
  graphQLEnumToPublicStatusRange,
  publicStatusRangeToGraphQLEnum,
  type PublicStatusAutoConfig,
  type PublicStatusRange,
  type PublicStatusRangeGraphQL,
  type PublicStatusSettings,
} from './summary';

const PUBLIC_STATUS_SETTINGS_QUERY = `
  query PublicStatusSettings {
    publicStatusSettings {
      defaultRange
      modelOrder
      auto {
        enabled
        maxModels
        minRequests
        excludedModels
        aliasRedirects {
          from
          to
        }
      }
    }
  }
`;

const UPDATE_PUBLIC_STATUS_SETTINGS_MUTATION = `
  mutation UpdatePublicStatusSettings($input: UpdatePublicStatusSettingsInput!) {
    updatePublicStatusSettings(input: $input) {
      defaultRange
      modelOrder
      auto {
        enabled
        maxModels
        minRequests
        excludedModels
        aliasRedirects {
          from
          to
        }
      }
    }
  }
`;

interface RawPublicStatusSettings {
  defaultRange: PublicStatusRangeGraphQL;
  modelOrder: string[];
  auto: PublicStatusAutoConfig;
}

function normalizeSettingsPayload(raw: RawPublicStatusSettings): PublicStatusSettings {
  return {
    defaultRange: graphQLEnumToPublicStatusRange(raw.defaultRange),
    modelOrder: raw.modelOrder ?? [],
    auto: {
      enabled: Boolean(raw.auto?.enabled),
      maxModels: raw.auto?.maxModels ?? 10,
      minRequests: raw.auto?.minRequests ?? 10,
      excludedModels: raw.auto?.excludedModels ?? [],
      aliasRedirects: raw.auto?.aliasRedirects ?? [],
    },
  };
}

export function usePublicStatusSettings(enabled: boolean) {
  return useQuery({
    queryKey: ['publicStatusSettings'],
    queryFn: async () => {
      const data = await graphqlRequest<{ publicStatusSettings: RawPublicStatusSettings }>(
        PUBLIC_STATUS_SETTINGS_QUERY
      );
      return normalizeSettingsPayload(data.publicStatusSettings);
    },
    enabled,
    staleTime: 0,
    gcTime: 0,
    refetchOnWindowFocus: false,
    retry: 1,
  });
}

export interface SavePublicStatusSettingsInput {
  defaultRange?: PublicStatusRange;
  modelOrder?: string[];
  auto?: PublicStatusAutoConfig;
}

export function useSavePublicStatusSettings() {
  const { t } = useTranslation();
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (input: SavePublicStatusSettingsInput) => {
      const gqlInput: Record<string, unknown> = {};
      if (input.defaultRange !== undefined) {
        gqlInput.defaultRange = publicStatusRangeToGraphQLEnum(input.defaultRange);
      }
      if (input.modelOrder !== undefined) {
        gqlInput.modelOrder = input.modelOrder;
      }
      if (input.auto !== undefined) {
        gqlInput.auto = input.auto;
      }

      const data = await graphqlRequest<{ updatePublicStatusSettings: RawPublicStatusSettings }>(
        UPDATE_PUBLIC_STATUS_SETTINGS_MUTATION,
        { input: gqlInput }
      );
      return normalizeSettingsPayload(data.updatePublicStatusSettings);
    },
    onSuccess: (_data, variables) => {
      if (variables.defaultRange !== undefined) {
        queryClient.removeQueries({
          queryKey: ['publicModelStatus', 'default'],
          exact: true,
          type: 'inactive',
        });
      }
      void queryClient.invalidateQueries({ queryKey: ['publicModelStatus'] });
      void queryClient.invalidateQueries({ queryKey: ['publicStatusSettings'] });
      toast.success(t('publicStatus.settings.saveSuccess'));
    },
    onError: (error) => {
      const message = error instanceof Error ? error.message : String(error);
      toast.error(message || t('publicStatus.settings.saveFailed'));
    },
  });
}
