import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';
import { isPublicStatusPath, shouldRedirectUnauthorizedToSignIn } from '../../../lib/auth-redirect.ts';
import { buildModelSettings } from '../../models/data/settings.ts';
import {
  hasActiveLocalSessionToken,
  hasLocalWriteChannelsScope,
  resolveConsoleLandingPath,
} from './session.ts';
import {
  PUBLIC_STATUS_RANGES,
  classifyProbePoint,
  compareDefaultPublicModelOrder,
  cyclePublicStatusSort,
  formatProbeBucketRange,
  publicStatusRangeToGraphQLEnum,
  sortPublicModelEntries,
  summarizeModelAvailability,
} from './summary.ts';

function encodeJwtSegment(obj) {
  return Buffer.from(JSON.stringify(obj), 'utf8').toString('base64url');
}

function makeFakeJwt(payload) {
  return `${encodeJwtSegment({ alg: 'HS256', typ: 'JWT' })}.${encodeJwtSegment(payload)}.sig`;
}

test('classifyProbePoint matches channel health thresholds', () => {
  assert.equal(classifyProbePoint({ timestamp: 1, totalRequestCount: 0, successRequestCount: 0 }), 'idle');
  assert.equal(classifyProbePoint({ timestamp: 1, totalRequestCount: 10, successRequestCount: 9 }), 'healthy');
  assert.equal(classifyProbePoint({ timestamp: 1, totalRequestCount: 10, successRequestCount: 5 }), 'warning');
  assert.equal(classifyProbePoint({ timestamp: 1, totalRequestCount: 10, successRequestCount: 4 }), 'error');
});

test('summarizeModelAvailability aggregates request counts and weighted TTFT/TPS', () => {
  const summary = summarizeModelAvailability([
    { timestamp: 100, totalRequestCount: 0, successRequestCount: 0 },
    { timestamp: 200, totalRequestCount: 10, successRequestCount: 10, avgTimeToFirstTokenMs: 400, avgTokensPerSecond: 60 },
    { timestamp: 300, totalRequestCount: 30, successRequestCount: 20, avgTimeToFirstTokenMs: 700, avgTokensPerSecond: 90 },
  ]);

  assert.equal(summary.totalRequests, 40);
  assert.equal(summary.successRequests, 30);
  assert.equal(summary.availabilityRate, 0.75);
  assert.equal(summary.status, 'degraded');
  assert.equal(summary.avgTimeToFirstTokenMs, 600);
  assert.equal(summary.avgTokensPerSecond, 80);
});

test('local session helpers validate JWT expiry, system scopes, and console landing path', () => {
  const nowMs = Date.UTC(2026, 11, 25, 12, 0, 0);
  const nowSec = Math.floor(nowMs / 1000);

  assert.equal(hasActiveLocalSessionToken('', nowMs), false);
  assert.equal(hasActiveLocalSessionToken('   ', nowMs), false);
  assert.equal(hasActiveLocalSessionToken('not-a-jwt', nowMs), false);
  assert.equal(hasActiveLocalSessionToken('a.!!!.c', nowMs), false);
  assert.equal(hasActiveLocalSessionToken(makeFakeJwt({ user_id: 1 }), nowMs), false);
  assert.equal(hasActiveLocalSessionToken(makeFakeJwt({ user_id: 1, exp: nowSec - 1 }), nowMs), false);
  assert.equal(hasActiveLocalSessionToken(makeFakeJwt({ user_id: 1, exp: nowSec }), nowMs), false);
  assert.equal(hasActiveLocalSessionToken(makeFakeJwt({ user_id: 1, exp: nowSec + 60 }), nowMs), true);

  assert.equal(hasLocalWriteChannelsScope(null), false);
  assert.equal(hasLocalWriteChannelsScope({ isOwner: false, scopes: ['read_channels'] }), false);
  assert.equal(hasLocalWriteChannelsScope({ isOwner: false, scopes: ['write_channels'] }), true);
  assert.equal(hasLocalWriteChannelsScope({ isOwner: false, scopes: ['*'] }), true);
  assert.equal(hasLocalWriteChannelsScope({ isOwner: true, scopes: [] }), true);

  const mockPicker = (preferred, hidden) => (hidden.includes(preferred) ? '/fallback' : preferred);
  assert.equal(resolveConsoleLandingPath({ isOwner: true, scopes: [] }, [], mockPicker), '/');
  assert.equal(resolveConsoleLandingPath({ isOwner: true, scopes: [] }, ['/'], mockPicker), '/fallback');
  assert.equal(resolveConsoleLandingPath({ isOwner: false, scopes: ['read_dashboard'] }, [], mockPicker), '/');
  assert.equal(
    resolveConsoleLandingPath({ isOwner: false, scopes: ['write_channels'], projects: [] }, [], mockPicker),
    '/models'
  );
  assert.equal(
    resolveConsoleLandingPath(
      { isOwner: false, scopes: ['write_channels'], projects: [{ projectID: '1' }] },
      [],
      mockPicker
    ),
    '/project/playground'
  );
});

