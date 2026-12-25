// 职责: 渲染公开模型可用性状态表的单行数据，包含图标、复制模型 ID、健康条与指标列。
// 关联文件:
//   frontend/src/features/public-status/index.tsx
//   frontend/src/features/public-status/components/model-availability-bar.tsx
//   frontend/src/features/public-status/data/summary.ts
//   frontend/src/components/model-icon.tsx
//   frontend/src/locales/en/publicStatus.json
//   frontend/src/locales/zh-CN/publicStatus.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
//   .agents/rules/frontend-ui.md

import { useCallback, useEffect, useRef, useState } from 'react';
import { IconCheck, IconCopy } from '@tabler/icons-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { copyTextToClipboard } from '@/lib/clipboard';
import { cn } from '@/lib/utils';
import { formatDuration } from '@/utils/format-duration';
import { ModelIcon } from '@/components/model-icon';
import { Badge } from '@/components/ui/badge';
import { TableCell, TableRow } from '@/components/ui/table';
import type {
  AvailabilityStatusLevel,
  ModelAvailabilitySummary,
  PublicModelAvailability,
} from '../data/summary';
import { ModelAvailabilityBar } from './model-availability-bar';

function statusDotColor(level: AvailabilityStatusLevel): string {
  switch (level) {
    case 'operational':
      return 'bg-green-500';
    case 'degraded':
      return 'bg-yellow-500';
    case 'outage':
      return 'bg-red-500';
    default:
      return 'bg-gray-300 dark:bg-muted-foreground/40';
  }
}

function statusTextColor(level: AvailabilityStatusLevel): string {
  switch (level) {
    case 'operational':
      return 'text-green-600 dark:text-green-400';
    case 'degraded':
      return 'text-yellow-600 dark:text-yellow-400';
    case 'outage':
      return 'text-red-600 dark:text-red-400';
    default:
      return 'text-muted-foreground';
  }
}

export interface ModelStatusRowProps {
  item: PublicModelAvailability;
  summary: ModelAvailabilitySummary;
  intervalMinutes?: number;
}

export function ModelStatusRow({ item, summary, intervalMinutes }: ModelStatusRowProps) {
  const { t } = useTranslation();
  const [copied, setCopied] = useState(false);
  const copyTimerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
    };
  }, []);

  const handleCopyModelID = useCallback(async () => {
    try {
      await copyTextToClipboard(item.modelId);
      setCopied(true);
      toast.success(t('publicStatus.copiedModelId', { modelId: item.modelId }));
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
      copyTimerRef.current = window.setTimeout(() => {
        setCopied(false);
        copyTimerRef.current = null;
      }, 1500);
    } catch {
      toast.error(t('publicStatus.copyFailed'));
    }
  }, [item.modelId, t]);

  return (
    <TableRow className='group/row table-row-hover border-0 !bg-[var(--table-background)] transition-colors'>
      <TableCell className='w-14 border-0 bg-inherit px-3 py-3 text-center'>
        <div className='flex items-center justify-center'>
          <ModelIcon icon={item.icon} className='h-5 w-5' />
        </div>
      </TableCell>

      <TableCell className='min-w-44 border-0 bg-inherit px-4 py-3'>
        <div className='max-w-56 truncate font-medium'>{item.name}</div>
      </TableCell>

      <TableCell className='min-w-48 border-0 bg-inherit px-4 py-3'>
        <div className='flex items-center gap-1.5'>
          <span className='max-w-60 truncate font-mono text-xs'>{item.modelId}</span>
          <button
            type='button'
            onClick={handleCopyModelID}
            className='text-muted-foreground hover:text-foreground inline-flex h-5 w-5 shrink-0 items-center justify-center rounded opacity-60 transition-opacity group-hover/row:opacity-100'
            title={t('publicStatus.copyModelId')}
            aria-label={t('publicStatus.copyModelId')}
          >
            {copied ? (
              <IconCheck className='h-3.5 w-3.5 text-green-600 dark:text-green-500' />
            ) : (
              <IconCopy className='h-3.5 w-3.5' />
            )}
          </button>
        </div>
      </TableCell>

      <TableCell className='w-28 border-0 bg-inherit px-4 py-3 whitespace-nowrap'>
        <Badge variant='secondary'>{t(`models.types.${item.type}`, { defaultValue: item.type })}</Badge>
      </TableCell>

      <TableCell className='min-w-40 border-0 bg-inherit px-4 py-3 text-center'>
        <ModelAvailabilityBar points={item.points} intervalMinutes={intervalMinutes} />
      </TableCell>

      <TableCell className='w-28 border-0 bg-inherit px-4 py-3 text-center whitespace-nowrap'>
        <div className='inline-flex items-center gap-1.5 text-sm font-medium tabular-nums'>
          <span className={cn('h-2 w-2 rounded-full', statusDotColor(summary.status))} />
          <span className={statusTextColor(summary.status)}>
            {summary.availabilityRate != null ? `${(summary.availabilityRate * 100).toFixed(1)}%` : '-'}
          </span>
        </div>
      </TableCell>

      <TableCell className='w-28 border-0 bg-inherit px-4 py-3 text-right text-sm tabular-nums whitespace-nowrap'>
        {summary.totalRequests > 0 ? (
          <span>
            {summary.successRequests} / {summary.totalRequests}
          </span>
        ) : (
          <span className='text-muted-foreground'>-</span>
        )}
      </TableCell>

      <TableCell className='w-28 border-0 bg-inherit px-4 py-3 text-right text-sm tabular-nums whitespace-nowrap'>
        {summary.avgTimeToFirstTokenMs != null ? (
          formatDuration(summary.avgTimeToFirstTokenMs)
        ) : (
          <span className='text-muted-foreground'>-</span>
        )}
      </TableCell>

      <TableCell className='w-28 border-0 bg-inherit px-4 py-3 text-right text-sm tabular-nums whitespace-nowrap'>
        {summary.avgTokensPerSecond != null ? (
          `${summary.avgTokensPerSecond.toFixed(1)} tok/s`
        ) : (
          <span className='text-muted-foreground'>-</span>
        )}
      </TableCell>
    </TableRow>
  );
}
