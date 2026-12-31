'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const S = require('../source.js');
const cases = require('../../../contracts/summary-v1/cases.json');

for (const c of cases) test(c.name, () => {
  assert.equal(Boolean(S.read(c.line).latest), c.valid);
});

test('failed replacements return no partial results or raw input', () => {
  for (const bad of ['', '   ', cases[0].line + '\r\nTEST-ONLY']) {
    const result = S.read(bad);
    assert.ok(result.error);
    assert.equal(result.latest, undefined);
    assert.doesNotMatch(result.error, /TEST-ONLY/);
  }
});

test('newest window wins irrespective of order and additional keys are discarded', () => {
  const row = JSON.parse(cases[0].line);
  const data = S.read(JSON.stringify({ ...row, extra: 'TEST-ONLY', end_utc: '2026-12-31T23:59:00Z' }) +
    '\n' + JSON.stringify({ ...row, end_utc: '2026-12-01T00:00:00Z' }));
  assert.equal(data.latest.end, Date.parse('2026-12-31T23:59:00Z'));
  assert.equal(data.latest.extra, undefined);
  assert.equal(data.count, 2);
});

test('synthetic status and staleness boundaries', () => {
  const now = Date.UTC(2026, 11, 1);
  for (const name of ['empty', 'idle', 'pending', 'blocked', 'healthy', 'stale']) {
    assert.equal(S.status(S.fixture(name, now), now), name);
  }
  const data = S.fixture('healthy', now);
  assert.equal(S.status(data, now + 180000), 'healthy');
  assert.equal(S.status(data, now + 180001), 'stale');
  assert.equal(S.status(data, now - 61000), 'future');
  data.latest.rejected = 1n;
  assert.equal(S.status(data, now), 'partial');
  data.latest.rejected = 900n;
  assert.equal(S.status(data, now), 'conflict');
});
