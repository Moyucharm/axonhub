// 职责: 根据 LobeHub 图标名称统一渲染模型品牌图标，缺失时展示回退图标。
// 关联文件:
//   frontend/src/features/models/components/models-columns.tsx
//   frontend/src/features/public-status/components/model-status-row.tsx
//   frontend/src/features/public-status/components/public-status-settings-dialog.tsx
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-ui.md

import * as Icons from '@lobehub/icons';
import { IconActivity } from '@tabler/icons-react';
import { cn } from '@/lib/utils';

export interface ModelIconProps {
  icon?: string | null;
  className?: string;
  fallback?: 'activity' | 'dash';
}

export function ModelIcon({ icon, className = 'h-5 w-5', fallback = 'activity' }: ModelIconProps) {
  const IconComponent = icon ? Icons[icon as keyof typeof Icons] : undefined;
  if (IconComponent) {
    return (
      // @ts-ignore dynamic LobeHub icon registry lookup
      <IconComponent className={cn('shrink-0', className)} />
    );
  }

  if (fallback === 'dash') {
    return <span className='text-muted-foreground text-xs'>-</span>;
  }
  return <IconActivity className={cn('text-muted-foreground shrink-0', className)} />;
}
