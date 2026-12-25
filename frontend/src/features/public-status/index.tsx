// 职责: 提供贴合 AxonHub 原生表格与渠道健康条风格的独立公开模型可用性状态页。
// 关联文件:
//   frontend/src/routes/status.tsx
//   frontend/src/features/public-status/data/public-status.ts
//   frontend/src/features/public-status/data/session.ts
//   frontend/src/features/public-status/data/summary.ts
//   frontend/src/features/public-status/components/public-status-header.tsx
//   frontend/src/features/public-status/components/model-status-row.tsx
//   frontend/src/features/public-status/components/public-status-ordering-dialog.tsx
//   frontend/src/locales/en/publicStatus.json
//   frontend/src/locales/zh-CN/publicStatus.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
//   .agents/rules/frontend-ui.md
// 注意事项:
//   此页面在无登录态下运行，页面加载与刷新不得调用依赖 JWT 的管理端 GraphQL 接口。
//   顶栏控制台入口与工具栏排序按钮仅在本地存在未过期登录 token（及对应写权限）时展示，未登录访客不可见。

import { useCallback, useEffect, useMemo, useState } from 'react';
import { IconArrowDown, IconArrowUp, IconArrowsSort, IconArrowsUpDown, IconRefresh } from '@tabler/icons-react';
import { useTranslation } from 'react-i18next';
import { ACCESS_TOKEN, USER_INFO, getUserFromStorage, useAuthStore, type AuthUser } from '@/stores/authStore';
import { getHiddenNavItems } from '@/stores/sidebarPrefsStore';
import { pickFallbackNavUrl } from '@/config/nav-items';
import { cn } from '@/lib/utils';
import { useDebounce } from '@/hooks/use-debounce';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { TableSkeleton } from '@/components/ui/table-skeleton';
import { TooltipProvider } from '@/components/ui/tooltip';
import { ModelStatusRow } from './components/model-status-row';
import { PublicStatusHeader } from './components/public-status-header';
import { PublicStatusOrderingDialog } from './components/public-status-ordering-dialog';
import { usePublicModelStatus } from './data/public-status';
import {
  hasActiveLocalSessionToken,
  hasLocalWriteChannelsScope,
  resolveConsoleLandingPath,
} from './data/session';
import {
  cyclePublicStatusSort,
  sortPublicModelEntries,
  summarizeModelAvailability,
  type PublicModelAvailability,
  type PublicStatusSortField,
  type PublicStatusSortState,
} from './data/summary';

const COLUMN_COUNT = 9;
const EMPTY_MODELS: PublicModelAvailability[] = [];

function readLocalAccessToken(fallbackToken: string): string {
  try {
    return window.localStorage.getItem(ACCESS_TOKEN) ?? '';
  } catch {
    return fallbackToken;
  }
}

function readLocalSessionUser(fallbackUser: AuthUser | null): AuthUser | null {
  try {
    return getUserFromStorage();
  } catch {
    return fallbackUser;
  }
}

interface LocalPublicStatusAccess {
  consolePath: string | null;
  canReorder: boolean;
}

// Client-only session check so /status shows console/order actions only for signed-in users without auth requests.
function useLocalPublicStatusAccess(): LocalPublicStatusAccess {
  const storeToken = useAuthStore((state) => state.auth.accessToken);
  const storeUser = useAuthStore((state) => state.auth.user);

  const readAccess = useCallback((): LocalPublicStatusAccess => {
    const hasLocalSession = hasActiveLocalSessionToken(readLocalAccessToken(storeToken));
    if (!hasLocalSession) {
      return { consolePath: null, canReorder: false };
    }
    const user = readLocalSessionUser(storeUser);
    return {
      consolePath: resolveConsoleLandingPath(user, getHiddenNavItems(), pickFallbackNavUrl),
      canReorder: hasLocalWriteChannelsScope(user),
    };
  }, [storeToken, storeUser]);

  const [access, setAccess] = useState<LocalPublicStatusAccess>(readAccess);

  useEffect(() => {
    const sync = () => {
      setAccess(readAccess());
    };

    sync();

    const handleStorage = (event: StorageEvent) => {
      if (event.key === ACCESS_TOKEN || event.key === USER_INFO || event.key === null) {
        sync();
      }
    };
    const handleVisibility = () => {
      if (document.visibilityState === 'visible') {
        sync();
      }
    };

    window.addEventListener('storage', handleStorage);
    window.addEventListener('focus', sync);
    document.addEventListener('visibilitychange', handleVisibility);
    return () => {
      window.removeEventListener('storage', handleStorage);
      window.removeEventListener('focus', sync);
      document.removeEventListener('visibilitychange', handleVisibility);
    };
  }, [readAccess]);

  return access;
}

