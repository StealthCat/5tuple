'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const M = require('../model.js');
const S = require('../synthetic.js');

const MIN = 60000, HOUR = 60 * MIN, T = Date.UTC(2026, 11, 1);
const win = (minute, count, extra) => ({ start: T + minute * MIN, end: T + (minute + 1) * MIN, seconds: 60, count, ...extra });
const run = (rows, step = 0, from = T, to = T + HOUR) => M.build(M.prepare(rows), from, to, step, { from, to });
const pts = (items) => items.filter((p) => !p.gap);
const gaps = (items) => items.filter((p) => p.gap).map((g) => [(g.start - T) / MIN, (g.end - T) / MIN]);

test('missing windows break the line and are never zero', () => {
  const items = run([win(0, 60), win(1, 60), win(4, 60), win(5, 0)], 0, T, T + 6 * MIN);
  assert.deepEqual(gaps(items), [[2, 4]]);
  assert.deepEqual(pts(items).map((p) => [p.rate, p.joined]), [[1, false], [1, true], [1, false], [0, true]]);
});

test('a bucket is cut at a gap instead of averaging across it', () => {
  const rows = [];
  for (let i = 0; i < 60; i++) if (i !== 17) rows.push(win(i, i < 17 ? 60 : 180));
  const items = run(rows, 30 * MIN);
  assert.deepEqual(gaps(items), [[17, 18]]);
  assert.deepEqual(pts(items).map((p) => [p.rate, p.windows, p.partial, p.joined]), [[1, 17, true, false], [3, 12, true, false], [3, 30, false, true]]);
});

test('no joined pair ever has a gap between them, at any bucket size', () => {
  let seed = 5;
  const next = () => (seed = seed * 48271 % 2147483647) / 2147483647;
  for (let round = 0; round < 40; round++) {
    const rows = [];
    for (let i = 0; i < 600; i++) if (next() > 0.1) rows.push(win(i, Math.floor(next() * 100)));
    for (const step of [0, 5 * MIN, 30 * MIN, HOUR]) {
      const items = run(rows, step, T, T + 600 * MIN);
      items.forEach((p, i) => { if (p.joined) assert.ok(!items[i - 1].gap && p.start - items[i - 1].end < 1000); });
      assert.equal(pts(items).reduce((n, p) => n + p.windows, 0), rows.length, 'every window counted once');
      const missing = gaps(items).reduce((n, [a, b]) => n + b - a, 0);
      assert.equal(missing, 600 - rows.length, 'every missing minute is shown');
    }
  }
});

test('timer drift under a second is not a gap', () => {
  const near = win(1, 60); near.start += 999;
  const far = win(1, 60); far.start += 1000;
  assert.deepEqual(gaps(run([win(0, 60), near], 0, T, T + 2 * MIN)), []);
  assert.equal(gaps(run([win(0, 60), far], 0, T, T + 2 * MIN)).length, 1);
});

test('a row with a hole inside it does not join its neighbors', () => {
  const items = run([win(0, 60), win(1, 60, { seconds: 40 }), win(2, 60)], 0, T, T + 3 * MIN);
  assert.deepEqual(items.map((p) => [p.joined, p.partial]), [[false, false], [false, true], [false, false]]);
  assert.equal(items[1].rate, 1.5, 'divides by covered time');
  assert.equal(pts(run([win(0, 60), win(1, 60, { seconds: 40 }), win(2, 60)], HOUR)).length, 3, 'also when bucketed');
});

test('one whole second missing inside a window counts, less is drift', () => {
  const middle = (seconds) => [win(0, 60), win(1, 118, { seconds }), win(2, 60)];
  for (const step of [0, HOUR]) {
    const items = run(middle(59), step, T, T + 3 * MIN);
    assert.deepEqual(items.map((p) => [p.joined, p.holed]), [[false, false], [false, true], [false, false]]);
    assert.equal(items[1].partial, true);
    assert.deepEqual([items[1].count, items[1].seconds, items[1].rate, items[1].inside], [118, 59, 2, 1000]);
    assert.deepEqual(M.notes(items[1]), ['Partial: covers 59 s of 1 min', '1 s missing within this window']);
  }
  assert.equal(run(middle(59.001), 0, T, T + 3 * MIN)[2].joined, true);
  assert.equal(run(middle(59.001), HOUR, T, T + 3 * MIN).length, 1);
  // Exactly one second short, but 3007 - 2.007 * 1000 comes out just under 1000.
  assert.equal(run([{ start: T, end: T + 3007, seconds: 2.007, count: 1 }], 0, T, T + 3007)[0].holed, true);
});

