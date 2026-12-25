// 职责: 提供贴合 AxonHub 原生风格的公开状态页统一设置弹窗（合并默认展示窗口与模型拖拽排序）。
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
//   同时供公开状态页与模型管理页管理员入口复用；使用独立按需 queryKey 避免后台 30 秒轮询打断未保存草稿。

import { memo, useCallback, useEffect, useRef, useState } from 'react';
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
  IconGripVertical,
  IconLoader2,
  IconRotate,
} from '@tabler/icons-react';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { ModelIcon } from '@/components/model-icon';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Label } from '@/components/ui/label';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { fetchPublicModelStatus } from '../data/public-status';
import { useSavePublicStatusSettings } from '../data/settings';
import {
  PUBLIC_STATUS_RANGES,
  compareDefaultPublicModelOrder,
  type PublicModelAvailability,
  type PublicStatusRange,
} from '../data/summary';

interface SettingsDraftState {
  defaultRange: PublicStatusRange;
  initialDefaultRange: PublicStatusRange;
  items: PublicModelAvailability[];
  orderChanged: boolean;
  resetOrderToDefault: boolean;
}

const EMPTY_DRAFT: SettingsDraftState = {
  defaultRange: '6h',
  initialDefaultRange: '6h',
  items: [],
  orderChanged: false,
  resetOrderToDefault: false,
};

interface ModelOrderingRowProps {
  model: PublicModelAvailability;
  index: number;
  total: number;
  onMoveToTop: (index: number) => void;
  onMoveToBottom: (index: number) => void;
}

