import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';
import { isPublicStatusPath, shouldRedirectUnauthorizedToSignIn } from '../../../lib/auth-redirect.ts';
import { decodeJwtClaims } from '../../../lib/jwt.ts';
import {
  MAX_MODEL_ALIASES,
  MAX_MODEL_ALIAS_LENGTH,
  buildModelSettings,
  normalizeModelAliases,
  sanitizeModelAliasesInput,
} from '../../models/data/settings.ts';
import {
  hasActiveLocalSessionToken,
  hasLocalWriteChannelsScope,
  resolveConsoleLandingPath,
} from './session.ts';
import {
  PUBLIC_STATUS_RANGES,
  autoConfigsEqual,
  classifyProbePoint,
  compareDefaultPublicModelOrder,
  cyclePublicStatusSort,
  filterVisibleDraftModels,
  formatProbeBucketRange,
  graphQLEnumToPublicStatusRange,
  hideAutoModelInDraft,
  publicStatusRangeToGraphQLEnum,
  reorderVisibleDraftModels,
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

test('buildModelSettings preserves publicAvailabilityEnabled, aliases, and normalizes routing policies', () => {
  const existing = {
    disableDeveloperSettingsInheritance: true,
    associations: [{ type: 'model', priority: 0, disabled: false, modelId: { modelId: 'gpt-5' } }],
    loadBalancerStrategy: 'system_default',
    traceStickyMode: 'system_default',
    publicAvailabilityEnabled: true,
    aliases: ['gpt-5-latest', 'gpt-5-alias'],
  };

  // Patching unrelated settings preserves publicAvailabilityEnabled and aliases.
  const preserved = buildModelSettings(existing, { loadBalancerStrategy: 'failover' });
  assert.equal(preserved.publicAvailabilityEnabled, true);
  assert.deepEqual(preserved.aliases, ['gpt-5-latest', 'gpt-5-alias']);
  assert.equal(preserved.loadBalancerStrategy, 'failover');
  assert.equal(preserved.traceStickyMode, 'default');
  assert.equal(preserved.disableDeveloperSettingsInheritance, true);

  // Explicit false and empty aliases override preserved values.
  const disabled = buildModelSettings(existing, { publicAvailabilityEnabled: false, aliases: [] });
  assert.equal(disabled.publicAvailabilityEnabled, false);
  assert.deepEqual(disabled.aliases, []);

  // normalizeModelAliases trims, deduplicates, removes primary modelID, and enforces length/count caps.
  assert.deepEqual(
    normalizeModelAliases([' deepseek-v4.1-flash ', 'deepseek-flash', '', 'deepseek-v4.1-flash'], 'deepseek-flash'),
    ['deepseek-v4.1-flash']
  );
  const tooLong = 'a'.repeat(MAX_MODEL_ALIAS_LENGTH + 1);
  const maxLen = 'b'.repeat(MAX_MODEL_ALIAS_LENGTH);
  assert.deepEqual(normalizeModelAliases([tooLong, maxLen], 'primary'), [maxLen]);
  const manyAliases = Array.from({ length: MAX_MODEL_ALIASES + 5 }, (_, i) => `alias-${i}`);
  assert.equal(normalizeModelAliases(manyAliases, 'primary').length, MAX_MODEL_ALIASES);

  // Empty defaults remain valid.
  const defaults = buildModelSettings();
  assert.deepEqual(defaults, {
    disableDeveloperSettingsInheritance: false,
    associations: [],
    loadBalancerStrategy: 'default',
    traceStickyMode: 'default',
    publicAvailabilityEnabled: false,
    aliases: [],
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

test('publicStatusRangeToGraphQLEnum and graphQLEnumToPublicStatusRange round-trip every range', () => {
  const enums = PUBLIC_STATUS_RANGES.map((r) => publicStatusRangeToGraphQLEnum(r));
  assert.deepEqual(enums, ['ONE_HOUR', 'SIX_HOURS', 'TWELVE_HOURS', 'TWENTY_FOUR_HOURS', 'THREE_DAYS']);
  assert.deepEqual(
    enums.map((e) => graphQLEnumToPublicStatusRange(e)),
    [...PUBLIC_STATUS_RANGES]
  );
  assert.equal(graphQLEnumToPublicStatusRange('UNKNOWN'), '6h');
});

test('autoConfigsEqual compares auto discovery settings accurately', () => {
  const base = {
    enabled: true,
    maxModels: 10,
    minRequests: 5,
    excludedModels: ['m-a'],
    aliasRedirects: [{ from: 'sonnet-4.6', to: 'claude-sonnet-4-6' }],
  };
  assert.equal(autoConfigsEqual(base, { ...base, excludedModels: ['m-a'], aliasRedirects: [{ from: 'sonnet-4.6', to: 'claude-sonnet-4-6' }] }), true);
  assert.equal(autoConfigsEqual(base, { ...base, enabled: false }), false);
  assert.equal(autoConfigsEqual(base, { ...base, maxModels: 12 }), false);
  assert.equal(autoConfigsEqual(base, { ...base, excludedModels: [] }), false);
  assert.equal(autoConfigsEqual(base, { ...base, aliasRedirects: [{ from: 'sonnet-4.6', to: 'other' }] }), false);
});

test('compareDefaultPublicModelOrder sorts cards before auto models and matches backend order', () => {
  const mixed = [
    { modelId: 'gpt-5.6-sol', name: 'GPT-5.6 Sol', developer: 'openai', icon: 'OpenAI', type: 'chat', source: 'auto', points: [] },
    { modelId: 'claude-99-nova', name: 'claude-99-nova', developer: 'anthropic', icon: 'Claude', type: 'chat', source: 'auto', points: [] },
    { modelId: 'gpt-card', name: 'GPT Card', developer: 'openai', icon: 'OpenAI', type: 'chat', source: 'card', points: [] },
    { modelId: 'claude-card', name: 'Claude Card', developer: 'anthropic', icon: 'Claude', type: 'chat', source: 'card', points: [] },
  ];

  assert.deepEqual(
    [...mixed].sort(compareDefaultPublicModelOrder).map((m) => m.modelId),
    ['claude-card', 'gpt-card', 'claude-99-nova', 'gpt-5.6-sol']
  );
});

test('filterVisibleDraftModels and reorderVisibleDraftModels support non-destructive hide/merge and undo', () => {
  const items = [
    { modelId: 'card-1', name: 'Card 1', developer: 'anthropic', icon: 'Claude', type: 'chat', source: 'card', points: [] },
    { modelId: 'auto-a', name: 'Auto A', developer: 'openai', icon: 'OpenAI', type: 'chat', source: 'auto', points: [] },
    { modelId: 'auto-b', name: 'Auto B', developer: 'openai', icon: 'OpenAI', type: 'chat', source: 'auto', points: [] },
    { modelId: 'auto-c', name: 'Auto C', developer: 'google', icon: 'Gemini', type: 'chat', source: 'auto', points: [] },
  ];

  // Hide auto-b and merge auto-a -> card-1 without deleting from source items.
  const autoDraft = {
    excludedModels: ['auto-b'],
    aliasRedirects: [{ from: 'auto-a', to: 'card-1' }],
  };
  const visible = filterVisibleDraftModels(items, autoDraft);
  assert.deepEqual(
    visible.map((m) => m.modelId),
    ['card-1', 'auto-c']
  );

  // Reorder visible models (auto-c before card-1) while keeping hidden slots intact.
  const reordered = reorderVisibleDraftModels(items, ['auto-c', 'card-1']);
  assert.deepEqual(
    reordered.map((m) => m.modelId),
    ['auto-c', 'auto-a', 'auto-b', 'card-1']
  );

  // Undoing hide/merge immediately restores auto-a and auto-b in place without losing them.
  const afterUndo = filterVisibleDraftModels(reordered, { excludedModels: [], aliasRedirects: [] });
  assert.deepEqual(
    afterUndo.map((m) => m.modelId),
    ['auto-c', 'auto-a', 'auto-b', 'card-1']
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

test('hideAutoModelInDraft prunes dangling redirects targeting the hidden model', () => {
  const initial = {
    enabled: true,
    maxModels: 10,
    minRequests: 5,
    excludedModels: [],
    aliasRedirects: [
      { from: 'auto-a', to: 'auto-b' },
      { from: 'auto-c', to: 'card-1' },
    ],
  };

  const next = hideAutoModelInDraft(initial, 'auto-b');
  assert.deepEqual(next.excludedModels, ['auto-b']);
  assert.deepEqual(next.aliasRedirects, [{ from: 'auto-c', to: 'card-1' }]);
});

test('sanitizeModelAliasesInput preserves oversized entries for Zod validation while trimming and deduping', () => {
  const tooLong = 'x'.repeat(MAX_MODEL_ALIAS_LENGTH + 10);
  const many = Array.from({ length: MAX_MODEL_ALIASES + 3 }, (_, i) => `alias-${i}`);

  assert.deepEqual(sanitizeModelAliasesInput([' primary ', ` ${tooLong} `, tooLong, ''], 'primary'), [tooLong]);
  assert.equal(sanitizeModelAliasesInput(many, 'primary').length, MAX_MODEL_ALIASES + 3);
});

test('decodeJwtClaims decodes non-ASCII UTF-8 JWT claims without mojibake', () => {
  const token = makeFakeJwt({ name: '幽浮喵工程师', exp: 2000000000 });
  const claims = decodeJwtClaims(token);
  assert.ok(claims);
  assert.equal(claims.name, '幽浮喵工程师');
  assert.equal(claims.exp, 2000000000);
});