test('time before the first and after the last window is unknown', () => {
  assert.deepEqual(gaps(run([win(10, 1), win(11, 1)])), [[0, 10], [12, 60]]);
  assert.deepEqual(gaps(run([])), [[0, 60]]);
  // Zoomed in, the holes keep their true length.
  const zoomed = M.build(M.prepare([win(10, 1)]), T + 5 * MIN, T + 20 * MIN, 0, { from: T, to: T + HOUR });
  assert.deepEqual(gaps(zoomed), [[0, 10], [11, 60]]);
});

test('zooming does not change what a bucket contains', () => {
  const rows = Array.from({ length: 120 }, (_, i) => win(i, i * 60));
  const all = pts(run(rows, 30 * MIN, T, T + 120 * MIN));
  const part = pts(M.build(M.prepare(rows), T + 40 * MIN, T + 50 * MIN, 30 * MIN, { from: T, to: T + 120 * MIN })).filter((p) => p.visible);
  assert.equal(part.length, 1);
  assert.deepEqual([part[0].rate, part[0].windows, part[0].partial], [all[1].rate, 30, false]);
});

test('short and edge buckets are marked partial', () => {
  const short = { start: T + 5 * MIN, end: T + 5 * MIN + 17500, seconds: 17.5, count: 35 };
  const rows = [0, 1, 2, 3, 4].map((i) => win(i, 60)).concat(short);
  const items = pts(run(rows, 0, T, T + 6 * MIN));
  assert.deepEqual(items.map((p) => p.partial), [false, false, false, false, false, true]);
  assert.equal(items[5].rate, 2);
  assert.match(M.notes(items[5])[0], /covers 17\.5 s of 1 min/);
  assert.equal(pts(run(rows, 30 * MIN))[0].partial, true);
  assert.equal(pts(run(rows.slice(0, 5), 5 * MIN))[0].partial, false);
});

test('buckets keep the extremes and exact totals', () => {
  const big = Number.MAX_SAFE_INTEGER;
  const [p] = pts(run([win(0, big), win(1, big), win(2, 0)], HOUR));
  assert.equal(p.count, 2n * BigInt(big));
  assert.equal(p.low, 0);
  assert.equal(p.high, big / 60);
});

test('idle, sampled and overlapping windows say so', () => {
  const [p] = pts(run([win(0, 0, { sampled: true }), { ...win(0, 0), start: T + 20000 }], HOUR));
  assert.deepEqual(M.notes(p), ['Partial: covers 2 min of 1 h', 'Idle: measured, nothing seen', 'Sampling metadata seen, value as observed', 'Windows overlap, average shown']);
});

test('unusable rows become gaps', () => {
  const data = M.prepare([win(0, 1), win(1, null), win(2, NaN), win(3, -1), win(4, 1, { seconds: 0 }), win(5, 2 ** 53), win(6, 1)]);
  assert.equal(data.skipped, 5);
  assert.deepEqual(gaps(M.build(data, T, T + 7 * MIN, 0, { from: T, to: T + 7 * MIN })), [[1, 6]]);
});

test('reads summary and query rows, one source and no octets', () => {
  const row = { start: T, end: T + MIN, seconds: 60, records: 120, datagrams: 6, octets: 9e6, sampling: 1 };
  assert.deepEqual(M.fromSummary([row], 'records'), [{ start: T, end: T + MIN, seconds: 60, count: 120, sampled: true }]);
  const q = (id) => ({ source_id: id, start_utc: '2026-12-01T00:00:00Z', end_utc: '2026-12-01T00:01:00Z', covered_seconds: 60, windows: 1, counts: { records: '18446744073709551616', datagrams: '6', octets: '9', sampling: '0' } });
  assert.deepEqual(M.fromQuery([q('a')], 'records'), [{ start: T, end: T + MIN, seconds: 60, windows: 1, count: 18446744073709551616n, sampled: false }]);
  assert.throws(() => M.fromQuery([q('a'), q('b')], 'records'), /one source/);
  for (const bad of ['octets', 'bandwidth', 'constructor']) assert.throws(() => M.fromSummary([row], bad), /not/);
});

test('rows that add up several windows are averages, whatever their length', () => {
  const H = 60 * MIN, rows = (size, windows, n = 4) => Array.from({ length: n }, (_, i) => ({ start: T + i * size, end: T + (i + 1) * size, seconds: size / 1000, count: 100, windows }));
  assert.equal(M.prepare(rows(5 * MIN, 1)).average, '', 'a real 5-minute window');
  assert.equal(M.prepare(rows(5 * MIN, undefined)).average, '', 'offline viewer rows');
  assert.equal(M.prepare(rows(5 * MIN, 5)).average, '5 min average');
  assert.equal(M.prepare(rows(24 * H, 1440)).average, '1 d average');
  // One bucket that holds a single window does not turn the rest back into windows.
  const mixed = rows(H, 60); mixed[0].windows = 1; mixed[0].seconds = 60;
  assert.equal(M.prepare(mixed).average, '1 h average');
  const data = M.prepare(rows(H, 60)), one = M.build(data, T, T + 4 * H, 0), two = M.build(data, T, T + 4 * H, 2 * H);
  assert.deepEqual(M.notes(one[0]), ['A 1 h average']);
  assert.deepEqual(M.notes(two[0]), ['Combines 2 rows, each a 1 h average']);
  assert.deepEqual(M.notes(M.build(data, T, T + 6 * H, 0).at(-1)), ['No usable data for 2 h']);
});

