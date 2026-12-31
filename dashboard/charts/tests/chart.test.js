'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const C = require('../chart.js');
const demo = require('../demo-data.js');

const MIN = 60000, T0 = Date.UTC(2026, 11, 1, 12);
const w = (i, value, extra) => ({ start: T0 + i * MIN, end: T0 + (i + 1) * MIN, seconds: 60, value, sampled: false, ...extra });
const range = (a, b) => ({ start: T0 + a * MIN, end: T0 + b * MIN });
const gaps = (v) => v.gaps.map((g) => [(g.start - T0) / MIN, (g.end - T0) / MIN, g.reason]);

test('a gap splits the line, and a measured zero does not', () => {
  const v = C.build([w(0, 60), w(1, 0), w(2, 60), w(5, 60), w(6, 60)], range(0, 8), 100);
  assert.deepEqual(gaps(v), [[3, 5, 'missing'], [7, 8, 'missing']]);
  assert.deepEqual(v.runs.map((r) => r.length), [3, 2]);
  assert.equal(v.points[1].rate, 0);
  assert.match(C.describe(v.points[1], 'records').join('. '), /^0 records\/s.*Measured zero, not a gap/);
  assert.match(C.describe(v.gaps[0], 'records').join('. '), /^Unknown.*no window was received/);
});

test('gaps start at one second, and carry the reason they were given', () => {
  assert.deepEqual(gaps(C.build([w(0, 1), w(1, 1, { start: T0 + MIN + 999 })], range(0, 2), 100)), []);
  assert.equal(C.build([w(0, 1), w(1, 1, { start: T0 + MIN + 1000 })], range(0, 2), 100).gaps.length, 1);
  const v = C.build([w(1, 1)], range(0, 3), 100, [{ ...range(0, 1), reason: 'expired' }, { ...range(2, 3), reason: 'not_yet' }]);
  assert.deepEqual(gaps(v), [[0, 1, 'expired'], [2, 3, 'not_yet']]);
});

test('an unavailable count is unknown, not zero', () => {
  const v = C.build([w(0, 5), w(1, null), w(2, 5)], range(0, 3), 100);
  assert.deepEqual(gaps(v), [[1, 2, 'unavailable']]);
  assert.equal(v.runs.length, 2);
});

test('rates use the measured duration of each window', () => {
  const v = C.build([w(0, 234, { end: T0 + 23400, seconds: 23.4 })], { start: T0, end: T0 + 23400 }, 100);
  assert.equal(v.points[0].rate, 10);
  assert.equal(v.points[0].partial, false);
});

test('merged points keep exact totals, extremes and gaps', () => {
  const d = demo.scene('month'), v = C.build(C.clean(d.windows), d.range, 400);
  assert.ok(v.step > 0 && v.points.length <= 440, `${v.points.length} points`);
  assert.equal(v.points.reduce((n, p) => n + p.value, 0n), d.windows.reduce((n, x) => n + BigInt(x.value), 0n));
  assert.equal(v.points.reduce((n, p) => n + p.windows, 0), d.windows.length);
  assert.equal(Math.max(...v.points.map((p) => p.high)), Math.max(...d.windows.map((x) => x.value / 60)), 'a one-minute spike survives');
  assert.equal(v.gaps.length, 2);
  assert.equal(v.runs.length, 3, 'even one missing minute in 30 days breaks the line');
  for (const p of v.points) for (const g of v.gaps) assert.ok(p.end <= g.start || p.start >= g.end, 'no point covers a gap');
  assert.equal(v.points.filter((p) => p.partial).length, 1, 'the whole missing day fills its intervals; the missing minute leaves one partial');
});

test('merging never averages rates of unequal windows', () => {
  const v = C.build([w(0, 600), w(1, 10, { end: T0 + MIN + 1000, seconds: 1 })], { start: T0, end: T0 + MIN + 1000 }, 1);
  assert.equal(v.points.length, 1);
  assert.equal(v.points[0].rate, 10);
  assert.equal(v.points[0].seconds, 61);
});

test('partial server buckets and sampling are marked, and values stay as observed', () => {
  const v = C.build([w(0, 300, { end: T0 + 5 * MIN, seconds: 180, sampled: true })], range(0, 5), 100);
  assert.equal(v.points[0].rate, 300 / 180);
  const words = C.describe(v.points[0], 'records').join('. ');
  assert.match(words, /Partial: some of this interval is unknown/);
  assert.match(words, /Not scaled up/);
});

