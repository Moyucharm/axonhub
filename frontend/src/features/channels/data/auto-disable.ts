// 职责: 渠道 Cron 定时停用与恢复配置的表单状态转换与 GraphQL 载荷序列化。
// 关联文件:
//   frontend/src/features/channels/data/schema.ts
//   frontend/src/features/channels/components/channels-availability-dialog.tsx
// 遵循的 Rules:
//   .agents/rules/frontend-general.md

import type { ChannelScheduledDisable } from './schema';

export type ScheduledDisableFormValue = {
  disableCron: string;
  disableTimezone: string;
  reenableMode: 'none' | 'opposite' | 'cron';
  reenableCron: string;
  reenableTimezone: string;
};

export function toScheduledDisableFormValue(value?: ChannelScheduledDisable | null): ScheduledDisableFormValue {
  const mode = value?.reenableMode === 'opposite' ? 'opposite' : value?.reenableMode === 'cron' ? 'cron' : 'none';
  // Opposite mode derives the re-enable from the disable cron's timezone, so
  // the stored re-enable fields are not used.
  const cronMode = mode === 'cron';
  return {
    disableCron: value?.disableCron ?? '',
    disableTimezone: value?.disableTimezone?.trim() || 'UTC',
    reenableMode: mode,
    reenableCron: cronMode ? (value?.reenableCron ?? '') : '',
    reenableTimezone: cronMode ? value?.reenableTimezone?.trim() || 'UTC' : 'UTC',
  };
}

export function serializeScheduledDisable(input?: ScheduledDisableFormValue | null): ChannelScheduledDisable | null {
  if (!input || input.disableCron.trim() === '') {
    return null;
  }

  const normalizedMode = input.reenableMode === 'cron' && input.reenableCron.trim() === '' ? 'none' : input.reenableMode;
  const reenableMode = normalizedMode === 'none' ? null : normalizedMode;
  const cronMode = normalizedMode === 'cron';

  return {
    disableCron: input.disableCron.trim(),
    disableTimezone: input.disableTimezone.trim() || null,
    reenableMode,
    reenableCron: cronMode ? input.reenableCron.trim() || null : null,
    reenableTimezone: cronMode ? input.reenableTimezone.trim() || null : null,
  };
}
