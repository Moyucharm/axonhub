// 职责: 提供复用 AxonHub 原生拖拽排序交互的公开状态页模型顺序调整弹窗。
// 关联文件:
//   frontend/src/features/public-status/data/public-status.ts
//   frontend/src/features/public-status/data/ordering.ts
//   frontend/src/features/public-status/data/summary.ts
//   frontend/src/features/public-status/index.tsx
//   frontend/src/features/models/components/models-dialogs.tsx
//   frontend/src/components/model-icon.tsx
//   frontend/src/locales/en/publicStatus.json
//   frontend/src/locales/zh-CN/publicStatus.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
//   .agents/rules/frontend-ui.md
// 注意事项:
//   同时供模型管理页与公开状态页管理员入口复用；使用独立按需 queryKey 避免被状态页 30 秒轮询打断草稿。

import { memo, useCallback, useEffect, useState } from 'react';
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
import { ArrowDownToLine, ArrowUpToLine, GripVertical, RotateCcw } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { ModelIcon } from '@/components/model-icon';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Separator } from '@/components/ui/separator';
import { useUpdatePublicStatusModelOrder } from '../data/ordering';
import { fetchPublicModelStatus } from '../data/public-status';
import { compareDefaultPublicModelOrder, type PublicModelAvailability } from '../data/summary';

interface OrderingDraftState {
  items: PublicModelAvailability[];
  hasChanges: boolean;
  resetToDefault: boolean;
}

const EMPTY_DRAFT: OrderingDraftState = {
  items: [],
  hasChanges: false,
  resetToDefault: false,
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
    opacity: isDragging ? 0.5 : 1,
  };

  return (
    <div
      ref={setNodeRef}
      style={style}
      className={`group bg-card flex items-center gap-2 rounded-md border p-1.5 hover:shadow-sm ${
        isDragging ? 'ring-primary/20 relative z-50 shadow-xl ring-2' : 'hover:border-primary/20'
      }`}
    >
      <div
        className='text-muted-foreground hover:text-foreground flex min-w-[40px] cursor-grab items-center gap-1 px-1 active:cursor-grabbing'
        {...attributes}
        {...listeners}
      >
        <GripVertical className='h-3.5 w-3.5' />
        <span className='w-[20px] text-center font-mono text-[10px]'>{index + 1}</span>
      </div>

      <div className='flex min-w-0 flex-1 items-center gap-2'>
        <ModelIcon icon={model.icon} className='h-4 w-4' />
        <span className='truncate text-sm font-medium'>{model.name}</span>
        <Badge variant='secondary' className='h-4 shrink-0 px-1.5 text-[10px] font-normal'>
          {t(`models.types.${model.type}`, { defaultValue: model.type })}
        </Badge>
        <div className='hidden min-w-0 flex-1 items-center gap-2 sm:flex'>
          <div className='bg-border h-3 w-[1px] shrink-0' />
          <span className='text-muted-foreground truncate font-mono text-xs opacity-75' title={model.modelId}>
            {model.modelId}
          </span>
        </div>
      </div>

      <div className='flex items-center gap-0.5 pr-1'>
        <Button
          type='button'
          variant='ghost'
          size='icon'
          className='text-muted-foreground hover:text-foreground h-6 w-6'
          onClick={() => onMoveToTop(index)}
          disabled={index === 0}
          title={t('common.moveToTop', 'Move to top')}
        >
          <ArrowUpToLine className='h-3.5 w-3.5' />
        </Button>
        <Button
          type='button'
          variant='ghost'
          size='icon'
          className='text-muted-foreground hover:text-foreground h-6 w-6'
          onClick={() => onMoveToBottom(index)}
          disabled={index === total - 1}
          title={t('common.moveToBottom', 'Move to bottom')}
        >
          <ArrowDownToLine className='h-3.5 w-3.5' />
        </Button>
      </div>
    </div>
  );
});

export interface PublicStatusOrderingDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onSaved?: () => void;
}

