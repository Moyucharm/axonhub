// 职责: 计算公开模型可用性状态页的时间片健康分级、单模型指标汇总与前端按列排序。
// 关联文件:
//   frontend/src/features/public-status/data/public-status.ts
//   frontend/src/features/public-status/components/model-availability-bar.tsx
//   frontend/src/features/public-status/components/public-status-settings-dialog.tsx
//   frontend/src/features/public-status/index.tsx
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
// 注意事项:
//   阈值与现有渠道健康条保持一致：>= 90% 正常，50%–90% 波动，< 50% 异常，无请求为空闲。
//   按数值列排序时，无数据（null 或 0 请求）的模型始终排在末尾，不因升降序浮到顶部。

export interface ModelProbePoint {
  timestamp: number;
  totalRequestCount: number;
  successRequestCount: number;
  avgTokensPerSecond?: number | null;
  avgTimeToFirstTokenMs?: number | null;
}

export type PublicModelAvailabilitySource = 'card' | 'auto';

export interface PublicModelAvailability {
  modelId: string;
  name: string;
  developer: string;
  icon: string;
  type: string;
  source?: PublicModelAvailabilitySource;
  points: ModelProbePoint[];
}

export interface PublicStatusAliasRedirect {
  from: string;
  to: string;
}

export interface PublicStatusAutoConfig {
  enabled: boolean;
  maxModels: number;
  minRequests: number;
  excludedModels: string[];
  aliasRedirects: PublicStatusAliasRedirect[];
}

export interface PublicStatusSettings {
  defaultRange: PublicStatusRange;
  modelOrder: string[];
  auto: PublicStatusAutoConfig;
}

export type PublicStatusRange = '1h' | '6h' | '12h' | '24h' | '3d';
export type PublicStatusRangeGraphQL =
  | 'ONE_HOUR'
  | 'SIX_HOURS'
  | 'TWELVE_HOURS'
  | 'TWENTY_FOUR_HOURS'
  | 'THREE_DAYS';

export const PUBLIC_STATUS_RANGES: readonly PublicStatusRange[] = ['1h', '6h', '12h', '24h', '3d'];

export function publicStatusRangeToGraphQLEnum(range: PublicStatusRange): PublicStatusRangeGraphQL {
  switch (range) {
    case '1h':
      return 'ONE_HOUR';
    case '6h':
      return 'SIX_HOURS';
    case '12h':
      return 'TWELVE_HOURS';
    case '24h':
      return 'TWENTY_FOUR_HOURS';
    case '3d':
      return 'THREE_DAYS';
    default:
      return 'SIX_HOURS';
  }
}

export function graphQLEnumToPublicStatusRange(value: PublicStatusRangeGraphQL | string): PublicStatusRange {
  switch (value) {
    case 'ONE_HOUR':
    case '1h':
      return '1h';
    case 'SIX_HOURS':
    case '6h':
      return '6h';
    case 'TWELVE_HOURS':
    case '12h':
      return '12h';
    case 'TWENTY_FOUR_HOURS':
    case '24h':
      return '24h';
    case 'THREE_DAYS':
    case '3d':
      return '3d';
    default:
      return '6h';
  }
}

export function autoConfigsEqual(a: PublicStatusAutoConfig, b: PublicStatusAutoConfig): boolean {
  if (
    a.enabled !== b.enabled ||
    a.maxModels !== b.maxModels ||
    a.minRequests !== b.minRequests ||
    a.excludedModels.length !== b.excludedModels.length ||
    a.aliasRedirects.length !== b.aliasRedirects.length
  ) {
    return false;
  }
  for (let i = 0; i < a.excludedModels.length; i += 1) {
    if (a.excludedModels[i] !== b.excludedModels[i]) {
      return false;
    }
  }
  for (let i = 0; i < a.aliasRedirects.length; i += 1) {
    if (a.aliasRedirects[i].from !== b.aliasRedirects[i].from || a.aliasRedirects[i].to !== b.aliasRedirects[i].to) {
      return false;
    }
  }
  return true;
}

export interface PublicModelStatusResponse {
  brandName: string;
  range: PublicStatusRange;
  defaultRange: PublicStatusRange;
  intervalMinutes: number;
  rangeMinutes: number;
  updatedAt: string;
  models: PublicModelAvailability[];
}

export type ProbePointHealth = 'healthy' | 'warning' | 'error' | 'idle';
export type AvailabilityStatusLevel = 'operational' | 'degraded' | 'outage' | 'idle';

