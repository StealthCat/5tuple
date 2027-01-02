'use strict';
// Tests run the exact script shipped in index.html, so there is no second copy to drift.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, '../index.html'), 'utf8');
const F = new Function(/<script id="flowwatch-core">([\s\S]*?)<\/script>/.exec(html)[1] + '\nreturn FlowWatch;')();
const fixture = (name) => fs.readFileSync(path.join(__dirname, 'fixtures', name), 'utf8');
const row = (over = {}) => ({
  schema: 1, end_utc: '2026-12-01T12:01:00Z', seconds: 60, datagrams: 22, rejected: 1, invalid: 1, missing_template: 2,
  templates: 3, options: 1, records: 104, ipv4: 81, ipv6: 22, vlan: 0, interfaces: 90, sampling: 1, octets: 532400, ...over,
});
const at = (minute, over) => row({ end_utc: `2026-12-01T12:${String(minute).padStart(2, '0')}:00Z`, ...over });
const jsonl = (...rows) => rows.map((r) => JSON.stringify(r) + '\n').join('');
const kinds = (d) => d.issues.map((i) => i.kind);
const all = (d) => F.select(d, -Infinity, Infinity);

function documentedRow(doc) {
  const match = /^```json\r?\n([\s\S]*?)^```\r?$/m.exec(doc);
  assert.ok(match, 'Missing fenced JSON example in docs/summary-v1.md');
  const d = F.parse(match[1]);
  assert.deepEqual(d.issues, [], 'Invalid summary row in docs/summary-v1.md');
  assert.equal(d.rows.length, 1, 'Expected one summary row in docs/summary-v1.md');
  return d.rows[0];
}

for (const [label, newline] of [['LF', '\n'], ['CRLF', '\r\n']]) {
  test('accepts the example in docs/summary-v1.md with ' + label, () => {
    const doc = fs.readFileSync(path.join(__dirname, '../../docs/summary-v1.md'), 'utf8');
    const example = documentedRow(doc.replace(/\r?\n/g, newline));
    assert.equal(example.records, 104);
    assert.equal(example.start, Date.UTC(2026, 11, 1, 12, 0, 0));
  });
}

test('rejects a missing or malformed summary example', () => {
  assert.throws(() => documentedRow('no example'), /Missing fenced JSON/);
  assert.throws(() => documentedRow('```json\n{broken\n```'), /Invalid summary row/);
  assert.throws(() => documentedRow('```json\r\n\r\n```'), /Expected one summary row/);
});

test('all-idle file is zero, not a gap, and has no receipt', () => {
  const d = F.parse(fixture('all-idle.jsonl')), t = F.totals(d.rows);
  assert.equal(d.rows.length, 10);
  assert.deepEqual([d.issues, d.gaps], [[], []]);
  assert.deepEqual([t.idle, t.records, t.lastReceipt], [10, 0, null]);
  assert.equal(F.percent(t.ipv4, t.records), null);
});

test('truncated last line is reported and earlier rows survive', () => {
  const d = F.parse(fixture('truncated-last-line.jsonl'));
  assert.equal(d.rows.length, 2);
  assert.deepEqual(d.issues.map((i) => [i.line, i.kind]), [[3, 'truncated']]);
});

test('a complete last line without a newline counts; a broken line with one is malformed', () => {
  assert.equal(F.parse(JSON.stringify(row())).rows.length, 1);
  assert.deepEqual(kinds(F.parse('{"schema":1,\n')), ['malformed']);
});

test('fractional interval keeps its real duration', () => {
  const d = F.parse(fixture('fractional-interval.jsonl')), r = d.rows[1];
  assert.deepEqual([d.issues, d.gaps], [[], []]);
  assert.equal(r.records / r.seconds, 2);
  assert.equal(r.end - r.start, 12500);
});

test('unsupported schemas are rejected without reading other fields', () => {
  const d = F.parse(fixture('unsupported-schema.jsonl'));
  assert.equal(d.rows.length, 0);
  assert.deepEqual(kinds(d), ['schema']);
  const { schema, ...none } = row();
  assert.deepEqual(kinds(F.parse(jsonl(row({ schema: '1' }), none))), ['schema', 'schema']);
});

