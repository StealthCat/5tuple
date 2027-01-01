'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const H = require('../model.js');
const O = require('../../overview/model.js');
const fs = require('node:fs');
const path = require('node:path');
const { cases, build, status, FROM, TO, GUIDE } = require('./fixtures.js');

const MIN = 60000, hm = t => new Date(t).toISOString().slice(11, 16);
const show = (data, end = TO) => H.events(data, end).list.filter(e => e.type === 'problem').reverse().map(e => hm(e.from) + '-' + hm(e.to) + ' ' + (e.recovered ? hm(e.recovered) : e.after));
const codes = (data, end = TO) => H.findings({ freshness: data.freshness, data, end, live: true }).map(f => f.code);

// Written by hand from the rules agreed on #28: what leads and follows, then each sustained period with its recovery.
const EXPECTED = {
  healthy: [['no_problems'], []],
  idle: [['idle'], []],
  silent: [['silent'], []],
  stale: [['data_stopped'], []],
  warmup: [['missing', 'recovered'], ['13:05-13:08 13:18']],
  blip: [['brief'], []],
  failing: [['problem'], ['13:30-14:00 continues']],
  recovered: [['recovered'], ['13:20-13:35 13:45']],
  unproven: [['problem'], ['13:35-13:55 better']],
  split: [['missing', 'recovered'], ['13:20-13:28 again', '13:29-13:36 13:46']],
  nosampling: [['no_problems'], []],
  norecords: [['no_records', 'too_little'], []],
  wrongsender: [['all_refused'], []],
  little: [['too_little', 'brief'], []],
  contradictory: [['contradiction'], []],
  mixed: [['recovered'], ['13:21-13:40 13:50']],
  boundary: [['recovered'], ['13:20-13:40 13:50']],
  under: [['brief'], []],
  idleafter: [['problem', 'silent'], ['13:20-13:40 silent']],
  rejectedafter: [['problem', 'refused'], ['13:20-13:40 silent']],
  gapafter: [['missing', 'recovered'], ['13:20-13:40 14:00']],
  large: [['no_problems'], []],
  empty: [['nothing_stored'], []]
};
test('every prepared case leads with the right finding and periods', () => {
  assert.deepEqual(Object.keys(EXPECTED).sort(), Object.keys(cases).sort());
  for (const [name, [found, periods]] of Object.entries(EXPECTED)) {
    const data = build(name);
    assert.deepEqual(codes(data), found, name);
    assert.deepEqual(show(data), periods, name);
  }
});

test('warm-up is only possible right after missing time, with nothing wrong before it', () => {
  const at = (name, type) => H.events(build(name), TO).list.filter(e => e.type === type).map(e => e.warmup);
  assert.deepEqual(at('warmup', 'problem'), [true]);
  assert.deepEqual(at('split', 'problem'), [false, false]);
  assert.deepEqual(at('recovered', 'problem'), [false]);
  const long = build('warmup'); long.rows.forEach(r => { r.counts.missing_template = r.counts.datagrams; });
  assert.deepEqual(H.events(long, TO).list.filter(e => e.type === 'problem').map(e => e.warmup), [false]); // 55 minutes is no warm-up
  const invalid = build('warmup'); invalid.rows.slice(0, 3).forEach(r => { r.counts.invalid = '20'; r.counts.missing_template = '0'; });
  assert.deepEqual(H.events(invalid, TO).list.filter(e => e.type === 'problem').map(e => e.warmup), [false]);
});

test('another source ends a stretch, for problems and for recovery', () => {
  const data = build('recovered');
  data.rows.slice(40).forEach(r => { r.source_id = 'f'.repeat(32); });
  assert.deepEqual(show(data), ['13:20-13:35 13:50']); // five good minutes from each side are never added up
});

test('enough data is no recovery while the share stays at the limit or above', () => {
  const data = build('gapafter');
  data.rows.slice(-2).forEach(r => { r.counts.missing_template = '8'; }); // 16 of 200 in the only long stretch, but in two rows
  assert.deepEqual(show(data), ['13:20-13:40 more']);
});

test('time missing inside an average breaks the stretch too', () => {
  const ask = { from: TO - 6 * 60 * MIN, to: TO, bucket: 300 };
  assert.deepEqual(show(build('failing', ask)), ['13:30-14:00 continues']);
  const holed = build('failing', ask), r = holed.rows.find(x => hm(Date.parse(x.start_utc)) === '13:45');
  r.covered_seconds = 240; r.windows = 4;
  assert.deepEqual(show(holed), ['13:30-13:45 more']); // never "better": 40% is still lost, in two rows only
  assert.equal(H.evidence(holed.rows).length, holed.rows.length - 1);
  // The newest average may just be filling. That is no hole, unless the service says time is missing in it.
  const filling = build('failing', { ...ask, to: TO + 5 * MIN, now: TO + 2 * MIN + 5000 });
  assert.equal(filling.rows.at(-1).covered_seconds, 120); assert.ok(H.evidence(filling.rows, filling.coverage.gaps).includes(filling.rows.at(-1)));
  const lost = [{ reason: 'missing', start_utc: new Date(TO + MIN).toISOString(), end_utc: new Date(TO + 2 * MIN).toISOString() }];
  assert.ok(!H.evidence(filling.rows, lost).includes(filling.rows.at(-1)));
});