export interface ModelAvailabilitySummary {
  totalRequests: number;
  successRequests: number;
  availabilityRate: number | null;
  avgTimeToFirstTokenMs: number | null;
  avgTokensPerSecond: number | null;
  status: AvailabilityStatusLevel;
}

export type PublicStatusSortField = 'name' | 'modelId' | 'type' | 'availability' | 'requests' | 'ttft' | 'tps';
export type PublicStatusSortDirection = 'asc' | 'desc';

export interface PublicStatusSortState {
  field: PublicStatusSortField;
  direction: PublicStatusSortDirection;
}

export interface SummarizedPublicModel {
  item: PublicModelAvailability;
  summary: ModelAvailabilitySummary;
}

export function classifyProbePoint(point: ModelProbePoint): ProbePointHealth {
  if (point.totalRequestCount <= 0) {
    return 'idle';
  }
  const rate = point.successRequestCount / point.totalRequestCount;
  if (rate >= 0.9) {
    return 'healthy';
  }
  if (rate >= 0.5) {
    return 'warning';
  }
  return 'error';
}

export function summarizeModelAvailability(points: ModelProbePoint[]): ModelAvailabilitySummary {
  let totalRequests = 0;
  let successRequests = 0;
  let weightedTtftSum = 0;
  let weightedTtftWeight = 0;
  let weightedTpsSum = 0;
  let weightedTpsWeight = 0;

  for (const point of points) {
    const total = Math.max(0, point.totalRequestCount || 0);
    const success = Math.max(0, point.successRequestCount || 0);
    totalRequests += total;
    successRequests += success;

    const weight = success > 0 ? success : 1;
    if (point.avgTimeToFirstTokenMs != null && Number.isFinite(point.avgTimeToFirstTokenMs) && point.avgTimeToFirstTokenMs > 0) {
      weightedTtftSum += point.avgTimeToFirstTokenMs * weight;
      weightedTtftWeight += weight;
    }
    if (point.avgTokensPerSecond != null && Number.isFinite(point.avgTokensPerSecond) && point.avgTokensPerSecond > 0) {
      weightedTpsSum += point.avgTokensPerSecond * weight;
      weightedTpsWeight += weight;
    }
  }

  const availabilityRate = totalRequests > 0 ? successRequests / totalRequests : null;
  let status: AvailabilityStatusLevel = 'idle';
  if (availabilityRate != null) {
    if (availabilityRate >= 0.9) {
      status = 'operational';
    } else if (availabilityRate >= 0.5) {
      status = 'degraded';
    } else {
      status = 'outage';
    }
  }

  return {
    totalRequests,
    successRequests,
    availabilityRate,
    avgTimeToFirstTokenMs: weightedTtftWeight > 0 ? weightedTtftSum / weightedTtftWeight : null,
    avgTokensPerSecond: weightedTpsWeight > 0 ? weightedTpsSum / weightedTpsWeight : null,
    status,
  };
}

export function getInitialSortDirection(field: PublicStatusSortField): PublicStatusSortDirection {
  switch (field) {
    case 'availability':
    case 'requests':
    case 'tps':
      return 'desc';
    default:
      return 'asc';
  }
}

export function cyclePublicStatusSort(
  current: PublicStatusSortState | null,
  field: PublicStatusSortField
): PublicStatusSortState | null {
  const initialDirection = getInitialSortDirection(field);
  if (!current || current.field !== field) {
    return { field, direction: initialDirection };
  }
  if (current.direction === initialDirection) {
    return { field, direction: initialDirection === 'asc' ? 'desc' : 'asc' };
  }
  return null;
}

function compareNullableNumber(a: number | null, b: number | null, direction: PublicStatusSortDirection): number {
  const aMissing = a == null || !Number.isFinite(a);
  const bMissing = b == null || !Number.isFinite(b);
  if (aMissing && bMissing) {
    return 0;
  }
  if (aMissing) {
    return 1;
  }
  if (bMissing) {
    return -1;
  }
  return direction === 'asc' ? a - b : b - a;
}

function compareText(a: string, b: string, direction: PublicStatusSortDirection): number {
  const result = a.localeCompare(b, undefined, { sensitivity: 'base', numeric: true });
  return direction === 'asc' ? result : -result;
}

