// 职责: 提供公开状态页设置弹窗内的可拖拽模型排序列表，支持置顶/置底以及自动发现模型的隐藏与合并操作。
// 关联文件:
//   frontend/src/features/public-status/components/public-status-settings-dialog.tsx
//   frontend/src/features/public-status/data/summary.ts
//   frontend/src/components/model-icon.tsx
//   frontend/src/locales/en/publicStatus.json
//   frontend/src/locales/zh-CN/publicStatus.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
//   .agents/rules/frontend-ui.md
// 注意事项:
//   合并目标 PopoverContent 必须通过 container 挂载到外层 Dialog 容器，避免 Radix Dialog 滚动锁拦截长列表滚轮事件。

import { memo, useMemo, useState } from 'react';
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
  sortableKeyboardCoordinates,
  useSortable,
  verticalListSortingStrategy,
} from '@dnd-kit/sortable';
import { CSS } from '@dnd-kit/utilities';
import {
  IconArrowBarToDown,
  IconArrowBarToUp,
  IconEyeOff,
  IconGitMerge,
  IconGripVertical,
  IconRotate,
} from '@tabler/icons-react';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { ModelIcon } from '@/components/model-icon';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import type { PublicModelAvailability } from '../data/summary';

interface ModelOrderingRowProps {
  model: PublicModelAvailability;
  index: number;
  total: number;
  allVisibleModels: PublicModelAvailability[];
  popoverContainer: HTMLElement | null;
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
  popoverContainer,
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
            <PopoverContent align='end' container={popoverContainer ?? undefined} className='w-64 p-1'>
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

export interface ModelOrderingListProps {
  visibleItems: PublicModelAvailability[];
  popoverContainer: HTMLElement | null;
  disabled?: boolean;
  onDragEnd: (event: DragEndEvent) => void;
  onMoveToTop: (modelId: string) => void;
  onMoveToBottom: (modelId: string) => void;
  onHideAutoModel: (modelId: string) => void;
  onMergeAutoModel: (fromModelId: string, toModelId: string) => void;
  onResetDefaultOrder: () => void;
}

export function ModelOrderingList({
  visibleItems,
  popoverContainer,
  disabled,
  onDragEnd,
  onMoveToTop,
  onMoveToBottom,
  onHideAutoModel,
  onMergeAutoModel,
  onResetDefaultOrder,
}: ModelOrderingListProps) {
  const { t } = useTranslation();
  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 4 } }),
    useSensor(KeyboardSensor, {
      coordinateGetter: sortableKeyboardCoordinates,
    })
  );

  return (
    <div className='space-y-2'>
      <div className='flex items-center justify-between'>
        <span className='text-sm font-medium'>{t('publicStatus.settings.modelOrder')}</span>
        {visibleItems.length > 1 && (
          <Button
            type='button'
            variant='ghost'
            size='sm'
            className='text-muted-foreground hover:text-foreground h-7 px-2 text-xs'
            onClick={onResetDefaultOrder}
            disabled={disabled}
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
          <DndContext sensors={sensors} collisionDetection={closestCenter} onDragEnd={onDragEnd}>
            <SortableContext items={visibleItems.map((item) => item.modelId)} strategy={verticalListSortingStrategy}>
              <div className='divide-y divide-[var(--table-border)]'>
                {visibleItems.map((model, index) => (
                  <ModelOrderingRow
                    key={model.modelId}
                    model={model}
                    index={index}
                    total={visibleItems.length}
                    allVisibleModels={visibleItems}
                    popoverContainer={popoverContainer}
                    onMoveToTop={onMoveToTop}
                    onMoveToBottom={onMoveToBottom}
                    onHideAutoModel={onHideAutoModel}
                    onMergeAutoModel={onMergeAutoModel}
                  />
                ))}
              </div>
            </SortableContext>
          </DndContext>
        </div>
      )}
    </div>
  );
}
