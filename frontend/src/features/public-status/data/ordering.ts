// 职责: 提供保存公开状态页模型展示顺序的管理端 GraphQL 变更钩子。
// 关联文件:
//   frontend/src/features/public-status/components/public-status-ordering-dialog.tsx
//   frontend/src/features/public-status/data/public-status.ts
//   internal/server/gql/model.graphql
//   frontend/src/locales/en/publicStatus.json
//   frontend/src/locales/zh-CN/publicStatus.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
// 注意事项:
//   该接口需要管理员 write_channels 权限，仅在管理员打开排序弹窗并点击保存时调用。

import { useMutation, useQueryClient } from '@tanstack/react-query';
import { graphqlRequest } from '@/gql/graphql';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';

const UPDATE_PUBLIC_STATUS_MODEL_ORDER_MUTATION = `
  mutation UpdatePublicStatusModelOrder($modelIDs: [String!]!) {
    updatePublicStatusModelOrder(modelIDs: $modelIDs)
  }
`;

export function useUpdatePublicStatusModelOrder() {
  const { t } = useTranslation();
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (modelIDs: string[]) => {
      const data = await graphqlRequest<{ updatePublicStatusModelOrder: boolean }>(
        UPDATE_PUBLIC_STATUS_MODEL_ORDER_MUTATION,
        { modelIDs }
      );
      return data.updatePublicStatusModelOrder;
    },
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ['publicModelStatus'] });
      toast.success(t('publicStatus.ordering.saveSuccess'));
    },
    onError: (error) => {
      const message = error instanceof Error ? error.message : String(error);
      toast.error(message || t('publicStatus.ordering.saveFailed'));
    },
  });
}
