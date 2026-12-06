import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';
import { serializeScheduledDisable, toScheduledDisableFormValue } from './auto-disable.ts';

const dataDir = import.meta.dirname;
const srcRoot = join(dataDir, '..', '..', '..');

function read(relativePath) {
  return readFileSync(join(srcRoot, relativePath), 'utf8');
}

test('toScheduledDisableFormValue defaults empty schedules and maps API values', () => {
  assert.deepEqual(toScheduledDisableFormValue(null), {
    disableCron: '',
    disableTimezone: 'UTC',
    reenableMode: 'none',
    reenableCron: '',
    reenableTimezone: 'UTC',
  });
  assert.deepEqual(toScheduledDisableFormValue({ disableCron: '0 22 * * *' }), {
    disableCron: '0 22 * * *',
    disableTimezone: 'UTC',
    reenableMode: 'none',
    reenableCron: '',
    reenableTimezone: 'UTC',
  });
  assert.deepEqual(
    toScheduledDisableFormValue({
      disableCron: '0 22 * * *',
      disableTimezone: 'Asia/Shanghai',
      reenableMode: 'cron',
      reenableCron: '0 2 * * *',
      reenableTimezone: '',
    }),
    {
      disableCron: '0 22 * * *',
      disableTimezone: 'Asia/Shanghai',
      reenableMode: 'cron',
      reenableCron: '0 2 * * *',
      reenableTimezone: 'UTC',
    }
  );
  // Opposite mode ignores the stored cron fields.
  assert.deepEqual(
    toScheduledDisableFormValue({
      disableCron: '0 22 * * *',
      reenableMode: 'opposite',
      reenableCron: '0 2 * * *',
      reenableTimezone: 'Asia/Shanghai',
    }),
    {
      disableCron: '0 22 * * *',
      disableTimezone: 'UTC',
      reenableMode: 'opposite',
      reenableCron: '',
      reenableTimezone: 'UTC',
    }
  );
});

test('serializeScheduledDisable drops blank scheduled disables and trims the rest', () => {
  assert.equal(
    serializeScheduledDisable({
      disableCron: '   ',
      disableTimezone: 'UTC',
      reenableMode: 'none',
      reenableCron: '',
      reenableTimezone: 'UTC',
    }),
    null
  );

  assert.deepEqual(
    serializeScheduledDisable({
      disableCron: ' 0 */6 * * * ',
      disableTimezone: '  Asia/Tokyo ',
      reenableMode: 'none',
      reenableCron: ' ',
      reenableTimezone: '',
    }),
    {
      disableCron: '0 */6 * * *',
      disableTimezone: 'Asia/Tokyo',
      reenableMode: null,
      reenableCron: null,
      reenableTimezone: null,
    }
  );

  assert.deepEqual(
    serializeScheduledDisable({
      disableCron: '0 22 * * *',
      disableTimezone: 'UTC',
      reenableMode: 'cron',
      reenableCron: ' 0 6 * * * ',
      reenableTimezone: 'Europe/Amsterdam',
    }),
    {
      disableCron: '0 22 * * *',
      disableTimezone: 'UTC',
      reenableMode: 'cron',
      reenableCron: '0 6 * * *',
      reenableTimezone: 'Europe/Amsterdam',
    }
  );

  assert.deepEqual(
    serializeScheduledDisable({
      disableCron: '0 1-3,6-9 * * 1-5',
      disableTimezone: 'UTC',
      reenableMode: 'opposite',
      reenableCron: '',
      reenableTimezone: 'UTC',
    }),
    {
      disableCron: '0 1-3,6-9 * * 1-5',
      disableTimezone: 'UTC',
      reenableMode: 'opposite',
      reenableCron: null,
      reenableTimezone: null,
    }
  );
});

test('channelPoliciesSchema exposes scheduledDisable and every channel query selects it', () => {
  const schemaSource = read('features/channels/data/schema.ts');
  const policiesBlock = schemaSource.match(/channelPoliciesSchema = z\.object\(\{[\s\S]*?\}\);/)?.[0] ?? '';
  assert.match(policiesBlock, /scheduledDisable:/);

  const channelsSource = read('features/channels/data/channels.ts');
  const ruleFieldCount = (channelsSource.match(/apiKeyAutoDisableRules \{/g) ?? []).length;
  const scheduledFieldCount = (channelsSource.match(/scheduledDisable \{/g) ?? []).length;
  assert.equal(scheduledFieldCount, ruleFieldCount, 'every policies block must select scheduledDisable');
  assert.ok(ruleFieldCount > 0);
});

test('scheduled-disable i18n keys exist in both locales', () => {
  const enChannels = JSON.parse(read('locales/en/channels.json'));
  const zhChannels = JSON.parse(read('locales/zh-CN/channels.json'));
  for (const key of [
    'channels.dialogs.availability.scheduled.title',
    'channels.dialogs.availability.scheduled.disableCron.label',
    'channels.dialogs.availability.scheduled.disableCron.placeholder',
    'channels.dialogs.availability.scheduled.disableCron.hint',
    'channels.dialogs.availability.scheduled.reenable.label',
    'channels.dialogs.availability.scheduled.reenable.placeholder',
    'channels.dialogs.availability.scheduled.reenableNone',
    'channels.dialogs.availability.scheduled.reenableOpposite',
    'channels.dialogs.availability.scheduled.reenableOppositeHint',
    'channels.dialogs.availability.scheduled.reenable.hint',
  ]) {
    assert.ok(enChannels[key], `${key} missing in en`);
    assert.ok(zhChannels[key], `${key} missing in zh-CN`);
  }
});