export function sortPublicModelEntries(
  entries: SummarizedPublicModel[],
  sort: PublicStatusSortState | null
): SummarizedPublicModel[] {
  if (!sort || entries.length <= 1) {
    return entries;
  }

  return [...entries].sort((a, b) => {
    switch (sort.field) {
      case 'name':
        return compareText(a.item.name, b.item.name, sort.direction);
      case 'modelId':
        return compareText(a.item.modelId, b.item.modelId, sort.direction);
      case 'type':
        return compareText(a.item.type, b.item.type, sort.direction);
      case 'availability':
        return compareNullableNumber(a.summary.availabilityRate, b.summary.availabilityRate, sort.direction);
      case 'requests':
        return compareNullableNumber(
          a.summary.totalRequests > 0 ? a.summary.totalRequests : null,
          b.summary.totalRequests > 0 ? b.summary.totalRequests : null,
          sort.direction
        );
      case 'ttft':
        return compareNullableNumber(a.summary.avgTimeToFirstTokenMs, b.summary.avgTimeToFirstTokenMs, sort.direction);
      case 'tps':
        return compareNullableNumber(a.summary.avgTokensPerSecond, b.summary.avgTokensPerSecond, sort.direction);
      default:
        return 0;
    }
  });
}

// Mirrors the backend fallback ordering (cards before auto, then developer -> name -> modelId).
export function compareDefaultPublicModelOrder(a: PublicModelAvailability, b: PublicModelAvailability): number {
  const aRank = a.source === 'auto' ? 1 : 0;
  const bRank = b.source === 'auto' ? 1 : 0;
  if (aRank !== bRank) {
    return aRank - bRank;
  }
  if (a.developer !== b.developer) {
    return a.developer < b.developer ? -1 : 1;
  }
  if (a.name !== b.name) {
    return a.name < b.name ? -1 : 1;
  }
  if (a.modelId !== b.modelId) {
    return a.modelId < b.modelId ? -1 : 1;
  }
  return 0;
}

// Hides an auto model in the current draft and prunes any redirect rules referencing it
// (either as source or target) so hiding a merge target never leaves dangling redirect rules.
export function hideAutoModelInDraft(auto: PublicStatusAutoConfig, modelId: string): PublicStatusAutoConfig {
  const excludedModels = auto.excludedModels.includes(modelId)
    ? auto.excludedModels
    : [...auto.excludedModels, modelId].sort();
  const aliasRedirects = auto.aliasRedirects.filter((rule) => rule.from !== modelId && rule.to !== modelId);
  return {
    ...auto,
    excludedModels,
    aliasRedirects,
  };
}

// Filters out auto models that are excluded or merged in the current draft without mutating source items,
// so undoing hide/merge before saving restores the row cleanly in place.
export function filterVisibleDraftModels(
  items: PublicModelAvailability[],
  auto: Pick<PublicStatusAutoConfig, 'excludedModels' | 'aliasRedirects'>
): PublicModelAvailability[] {
  const hidden = new Set<string>(auto.excludedModels);
  for (const rule of auto.aliasRedirects) {
    hidden.add(rule.from);
  }
  return items.filter((item) => item.source !== 'auto' || !hidden.has(item.modelId));
}

// Applies a new ordering of visible model IDs back onto the full draft list while keeping hidden items at their slots.
export function reorderVisibleDraftModels(
  items: PublicModelAvailability[],
  nextVisibleIds: string[]
): PublicModelAvailability[] {
  const visibleSet = new Set(nextVisibleIds);
  const byId = new Map(items.map((item) => [item.modelId, item]));
  const orderedVisible = nextVisibleIds
    .map((id) => byId.get(id))
    .filter((item): item is PublicModelAvailability => item !== undefined);

  let cursor = 0;
  return items.map((item) => {
    if (!visibleSet.has(item.modelId)) {
      return item;
    }
    const replacement = orderedVisible[cursor];
    cursor += 1;
    return replacement ?? item;
  });
}

function pad2(n: number): string {
  return String(n).padStart(2, '0');
}

function formatMonthDay(date: Date): string {
  return `${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}`;
}

function formatHourMinute(date: Date): string {
  return `${pad2(date.getHours())}:${pad2(date.getMinutes())}`;
}

// Format a probe bucket's covered local time span [timestamp - interval, timestamp].
export function formatProbeBucketRange(timestampSec: number, intervalMinutes?: number): string {
  const end = new Date(timestampSec * 1000);
  const endDay = formatMonthDay(end);
  const endTime = formatHourMinute(end);

  if (!intervalMinutes || intervalMinutes <= 0) {
    return `${endDay} ${endTime}`;
  }

  const start = new Date((timestampSec - intervalMinutes * 60) * 1000);
  const startDay = formatMonthDay(start);
  const startTime = formatHourMinute(start);

  if (startDay === endDay) {
    return `${startDay} ${startTime}–${endTime}`;
  }
  return `${startDay} ${startTime}–${endDay} ${endTime}`;
}