test('buildModelSettings preserves publicAvailabilityEnabled and normalizes routing policies', () => {
  const existing = {
    disableDeveloperSettingsInheritance: true,
    associations: [{ type: 'model', priority: 0, disabled: false, modelId: { modelId: 'gpt-5' } }],
    loadBalancerStrategy: 'system_default',
    traceStickyMode: 'system_default',
    publicAvailabilityEnabled: true,
  };

  // Patching unrelated settings preserves publicAvailabilityEnabled: true.
  const preserved = buildModelSettings(existing, { loadBalancerStrategy: 'failover' });
  assert.equal(preserved.publicAvailabilityEnabled, true);
  assert.equal(preserved.loadBalancerStrategy, 'failover');
  assert.equal(preserved.traceStickyMode, 'default');
  assert.equal(preserved.disableDeveloperSettingsInheritance, true);

  // Explicit false overrides preserved value.
  const disabled = buildModelSettings(existing, { publicAvailabilityEnabled: false });
  assert.equal(disabled.publicAvailabilityEnabled, false);

  // Empty defaults remain valid.
  const defaults = buildModelSettings();
  assert.deepEqual(defaults, {
    disableDeveloperSettingsInheritance: false,
    associations: [],
    loadBalancerStrategy: 'default',
    traceStickyMode: 'default',
    publicAvailabilityEnabled: false,
  });
});

test('cyclePublicStatusSort and sortPublicModelEntries handle 3-state cycling and keep empty metrics at bottom', () => {
  let state = cyclePublicStatusSort(null, 'availability');
  assert.deepEqual(state, { field: 'availability', direction: 'desc' });
  state = cyclePublicStatusSort(state, 'availability');
  assert.deepEqual(state, { field: 'availability', direction: 'asc' });
  state = cyclePublicStatusSort(state, 'availability');
  assert.equal(state, null);

  state = cyclePublicStatusSort(null, 'ttft');
  assert.deepEqual(state, { field: 'ttft', direction: 'asc' });
  state = cyclePublicStatusSort(state, 'ttft');
  assert.deepEqual(state, { field: 'ttft', direction: 'desc' });
  state = cyclePublicStatusSort(state, 'ttft');
  assert.equal(state, null);

  const entries = [
    {
      item: { modelId: 'idle-model', name: 'Alpha', developer: 'openai', icon: 'OpenAI', type: 'chat', points: [] },
      summary: summarizeModelAvailability([]),
    },
    {
      item: { modelId: 'slow-model', name: 'Gamma', developer: 'google', icon: 'Google', type: 'chat', points: [] },
      summary: summarizeModelAvailability([
        { timestamp: 1, totalRequestCount: 10, successRequestCount: 6, avgTimeToFirstTokenMs: 900, avgTokensPerSecond: 30 },
      ]),
    },
    {
      item: { modelId: 'fast-model', name: 'Beta', developer: 'anthropic', icon: 'Anthropic', type: 'chat', points: [] },
      summary: summarizeModelAvailability([
        { timestamp: 1, totalRequestCount: 20, successRequestCount: 20, avgTimeToFirstTokenMs: 250, avgTokensPerSecond: 85 },
      ]),
    },
  ];

  assert.deepEqual(
    sortPublicModelEntries(entries, null).map((e) => e.item.modelId),
    ['idle-model', 'slow-model', 'fast-model']
  );

  assert.deepEqual(
    sortPublicModelEntries(entries, { field: 'availability', direction: 'desc' }).map((e) => e.item.modelId),
    ['fast-model', 'slow-model', 'idle-model']
  );
  assert.deepEqual(
    sortPublicModelEntries(entries, { field: 'availability', direction: 'asc' }).map((e) => e.item.modelId),
    ['slow-model', 'fast-model', 'idle-model']
  );

  assert.deepEqual(
    sortPublicModelEntries(entries, { field: 'ttft', direction: 'asc' }).map((e) => e.item.modelId),
    ['fast-model', 'slow-model', 'idle-model']
  );

  const defaultSorted = [...entries.map((e) => e.item)].sort(compareDefaultPublicModelOrder);
  assert.deepEqual(
    defaultSorted.map((m) => m.modelId),
    ['fast-model', 'slow-model', 'idle-model']
  );
});