const ModelOrderingRow = memo(function ModelOrderingRow({
  model,
  index,
  total,
  onMoveToTop,
  onMoveToBottom,
}: ModelOrderingRowProps) {
  const { attributes, listeners, setNodeRef, transform, transition, isDragging } = useSortable({ id: model.modelId });
  const { t } = useTranslation();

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
        isDragging && 'relative z-50 rounded-lg border border-[var(--table-border)] shadow-md opacity-90'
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
        <div className='flex items-center gap-2'>
          <span className='truncate text-sm font-medium'>{model.name}</span>
          <Badge variant='secondary' className='h-4 shrink-0 px-1.5 text-[10px] font-normal'>
            {t(`models.types.${model.type}`, { defaultValue: model.type })}
          </Badge>
        </div>
        <div className='text-muted-foreground truncate font-mono text-xs'>{model.modelId}</div>
      </div>

      <div className='flex shrink-0 items-center gap-0.5 opacity-60 transition-opacity group-hover:opacity-100'>
        <Button
          type='button'
          variant='ghost'
          size='icon'
          className='text-muted-foreground hover:text-foreground h-7 w-7'
          onClick={() => onMoveToTop(index)}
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
          onClick={() => onMoveToBottom(index)}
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

export function PublicStatusSettingsDialog({ open, onOpenChange, onSaved }: PublicStatusSettingsDialogProps) {
  const { t } = useTranslation();
  const { data, isLoading, error, refetch } = useQuery({
    queryKey: ['publicModelStatus', 'settings'],
    queryFn: ({ signal }) => fetchPublicModelStatus(signal),
    enabled: open,
    staleTime: 0,
    gcTime: 0,
    refetchOnWindowFocus: false,
    retry: 1,
  });
  const saveMutation = useSavePublicStatusSettings();

  const [draft, setDraft] = useState<SettingsDraftState>(EMPTY_DRAFT);
  const hydratedForOpenRef = useRef(false);

  useEffect(() => {
    if (!open) {
      hydratedForOpenRef.current = false;
      setDraft(EMPTY_DRAFT);
      return;
    }
    if (data && !hydratedForOpenRef.current) {
      hydratedForOpenRef.current = true;
      setDraft({
        defaultRange: data.defaultRange,
        initialDefaultRange: data.defaultRange,
        items: data.models,
        orderChanged: false,
        resetOrderToDefault: false,
      });
    }
  }, [open, data]);

  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 4 } }),
    useSensor(KeyboardSensor, {
      coordinateGetter: sortableKeyboardCoordinates,
    })
  );

  const handleRangeChange = useCallback((value: string) => {
    setDraft((prev) => ({
      ...prev,
      defaultRange: value as PublicStatusRange,
    }));
  }, []);

  const handleDragEnd = useCallback((event: DragEndEvent) => {
    const { active, over } = event;
    if (!over || active.id === over.id) {
      return;
    }

    setDraft((prev) => {
      const oldIndex = prev.items.findIndex((item) => item.modelId === active.id);
      const newIndex = prev.items.findIndex((item) => item.modelId === over.id);
      if (oldIndex === -1 || newIndex === -1) {
        return prev;
      }
      return {
        ...prev,
        items: arrayMove(prev.items, oldIndex, newIndex),
        orderChanged: true,
        resetOrderToDefault: false,
      };
    });
  }, []);

  const handleMoveToTop = useCallback((index: number) => {
    setDraft((prev) => {
      if (!prev.items.length || index <= 0) {
        return prev;
      }
      return {
        ...prev,
        items: arrayMove(prev.items, index, 0),
        orderChanged: true,
        resetOrderToDefault: false,
      };
    });
  }, []);

  const handleMoveToBottom = useCallback((index: number) => {
    setDraft((prev) => {
      if (!prev.items.length || index >= prev.items.length - 1) {
        return prev;
      }
      return {
        ...prev,
        items: arrayMove(prev.items, index, prev.items.length - 1),
        orderChanged: true,
        resetOrderToDefault: false,
      };
    });
  }, []);

  const handleResetDefaultOrder = useCallback(() => {
    setDraft((prev) => ({
      ...prev,
      items: [...prev.items].sort(compareDefaultPublicModelOrder),
      orderChanged: true,
      resetOrderToDefault: true,
    }));
  }, []);

  const handleOpenChange = useCallback(
    (nextOpen: boolean) => {
      if (!nextOpen) {
        hydratedForOpenRef.current = false;
        setDraft(EMPTY_DRAFT);
      }
      onOpenChange(nextOpen);
    },
    [onOpenChange]
  );

  const rangeChanged = draft.defaultRange !== draft.initialDefaultRange;
  const hasChanges = rangeChanged || draft.orderChanged;

  const handleSave = async () => {
    try {
      await saveMutation.mutateAsync({
        defaultRange: rangeChanged ? draft.defaultRange : undefined,
        modelOrder: draft.orderChanged
          ? draft.resetOrderToDefault
            ? []
            : draft.items.map((item) => item.modelId)
          : undefined,
      });
      hydratedForOpenRef.current = false;
      setDraft(EMPTY_DRAFT);
      onSaved?.({ rangeChanged, orderChanged: draft.orderChanged });
      onOpenChange(false);
    } catch {
      // Error toast is handled by useSavePublicStatusSettings.
    }
  };

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent className='sm:max-w-lg' aria-describedby={undefined}>
        <DialogHeader>
          <DialogTitle>{t('publicStatus.settings.title')}</DialogTitle>
        </DialogHeader>

        {isLoading ? (
          <div className='flex items-center justify-center py-10'>
            <IconLoader2 className='text-muted-foreground h-5 w-5 animate-spin' />
          </div>
        ) : error ? (
          <div className='flex flex-col items-center justify-center gap-3 py-8 text-center'>
            <p className='text-sm font-medium'>{t('publicStatus.error.title')}</p>
            <p className='text-muted-foreground text-xs'>{error instanceof Error ? error.message : String(error)}</p>
            <Button type='button' variant='outline' size='sm' onClick={() => void refetch()}>
              {t('publicStatus.error.retry')}
            </Button>
          </div>
        ) : (
          <div className='space-y-4'>
            <div className='flex items-center justify-between gap-4 rounded-xl border border-[var(--table-border)] bg-[var(--table-background)] px-4 py-3'>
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

            <div className='space-y-2'>
              <div className='flex items-center justify-between'>
                <span className='text-sm font-medium'>{t('publicStatus.settings.modelOrder')}</span>
                {draft.items.length > 1 && (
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

              {draft.items.length === 0 ? (
                <div className='rounded-xl border border-[var(--table-border)] bg-[var(--table-background)] py-8 text-center'>
                  <p className='text-muted-foreground text-sm'>{t('publicStatus.ordering.empty')}</p>
                </div>
              ) : (
                <div className='max-h-[45vh] overflow-y-auto rounded-xl border border-[var(--table-border)] bg-[var(--table-background)]'>
                  <DndContext sensors={sensors} collisionDetection={closestCenter} onDragEnd={handleDragEnd}>
                    <SortableContext items={draft.items.map((item) => item.modelId)} strategy={verticalListSortingStrategy}>
                      <div className='divide-y divide-[var(--table-border)]'>
                        {draft.items.map((model, index) => (
                          <ModelOrderingRow
                            key={model.modelId}
                            model={model}
                            index={index}
                            total={draft.items.length}
                            onMoveToTop={handleMoveToTop}
                            onMoveToBottom={handleMoveToBottom}
                          />
                        ))}
                      </div>
                    </SortableContext>
                  </DndContext>
                </div>
              )}
            </div>
          </div>
        )}

        <DialogFooter>
          <Button type='button' variant='outline' size='sm' onClick={() => handleOpenChange(false)}>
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
    </Dialog>
  );
}
