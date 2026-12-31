'use strict';
const { test } = require('node:test'), assert = require('node:assert/strict');
require('../../../read-api/tests/client.test.js'); // the shared client has no browser suite of its own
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

test('decoding: needs a share, a sample, time and more than one burst', () => {
  const judge = list => M.decoding(rows(list));
  assert.equal(judge(all(10, [20, 1])).sustained, true); // exactly 5%
  assert.equal(judge([...all(9, [20, 1]), [21, 1]]).sustained, false); // just below
  assert.equal(judge(all(9, [20, 2])), null); // too short
  assert.equal(judge(all(20, [2, 1])), null); // too few datagrams
  assert.equal(judge([...all(9, [10, 0]), [10, 10]]).sustained, false); // one burst
  assert.equal(judge([...all(5, [20, 2]), ...all(5, [20, 2, 1])]), null); // broken by a gap
  assert.equal(judge([...all(600, [20, 0]), ...all(10, [20, 2])]).sustained, true); // recent, not diluted by the day
  assert.equal(judge([...all(10, [20, 2]), ...all(10, [20, 0])]).sustained, false); // over
  assert.equal(M.decoding(rows(all(10, [20, 2])), { ...M.DEFAULTS, decodeShare: 0.2 }).sustained, false); // configurable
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

test('settled: only the minute still on its way is left off', () => {
  const data = (state, end) => ({ rows: [{ end_utc: M.utc(end) }], freshness: { state, stale_after_seconds: 180 }, coverage: { reasons: ['not_yet'] } });
  assert.equal(M.settled(data('fresh', T - M.MIN), { to: T }), T - M.MIN);
  assert.equal(M.settled(data('stale', T - M.MIN), { to: T }), T);
  assert.equal(M.settled(data('fresh', T - 10 * M.MIN), { to: T }), T);
  assert.equal(M.settled({ rows: [] , freshness: { state: 'fresh' }, coverage: { reasons: ['not_yet'] } }, { to: T }), T);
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