test('partial rows name the missing fields and explain the gap they leave', () => {
  const { records, ...partial } = at(2);
  const d = F.parse(jsonl(at(1), partial, at(3)));
  assert.deepEqual(kinds(d), ['partial']);
  assert.match(d.issues[0].detail, /Missing records/);
  assert.deepEqual(d.gaps.map((g) => g.lines), [[2]]);
});

test('invalid values are rejected', () => {
  for (const over of [{ records: -1 }, { records: 1.5 }, { records: '5' }, { records: null }, { octets: -1 },
    { seconds: 0 }, { seconds: '60' }, { end_utc: '2026-02-30T00:00:00Z' }, { end_utc: '2026-12-01T12:00:00+02:00' },
    { end_utc: '2026-12-01 12:00:00' }, { end_utc: 5 }, { end_utc: '2026-12-01T24:00:00Z' }, { end_utc: '9999-99-99T99:99:99Z' }]) {
    const d = F.parse(jsonl(row(over)));
    assert.deepEqual([d.rows.length, kinds(d)], [0, ['invalid']], JSON.stringify(over));
  }
  assert.deepEqual(kinds(F.parse('null\n[]\n5\nnope\n')), Array(4).fill('malformed'));
});

test('unknown keys, BOM, CRLF and blank lines are tolerated', () => {
  const d = F.parse('\uFEFF' + jsonl(at(1, { extra: 'x' }), at(2)).replaceAll('\n', '\r\n\r\n'));
  assert.deepEqual([d.rows.length, d.issues.length], [2, 0]);
});

test('gaps are found, while whole-second rounding is not a gap', () => {
  const d = F.parse(jsonl(at(1), at(2), at(5)));
  assert.deepEqual(d.gaps.map((g) => (g.end - g.start) / 1000), [120]);
  assert.equal(F.parse(jsonl(at(1), at(2, { seconds: 59.2 }))).gaps.length, 0);
});

test('sorts rows, drops exact duplicates and flags overlaps', () => {
  const d = F.parse(jsonl(at(2), at(1), at(1), at(2, { records: 200 })));
  assert.equal(d.rows.length, 3);
  assert.deepEqual(kinds(d), ['duplicate', 'overlap']);
  assert.equal(d.rows[0].line, 2);
});

test('impossible count relationships are flagged but kept', () => {
  const d = F.parse(jsonl(row({ ipv4: 500 }), at(2, { sampling: 106 }), at(3, { sampling: 105 })));
  assert.equal(d.rows.length, 3);
  assert.deepEqual(d.issues.map((i) => [i.line, i.kind]), [[1, 'inconsistent'], [2, 'inconsistent']]);
});

test('range selection keeps overlapping windows whole and clips gaps', () => {
  const d = F.parse(jsonl(at(1), at(2), at(5)));
  const m = (n, s = 0) => Date.UTC(2026, 11, 1, 12, n, s);
  const v = F.select(d, m(1, 30), m(3));
  assert.deepEqual(v.rows.map((r) => r.line), [2]);
  assert.equal(F.totals(v.rows).records, 104);
  assert.deepEqual(v.gaps.map((g) => [g.start, g.end]), [[m(2), m(3)]]);
  assert.deepEqual([v.start, v.end], [m(1), m(3)]);
  assert.equal(F.select(d, m(2), m(4)).rows.length, 0);
});

test('last receipt ignores windows with only other-source datagrams', () => {
  const d = F.parse(jsonl(at(1), at(2, { datagrams: 3, rejected: 3, invalid: 0, missing_template: 0 })));
  const t = F.totals(d.rows);
  assert.equal(t.lastReceipt.line, 1);
  assert.equal(t.fromExporter, 21);
  assert.match(F.describe(d.rows[1]), /Other sources only/);
});

test('freshness reports fresh, stale and future data', () => {
  const { rows } = F.parse(jsonl(row())), end = rows[0].end;
  assert.equal(F.freshness(rows, end + 60e3).state, 'fresh');
  assert.equal(F.freshness(rows, end + 181e3).state, 'stale');
  assert.equal(F.freshness(rows, end - 120e3).state, 'future');
});