test('coarser averages can hide a brief problem, and never invent a sustained one', () => {
  const data = build('blip', { from: TO - 24 * 60 * MIN, to: TO, bucket: 3600 });
  assert.deepEqual(codes(data), ['brief']);
  assert.deepEqual(codes(build('blip', { from: FROM, to: FROM + 20 * MIN })), ['no_problems']);
});

test('sums are exact, and contradicting counts give no share', () => {
  const big = H.sum(build('large').rows);
  assert.equal(big.octets, 2n ** 64n - 1n + 5900000n); assert.equal(big.records, 2n ** 53n + 1n + 11800n);
  const t = H.sum(build('contradictory').rows);
  assert.deepEqual([t.contradicts, t.accepted, t.bad, t.decoded], [true, null, null, null]);
  const ok = H.sum(build('recovered').rows);
  assert.deepEqual([ok.accepted, ok.bad, ok.decoded], [1200n, 120n, 1080n]);
});

test('fields: seen, not seen and not measurable are three things', () => {
  const state = name => Object.fromEntries(H.fields(H.sum(build(name).rows)).map(f => [f.key, f.state]));
  assert.deepEqual(state('healthy'), { ipv4: 'seen', ipv6: 'seen', vlan: 'seen', interfaces: 'seen', sampling: 'seen' });
  assert.equal(state('nosampling').sampling, 'not_seen');
  assert.ok(Object.values(state('norecords')).every(x => x === 'unmeasurable'));
  const f = H.fields(H.sum(build('healthy').rows)).find(x => x.key === 'sampling');
  assert.deepEqual([f.seen, f.whole], [246n, 12006n]); // options records carry it too
});

test('intervals keep every count, and unknown stays apart from zero', () => {
  for (const [minutes, bucket] of [[15, 0], [60, 0], [1440, 0], [10080, 300], [43200, 3600]]) {
    const data = build('gapafter', { from: TO - minutes * MIN, to: TO, bucket }), { step, list } = H.intervals(data.rows, TO - minutes * MIN, TO, bucket ? bucket * 1000 : MIN);
    assert.ok(list.length <= 31 && list.length >= 12, minutes + ': ' + list.length); assert.equal(step % (bucket * 1000 || MIN), 0);
    assert.equal(list.reduce((n, x) => n + x.datagrams, 0n), BigInt(data.totals.counts.datagrams));
  }
  const gap = H.intervals(build('gapafter').rows, FROM, TO).list.find(x => hm(x.from) === '13:45');
  assert.deepEqual([gap.known, gap.covered], [false, 0]);
  const idle = H.intervals(build('idle').rows, FROM, TO).list[0];
  assert.deepEqual([idle.known, idle.covered, idle.datagrams], [true, 1, 0n]);
  // A range that starts and ends off the grid, in its own first and last interval.
  const odd = H.intervals(build('healthy', { from: FROM + 3 * MIN, to: TO - 2 * MIN }).rows, FROM + 3 * MIN, TO - 2 * MIN).list;
  assert.deepEqual([odd[0].covered, odd.at(-1).covered, hm(odd[0].from), hm(odd.at(-1).to)], [1, 1, '13:03', '13:58']);
});

test('time that has not arrived yet is not reported as missing', () => {
  const now = TO + 20000, q = { from: FROM + 2 * MIN, to: TO + MIN }, data = build('healthy', { ...q, now });
  const end = O.settled(data, q);
  assert.equal(end, TO); assert.deepEqual(codes(data, end), ['no_problems']); assert.deepEqual(H.events(data, end).list, []);
});

test('a failure leads alone, and stale data does not repeat itself', () => {
  const data = build('failing');
  assert.deepEqual(H.findings({ problem: 'offline', freshness: data.freshness, data, end: TO }).map(f => f.code), ['offline']);
  const late = build('stale', { from: FROM + 40 * MIN, to: TO });
  assert.deepEqual(codes(late), ['data_stopped']);
  assert.deepEqual(H.findings({ freshness: late.freshness, data: late, end: TO, live: false }).map(f => f.code), ['data_stopped', 'range_unknown']);
});

