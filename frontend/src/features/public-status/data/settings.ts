// 职责: 提供保存公开状态页配置（默认展示窗口与模型顺序）的管理端 GraphQL 变更钩子。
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
//   仅在管理员点击保存时按变更项执行对应变更，并在失效缓存前清理非活跃默认窗口快照避免切回默认时短暂闪回旧值。

import { useMutation, useQueryClient } from '@tanstack/react-query';
import { graphqlRequest } from '@/gql/graphql';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { publicStatusRangeToGraphQLEnum, type PublicStatusRange } from './summary';

const UPDATE_PUBLIC_STATUS_DEFAULT_RANGE_MUTATION = `
  mutation UpdatePublicStatusDefaultRange($range: PublicStatusRange!) {
    updatePublicStatusDefaultRange(range: $range)
  }
`;

const UPDATE_PUBLIC_STATUS_MODEL_ORDER_MUTATION = `
  mutation UpdatePublicStatusModelOrder($modelIDs: [String!]!) {
    updatePublicStatusModelOrder(modelIDs: $modelIDs)
  }
`;

export interface SavePublicStatusSettingsInput {
  defaultRange?: PublicStatusRange;
  modelOrder?: string[];
}

export function useSavePublicStatusSettings() {
  const { t } = useTranslation();
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (input: SavePublicStatusSettingsInput) => {
      if (input.defaultRange !== undefined) {
        await graphqlRequest<{ updatePublicStatusDefaultRange: boolean }>(
          UPDATE_PUBLIC_STATUS_DEFAULT_RANGE_MUTATION,
          { range: publicStatusRangeToGraphQLEnum(input.defaultRange) }
        );
      }
      if (input.modelOrder !== undefined) {
        await graphqlRequest<{ updatePublicStatusModelOrder: boolean }>(
          UPDATE_PUBLIC_STATUS_MODEL_ORDER_MUTATION,
          { modelIDs: input.modelOrder }
        );
      }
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
      toast.success(t('publicStatus.settings.saveSuccess'));
    },
    onError: (error) => {
      const message = error instanceof Error ? error.message : String(error);
      toast.error(message || t('publicStatus.settings.saveFailed'));
    },
  });
}
