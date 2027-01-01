'use strict';
const assert = require('node:assert/strict');
const test = require('node:test');
const M = require('../model');
const view = { version: 1, name: 'Private', minutes: 60, columns: ['src_addr'], end_utc: null };
const sample = (records, state = records === '0' ? 'none' : 'unresolved') => ({
  totals: { records }, coverage: { state: 'complete', gaps: [], reasons: [] }, sampling: { state }
});

test('fixed and rolling ranges compare elapsed hours across both New York clock changes', () => {
  const fmt = new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit', timeZone: 'America/New_York' });
  for (const [instant, local] of [['2026-03-08T07:30:00Z', ['01:30', '03:30']], ['2026-11-01T06:30:00Z', ['01:30', '01:30']]]) {
    const fixed = M.periods({ ...view, end_utc: instant }, '2026-12-01T13:00:00Z');
    assert.deepEqual(fixed, M.periods(view, instant.replace(':00Z', ':37Z')));
    assert.deepEqual([fixed[0].from_utc, fixed[0].to_utc].map(x => fmt.format(new Date(x))), local);
    assert.equal(fixed[1].to_utc, fixed[0].from_utc);
    for (const p of fixed) assert.equal(Date.parse(p.to_utc) - Date.parse(p.from_utc), 3600000);
  }
});

test('exact changes, decreases, very large counters and zero denominators', () => {
  const changes = (a,b) => M.compare(sample(a), sample(b));
  assert.equal(changes('9007199254740994','9007199254740993').delta, 1n);
  assert.equal(changes('5','3').relative, '+66.67%');
  assert.equal(changes('2','3').relative, '−33.33%');
  assert.equal(changes('0','4').relative, '−100.00%');
  for (const now of ['0','4']) {
    assert.equal(changes(now,'0').relative, null);
    assert.equal(changes(now,'0').delta, BigInt(now));
  }
});

test('gaps, partial windows, lost detail and changes in sampling withhold deltas', () => {
  for (const coverage of [{ state: 'none' }, { state: 'partial' }, { state: 'complete', gaps: [{}] },
    { state: 'complete', gaps_truncated: true }, { state: 'complete', reasons: ['detail_loss'] }])
    assert.equal(M.compare({ ...sample('1'), coverage }, sample('2')).delta, undefined);
  for (const state of ['mixed','reported']) assert.equal(M.compare(sample('1', state), sample('2')).delta, undefined);
});

test('strict opaque fragments and versioned definitions', () => {
  const key = 'ab'.repeat(16);
  assert.equal(M.handle(M.link(key)), key);
  for (const x of ['#saved=192.0.2.1', '#saved=' + key + '&filter=test', '#saved=' + key + '#']) assert.equal(M.handle(x), null);
  assert.throws(() => M.link('192.0.2.1'));
  for (const change of [{ version: 2 }, { minutes: 1441 }, { minutes: 0 }, { columns: [] }, { columns: ['src_addr','src_addr'] }])
    assert.equal(M.compatible({ ...view, ...change }), false);
});
