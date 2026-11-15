import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
import test from 'node:test';

const require = createRequire(import.meta.url);
const dependencyOf = (entry, name) => createRequire(entry).resolve(name);

test('dialog and menu transitions share the same installed dismissable-layer instance', () => {
  const dialog = require.resolve('@radix-ui/react-dialog');
  const dropdown = require.resolve('@radix-ui/react-dropdown-menu');
  const menu = dependencyOf(dropdown, '@radix-ui/react-menu');
  const layer = dependencyOf(dialog, '@radix-ui/react-dismissable-layer');
  assert.equal(dependencyOf(menu, '@radix-ui/react-dismissable-layer'), layer);
  for (const name of ['@radix-ui/react-popover', '@radix-ui/react-tooltip', '@radix-ui/react-select']) {
    assert.equal(dependencyOf(require.resolve(name), '@radix-ui/react-dismissable-layer'), layer, name);
  }
});
