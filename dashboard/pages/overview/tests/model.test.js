'use strict';
const { test } = require('node:test'), assert = require('node:assert/strict');
// The shared files have no browser suite of their own.
require('../../../read-api/tests/client.test.js');
require('../../../read-api/tests/decode.test.js');
const M = require('../model.js');
const T = Date.parse('2026-12-01T14:00:00Z'), S = '0'.repeat(31) + '1';
const status = { now_utc: '2026-12-01T14:00:20Z', capabilities: { rankings: 'available' }, retention: { summary_seconds: 2592000, detail_seconds: 86400 }, limits: { windows_page: 5000, detail_range_seconds: 86400 } };
const query = (minutes, end = T) => M.windowsQuery(end - minutes * M.MIN, end, S, status);
const counts = x => ({ datagrams: '0', rejected: '0', invalid: '0', missing_template: '0', records: '0', sampling: '0', ...Object.fromEntries(Object.entries(x).map(([k, v]) => [k, String(v)])) });
// One-minute rows from T: [accepted datagrams, missing templates, minutes of gap before].
const rows = list => list.map(([d, m, skip = 0], i) => ({ start_utc: M.utc(T + (i + skip) * M.MIN), end_utc: M.utc(T + (i + skip + 1) * M.MIN), windows: 1, covered_seconds: 60, counts: counts({ datagrams: d + 1, rejected: 1, missing_template: m }) }));
const all = (n, x) => Array(n).fill(x);
const side = (records, sampling = 0, seconds = 3600, more = {}) => ({ q: { from: 0, to: M.HOUR }, data: { rows: [], coverage: { state: 'complete', reasons: [] }, totals: { covered_seconds: seconds, counts: counts({ records, sampling, datagrams: records }) }, ...more } });

test('queries: one page, whole first row, kept data only', () => {
  for (const [minutes, bucket] of [[1, 0], [60, 0], [1440, 0], [1441, 300], [10080, 300], [10081, 3600], [43200, 3600]]) {
    for (const end of [T, T + M.MIN, T - 7 * M.MIN]) {
      const q = query(minutes, end);
      assert.equal(q.bucket, bucket);
      assert.equal(q.from % q.step, 0);
      assert.ok((q.to - q.from) / q.step + 1 <= 5000);
      assert.equal(q.shortened, minutes === 43200, minutes + ' minutes');
      assert.ok(q.from >= Date.parse(status.now_utc) - 30 * M.DAY);
    }
  }
  assert.equal(M.windowsQuery(T - 31 * M.DAY, T - 30 * M.DAY, S, status), null);
  assert.equal(M.windowsQuery(T - M.HOUR, T, S, status, false).bucket, 300);
});

test('comparison: same request moved back, or a reason', () => {
  for (const [minutes, compare, shift] of [[60, 'previous', M.HOUR], [60, 'day', M.DAY], [10080, 'week', 7 * M.DAY], [1441, 'previous', 1445 * M.MIN]]) {
    const q = query(minutes), p = M.priorQuery(q, compare, status);
    assert.equal(p.shift, shift); assert.equal(p.shift % q.step, 0); assert.ok(p.q.to <= q.from + q.step);
    assert.equal(p.q.to - p.q.from, q.to - q.from);
    assert.deepEqual(p.q.body.range, { from_utc: M.utc(q.from - shift), to_utc: M.utc(q.to - shift) });
  }
  // A live week rarely ends on a whole 5 minutes.
  assert.ok(M.priorQuery(query(10080, T + M.MIN), 'previous', status).q);
  assert.equal(M.priorQuery(query(1441), 'day', status).why, 'overlap');
  assert.equal(M.priorQuery(query(15 * 1440), 'previous', status).why, 'expired');
  assert.equal(M.priorQuery(query(60), 'none', status).why, 'off');
});

test('rankings: hidden without the right, limited to a day and to kept records', () => {
  const ask = (state, minutes, end = T) => M.rankings({ ...status, capabilities: { rankings: state } }, end - minutes * M.MIN, end);
  assert.deepEqual(ask('disabled', 60), { show: false }); assert.deepEqual(ask('not_permitted', 60), { show: false });
  assert.equal(ask('unavailable', 60).problem, 'unavailable'); assert.equal(ask('something_new', 60).problem, 'unavailable');
  assert.equal(ask('available', 1441).problem, 'range'); assert.equal(ask('available', 60, T - 2 * M.DAY).problem, 'expired');
  assert.equal(ask('available', 60).shortened, false); assert.equal(ask('available', 1440).shortened, true);
});

test('volume: a ratio only against a comparable baseline', () => {
  assert.equal(M.change(side(600), side(400)).ratio, 1.5);
  assert.equal(M.change(side(300, 0, 3300), side(300, 0, 3300)).ratio, 1);
  for (const [now, before, why] of [[side(600), side(400, 9), 'sampling'], [side(60), side(20), 'too_little'], [side(600), side(400, 0, 3000), 'coverage'], [side(600), side(0), 'was_idle'], [side(0), side(0), 'both_idle'], [side(600), { why: 'failed' }, 'failed']])
    assert.deepEqual(M.change(now, before), { ratio: null, why });
  const big = side('900719925474099300000'), half = side('450359962737049650000');
  assert.equal(M.change(big, half).ratio, 2);
});

