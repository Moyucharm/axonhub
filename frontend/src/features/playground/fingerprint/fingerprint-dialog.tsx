// 职责: 提供测试场一键模型指纹检测弹窗，展示 3 轮采样进度与 Dubias 模型置信度排名。
// 关联文件:
//   frontend/src/features/playground/index.tsx
//   frontend/src/features/playground/fingerprint/client.ts
//   frontend/src/features/playground/fingerprint/protocol.ts
//   frontend/src/locales/en/playground.json
//   frontend/src/locales/zh-CN/playground.json
// 遵循的 Rules:
//   .agents/rules/frontend-general.md
//   .agents/rules/frontend-i18n.md
//   .agents/rules/frontend-ui.md
// 注意事项:
//   结果仅存前端内存；关闭弹窗或切换目标时中止在途请求避免浪费上游 token。

import { useCallback, useEffect, useRef, useState } from 'react';
import { AlertTriangle, Fingerprint, Loader2, Play, RotateCcw, Square, XCircle } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Progress } from '@/components/ui/progress';
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { cn } from '@/lib/utils';
import type { PlaygroundModelSource } from '../selection';
import { runFingerprintStream } from './client';
import { formatConfidence, type FingerprintResult, type FingerprintSample } from './protocol';

interface FingerprintDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  modelSource: PlaygroundModelSource;
  channelId: string;
  channelName: string;
  model: string;
  projectId: string | null;
}

