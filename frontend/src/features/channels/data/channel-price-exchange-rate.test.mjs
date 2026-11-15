import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import ts from 'typescript';

const source = readFileSync(new URL('../components/channels-model-price-dialog.tsx', import.meta.url), 'utf8');
const ast = ts.createSourceFile('prices.tsx', source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
const names = ['buildItemsFromProviderModel', 'mergeItemsWithProviderCost'];
const functions = ast.statements.filter((node) => ts.isFunctionDeclaration(node) && names.includes(node.name?.text));
const compiled = ts.transpileModule(functions.map((node) => node.getText(ast)).join('\n'), {
  compilerOptions: { target: ts.ScriptTarget.ES2023, module: ts.ModuleKind.None },
}).outputText;
const helpers = new Function(`${compiled}\nreturn { ${names.join(', ')} };`)();
const model = { cost: { input: 1, output: 2, cache_read: 0.25, cache_write: 0.5 } };

function findVariable(name) {
  let result;
  function visit(node) {
    if (ts.isVariableDeclaration(node) && node.name.getText(ast) === name) result = node;
    ts.forEachChild(node, visit);
  }
  visit(ast);
  assert.ok(result, `${name} must exist`);
  return result;
}

test('catalog prices apply both multiplier and exchange rate to every token price', () => {
  const items = helpers.buildItemsFromProviderModel(model, 0.5, 7.2);
  assert.deepEqual(items.map((item) => item.pricing.usagePerUnit), ['3.6000', '7.2000', '0.9000', '1.8000']);
});

test('exact matches convert catalog prices while keeping unrelated item codes', () => {
  const custom = { itemCode: 'custom', pricing: { mode: 'flat_fee', flatFee: '9' } };
  const items = helpers.mergeItemsWithProviderCost([
    { itemCode: 'prompt_tokens', pricing: { mode: 'flat_fee', flatFee: '10' } }, custom,
  ], model, 0.5, 7.2);
  assert.equal(items.find((item) => item.itemCode === 'prompt_tokens').pricing.usagePerUnit, '3.6000');
  assert.equal(items.find((item) => item.itemCode === 'prompt_tokens').pricing.flatFee, '');
  assert.equal(items.find((item) => item.itemCode === 'custom'), custom);
});

test('borrowed and manual prices convert the source and clear the old schedule', () => {
  const declaration = findVariable('applyCatalogPriceToIndex').getText(ast);
  const js = ts.transpileModule(`const ${declaration};`, { compilerOptions: { target: ts.ScriptTarget.ES2023 } }).outputText;
  const writes = new Map();
  const apply = new Function('useCallback', 'getValues', 'setValue', ...names, 'multiplier', 'exchangeRate', `${js}\nreturn applyCatalogPriceToIndex;`)(
    (fn) => fn,
    () => [{ itemCode: 'custom', pricing: { mode: 'flat_fee', flatFee: '9' } }],
    (path, value) => writes.set(path, value),
    helpers.buildItemsFromProviderModel, helpers.mergeItemsWithProviderCost, 0.5, 7.2,
  );
  apply(0, model, { replace: true });
  assert.equal(writes.get('prices.0.price.items').length, 4);
  assert.equal(writes.get('prices.0.price.items')[0].pricing.usagePerUnit, '3.6000');
  assert.equal(writes.get('prices.0.price.schedule'), null);
  writes.clear();
  apply(0, model);
  assert.equal(writes.has('prices.0.price.schedule'), false);
});

test('all append and update paths pass the configured exchange rate', () => {
  const calls = [];
  function visit(node) {
    if (ts.isCallExpression(node) && names.includes(node.expression.getText(ast))) calls.push(node);
    ts.forEachChild(node, visit);
  }
  visit(ast);
  assert.equal(calls.length, 5, 'include the shared update helpers and each append path');
  for (const call of calls) {
    assert.equal(call.arguments.at(-1)?.getText(ast), 'exchangeRate', call.getText(ast));
  }
  for (const name of ['applyCatalogPriceToIndex', 'applyProviderModelById', 'bulkMatchAndFill', 'applyManualPriceSource']) {
    const call = findVariable(name).initializer;
    assert.ok(ts.isCallExpression(call));
    assert.match(call.arguments[1].getText(ast), /\bexchangeRate\b/, `${name} must refresh its closure when the exchange rate changes`);
  }
});
