// 职责: 提供贴合 AxonHub 原生风格的公开状态页统一设置弹窗（默认展示窗口、自动热门模型、拖拽排序、隐藏与别名合并）。
// 关联文件:
//   frontend/src/features/public-status/index.tsx
//   frontend/src/features/public-status/data/public-status.ts
//   frontend/src/features/public-status/data/settings.ts
//   frontend/src/features/public-status/data/summary.ts
//   frontend/src/features/models/components/models-dialogs.tsx
//   frontend/src/components/model-icon.tsx
//   frontend/src/locales/en/publicStatus.json
//   frontend/src/locales/zh-CN/publicStatus.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
//   .agents/rules/frontend-ui.md
// 注意事项:
//   同时供公开状态页与模型管理页管理员入口复用；弹窗关闭时彻底卸载内部查询组件以确保每次打开都拉取最新状态，避免旧缓存水合。
//   草稿内隐藏或合并自动模型时不破坏性删行，而是通过派生可见列表过滤，确保保存前撤销可原位还原。
//   界面文案保持极简，仅展示必要标签与操作项，不添加设计说明文案。

import { memo, useCallback, useEffect, useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import {
  DndContext,
  KeyboardSensor,
  PointerSensor,
  closestCenter,
  useSensor,
  useSensors,
  type DragEndEvent,
} from '@dnd-kit/core';
import {
  SortableContext,
  arrayMove,
  sortableKeyboardCoordinates,
  useSortable,
  verticalListSortingStrategy,
} from '@dnd-kit/sortable';
import { CSS } from '@dnd-kit/utilities';
import {
  IconArrowBarToDown,
  IconArrowBarToUp,
  IconArrowRight,
  IconEyeOff,
  IconGitMerge,
  IconGripVertical,
  IconLoader2,
  IconRotate,
  IconX,
} from '@tabler/icons-react';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { ModelIcon } from '@/components/model-icon';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { fetchPublicModelStatus } from '../data/public-status';
import { usePublicStatusSettings, useSavePublicStatusSettings } from '../data/settings';
import {
  PUBLIC_STATUS_RANGES,
  autoConfigsEqual,
  compareDefaultPublicModelOrder,
  filterVisibleDraftModels,
  reorderVisibleDraftModels,
  type PublicModelAvailability,
  type PublicStatusAutoConfig,
  type PublicStatusRange,
} from '../data/summary';

interface SettingsDraftState {
  defaultRange: PublicStatusRange;
  initialDefaultRange: PublicStatusRange;
  auto: PublicStatusAutoConfig;
  initialAuto: PublicStatusAutoConfig;
  maxModelsInput: string;
  minRequestsInput: string;
  items: PublicModelAvailability[];
  orderChanged: boolean;
  resetOrderToDefault: boolean;
}

function clampPositiveInt(raw: string, fallback: number, min: number, max: number): number {
  const parsed = Number.parseInt(raw, 10);
  if (!Number.isFinite(parsed) || parsed < min) {
    return fallback;
  }
  return Math.min(parsed, max);
}

interface ModelOrderingRowProps {
  model: PublicModelAvailability;
  index: number;
  total: number;
  allVisibleModels: PublicModelAvailability[];
  onMoveToTop: (modelId: string) => void;
  onMoveToBottom: (modelId: string) => void;
  onHideAutoModel: (modelId: string) => void;
  onMergeAutoModel: (fromModelId: string, toModelId: string) => void;
}

const ModelOrderingRow = memo(function ModelOrderingRow({
  model,
  index,
  total,
  allVisibleModels,
  onMoveToTop,
  onMoveToBottom,
  onHideAutoModel,
  onMergeAutoModel,
}: ModelOrderingRowProps) {
  const { attributes, listeners, setNodeRef, transform, transition, isDragging } = useSortable({ id: model.modelId });
  const { t } = useTranslation();
  const [mergeOpen, setMergeOpen] = useState(false);

  const isAuto = model.source === 'auto';
  const mergeTargets = useMemo(
    () => (isAuto ? allVisibleModels.filter((other) => other.modelId !== model.modelId) : []),
    [isAuto, allVisibleModels, model.modelId]
  );

  const style = {
    transform: CSS.Transform.toString(transform),
    transition,
  };

  return (
    <div
      ref={setNodeRef}
      style={style}
      className={cn(
        'group flex items-center gap-3 bg-[var(--table-background)] px-3 py-2.5 transition-colors hover:bg-accent/40',
        isDragging && 'relative z-50 rounded-lg border border-[var(--table-border)] opacity-90 shadow-md'
      )}
    >
      <button
        type='button'
        className='text-muted-foreground hover:text-foreground inline-flex shrink-0 cursor-grab items-center active:cursor-grabbing'
        aria-label={t('common.dragToReorder', { label: model.name })}
        {...attributes}
        {...listeners}
      >
        <IconGripVertical className='h-4 w-4' />
      </button>

      <span className='text-muted-foreground w-4 shrink-0 text-center font-mono text-xs tabular-nums'>
        {index + 1}
      </span>

      <ModelIcon icon={model.icon} className='h-4 w-4' />

      <div className='min-w-0 flex-1'>
        <div className='flex items-center gap-1.5'>
          <span className='truncate text-sm font-medium'>{model.name}</span>
          <Badge variant='secondary' className='h-4 shrink-0 px-1.5 text-[10px] font-normal'>
            {t(`models.types.${model.type}`, { defaultValue: model.type })}
          </Badge>
          {isAuto && (
            <Badge variant='outline' className='text-muted-foreground h-4 shrink-0 px-1.5 text-[10px] font-normal'>
              {t('publicStatus.settings.autoBadge')}
            </Badge>
          )}
        </div>
        <div className='text-muted-foreground truncate font-mono text-xs'>{model.modelId}</div>
      </div>

      <div className='flex shrink-0 items-center gap-0.5 opacity-65 transition-opacity group-hover:opacity-100'>
        {isAuto && mergeTargets.length > 0 && (
          <Popover open={mergeOpen} onOpenChange={setMergeOpen}>
            <PopoverTrigger asChild>
              <Button
                type='button'
                variant='ghost'
                size='icon'
                className='text-muted-foreground hover:text-foreground h-7 w-7'
                title={t('publicStatus.settings.mergeInto')}
              >
                <IconGitMerge className='h-3.5 w-3.5' />
              </Button>
            </PopoverTrigger>
            <PopoverContent align='end' className='w-64 p-1'>
              <div className='text-muted-foreground px-2 py-1.5 text-xs font-medium'>
                {t('publicStatus.settings.mergeInto')}
              </div>
              <div className='max-h-52 overflow-y-auto'>
                {mergeTargets.map((target) => (
                  <button
                    key={target.modelId}
                    type='button'
                    className='hover:bg-accent flex w-full items-center gap-2 rounded-sm px-2 py-1.5 text-left text-xs transition-colors'
                    onClick={() => {
                      setMergeOpen(false);
                      onMergeAutoModel(model.modelId, target.modelId);
                    }}
                  >
                    <ModelIcon icon={target.icon} className='h-3.5 w-3.5 shrink-0' />
                    <div className='min-w-0 flex-1'>
                      <div className='truncate font-medium'>{target.name}</div>
                      <div className='text-muted-foreground truncate font-mono text-[11px]'>{target.modelId}</div>
                    </div>
                  </button>
                ))}
              </div>
            </PopoverContent>
          </Popover>
        )}

        {isAuto && (
          <Button
            type='button'
            variant='ghost'
            size='icon'
            className='text-muted-foreground hover:text-foreground h-7 w-7'
            onClick={() => onHideAutoModel(model.modelId)}
            title={t('publicStatus.settings.hideModel')}
          >
            <IconEyeOff className='h-3.5 w-3.5' />
          </Button>
        )}

        <Button
          type='button'
          variant='ghost'
          size='icon'
          className='text-muted-foreground hover:text-foreground h-7 w-7'
          onClick={() => onMoveToTop(model.modelId)}
          disabled={index === 0}
          title={t('common.moveToTop', 'Move to top')}
        >
          <IconArrowBarToUp className='h-3.5 w-3.5' />
        </Button>
        <Button
          type='button'
          variant='ghost'
          size='icon'
          className='text-muted-foreground hover:text-foreground h-7 w-7'
          onClick={() => onMoveToBottom(model.modelId)}
          disabled={index === total - 1}
          title={t('common.moveToBottom', 'Move to bottom')}
        >
          <IconArrowBarToDown className='h-3.5 w-3.5' />
        </Button>
      </div>
    </div>
  );
});

export interface PublicStatusSettingsSavedEvent {
  rangeChanged: boolean;
  orderChanged: boolean;
}

export interface PublicStatusSettingsDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onSaved?: (event: PublicStatusSettingsSavedEvent) => void;
}