interface SortableTableHeadProps {
  field: PublicStatusSortField;
  label: string;
  sort: PublicStatusSortState | null;
  onSort: (field: PublicStatusSortField) => void;
  align?: 'left' | 'center' | 'right';
  className?: string;
}

function SortableTableHead({ field, label, sort, onSort, align = 'left', className }: SortableTableHeadProps) {
  const isActive = sort?.field === field;
  const ariaSort = isActive ? (sort.direction === 'asc' ? 'ascending' : 'descending') : 'none';

  return (
    <TableHead
      aria-sort={ariaSort}
      className={cn(
        'text-muted-foreground border-0 px-4 text-xs font-semibold tracking-wider uppercase',
        align === 'center' && 'text-center',
        align === 'right' && 'text-right',
        className
      )}
    >
      <button
        type='button'
        onClick={() => onSort(field)}
        className={cn(
          'hover:text-foreground inline-flex cursor-pointer items-center gap-1 uppercase transition-colors select-none',
          isActive && 'text-foreground',
          align === 'center' && 'mx-auto',
          align === 'right' && 'ml-auto'
        )}
      >
        <span>{label}</span>
        {isActive ? (
          sort.direction === 'asc' ? (
            <IconArrowUp className='h-3.5 w-3.5 shrink-0' />
          ) : (
            <IconArrowDown className='h-3.5 w-3.5 shrink-0' />
          )
        ) : (
          <IconArrowsUpDown className='h-3 w-3 shrink-0 opacity-45' />
        )}
      </button>
    </TableHead>
  );
}

