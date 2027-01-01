'use strict';
const test = require('node:test'),
  assert = require('node:assert/strict');
const { example } = require('./fixture');
const { generate } = require('./generate');
test('only version metadata and aggregates leave the index, references expire', () => {
  const a = example(),
    b = example(),
    ref = a.summary.cells[0].ref;
  const text = JSON.stringify(a.summary);
  assert.doesNotMatch(text, /sample-1\b|addr|cidr|license|10\.0\.0|abcd|lookup/);
  assert.equal(a.resolve([ref]).length, a.summary.cells[0].records);
  assert.throws(() => b.resolve([ref]));
  a.clear();
  assert.throws(() => a.resolve([ref]));
});
test('generated offline sample matches the domain snapshot', () => {
  const path = require.resolve('../../dashboard/features/geography/tests/sample.js');
  assert.equal(require('node:fs').readFileSync(path, 'utf8').replaceAll('\r\n', '\n'), generate());
});
test('coverage remains available without any fresh provider', () => {
  for (const mode of ['absent', 'stale']) {
    const { summary } = example(mode);
    assert.ok(summary.cells.every((c) => !c.country && !c.asn));
    assert.equal(summary.metadata.asn.state, mode);
    assert.deepEqual(
      new Set(summary.cells.map((c) => c.type)),
      new Set(['private', 'reserved', 'unknown', 'unmapped'])
    );
  }
});