test('a month of idle minutes is quick to judge', () => {
  const data = build('idle', { from: TO - 1440 * MIN, to: TO }), t = performance.now();
  assert.deepEqual(codes(data), ['idle']); assert.ok(performance.now() - t < 1000);
});

test('the pilot guide has every part that the page links to', () => {
  const guide = fs.readFileSync(path.join(__dirname, '../../../../docs/pilot.md'), 'utf8');
  const parts = [...guide.matchAll(/^#+ (.+)$/gm)].map(m => m[1].toLowerCase().replace(/[^\w\- ]/g, '').replace(/ /g, '-'));
  assert.ok(GUIDE.length); for (const part of GUIDE) assert.ok(parts.includes(part), part);
});

test('the overview speaks only for the newest evidence after a problem that is over', () => {
  const look = (name, change = x => x) => { const data = change(build(name)); return O.findings({ freshness: data.freshness, now: { data, q: O.windowsQuery(FROM, TO, data.rows[0]?.source_id, { ...status(name), sources: [] }) }, before: null, live: true }); };
  const [lead, ...rest] = look('recovered');
  assert.deepEqual([lead.code, hm(lead.ended), hm(lead.to), rest.length], ['nothing_unusual', '13:35', '14:00', 0]); assert.ok(lead.from >= lead.ended);
  assert.deepEqual(look('healthy'), [{ level: 'good', code: 'nothing_unusual' }]);
  assert.deepEqual(look('blip'), [{ level: 'good', code: 'nothing_unusual' }]); // brief, no limit crossed
  // Everything that is wrong or unknown now still leads, and says so itself.
  assert.equal(look('failing')[0].code, 'missing_templates');
  assert.equal(look('stale')[0].code, 'data_stopped');
  assert.ok(look('warmup').some(f => f.code === 'time_missing')); assert.ok(look('gapafter').every(f => f.code !== 'nothing_unusual'));
});

test('the overview calls nothing recovered without enough evidence from after the problem', () => {
  const look = (name, change) => { const data = build(name), q = O.windowsQuery(FROM, TO, data.rows[0].source_id, status(name)); change(data); return O.findings({ freshness: data.freshness, now: { data, q }, before: null, live: true }); };
  const since = (data, from, counts) => data.rows.filter(r => hm(Date.parse(r.start_utc)) >= from).forEach(r => Object.assign(r.counts, counts));
  const few = { datagrams: '1', rejected: '0', invalid: '0', missing_template: '0' };
  // The stretch after the gap has 10 datagrams. The newest judgement is null, which proves nothing.
  const little = look('gapafter', d => since(d, '13:50', few));
  assert.deepEqual(little.map(f => f.code), ['time_missing', 'recovery_unknown']); assert.equal(hm(little[1].ended), '13:40');
  // Enough good datagrams, but for a shorter time than the rule asks.
  assert.deepEqual(look('gapafter', d => d.rows.splice(-3)).map(f => f.code), ['time_missing', 'recovery_unknown']);
  // Without a gap, the newest evidence can still reach back into the problem. That is no all-clear either.
  // At 13:44 its share is already below the limit, and at 13:45 it is all from after the problem.
  const until = minute => look('recovered', d => { d.rows = d.rows.filter(r => Date.parse(r.start_utc) < FROM + minute * MIN); }).map(f => f.code);
  assert.deepEqual([43, 44, 45].map(until), [['recovery_unknown'], ['recovery_unknown'], ['nothing_unusual']]);
  // Silence after the problem keeps the problem itself in front.
  assert.equal(look('recovered', d => since(d, '13:35', { ...few, datagrams: '0' }))[0].code, 'missing_templates');
});

test('the largest answer is read a fixed number of times, not once per earlier row', () => {
  for (const problem of [() => 1, i => i % 2 * 2, i => i % 800 < 80 ? 90 : 0]) {
    const data = build('healthy'), { counts } = data.rows[0], iso = t => new Date(t).toISOString().replace('.000Z', 'Z'), n = 5000;
    let reads = 0;
    data.rows = Array.from({ length: n }, (_, i) => ({ source_id: data.rows[0].source_id, start_utc: iso(FROM + i * 1000), end_utc: iso(FROM + i * 1000 + 1000), covered_seconds: 1, get counts() { reads++; return { ...counts, datagrams: '100', invalid: String(problem(i)), missing_template: '0', rejected: '0' }; } }));
    H.events(data, FROM + n * 1000); const health = reads; reads = 0;
    O.findings({ freshness: data.freshness, now: { data, q: { from: FROM, to: FROM + n * 1000, body: {} } }, before: null, live: true });
    assert.ok(health < 150 * n && reads < 10 * n, 'reads per row: ' + health / n + ' and ' + reads / n);
  }
});