test('an average reaching past the range is partial, not missing data', () => {
  const H = 60 * MIN, row = (i, seconds) => ({ start: T + i * H, end: T + (i + 1) * H, seconds, count: 3600, windows: seconds / 60 });
  const from = T + 15 * MIN, to = T + 2.5 * H;
  const items = M.build(M.prepare([row(0, 2700), row(1, 3600), row(2, 1800)]), from, to, 0, { from, to });
  assert.deepEqual(items.map((p) => [p.gap, p.partial, p.holed, p.highPartial]), [[undefined, true, false, true], [undefined, false, false, false], [undefined, true, false, true]]);
  assert.deepEqual(M.notes(items[2]), ['A 1 h average', 'Partial: covers 30 min of 1 h']);
  // Ten minutes really missing before the end are still reported.
  const short = M.build(M.prepare([row(1, 3600), row(2, 1200)]), T + H, to, 0, { from: T + H, to }).at(-1);
  assert.deepEqual([short.holed, short.inside], [true, 10 * MIN]);
});

test('scales start at zero, cover the maximum and label distinctly', () => {
  for (const max of [0.004, 0.3, 1, 7, 99, 1284, 9999, 52300, 1.5e6, 4e12]) {
    const s = M.niceScale(max, 4), n = Math.round(s.max / s.step);
    assert.ok(s.max >= max * (1 - 1e-9) && n >= 2 && n <= 5, `${max}: ${JSON.stringify(s)}`);
    const labels = Array.from({ length: n + 1 }, (_, i) => M.tickValue(i * s.step, s.max));
    assert.equal(new Set(labels).size, n + 1, labels.join());
  }
  assert.deepEqual(M.niceScale(0, 4), { max: 1, step: 1 });
  assert.deepEqual([M.tickValue(2500, 5000), M.tickValue(2500, 10000), M.tickValue(0, 10000)], ['2,500', '2.5K', '0']);
});

test('offers a focused scale only when a few points tower over the rest', () => {
  const rows = (peak) => Array.from({ length: 60 }, (_, i) => win(i, i === 40 ? peak : 6000));
  assert.equal(M.outlierLimit(run(rows(12000))), null);
  assert.ok(Math.abs(M.outlierLimit(run(rows(3e6))) - 110) < 1e-9);
  assert.equal(M.outlierLimit(run(rows(0).map((r, i) => ({ ...r, count: i === 3 ? 5 : 0 })))), null);
});

test('time labels are UTC and show dates when they change', () => {
  const { step, at } = M.timeTicks(T - 6 * HOUR, T + 6 * HOUR, 6);
  assert.equal(step, 2 * HOUR);
  assert.deepEqual(at.map((t) => M.tickTime(t, step)), ['18:00', '20:00', '22:00', 'Dec 1', '02:00', '04:00', '06:00']);
  assert.equal(M.range(T, T + MIN), 'Dec 1, 00:00 to 00:01 UTC');
  assert.equal(M.range(T - MIN, T + 17500, true), 'Nov 30, 2026, 23:59:00 to Dec 1, 2026, 00:00:18 UTC');
});

test('30 days of windows become a bounded number of points', () => {
  const data = M.prepare(M.fromSummary(S.month(), 'records')), from = S.NOW - 720 * HOUR;
  assert.equal(data.rows.length, 43200 - 2013);
  const step = M.pickStep(data, from, S.NOW, 366);
  assert.equal(step, 2 * HOUR);
  const items = M.build(data, from, S.NOW, step, { from, to: S.NOW });
  assert.ok(items.length < 375, String(items.length));
  assert.equal(items.filter((p) => p.gap).length, 3);
});

test('styles use only shared tokens', () => {
  const css = fs.readFileSync(path.join(__dirname, '../chart.css'), 'utf8'), tokens = fs.readFileSync(path.join(__dirname, '../../ui/tokens.css'), 'utf8');
  assert.equal(css.match(/#[0-9a-f]{3,8}\b|rgba?\(|hsla?\(/gi), null);
  for (const [, v] of css.matchAll(/var\((--fw-[\w-]+)/g)) assert.ok(tokens.includes(v + ':'), v);
});