test('percentages never round a partial share to 0 or 100', () => {
  assert.deepEqual([[0, 5], [1, 1e5], [99999, 1e5], [5, 5], [1, 3], [0, 0]].map(([n, d]) => F.percent(n, d)),
    ['0%', '<0.1%', '>99.9%', '100%', '33.3%', null]);
});

test('demo contains every advertised condition and only its one intended issue', () => {
  const end = Date.UTC(2026, 11, 1, 14), d = F.parse(F.demo(end)), t = F.totals(d.rows);
  assert.deepEqual(kinds(d), ['partial']);
  assert.equal(d.rows.at(-1).end, end);
  assert.equal(d.rows.at(-1).seconds, 23.4);
  assert.equal(d.gaps.length, 2);
  assert.ok(t.idle && t.invalid && t.missing_template && t.rejected && t.records);
  assert.equal(all(d).items.length, d.rows.length + 2);
});

test('a missing one-second window is a gap, including a rejected middle row', () => {
  const second = (n) => row({ end_utc: '2026-12-01T12:00:0' + n + '.100Z', seconds: 1 });
  const { records, ...bad } = second(2);
  for (const middle of [[], [bad]]) {
    const d = F.parse(jsonl(second(1), ...middle, second(3)));
    assert.equal(d.gaps.length, 1);
    assert.equal(d.gaps[0].end - d.gaps[0].start, 1000);
    assert.deepEqual(d.gaps[0].lines, middle.length ? [2] : []);
  }
  assert.equal(F.parse(jsonl(second(1), second(2))).gaps.length, 0);
});

test('wide octets preserve the window and never display rounded bytes', () => {
  const wide = (n) => jsonl(at(2)).replace('"octets":532400', '"octets":' + n);
  const line = wide('18446744073709551615');
  const d = F.parse(jsonl(at(1)) + line + line);
  assert.equal(d.rows.length, 2);
  const totals = F.totals(d.rows);
  assert.equal(totals.records, 208);
  const supportsSource = JSON.parse('1', (key, value, ctx) => !!ctx?.source);
  if (supportsSource) {
    assert.equal(d.rows[1].octets, 18446744073709551615n);
    assert.equal(totals.octets, 18446744073710084015n);
    assert.deepEqual(kinds(F.parse(wide('18446744073709551616'))), ['invalid']);
  } else {
    assert.equal(totals.octets, null);
    assert.ok(kinds(d).includes('precision'));
  }
  assert.ok(kinds(d).includes('duplicate'));
  assert.equal(F.totals(F.parse(jsonl(at(1, { octets: Number.MAX_SAFE_INTEGER }), at(2, { octets: 2 }))).rows).octets, 9007199254740993n);
});

test('an out-of-range duration cannot discard neighboring windows', () => {
  const d = F.parse(jsonl(at(1), at(2, { seconds: 1e18 }), at(3, { seconds: 1e-310 }), at(4)));
  assert.deepEqual(kinds(d), ['invalid', 'invalid']);
  assert.deepEqual(d.rows.map(r => r.line), [1, 4]);
});

test('gap neighbours follow windows and stop at both ends', () => {
  const v = all(F.parse(jsonl(at(1), at(3), at(5))));
  const [a, b] = v.gaps;
  const steps = i => F.gapSteps(v, i);
  assert.deepEqual(steps(-1), { previous: undefined, next: a, position: 0 });
  assert.deepEqual(steps(1), { previous: undefined, next: b, position: 1 });
  assert.deepEqual(steps(2), { previous: a, next: b, position: 0 });
  assert.deepEqual(steps(3), { previous: a, next: undefined, position: 2 });
  assert.deepEqual(steps(4), { previous: b, next: undefined, position: 0 });
});

test('gap neighbours use clipped intervals and exclude zero traffic', () => {
  const data = F.parse(jsonl(at(1), at(3), at(5)));
  const start = data.gaps[1].start;
  const one = F.select(data, start + 1000, start + 2000);
  assert.equal(F.gapSteps(one, -1).next, one.items[0]);
  assert.deepEqual(F.gapSteps(one, 0), { previous: undefined, next: undefined, position: 1 });
  const idle = all(F.parse(fixture('all-idle.jsonl')));
  assert.deepEqual(F.gapSteps(idle, 4), { previous: undefined, next: undefined, position: 0 });
});
