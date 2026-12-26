// 职责: 渲染公开状态页设置弹窗内的已合并别名规则与已隐藏模型管理列表。
// 关联文件:
//   frontend/src/features/public-status/components/public-status-settings-dialog.tsx
//   frontend/src/features/public-status/data/summary.ts
//   frontend/src/locales/en/publicStatus.json
//   frontend/src/locales/zh-CN/publicStatus.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
//   .agents/rules/frontend-ui.md

import { IconArrowRight, IconX } from '@tabler/icons-react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import type { PublicStatusAliasRedirect } from '../data/summary';

export interface AutoRulesSectionProps {
  aliasRedirects: PublicStatusAliasRedirect[];
  excludedModels: string[];
  onRemoveRedirect: (fromModelId: string) => void;
  onRestoreExcludedModel: (modelId: string) => void;
}

export function AutoRulesSection({
  aliasRedirects,
  excludedModels,
  onRemoveRedirect,
  onRestoreExcludedModel,
}: AutoRulesSectionProps) {
  const { t } = useTranslation();

  return (
    <>
      {aliasRedirects.length > 0 && (
        <div className='space-y-2'>
          <span className='text-sm font-medium'>{t('publicStatus.settings.mergedAliases')}</span>
          <div className='divide-y divide-[var(--table-border)] rounded-xl border border-[var(--table-border)] bg-[var(--table-background)]'>
            {aliasRedirects.map((rule) => (
              <div key={rule.from} className='flex items-center justify-between gap-2 px-3 py-2 text-xs'>
                <div className='flex min-w-0 items-center gap-1.5 font-mono'>
                  <span className='text-muted-foreground truncate'>{rule.from}</span>
                  <IconArrowRight className='text-muted-foreground h-3 w-3 shrink-0' />
                  <span className='truncate font-medium'>{rule.to}</span>
                </div>
                <Button
                  type='button'
                  variant='ghost'
                  size='icon'
                  className='text-muted-foreground hover:text-foreground h-6 w-6 shrink-0'
                  onClick={() => onRemoveRedirect(rule.from)}
                  title={t('publicStatus.settings.removeRule')}
                >
                  <IconX className='h-3.5 w-3.5' />
                </Button>
              </div>
            ))}
          </div>
        </div>
      )}

      {excludedModels.length > 0 && (
        <div className='space-y-2'>
          <span className='text-sm font-medium'>{t('publicStatus.settings.hiddenModels')}</span>
          <div className='divide-y divide-[var(--table-border)] rounded-xl border border-[var(--table-border)] bg-[var(--table-background)]'>
            {excludedModels.map((modelId) => (
              <div key={modelId} className='flex items-center justify-between gap-2 px-3 py-2 text-xs'>
                <span className='truncate font-mono'>{modelId}</span>
                <Button
                  type='button'
                  variant='ghost'
                  size='icon'
                  className='text-muted-foreground hover:text-foreground h-6 w-6 shrink-0'
                  onClick={() => onRestoreExcludedModel(modelId)}
                  title={t('publicStatus.settings.restoreModel')}
                >
                  <IconX className='h-3.5 w-3.5' />
                </Button>
              </div>
            ))}
          </div>
        </div>
      )}
    </>
  );
}