export default function PublicStatusPage() {
  const { t } = useTranslation();
  const { consolePath, canReorder } = useLocalPublicStatusAccess();
  const { data, isLoading, isFetching, error, refetch } = usePublicModelStatus();
  const [searchQuery, setSearchQuery] = useState('');
  const [sort, setSort] = useState<PublicStatusSortState | null>(null);
  const [orderingOpen, setOrderingOpen] = useState(false);
  const debouncedSearch = useDebounce(searchQuery.trim().toLowerCase(), 200);

  const brandName = data?.brandName || 'AxonHub';
  const models = data?.models ?? EMPTY_MODELS;

  useEffect(() => {
    document.title = `${brandName} · ${t('publicStatus.title')}`;
  }, [brandName, t]);

  useEffect(() => {
    if (!canReorder) {
      setOrderingOpen(false);
    }
  }, [canReorder]);

  const summarizedModels = useMemo(
    () =>
      models.map((item) => ({
        item,
        summary: summarizeModelAvailability(item.points),
      })),
    [models]
  );

  const visibleModels = useMemo(() => {
    const filtered = debouncedSearch
      ? summarizedModels.filter(
          ({ item }) =>
            item.name.toLowerCase().includes(debouncedSearch) ||
            item.modelId.toLowerCase().includes(debouncedSearch) ||
            item.developer.toLowerCase().includes(debouncedSearch)
        )
      : summarizedModels;

    return sortPublicModelEntries(filtered, sort);
  }, [summarizedModels, debouncedSearch, sort]);

  const handleToggleSort = useCallback((field: PublicStatusSortField) => {
    setSort((current) => cyclePublicStatusSort(current, field));
  }, []);

  return (
    <TooltipProvider delayDuration={150}>
      <div className='bg-background text-foreground min-h-screen'>
        <PublicStatusHeader brandName={brandName} consolePath={consolePath} />

        <main className='mx-auto w-full max-w-7xl px-4 py-6 sm:px-6'>
          <div className='mb-4 flex flex-wrap items-center justify-between gap-3'>
            <div className='flex flex-wrap items-center gap-4'>
              <h1 className='text-xl font-bold tracking-tight'>{t('publicStatus.title')}</h1>
              {!error && (
                <Input
                  value={searchQuery}
                  onChange={(e) => setSearchQuery(e.target.value)}
                  placeholder={t('publicStatus.searchPlaceholder')}
                  className='h-8 w-[180px] lg:w-[250px]'
                />
              )}
            </div>

            <div className='flex items-center gap-2'>
              {canReorder && !error && (
                <Button
                  type='button'
                  variant='outline'
                  size='sm'
                  onClick={() => setOrderingOpen(true)}
                  className='h-8 gap-1.5 px-2.5 text-xs'
                >
                  <IconArrowsSort className='h-3.5 w-3.5' />
                  <span>{t('publicStatus.ordering.button')}</span>
                </Button>
              )}

              <Button
                type='button'
                variant='outline'
                size='sm'
                onClick={() => void refetch()}
                disabled={isFetching}
                className='h-8 gap-1.5 px-2.5 text-xs'
              >
                <IconRefresh className={cn('h-3.5 w-3.5', isFetching && 'animate-spin')} />
                <span>{t('publicStatus.refresh')}</span>
              </Button>
            </div>
          </div>

          {error ? (
            <div className='shadow-soft flex flex-col items-center justify-center gap-3 rounded-2xl border border-[var(--table-border)] bg-[var(--table-background)] py-16 text-center'>
              <p className='text-base font-semibold'>{t('publicStatus.error.title')}</p>
              <p className='text-muted-foreground text-sm'>{error instanceof Error ? error.message : String(error)}</p>
              <Button variant='outline' size='sm' onClick={() => void refetch()}>
                {t('publicStatus.error.retry')}
              </Button>
            </div>
          ) : (
            <div className='shadow-soft relative overflow-x-auto rounded-2xl border border-[var(--table-border)]'>
              <div className='min-w-max'>
                <Table className='border-separate border-spacing-0 rounded-2xl bg-[var(--table-background)]'>
                  <TableHeader className='bg-[var(--table-header)] shadow-sm'>
                    <TableRow className='border-0'>
                      <TableHead className='text-muted-foreground w-14 border-0 px-3 text-center text-xs font-semibold tracking-wider uppercase'>
                        {t('models.columns.icon')}
                      </TableHead>
                      <SortableTableHead
                        field='name'
                        label={t('common.columns.name')}
                        sort={sort}
                        onSort={handleToggleSort}
                        className='min-w-44'
                      />
                      <SortableTableHead
                        field='modelId'
                        label={t('models.columns.modelId')}
                        sort={sort}
                        onSort={handleToggleSort}
                        className='min-w-48'
                      />
                      <SortableTableHead
                        field='type'
                        label={t('models.columns.type')}
                        sort={sort}
                        onSort={handleToggleSort}
                        className='w-28'
                      />
                      <TableHead className='text-muted-foreground min-w-40 border-0 px-4 text-center text-xs font-semibold tracking-wider uppercase'>
                        {t('channels.columns.health')}
                      </TableHead>
                      <SortableTableHead
                        field='availability'
                        label={t('publicStatus.columns.availability')}
                        sort={sort}
                        onSort={handleToggleSort}
                        align='center'
                        className='w-28'
                      />
                      <SortableTableHead
                        field='requests'
                        label={t('publicStatus.metrics.requests')}
                        sort={sort}
                        onSort={handleToggleSort}
                        align='right'
                        className='w-28'
                      />
                      <SortableTableHead
                        field='ttft'
                        label={t('publicStatus.metrics.ttft')}
                        sort={sort}
                        onSort={handleToggleSort}
                        align='right'
                        className='w-28'
                      />
                      <SortableTableHead
                        field='tps'
                        label={t('publicStatus.metrics.tps')}
                        sort={sort}
                        onSort={handleToggleSort}
                        align='right'
                        className='w-28'
                      />
                    </TableRow>
                  </TableHeader>

                  <TableBody className='space-y-1 !bg-[var(--table-background)] p-2'>
                    {isLoading ? (
                      <TableSkeleton rows={6} columns={COLUMN_COUNT} />
                    ) : visibleModels.length > 0 ? (
                      visibleModels.map(({ item, summary }) => (
                        <ModelStatusRow key={item.modelId} item={item} summary={summary} />
                      ))
                    ) : (
                      <TableRow className='!bg-[var(--table-background)]'>
                        <TableCell colSpan={COLUMN_COUNT} className='h-32 border-0 text-center'>
                          <p className='text-muted-foreground text-sm'>
                            {models.length === 0 ? t('publicStatus.empty.title') : t('publicStatus.emptyFiltered.title')}
                          </p>
                        </TableCell>
                      </TableRow>
                    )}
                  </TableBody>
                </Table>
              </div>
            </div>
          )}
        </main>
      </div>

      {canReorder && (
        <PublicStatusOrderingDialog
          open={orderingOpen}
          onOpenChange={setOrderingOpen}
          onSaved={() => setSort(null)}
        />
      )}
    </TooltipProvider>
  );
}
