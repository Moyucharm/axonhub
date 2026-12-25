// 职责: 按 AxonHub 渠道健康列（ChannelHealthCell）风格渲染模型时间片纤细竖条与区间悬浮提示。
// 关联文件:
//   frontend/src/features/channels/components/channel-health-cell.tsx
//   frontend/src/features/public-status/data/summary.ts
//   frontend/src/features/public-status/components/model-status-row.tsx
//   frontend/src/locales/en/publicStatus.json
//   frontend/src/locales/zh-CN/publicStatus.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md

import { memo } from 'react';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { formatDuration } from '@/utils/format-duration';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { classifyProbePoint, formatProbeBucketRange, type ModelProbePoint } from '../data/summary';

interface ModelAvailabilityBarProps {
  points: ModelProbePoint[];
  intervalMinutes?: number;
}

export const ModelAvailabilityBar = memo(({ points, intervalMinutes }: ModelAvailabilityBarProps) => {
  const { t } = useTranslation();

  if (!points || points.length === 0) {
    return <span className='text-muted-foreground text-xs'>-</span>;
  }

  return (
    <div className='inline-flex items-center justify-center gap-0.5'>
      {points.map((point, index) => {
        const health = classifyProbePoint(point);
        const hasRequests = point.totalRequestCount > 0;
        const ratePercent = hasRequests ? ((point.successRequestCount / point.totalRequestCount) * 100).toFixed(1) : null;
        const probeRange = formatProbeBucketRange(point.timestamp, intervalMinutes);

        return (
          <Tooltip key={`${point.timestamp}-${index}`}>
            <TooltipTrigger asChild>
              <div
                className={cn(
                  'h-7 w-1.5 cursor-help rounded-sm transition-opacity hover:opacity-80',
                  health === 'healthy' && 'bg-green-500',
                  health === 'warning' && 'bg-yellow-500',
                  health === 'error' && 'bg-red-500',
                  health === 'idle' && 'bg-gray-200 dark:bg-muted'
                )}
              />
            </TooltipTrigger>
            <TooltipContent>
              <div className='space-y-1 text-xs'>
                <div>
                  {t('publicStatus.tooltip.time')}: {probeRange}
                </div>
                <div>
                  {t('publicStatus.tooltip.successRate')}:{' '}
                  {hasRequests
                    ? `${point.successRequestCount}/${point.totalRequestCount} (${ratePercent}%)`
                    : t('publicStatus.tooltip.noRequests')}
                </div>
                <div>
                  {t('publicStatus.tooltip.ttft')}:{' '}
                  {point.avgTimeToFirstTokenMs != null ? formatDuration(point.avgTimeToFirstTokenMs) : '-'}
                </div>
                <div>
                  {t('publicStatus.tooltip.tps')}:{' '}
                  {point.avgTokensPerSecond != null ? `${point.avgTokensPerSecond.toFixed(1)} tok/s` : '-'}
                </div>
              </div>
            </TooltipContent>
          </Tooltip>
        );
      })}
    </div>
  );
});

ModelAvailabilityBar.displayName = 'ModelAvailabilityBar';