test('findings: the most urgent leads, unknown is never healthy', () => {
  const fresh = { state: 'fresh' }, codes = x => M.findings({ freshness: fresh, live: true, before: side(400), ...x }).map(f => f.level + ':' + f.code);
  assert.deepEqual(codes({ now: side(420) }), ['good:nothing_unusual']);
  assert.deepEqual(codes({ now: side(600) }), ['info:volume_changed']);
  assert.deepEqual(codes({ now: side(599) }), ['good:nothing_unusual']);
  assert.deepEqual(codes({ now: side(100) }), ['info:volume_changed']);
  assert.deepEqual(codes({ now: side(0) }), ['info:idle']);
  assert.deepEqual(codes({ problem: 'offline', now: side(420) }), ['bad:offline']);
  assert.deepEqual(codes({ freshness: { state: 'empty' } }), ['warn:nothing_stored']);
  assert.deepEqual(codes({ now: null }), ['warn:range_unknown']);
  const none = side(0, 0, 0, { coverage: { state: 'none', reasons: ['not_yet'] } }), stale = { state: 'stale', newest_window_end_utc: M.utc(T) };
  assert.deepEqual(codes({ now: none }), ['warn:range_unknown']);
  assert.deepEqual(codes({ freshness: stale, now: none }), ['bad:data_stopped']);
  assert.deepEqual(codes({ freshness: stale, now: none, live: false }), ['bad:data_stopped', 'warn:range_unknown']);
  assert.deepEqual(codes({ now: side(600, 0, 3400, { rows: rows(all(10, [20, 2])), coverage: { state: 'partial', reasons: ['missing'] } }) }), ['warn:missing_templates', 'warn:time_missing', 'info:volume_changed']);
});

test('findings: decode evidence states its time, and silence is not recovery', () => {
  const find = list => M.findings({ freshness: { state: 'fresh' }, live: true, before: side(420), now: side(420, 0, 3600, { rows: rows(list) }) })[0];
  const now = find(all(10, [20, 2])), later = find([...all(10, [20, 2]), ...all(20, [0, 0])]);
  assert.deepEqual([now.code, now.quiet], ['missing_templates', false]);
  assert.deepEqual([later.code, later.quiet, later.to, later.seconds], ['missing_templates', true, T + 10 * M.MIN, 600]);
  assert.equal(find(all(10, [10, 11])).code, 'inconsistent_counts');
});

test('settled: only the trailing gap of time still on its way is left off', () => {
  const at = n => T + n * M.MIN, gap = (a, b, reason = 'not_yet', source_id = 'a') => ({ source_id, start_utc: M.utc(at(a)), end_utc: M.utc(at(b)), reason });
  // The last row covers minutes a to b, the range ends at minute to.
  const end = (a, b, to, gaps, state = 'fresh') => (M.settled({ rows: [{ source_id: 'a', start_utc: M.utc(at(a)), end_utc: M.utc(at(b)) }], freshness: { state, stale_after_seconds: 180 }, coverage: { gaps } }, { to: at(to) }) - T) / M.MIN;
  assert.equal(end(2, 3, 4, [gap(3, 4)]), 3); // one-minute windows
  assert.equal(end(0, 5, 4, [gap(3, 4)]), 3); // a 5-minute average in progress, 180 s covered
  assert.equal(end(0, 60, 4, [gap(3, 4)]), 3); // the same hour
  assert.equal(end(0, 5, 4, [gap(1, 2, 'missing'), gap(3, 4, 'not_yet', 'b'), gap(3, 4)]), 3);
  assert.equal(end(0, 5, 6, [gap(3, 6)]), 3); // exactly the limit
  assert.equal(end(0, 5, 7, [gap(3, 7)]), 7); // longer is worth showing
  assert.equal(end(0, 5, 4, [gap(3, 4)], 'stale'), 4);
  assert.equal(end(0, 5, 4, [gap(3, 4, 'missing')]), 4); // really missing
  assert.equal(end(0, 5, 4, [gap(1, 2)]), 4); // not at the end
  assert.equal(end(0, 5, 4, [gap(3, 4, 'not_yet', 'b')]), 4); // another source
  assert.equal(end(3, 4, 4, []), 4);
  assert.equal(M.settled({ rows: [], freshness: { state: 'fresh', stale_after_seconds: 180 }, coverage: { gaps: [gap(3, 4)] } }, { to: at(4) }), at(4));
});

test('waiting grows, is capped and respects the service', () => {
  assert.deepEqual([0, 1, 2, 3, 4, 9].map(n => M.backoff(n)), [15000, 30000, 60000, 120000, 240000, 240000]);
  assert.equal(M.backoff(0, 60), 60000);
});

test('filters: history gets a number, never the filter', () => {
  let n = 0;
  const m = M.memory(() => 'id' + ++n), f = M.narrow(M.narrow({}, 'address', '192.0.2.1'), 'dst_port', 443), id = m.keep(f);
  assert.equal(id, 'id1'); assert.deepEqual(m.find(id), { address: ['192.0.2.1'], dst_port: [443] });
  assert.deepEqual(M.widen(f, 'address'), { dst_port: [443] });
  m.clear(); assert.equal(m.find(id), null);
  assert.equal(M.label('protocol', 17), 'UDP (17)'); assert.equal(M.label('protocol', 200), 'Protocol 200');
});