test('counts past 2^53 stay exact in words', () => {
  const v = C.build([w(0, 9007199254740993n), w(1, 9007199254740993n)], range(0, 2), 1);
  assert.match(C.describe(v.points[0], 'records')[2], /^18,014,398,509,481,986 records/);
});

test('overlapping windows are counted for the warning', () => {
  assert.equal(C.build([w(0, 1), w(0.5, 1), w(1.5, 1)], range(0, 3), 100).overlaps, 1);
});

test('the axis is linear, starts at zero and covers the highest value', () => {
  for (const max of [0, 0.003, 1, 7, 99.9, 1284, 10000, 34872, 1e6, 3.3e17]) {
    const t = C.yTicks(max), step = t[1];
    assert.equal(t[0], 0);
    assert.ok(t.at(-1) >= max && t.length >= 2 && t.length <= 6, `${max}: ${t}`);
    t.forEach((v, i) => assert.ok(Math.abs(v - i * step) <= step * 1e-9));
    assert.equal(new Set(t.map((v) => C.yLabel(v, t.at(-1)))).size, t.length, `distinct labels for ${max}`);
  }
});

test('the typical range is offered only for real outliers', () => {
  const view = (n) => { const d = demo.scene(n); return C.build(C.clean(d.windows), d.range, 400).points; };
  assert.equal(C.typicalTop(view('day')), null);
  assert.equal(C.typicalTop(view('idle')), null);
  const top = C.typicalTop(view('outlier'));
  assert.ok(top > 500 && top < 1000, String(top));
});

test('time labels are UTC and show dates when they change', () => {
  assert.equal(C.span(T0, T0 + 5 * MIN), '1 Dec 12:00 to 12:05 UTC');
  assert.equal(C.span(T0, T0 + 12 * 60 * MIN), '1 Dec 12:00 to 2 Dec 00:00 UTC');
  assert.equal(C.span(T0, T0 + 23400), '1 Dec 12:00:00 to 12:00:23 UTC');
  assert.deepEqual(C.xTicks({ start: T0, end: T0 + 24 * 60 * MIN }, 4).map((t) => t.text), ['12:00', '18:00', '2 Dec', '06:00', '12:00']);
  assert.ok(C.xTicks({ start: T0 - 29 * 1440 * MIN, end: T0 }, 6).every((t) => /^\d+ (Nov|Dec)$/.test(t.text)));
});

test('octets cannot be plotted as a rate', () => {
  for (const name of ['octets', 'bytes', 'constructor', undefined]) {
    assert.throws(() => C.fromSummary([], name), /Not a rate/);
    assert.throws(() => C.fromApi([], name), /Not a rate/);
  }
});

test('reads rows from the offline viewer', () => {
  const html = fs.readFileSync(path.join(__dirname, '../../index.html'), 'utf8');
  const source = /<script id="flowwatch-core">([\s\S]*?)<\/script>/.exec(html)[1];
  const { parse } = new Function(source + '\nreturn FlowWatch;')();
  const line = (end, n) => JSON.stringify({ schema: 1, end_utc: end, seconds: 60, datagrams: 9, rejected: 0, invalid: 0, missing_template: 0, templates: 0, options: 0, records: n, ipv4: 0, ipv6: 0, vlan: 0, interfaces: 0, sampling: 1, octets: 5 });
  const rows = parse(line('2026-12-01T12:01:00Z', 120) + '\n' + line('2026-12-01T12:02:00Z', 60)).rows;
  assert.deepEqual(C.fromSummary(rows, 'records').map((x) => [x.start, x.end, x.seconds, x.value, x.sampled]), [[T0, T0 + MIN, 60, 120, true], [T0 + MIN, T0 + 2 * MIN, 60, 60, true]]);
});

test('reads rows from the read API with exact counters', () => {
  const row = { start_utc: '2026-12-01T12:00:00Z', end_utc: '2026-12-01T12:05:00Z', covered_seconds: 180, counts: { records: '9007199254740993', sampling: '0' } };
  assert.deepEqual(C.fromApi([row], 'records'), [{ start: T0, end: T0 + 5 * MIN, seconds: 180, value: 9007199254740993n, sampled: false }]);
});

test('styles use only defined tokens and no loose colors', () => {
  const css = fs.readFileSync(path.join(__dirname, '../chart.css'), 'utf8'), tokens = fs.readFileSync(path.join(__dirname, '../../ui/tokens.css'), 'utf8');
  for (const [, name] of css.matchAll(/var\((--fw-[\w-]+)/g)) assert.ok(tokens.includes(name + ':'), name);
  assert.equal(css.match(/#[0-9a-f]{3,8}\b|rgb|hsl/gi), null);
});
