'use strict';
const { test } = require('node:test'), assert = require('node:assert/strict');
const FlowDecode = require('../decode.js');
const T = Date.parse('2026-12-01T13:00:00Z'), MIN = 60000, all = (n, x) => Array(n).fill(x);
// One-minute rows from T: [accepted, missing templates, {gap, source, invalid, rejected}]. gap is minutes missing before the row.
function rows(list) {
  let t = T;
  return list.map(([accepted, missing, { gap = 0, source = 'a', invalid = 0, rejected = 1 } = {}]) => {
    t += gap * MIN;
    const start = t; t += MIN;
    return { source_id: source, start_utc: new Date(start).toISOString(), end_utc: new Date(t).toISOString(), covered_seconds: 60,
      counts: { datagrams: String(accepted + rejected), rejected: String(rejected), invalid: String(invalid), missing_template: String(missing) } };
  });
}
const judge = (list, options) => FlowDecode.judge(rows(list), options), at = minute => T + minute * MIN;

test('decode: needs a share, a sample, time and more than one burst', () => {
  assert.equal(judge(all(10, [20, 1])).sustained, true); // exactly 5%
  assert.equal(judge([...all(9, [20, 1]), [21, 1]]).sustained, false); // just below
  assert.equal(judge(all(9, [20, 2])), null); // too short
  assert.equal(judge(all(20, [2, 1])), null); // too few datagrams
  assert.equal(judge([...all(9, [10, 0]), [10, 10]]).sustained, false); // one burst
  assert.equal(judge(Array.from({ length: 10 }, (_, i) => [20, i % 2 ? 4 : 0])).sustained, true); // mixed rows, 10% together
  assert.equal(judge([...all(600, [20, 0]), ...all(10, [20, 2])]).sustained, true); // recent, not diluted by the day
  assert.equal(judge([...all(10, [20, 2]), ...all(10, [20, 0])]).sustained, false); // healthy evidence since
  assert.equal(judge(all(10, [20, 2]), { decodeShare: 0.2 }).sustained, false); // configurable
  assert.equal(judge([]), null);
});

test('decode: never joins missing time or two sources', () => {
  assert.equal(judge([...all(5, [20, 2]), [20, 2, { gap: 1 }], ...all(4, [20, 2])]), null);
  assert.equal(judge([...all(5, [20, 2]), ...all(5, [20, 2, { source: 'b' }])]), null);
  assert.equal(judge([...all(10, [20, 0]), ...all(10, [20, 2, { source: 'b' }])]).sustained, true);
});

test('decode: contradicting counts are never a share', () => {
  assert.deepEqual(judge(all(10, [10, 11])), { inconsistent: true, from: at(9), to: at(10) });
  assert.equal(judge([...all(9, [20, 0]), [5, 3, { invalid: 3 }]]).inconsistent, true);
  assert.equal(judge([...all(9, [20, 0]), [-1, 0]]).inconsistent, true);
  assert.equal(judge(all(10, [20, 20])).share, 1);
});

test('decode: silence adds nothing and keeps the time of the evidence', () => {
  const found = judge(all(10, [20, 2])), quiet = judge([...all(10, [20, 2]), ...all(20, [0, 0, { rejected: 0 }])]), refused = judge([...all(10, [20, 2]), ...all(20, [0, 0, { rejected: 5 }])]);
  assert.deepEqual(found, { share: 0.1, sustained: true, templates: true, seconds: 600, from: at(0), to: at(10), last: at(10) });
  assert.deepEqual(quiet, found); assert.deepEqual(refused, found);
  assert.equal(judge([...all(5, [20, 2]), ...all(20, [0, 0]), ...all(4, [20, 2])]), null); // idle minutes don't make up the time
  assert.equal(judge([...all(5, [20, 2]), ...all(20, [0, 0]), ...all(5, [20, 2])]).seconds, 600);
  assert.equal(judge([...all(10, [20, 2]), ...all(3, [20, 0])]).last, at(10));
});

test('decode: exact with counters beyond a number', () => {
  const big = rows(all(10, [20, 1]));
  for (const r of big) Object.assign(r.counts, { datagrams: '18014398509481984', rejected: '0', invalid: '0', missing_template: '18014398509481984' });
  assert.equal(FlowDecode.judge(big).share, 1);
  big[9].counts.missing_template = '18014398509481985';
  assert.equal(FlowDecode.judge(big).inconsistent, true);
});

test('the history judges every row as if it were the newest, in one pass', () => {
  // The rule written out the slow way: backwards from the newest row, until there is enough evidence.
  function slow(list) {
    let accepted = 0, bad = 0, missing = 0, seconds = 0, n = 0, affected = 0, to = null, last = null;
    for (let i = list.length - 1; i >= 0; i--) {
      const r = list[i], next = list[i + 1], from = Date.parse(r.start_utc), end = Date.parse(r.end_utc), [d, rejected, invalid, templates] = ['datagrams', 'rejected', 'invalid', 'missing_template'].map(k => Number(r.counts[k]));
      if (next && (next.source_id !== r.source_id || Date.parse(next.start_utc) - end >= 1000)) return null;
      if (d < rejected || invalid + templates > d - rejected) return { inconsistent: true, from, to: end };
      if (d === rejected) continue;
      to ??= end; accepted += d - rejected; bad += invalid + templates; missing += templates; seconds += r.covered_seconds; n++;
      if (invalid + templates) { affected++; last ??= end; }
      if (accepted >= 100 && seconds >= 600 && n >= 3) return { share: bad / accepted, sustained: bad / accepted >= .05 && affected >= 3, templates: missing * 2 >= bad, seconds, from, to, last };
    }
    return null;
  }
  const good = all(12, [20, 0]), bad = all(12, [20, 4]), none = all(15, [0, 0]), few = all(15, [1, 0]);
  const cases = {
    gaps: [...bad, [20, 0, { gap: 3 }], ...good, [20, 4, { gap: 1 }], ...bad], sources: [...bad, ...all(12, [20, 0, { source: 'b' }]), ...bad],
    'low counts': [...bad, ...few, ...few, ...good], silence: [...bad, ...none, ...good, ...none, ...bad], refused: [...bad, ...all(5, [0, 0, { rejected: 9 }]), ...good],
    inconsistent: [...bad, [5, 9], ...good, [-1, 0], ...bad, [5, 9], [20, 0, { gap: 1 }], ...good], invalid: [...good, ...all(12, [20, 1, { invalid: 2 }]), ...good]
  };
  for (const [name, list] of Object.entries(cases)) {
    const made = rows(list), history = FlowDecode.history(made);
    assert.equal(history.length, made.length);
    made.forEach((_, i) => assert.deepEqual(history[i], slow(made.slice(0, i + 1)), name + ', row ' + i));
    assert.deepEqual(FlowDecode.judge(made), history.at(-1));
  }
  assert.deepEqual(FlowDecode.history([]), []);
});

test('parts of a second leave no remainder behind', () => {
  const made = Array.from({ length: 9000 }, (_, i) => ({ source_id: 'a', start_utc: new Date(T + i * 1100).toISOString(), end_utc: new Date(T + i * 1100 + 1100).toISOString(), covered_seconds: 1.1,
    counts: { datagrams: '1', rejected: '0', invalid: '0', missing_template: '0' } })), history = FlowDecode.history(made);
  assert.equal(history[544], null); assert.equal(history[545].seconds, 600.6); assert.equal(history.at(-1).seconds, 600.6);
});