export function PublicStatusOrderingDialog({ open, onOpenChange, onSaved }: PublicStatusOrderingDialogProps) {
  const { t } = useTranslation();
  const { data, isLoading, error, refetch } = useQuery({
    queryKey: ['publicModelStatus', 'ordering'],
    queryFn: ({ signal }) => fetchPublicModelStatus(signal),
    enabled: open,
    staleTime: 0,
    gcTime: 0,
    refetchOnWindowFocus: false,
    retry: 1,
  });
  const updateOrderMutation = useUpdatePublicStatusModelOrder();

  const [draft, setDraft] = useState<OrderingDraftState>(EMPTY_DRAFT);

  useEffect(() => {
    if (!open) {
      setDraft(EMPTY_DRAFT);
      return;
    }
    if (data?.models) {
      setDraft({
        items: data.models,
        hasChanges: false,
        resetToDefault: false,
      });
    }
  }, [open, data]);

  const sensors = useSensors(
    useSensor(PointerSensor),
    useSensor(KeyboardSensor, {
      coordinateGetter: sortableKeyboardCoordinates,
    })
  );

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
        items: arrayMove(prev.items, oldIndex, newIndex),
        hasChanges: true,
        resetToDefault: false,
      };
    });
  }, []);

  const handleMoveToTop = useCallback((index: number) => {
    setDraft((prev) => {
      if (!prev.items.length || index <= 0) {
        return prev;
      }
      return {
        items: arrayMove(prev.items, index, 0),
        hasChanges: true,
        resetToDefault: false,
      };
    });
  }, []);

  const handleMoveToBottom = useCallback((index: number) => {
    setDraft((prev) => {
      if (!prev.items.length || index >= prev.items.length - 1) {
        return prev;
      }
      return {
        items: arrayMove(prev.items, index, prev.items.length - 1),
        hasChanges: true,
        resetToDefault: false,
      };
    });
  }, []);

  const handleResetDefault = useCallback(() => {
    setDraft((prev) => ({
      items: [...prev.items].sort(compareDefaultPublicModelOrder),
      hasChanges: true,
      resetToDefault: true,
    }));
  }, []);

  const handleDialogOpenChange = useCallback(
    (nextOpen: boolean) => {
      if (!nextOpen) {
        setDraft(EMPTY_DRAFT);
      }
      onOpenChange(nextOpen);
    },
    [onOpenChange]
  );

  const handleSave = async () => {
    try {
      const payload = draft.resetToDefault ? [] : draft.items.map((item) => item.modelId);
      await updateOrderMutation.mutateAsync(payload);
      setDraft(EMPTY_DRAFT);
      onSaved?.();
      onOpenChange(false);
    } catch {
      // Error toast is handled by useUpdatePublicStatusModelOrder.
    }
  };

  return (
    <Dialog open={open} onOpenChange={handleDialogOpenChange}>
      <DialogContent className='flex max-h-[85vh] flex-col sm:max-w-3xl'>
        <DialogHeader className='flex-shrink-0 text-left'>
          <DialogTitle className='flex items-center gap-2'>
            <GripVertical className='text-muted-foreground h-5 w-5' />
            {t('publicStatus.ordering.title')}
          </DialogTitle>
          <DialogDescription className='text-muted-foreground text-sm'>
            {t('publicStatus.ordering.description')}
          </DialogDescription>
        </DialogHeader>

        <Separator className='flex-shrink-0' />

        <div className='-mr-4 min-h-[16rem] max-h-[32rem] w-full flex-1 overflow-y-auto py-1 pr-4'>
          {isLoading ? (
            <div className='flex items-center justify-center py-12'>
              <div className='flex flex-col items-center gap-3'>
                <div className='border-primary h-8 w-8 animate-spin rounded-full border-b-2' />
                <div className='text-muted-foreground text-sm'>{t('common.loading', 'Loading')}</div>
              </div>
            </div>
          ) : error ? (
            <div className='flex flex-col items-center justify-center gap-3 py-12 text-center'>
              <p className='text-sm font-medium'>{t('publicStatus.error.title')}</p>
              <p className='text-muted-foreground text-xs'>{error instanceof Error ? error.message : String(error)}</p>
              <Button type='button' variant='outline' size='sm' onClick={() => void refetch()}>
                {t('publicStatus.error.retry')}
              </Button>
            </div>
          ) : draft.items.length === 0 ? (
            <div className='flex items-center justify-center py-12'>
              <div className='flex flex-col items-center gap-3 text-center'>
                <GripVertical className='text-muted-foreground/30 h-12 w-12' />
                <div className='text-muted-foreground text-sm'>{t('publicStatus.ordering.empty')}</div>
              </div>
            </div>
          ) : (
            <div className='flex flex-col gap-3 p-0.5'>
              <div className='flex flex-wrap items-center justify-between gap-2 px-1 py-1'>
                <div className='text-muted-foreground flex items-center gap-3 text-xs'>
                  <span>{t('publicStatus.ordering.dragHint')}</span>
                  <Badge variant='secondary' className='font-mono'>
                    {t('publicStatus.ordering.modelCount', { count: draft.items.length })}
                  </Badge>
                  {draft.hasChanges && (
                    <Badge
                      variant='outline'
                      className='border-amber-200 bg-amber-50 text-amber-600 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-400'
                    >
                      {t('common.unsavedChanges', 'Unsaved changes')}
                    </Badge>
                  )}
                </div>
                {draft.items.length > 1 && (
                  <Button
                    type='button'
                    variant='ghost'
                    size='sm'
                    className='text-muted-foreground hover:text-foreground h-7 gap-1 px-2 text-xs'
                    onClick={handleResetDefault}
                    disabled={updateOrderMutation.isPending}
                  >
                    <RotateCcw className='h-3.5 w-3.5' />
                    <span>{t('publicStatus.ordering.resetDefault')}</span>
                  </Button>
                )}
              </div>

              <DndContext sensors={sensors} collisionDetection={closestCenter} onDragEnd={handleDragEnd}>
                <SortableContext items={draft.items.map((item) => item.modelId)} strategy={verticalListSortingStrategy}>
                  <div className='space-y-1'>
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

        <DialogFooter pinned>
          <div className='flex w-full items-center justify-between gap-3'>
            <div className='text-muted-foreground text-xs'>
              {draft.hasChanges && (
                <span className='flex items-center gap-1'>
                  <span className='h-2 w-2 rounded-full bg-amber-500' />
                  {t('common.unsavedChanges', 'Unsaved changes')}
                </span>
              )}
            </div>
            <div className='flex items-center gap-2'>
              <Button type='button' variant='outline' onClick={() => handleDialogOpenChange(false)}>
                {t('common.buttons.cancel')}
              </Button>
              <Button
                type='button'
                onClick={() => void handleSave()}
                disabled={!draft.hasChanges || draft.items.length === 0 || Boolean(error) || updateOrderMutation.isPending}
                className='min-w-[110px]'
              >
                {updateOrderMutation.isPending ? t('common.buttons.saving') : t('publicStatus.ordering.saveButton')}
              </Button>
            </div>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