test('publicStatusRangeToGraphQLEnum maps every supported display range', () => {
  assert.deepEqual(
    PUBLIC_STATUS_RANGES.map((r) => publicStatusRangeToGraphQLEnum(r)),
    ['ONE_HOUR', 'SIX_HOURS', 'TWELVE_HOURS', 'TWENTY_FOUR_HOURS', 'THREE_DAYS']
  );
});

test('formatProbeBucketRange formats same-day and cross-day bucket spans accurately', () => {
  const sameDayEnd = Math.floor(new Date(2026, 11, 25, 15, 0, 0).getTime() / 1000);
  assert.equal(formatProbeBucketRange(sameDayEnd, 15), '12-25 14:45–15:00');
  assert.equal(formatProbeBucketRange(sameDayEnd, 0), '12-25 15:00');

  const crossDayEnd = Math.floor(new Date(2026, 11, 25, 1, 30, 0).getTime() / 1000);
  assert.equal(formatProbeBucketRange(crossDayEnd, 180), '12-24 22:30–12-25 01:30');
});

test('public status paths never trigger unauthorized redirect even with a stale token', () => {
  assert.equal(isPublicStatusPath('/status'), true);
  assert.equal(isPublicStatusPath('/status/details'), true);
  assert.equal(isPublicStatusPath('/status-other'), false);
  assert.equal(shouldRedirectUnauthorizedToSignIn('stale-jwt-token', '/status'), false);
  assert.equal(shouldRedirectUnauthorizedToSignIn('stale-jwt-token', '/status/details'), false);
  assert.equal(shouldRedirectUnauthorizedToSignIn('stale-jwt-token', '/models'), true);
});

test('public status and models i18n locale keys remain symmetric across en and zh-CN', () => {
  const srcRoot = join(import.meta.dirname, '..', '..', '..');

  const enStatus = JSON.parse(readFileSync(join(srcRoot, 'locales', 'en', 'publicStatus.json'), 'utf8'));
  const zhStatus = JSON.parse(readFileSync(join(srcRoot, 'locales', 'zh-CN', 'publicStatus.json'), 'utf8'));
  assert.deepEqual(Object.keys(enStatus).sort(), Object.keys(zhStatus).sort());

  const enModels = JSON.parse(readFileSync(join(srcRoot, 'locales', 'en', 'models.json'), 'utf8'));
  const zhModels = JSON.parse(readFileSync(join(srcRoot, 'locales', 'zh-CN', 'models.json'), 'utf8'));
  assert.deepEqual(Object.keys(enModels).sort(), Object.keys(zhModels).sort());
});