export function FingerprintDialog({
  open,
  onOpenChange,
  modelSource,
  channelId,
  channelName,
  model,
  projectId,
}: FingerprintDialogProps) {
  const { t } = useTranslation();
  const [parallel, setParallel] = useState<1 | 3>(3);
  const [running, setRunning] = useState(false);
  const [samples, setSamples] = useState<FingerprintSample[]>([]);
  const [result, setResult] = useState<FingerprintResult | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [showAll, setShowAll] = useState(false);
  const abortRef = useRef<AbortController | null>(null);

  const stop = useCallback(() => {
    abortRef.current?.abort();
    abortRef.current = null;
    setRunning(false);
  }, []);

  const targetKey = `${modelSource}:${modelSource === 'channel' ? channelId : ''}:${model}`;
  useEffect(() => {
    stop();
    setSamples([]);
    setResult(null);
    setError(null);
    setShowAll(false);
  }, [targetKey, stop]);

  useEffect(() => {
    if (!open) stop();
    return stop;
  }, [open, stop]);

  const start = useCallback(async () => {
    if (!model) return;
    stop();
    const ctrl = new AbortController();
    abortRef.current = ctrl;
    setRunning(true);
    setSamples([]);
    setResult(null);
    setError(null);
    setShowAll(false);

    try {
      const done = await runFingerprintStream(
        { model, channelId: modelSource === 'channel' ? channelId : undefined, projectId, parallel },
        {
          onSample: (s) =>
            setSamples((prev) => {
              const next = [...prev];
              next[s.index] = s;
              return next;
            }),
          onResult: (r) => {
            setResult(r);
            setSamples(r.samples);
            setRunning(false);
          },
          onError: (msg) => {
            setError(msg);
            setRunning(false);
          },
        },
        ctrl.signal
      );
      if (!done && !ctrl.signal.aborted) setError(t('playground.fingerprint.errors.streamInterrupted'));
    } catch (err) {
      if (!ctrl.signal.aborted) setError(err instanceof Error ? err.message : String(err));
    } finally {
      if (abortRef.current === ctrl) {
        abortRef.current = null;
        setRunning(false);
      }
    }
  }, [channelId, model, modelSource, parallel, projectId, stop, t]);

  const analysis = result?.analysis ?? null;
  const candidates = analysis?.results ?? [];
  const visible = showAll ? candidates : candidates.slice(0, 5);
  const minScore = candidates.length ? Math.min(...candidates.map((c) => c.score)) : 0;
  const maxScore = candidates.length ? Math.max(...candidates.map((c) => c.score)) : 1;

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className='sm:max-w-xl'>
        <DialogHeader>
          <DialogTitle className='flex items-center gap-2'>
            <Fingerprint className='size-5' />
            {t('playground.fingerprint.title')}
          </DialogTitle>
          <DialogDescription>{t('playground.fingerprint.description')}</DialogDescription>
        </DialogHeader>

        <div className='bg-muted/40 flex flex-col gap-3 rounded-xl border p-3 sm:flex-row sm:items-center sm:justify-between'>
          <div className='min-w-0'>
            <div className='text-muted-foreground truncate text-xs'>
              {modelSource === 'channel' ? `${t('playground.settings.channel')}: ${channelName || channelId}` : t('playground.settings.modelGateway')}
            </div>
            <div className='truncate font-mono text-sm font-semibold'>{model || '—'}</div>
          </div>

          <div className='flex shrink-0 items-center gap-2'>
            <Tabs value={String(parallel)} onValueChange={(v) => !running && setParallel(v === '1' ? 1 : 3)}>
              <TabsList className='h-8'>
                <TabsTrigger value='3' disabled={running} className='h-7 px-2.5 text-xs'>
                  {t('playground.fingerprint.mode.parallel')}
                </TabsTrigger>
                <TabsTrigger value='1' disabled={running} className='h-7 px-2.5 text-xs'>
                  {t('playground.fingerprint.mode.serial')}
                </TabsTrigger>
              </TabsList>
            </Tabs>

            {running ? (
              <Button size='sm' variant='destructive' onClick={stop} className='h-8 gap-1.5 text-xs'>
                <Square className='size-3.5' />
                {t('playground.fingerprint.actions.stop')}
              </Button>
            ) : (
              <Button size='sm' onClick={start} disabled={!model} className='h-8 gap-1.5 text-xs'>
                {result || error ? <RotateCcw className='size-3.5' /> : <Play className='size-3.5' />}
                {result || error ? t('playground.fingerprint.actions.rerun') : t('playground.fingerprint.actions.start')}
              </Button>
            )}
          </div>
        </div>

        {running && samples.length === 0 && (
          <div className='bg-muted/30 flex items-center gap-2 rounded-xl border px-3.5 py-4 text-xs'>
            <Loader2 className='text-primary size-4 animate-spin' />
            <span>{t('playground.fingerprint.status.loadingDetector')}</span>
          </div>
        )}

        {samples.length > 0 && (
          <div className='grid grid-cols-1 gap-2.5 sm:grid-cols-3'>
            {samples.map((s) => {
              const done = s.state === 'complete' || s.state === 'truncated';
              const pct = done ? 100 : s.expected_count > 0 ? Math.min(100, Math.round((s.count / s.expected_count) * 100)) : 0;
              const variant = done ? 'default' : s.state === 'failed' ? 'destructive' : s.state === 'streaming' || s.state === 'retrying' ? 'secondary' : 'outline';
              return (
                <div key={s.index} className='space-y-1.5 rounded-xl border p-2.5'>
                  <div className='flex items-center justify-between gap-1'>
                    <span className='text-xs font-semibold'>#{s.index + 1}</span>
                    <Badge variant={variant} className='text-[11px]'>
                      {t(`playground.fingerprint.state.${s.state}`)}
                    </Badge>
                  </div>
                  <div className='text-muted-foreground flex justify-between font-mono text-[11px]'>
                    <span>
                      {s.count}/{s.expected_count}
                    </span>
                    {s.response_model && (
                      <span className='max-w-[100px] truncate' title={s.response_model}>
                        {s.response_model}
                      </span>
                    )}
                  </div>
                  <Progress value={pct} className='h-1.5' />
                  {modelSource === 'model' && s.channel_name && (
                    <div className='text-muted-foreground truncate text-[11px]' title={s.channel_name}>
                      {t('playground.settings.channel')}: {s.channel_name}
                    </div>
                  )}
                  {s.error && (
                    <p className='text-destructive line-clamp-2 text-[11px]' title={s.error}>
                      {s.error}
                    </p>
                  )}
                </div>
              );
            })}
          </div>
        )}

        {(error || result?.error) && (
          <div className='border-destructive/40 bg-destructive/10 text-destructive flex items-start gap-2 rounded-xl border px-3 py-2 text-xs'>
            <XCircle className='mt-0.5 size-4 shrink-0' />
            <span>{error || result?.error}</span>
          </div>
        )}

        {result?.mixed_channels_warning && (
          <div className='flex items-start gap-2 rounded-xl border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-300'>
            <AlertTriangle className='mt-0.5 size-4 shrink-0' />
            <span>{t('playground.fingerprint.result.mixedChannelsWarning')}</span>
          </div>
        )}

        {result?.distribution_warning && (
          <div className='flex items-start gap-2 rounded-xl border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-300'>
            <AlertTriangle className='mt-0.5 size-4 shrink-0' />
            <span>{t('playground.fingerprint.result.distributionWarning')}</span>
          </div>
        )}

        {analysis?.prediction && (
          <div className='space-y-3'>
            <div className='bg-primary/5 border-primary/20 flex items-center justify-between gap-3 rounded-xl border p-3.5'>
              <div className='min-w-0'>
                <div className='flex items-center gap-2'>
                  <span className='text-muted-foreground text-xs'>{t('playground.fingerprint.result.topMatch')}</span>
                  <Badge variant={analysis.decision === 'scored' ? 'default' : 'secondary'} className='text-[11px]'>
                    {analysis.decision === 'scored' && analysis.probability != null
                      ? t('playground.fingerprint.result.calibrated', { count: analysis.used_outputs })
                      : t('playground.fingerprint.result.partial', { count: analysis.used_outputs })}
                  </Badge>
                </div>
                <div className='mt-0.5 truncate text-base font-bold'>{analysis.prediction_name || analysis.prediction}</div>
                {analysis.family_prediction_name && (
                  <div className='text-muted-foreground text-xs'>{analysis.family_prediction_name}</div>
                )}
              </div>
              {analysis.probability != null && (
                <div className='text-primary shrink-0 font-mono text-2xl font-bold'>{formatConfidence(analysis.probability)}</div>
              )}
            </div>

            {candidates.length > 0 && (
              <div className='space-y-1.5'>
                <div className='flex items-center justify-between'>
                  <span className='text-xs font-semibold'>{t('playground.fingerprint.result.candidates')}</span>
                  {candidates.length > 5 && (
                    <Button variant='ghost' size='sm' className='h-6 px-2 text-xs' onClick={() => setShowAll((v) => !v)}>
                      {showAll ? t('playground.fingerprint.actions.showTop') : t('playground.fingerprint.actions.showAll', { count: candidates.length })}
                    </Button>
                  )}
                </div>
                <div className='max-h-56 space-y-2 overflow-y-auto pr-1'>
                  {visible.map((c, idx) => {
                    const width =
                      c.probability != null
                        ? Math.max(2, Math.round(c.probability * 100))
                        : maxScore > minScore
                          ? Math.max(4, Math.round(((c.score - minScore) / (maxScore - minScore)) * 100))
                          : 100;
                    return (
                      <div key={c.model} className='space-y-1'>
                        <div className='flex items-center justify-between gap-2 text-xs'>
                          <span className={cn('truncate', idx === 0 && 'font-semibold')}>
                            {idx + 1}. {c.display_name || c.model}
                          </span>
                          <span className='shrink-0 font-mono text-xs'>
                            {c.probability != null ? formatConfidence(c.probability) : c.score.toFixed(2)}
                          </span>
                        </div>
                        <div className='bg-muted h-1.5 overflow-hidden rounded-full'>
                          <div className={cn('h-full rounded-full', idx === 0 ? 'bg-primary' : 'bg-primary/40')} style={{ width: `${width}%` }} />
                        </div>
                      </div>
                    );
                  })}
                </div>
              </div>
            )}
          </div>
        )}

        <p className='text-muted-foreground border-t pt-2.5 text-[11px] leading-relaxed'>
          {t('playground.fingerprint.result.disclaimer')}
        </p>
      </DialogContent>
    </Dialog>
  );
}