interface PublicStatusSettingsDialogBodyProps {
  onClose: () => void;
  onSaved?: (event: PublicStatusSettingsSavedEvent) => void;
}

function PublicStatusSettingsDialogBody({ onClose, onSaved }: PublicStatusSettingsDialogBodyProps) {
  const { t } = useTranslation();
  const statusQuery = useQuery({
    queryKey: ['publicModelStatus', 'settings'],
    queryFn: ({ signal }) => fetchPublicModelStatus(signal),
    staleTime: 0,
    gcTime: 0,
    refetchOnWindowFocus: false,
    retry: 1,
  });
  const settingsQuery = usePublicStatusSettings(true);
  const saveMutation = useSavePublicStatusSettings();

  const [draft, setDraft] = useState<SettingsDraftState | null>(null);

  useEffect(() => {
    if (draft !== null) {
      return;
    }
    if (statusQuery.data && settingsQuery.data) {
      const auto = settingsQuery.data.auto;
      setDraft({
        defaultRange: settingsQuery.data.defaultRange,
        initialDefaultRange: settingsQuery.data.defaultRange,
        auto,
        initialAuto: auto,
        maxModelsInput: String(auto.maxModels),
        minRequestsInput: String(auto.minRequests),
        items: statusQuery.data.models,
        orderChanged: false,
        resetOrderToDefault: false,
      });
    }
  }, [draft, statusQuery.data, settingsQuery.data]);

  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 4 } }),
    useSensor(KeyboardSensor, {
      coordinateGetter: sortableKeyboardCoordinates,
    })
  );

  const visibleItems = useMemo(
    () => (draft ? filterVisibleDraftModels(draft.items, draft.auto) : []),
    [draft]
  );

  const handleRangeChange = useCallback((value: string) => {
    setDraft((prev) => (prev ? { ...prev, defaultRange: value as PublicStatusRange } : prev));
  }, []);

  const handleAutoEnabledChange = useCallback((checked: boolean) => {
    setDraft((prev) => (prev ? { ...prev, auto: { ...prev.auto, enabled: checked } } : prev));
  }, []);

  const handleMaxModelsChange = useCallback((value: string) => {
    setDraft((prev) =>
      prev
        ? {
            ...prev,
            maxModelsInput: value,
            auto: {
              ...prev.auto,
              maxModels: clampPositiveInt(value, prev.initialAuto.maxModels, 1, 50),
            },
          }
        : prev
    );
  }, []);

  const handleMaxModelsBlur = useCallback(() => {
    setDraft((prev) => (prev ? { ...prev, maxModelsInput: String(prev.auto.maxModels) } : prev));
  }, []);

  const handleMinRequestsChange = useCallback((value: string) => {
    setDraft((prev) =>
      prev
        ? {
            ...prev,
            minRequestsInput: value,
            auto: {
              ...prev.auto,
              minRequests: clampPositiveInt(value, prev.initialAuto.minRequests, 1, 100000),
            },
          }
        : prev
    );
  }, []);

  const handleMinRequestsBlur = useCallback(() => {
    setDraft((prev) => (prev ? { ...prev, minRequestsInput: String(prev.auto.minRequests) } : prev));
  }, []);

  const handleHideAutoModel = useCallback((modelId: string) => {
    setDraft((prev) => {
      if (!prev) {
        return prev;
      }
      const excluded = prev.auto.excludedModels.includes(modelId)
        ? prev.auto.excludedModels
        : [...prev.auto.excludedModels, modelId].sort();
      return {
        ...prev,
        auto: {
          ...prev.auto,
          excludedModels: excluded,
        },
      };
    });
  }, []);

  const handleRestoreExcludedModel = useCallback((modelId: string) => {
    setDraft((prev) =>
      prev
        ? {
            ...prev,
            auto: {
              ...prev.auto,
              excludedModels: prev.auto.excludedModels.filter((id) => id !== modelId),
            },
          }
        : prev
    );
  }, []);

  const handleMergeAutoModel = useCallback((fromModelId: string, toModelId: string) => {
    if (fromModelId === toModelId) {
      return;
    }
    setDraft((prev) => {
      if (!prev) {
        return prev;
      }
      const nextRedirects = [
        ...prev.auto.aliasRedirects.filter((r) => r.from !== fromModelId),
        { from: fromModelId, to: toModelId },
      ].sort((a, b) => (a.from < b.from ? -1 : a.from > b.from ? 1 : 0));
      return {
        ...prev,
        auto: {
          ...prev.auto,
          aliasRedirects: nextRedirects,
        },
      };
    });
  }, []);

  const handleRemoveRedirect = useCallback((fromModelId: string) => {
    setDraft((prev) =>
      prev
        ? {
            ...prev,
            auto: {
              ...prev.auto,
              aliasRedirects: prev.auto.aliasRedirects.filter((r) => r.from !== fromModelId),
            },
          }
        : prev
    );
  }, []);

  const handleDragEnd = useCallback((event: DragEndEvent) => {
    const { active, over } = event;
    if (!over || active.id === over.id) {
      return;
    }

    setDraft((prev) => {
      if (!prev) {
        return prev;
      }
      const currentVisibleIds = filterVisibleDraftModels(prev.items, prev.auto).map((item) => item.modelId);
      const oldIndex = currentVisibleIds.indexOf(String(active.id));
      const newIndex = currentVisibleIds.indexOf(String(over.id));
      if (oldIndex === -1 || newIndex === -1) {
        return prev;
      }
      const nextVisibleIds = arrayMove(currentVisibleIds, oldIndex, newIndex);
      return {
        ...prev,
        items: reorderVisibleDraftModels(prev.items, nextVisibleIds),
        orderChanged: true,
        resetOrderToDefault: false,
      };
    });
  }, []);

  const handleMoveToTop = useCallback((modelId: string) => {
    setDraft((prev) => {
      if (!prev) {
        return prev;
      }
      const currentVisibleIds = filterVisibleDraftModels(prev.items, prev.auto).map((item) => item.modelId);
      const index = currentVisibleIds.indexOf(modelId);
      if (index <= 0) {
        return prev;
      }
      return {
        ...prev,
        items: reorderVisibleDraftModels(prev.items, arrayMove(currentVisibleIds, index, 0)),
        orderChanged: true,
        resetOrderToDefault: false,
      };
    });
  }, []);

  const handleMoveToBottom = useCallback((modelId: string) => {
    setDraft((prev) => {
      if (!prev) {
        return prev;
      }
      const currentVisibleIds = filterVisibleDraftModels(prev.items, prev.auto).map((item) => item.modelId);
      const index = currentVisibleIds.indexOf(modelId);
      if (index === -1 || index >= currentVisibleIds.length - 1) {
        return prev;
      }
      return {
        ...prev,
        items: reorderVisibleDraftModels(prev.items, arrayMove(currentVisibleIds, index, currentVisibleIds.length - 1)),
        orderChanged: true,
        resetOrderToDefault: false,
      };
    });
  }, []);

  const handleResetDefaultOrder = useCallback(() => {
    setDraft((prev) =>
      prev
        ? {
            ...prev,
            items: [...prev.items].sort(compareDefaultPublicModelOrder),
            orderChanged: true,
            resetOrderToDefault: true,
          }
        : prev
    );
  }, []);

  const isLoading = statusQuery.isLoading || settingsQuery.isLoading || (draft === null && !statusQuery.error && !settingsQuery.error);
  const error = statusQuery.error ?? settingsQuery.error;

  const rangeChanged = draft ? draft.defaultRange !== draft.initialDefaultRange : false;
  const autoChanged = useMemo(
    () => (draft ? !autoConfigsEqual(draft.auto, draft.initialAuto) : false),
    [draft]
  );
  const hasChanges = Boolean(draft && (rangeChanged || draft.orderChanged || autoChanged));

  const handleSave = async () => {
    if (!draft) {
      return;
    }
    try {
      await saveMutation.mutateAsync({
        defaultRange: rangeChanged ? draft.defaultRange : undefined,
        modelOrder: draft.orderChanged
          ? draft.resetOrderToDefault
            ? []
            : visibleItems.map((item) => item.modelId)
          : undefined,
        auto: autoChanged ? draft.auto : undefined,
      });
      onSaved?.({ rangeChanged, orderChanged: draft.orderChanged });
      onClose();
    } catch {
      // Error toast is handled by useSavePublicStatusSettings.
    }
  };

  return (
    <DialogContent className='flex max-h-[85vh] flex-col sm:max-w-lg' aria-describedby={undefined}>
      <DialogHeader>
        <DialogTitle>{t('publicStatus.settings.title')}</DialogTitle>
      </DialogHeader>

      {isLoading ? (
        <div className='flex items-center justify-center py-10'>
          <IconLoader2 className='text-muted-foreground h-5 w-5 animate-spin' />
        </div>
      ) : error || !draft ? (
        <div className='flex flex-col items-center justify-center gap-3 py-8 text-center'>
          <p className='text-sm font-medium'>{t('publicStatus.error.title')}</p>
          <p className='text-muted-foreground text-xs'>{error instanceof Error ? error.message : String(error ?? '')}</p>
          <Button
            type='button'
            variant='outline'
            size='sm'
            onClick={() => {
              void statusQuery.refetch();
              void settingsQuery.refetch();
            }}
          >
            {t('publicStatus.error.retry')}
          </Button>
        </div>
      ) : (
        <div className='min-h-0 flex-1 space-y-4 overflow-y-auto pr-1'>
          <div className='divide-y divide-[var(--table-border)] rounded-xl border border-[var(--table-border)] bg-[var(--table-background)]'>
            <div className='flex items-center justify-between gap-4 px-4 py-3'>
              <Label htmlFor='public-status-default-range' className='text-sm font-medium'>
                {t('publicStatus.settings.defaultRange')}
              </Label>
              <Select value={draft.defaultRange} onValueChange={handleRangeChange}>
                <SelectTrigger id='public-status-default-range' size='sm' className='w-32 text-xs'>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {PUBLIC_STATUS_RANGES.map((rangeOption) => (
                    <SelectItem key={rangeOption} value={rangeOption}>
                      {t(`publicStatus.range.${rangeOption}`)}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>

            <div className='flex items-center justify-between gap-4 px-4 py-3'>
              <Label htmlFor='public-status-auto-enabled' className='text-sm font-medium'>
                {t('publicStatus.settings.autoEnabled')}
              </Label>
              <Switch
                id='public-status-auto-enabled'
                checked={draft.auto.enabled}
                onCheckedChange={handleAutoEnabledChange}
              />
            </div>

            {draft.auto.enabled && (
              <div className='grid grid-cols-2 gap-3 px-4 py-3'>
                <div className='space-y-1.5'>
                  <Label htmlFor='public-status-auto-max' className='text-muted-foreground text-xs font-medium'>
                    {t('publicStatus.settings.autoMaxModels')}
                  </Label>
                  <Input
                    id='public-status-auto-max'
                    type='number'
                    min={1}
                    max={50}
                    value={draft.maxModelsInput}
                    onChange={(e) => handleMaxModelsChange(e.target.value)}
                    onBlur={handleMaxModelsBlur}
                    className='h-8 text-xs tabular-nums'
                  />
                </div>
                <div className='space-y-1.5'>
                  <Label htmlFor='public-status-auto-min-req' className='text-muted-foreground text-xs font-medium'>
                    {t('publicStatus.settings.autoMinRequests')}
                  </Label>
                  <Input
                    id='public-status-auto-min-req'
                    type='number'
                    min={1}
                    max={100000}
                    value={draft.minRequestsInput}
                    onChange={(e) => handleMinRequestsChange(e.target.value)}
                    onBlur={handleMinRequestsBlur}
                    className='h-8 text-xs tabular-nums'
                  />
                </div>
              </div>
            )}
          </div>

          <div className='space-y-2'>
            <div className='flex items-center justify-between'>
              <span className='text-sm font-medium'>{t('publicStatus.settings.modelOrder')}</span>
              {visibleItems.length > 1 && (
                <Button
                  type='button'
                  variant='ghost'
                  size='sm'
                  className='text-muted-foreground hover:text-foreground h-7 px-2 text-xs'
                  onClick={handleResetDefaultOrder}
                  disabled={saveMutation.isPending}
                >
                  <IconRotate className='mr-1 h-3.5 w-3.5' />
                  {t('publicStatus.ordering.resetDefault')}
                </Button>
              )}
            </div>

            {visibleItems.length === 0 ? (
              <div className='rounded-xl border border-[var(--table-border)] bg-[var(--table-background)] py-8 text-center'>
                <p className='text-muted-foreground text-sm'>{t('publicStatus.ordering.empty')}</p>
              </div>
            ) : (
              <div className='max-h-[36vh] overflow-y-auto rounded-xl border border-[var(--table-border)] bg-[var(--table-background)]'>
                <DndContext sensors={sensors} collisionDetection={closestCenter} onDragEnd={handleDragEnd}>
                  <SortableContext items={visibleItems.map((item) => item.modelId)} strategy={verticalListSortingStrategy}>
                    <div className='divide-y divide-[var(--table-border)]'>
                      {visibleItems.map((model, index) => (
                        <ModelOrderingRow
                          key={model.modelId}
                          model={model}
                          index={index}
                          total={visibleItems.length}
                          allVisibleModels={visibleItems}
                          onMoveToTop={handleMoveToTop}
                          onMoveToBottom={handleMoveToBottom}
                          onHideAutoModel={handleHideAutoModel}
                          onMergeAutoModel={handleMergeAutoModel}
                        />
                      ))}
                    </div>
                  </SortableContext>
                </DndContext>
              </div>
            )}
          </div>

          {draft.auto.aliasRedirects.length > 0 && (
            <div className='space-y-2'>
              <span className='text-sm font-medium'>{t('publicStatus.settings.mergedAliases')}</span>
              <div className='divide-y divide-[var(--table-border)] rounded-xl border border-[var(--table-border)] bg-[var(--table-background)]'>
                {draft.auto.aliasRedirects.map((rule) => (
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
                      onClick={() => handleRemoveRedirect(rule.from)}
                      title={t('publicStatus.settings.removeRule')}
                    >
                      <IconX className='h-3.5 w-3.5' />
                    </Button>
                  </div>
                ))}
              </div>
            </div>
          )}

          {draft.auto.excludedModels.length > 0 && (
            <div className='space-y-2'>
              <span className='text-sm font-medium'>{t('publicStatus.settings.hiddenModels')}</span>
              <div className='divide-y divide-[var(--table-border)] rounded-xl border border-[var(--table-border)] bg-[var(--table-background)]'>
                {draft.auto.excludedModels.map((modelId) => (
                  <div key={modelId} className='flex items-center justify-between gap-2 px-3 py-2 text-xs'>
                    <span className='truncate font-mono'>{modelId}</span>
                    <Button
                      type='button'
                      variant='ghost'
                      size='icon'
                      className='text-muted-foreground hover:text-foreground h-6 w-6 shrink-0'
                      onClick={() => handleRestoreExcludedModel(modelId)}
                      title={t('publicStatus.settings.restoreModel')}
                    >
                      <IconX className='h-3.5 w-3.5' />
                    </Button>
                  </div>
                ))}
              </div>
            </div>
          )}
        </div>
      )}

      <DialogFooter>
        <Button type='button' variant='outline' size='sm' onClick={onClose}>
          {t('common.buttons.cancel')}
        </Button>
        <Button
          type='button'
          size='sm'
          onClick={() => void handleSave()}
          disabled={!hasChanges || isLoading || Boolean(error) || saveMutation.isPending}
        >
          {saveMutation.isPending ? t('common.buttons.saving') : t('common.buttons.save')}
        </Button>
      </DialogFooter>
    </DialogContent>
  );
}

export function PublicStatusSettingsDialog({ open, onOpenChange, onSaved }: PublicStatusSettingsDialogProps) {
  const handleClose = useCallback(() => onOpenChange(false), [onOpenChange]);

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      {open ? <PublicStatusSettingsDialogBody onClose={handleClose} onSaved={onSaved} /> : null}
    </Dialog>
  );
}
