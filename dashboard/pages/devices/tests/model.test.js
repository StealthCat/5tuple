'use strict';
const test = require('node:test'), assert = require('node:assert/strict');
const M = require('../model.js'), X = require('./fixtures.js');
const Chart = require('../../../charts/model.js');
const { at, name, is, NOW } = X, HOUR = { from: at(0), to: at(60) }, DAY = at(-780);
const ask = (scenario, op, body) => X.service(scenario)(op, body).data;
const range = { from_utc: X.iso(at(0)), to_utc: X.iso(at(60)) };
const entity = (value, scenario, bucket_seconds = 60) => ask(scenario, 'entities/query', { range, entity: { kind: 'address', value }, bucket_seconds });
const rank = (body, scenario) => ask(scenario, 'rankings/query', { range, limit: 100, ...body });
const judge = (a, scenario) => M.assess(entity(a, scenario).identity, HOUR, NOW);

test('a name is a heading only if high-confidence evidence with both dates covers the whole range', () => {
  const lease = (c, from, to, e = 'dhcp') => M.assess(is('resolved', name('a.invalid', e, c, from, to)), HOUR, NOW);
  for (const e of ['dhcp', 'inventory']) assert.deepEqual([lease('high', at(0), at(60), e).code, lease('high', at(0), at(60), e).heading], ['held', 'a.invalid']);
  for (const [got, code] of [[lease('medium', DAY, at(600)), 'likely'], [lease('low', DAY, at(600)), 'likely'], [lease('high', at(0) + 1, at(600)), 'partly'], [lease('high', DAY, at(60) - 1), 'partly'],
    [lease('high', DAY, at(0)), 'other_time'], [lease('high', at(60), at(600)), 'other_time'], [lease('high', DAY, at(600), 'ptr'), 'current_label'], [lease('high', DAY, at(600), 'guess'), 'current_label']]) {
    assert.equal(got.code, code); assert.equal(got.heading, null, code);
  }
});
test('a date that was not reported proves nothing, but can still rule a name out', () => {
  for (const e of ['dhcp', 'inventory']) for (const [from, to, code] of [[DAY, null, 'undated'], [null, at(600), 'undated'], [null, null, 'undated'], [at(20), null, 'undated'], [at(60), null, 'other_time'], [null, at(0), 'other_time']]) {
    const got = M.assess(is('resolved', name('a', e, 'high', from, to)), HOUR, NOW); assert.deepEqual([got.code, got.heading], [code, null], [e, from, to].join());
  }
  const both = M.assess(is('resolved', name('old', 'dhcp', 'high', DAY, at(0)), name('now', 'dhcp', 'high', DAY, null)), HOUR, NOW);
  assert.deepEqual([both.code, both.main.name], ['undated', 'now']);
});
test('every other state falls back to the address', () => {
  for (const [identity, code] of [[is('disabled'), 'off'], [is('unavailable'), 'failed'], [is('none'), 'unnamed'], [is('resolved'), 'unreadable'], [{ state: 'new', names: [name('a', 'dhcp', 'high', DAY, null)] }, 'unreadable'],
    [null, 'unreadable'], [{ state: 'resolved', names: [{ name: 5 }, null] }, 'unreadable']]) {
    const got = M.assess(identity, HOUR, NOW); assert.deepEqual([got.code, got.heading], [code, null]);
  }
});
test('reassigned and conflicting are told apart', () => {
  assert.equal(judge('192.0.2.61').code, 'reassigned'); assert.equal(judge('192.0.2.32').code, 'conflict');
  const two = (aTo, bFrom, b = 'b') => M.assess(is('conflict', name(b, 'dhcp', 'medium', bFrom, null), name('a', 'dhcp', 'medium', DAY, aTo)), HOUR, NOW).code;
  assert.equal(two(at(20), at(20)), 'reassigned'); assert.equal(two(at(21), at(20)), 'conflict'); assert.equal(two(null, at(20)), 'conflict'); assert.equal(two(at(20), at(30), 'a'), 'conflict');
});
test('each synthetic device gets the verdict it was made for', () => {
  const got = Object.fromEntries(Object.keys(X.DEVICES).map(a => [a, judge(a).code]));
  assert.deepEqual(got, { '192.0.2.14': 'held', '2001:db8::14': 'current_label', '192.0.2.32': 'conflict', '192.0.2.61': 'reassigned', '192.0.2.98': 'partly', '192.0.2.120': 'current_label', '192.0.2.130': 'other_time',
    '192.0.2.140': 'failed', '192.0.2.150': 'held', '192.0.2.160': 'likely', '192.0.2.170': 'undated', [X.TEMP]: 'unnamed' });
  for (const a of Object.keys(X.DEVICES)) { assert.equal(judge(a, 'unnamed').code, 'unnamed'); assert.equal(judge(a, 'names-off').code, 'off'); }
});
test('the same lease proves a shorter range but not the whole hour', () => {
  const lease = is('resolved', name('tv', 'dhcp', 'high', at(20), at(600)));
  assert.equal(M.assess(lease, { from: at(25), to: at(50) }, NOW).code, 'held'); assert.equal(M.assess(lease, { from: at(5), to: at(50) }, NOW).code, 'partly');
});
test('addresses that share a name stay separate rows', () => {
  const named = a => entity(a).identity.names[0].name, rows = M.directory(rank({ dimension: 'address' }), {}).rows;
  assert.equal(named('192.0.2.14'), named('2001:db8::14'));
  for (const a of ['192.0.2.14', '2001:db8::14', X.TEMP]) assert.equal(rows.filter(r => r.address === a).length, 1);
});
test('addresses are parsed as the contract does', () => {
  for (const a of ['192.0.2.1', '::', '::1', '2001:db8::', '2001:DB8:0:0:0:0:0:8', '2001:db8::192.0.2.1']) assert.ok(M.parseAddress(a), a);
  for (const a of ['', '192.0.2', '192.0.2.256', '192.0.2.01', '1.2.3.4.5', '::ffff:192.0.2.1', '::ffff:c000:201', 'fe80::1%eth0', '1::2::3', '1:2:3:4:5:6:7', '1:2:3:4:5:6:7:8:9', '1:2:3:4:5:6:7::8', ':1', '12345::', 'nas', null, ' 192.0.2.1']) assert.equal(M.parseAddress(a), null, String(a));
  for (const p of ['192.0.2.0/24', '0.0.0.0/0', '2001:db8::/32', '::/0', '192.0.2.7/32', '192.0.2.7']) assert.ok(M.parsePrefix(p), p);
  for (const p of ['192.0.2.1/24', '192.0.2.0/33', '192.0.2.0/024', '192.0.2.0/', '/24', '2001:db8::1/64', '::/129', '1.2.3.0/24/1']) assert.equal(M.parsePrefix(p), null, p);
  assert.ok(M.sameAddress('2001:db8::8', '2001:DB8:0:0:0:0:0:8')); assert.ok(M.contains('2001:db8::/64', X.TEMP));
  assert.ok(!M.contains('192.0.2.0/25', '192.0.2.160')); assert.ok(!M.contains('0.0.0.0/0', '::1')); assert.ok(!M.contains('::/0', '192.0.2.1'));
});
test('only an allowed account on a site with detail may ask', () => {
  for (const [s, want] of [['named', 'available'], ['names-off', 'available'], ['aggregate', 'disabled'], ['viewer', 'not_permitted'], ['error', 'unavailable']]) assert.equal(M.access(ask(s, 'status')), want);
  const s = ask('named', 'status'); s.capabilities.entities = 'not_permitted'; assert.equal(M.access(s), 'not_permitted'); s.capabilities.entities = 'later'; assert.equal(M.access(s), 'unavailable');
});
test('ranges stay within 24 hours and retention', () => {
  const s = ask('named', 'status');
  assert.deepEqual(M.range(s, at(0), at(60)), { from: at(0), to: at(60), shortened: false, bucket: 60, body: range });
  const day = M.range(s, at(-1380), at(60)); assert.equal(day.shortened, true); assert.equal(day.from, at(-1377)); assert.equal(day.bucket, 300);
  assert.equal(M.range(s, at(-1381), at(60)).problem, 'range'); assert.equal(M.range(s, at(-3000), at(-2000)).problem, 'expired');
});
test('a network keeps its own addresses, with complete counts', () => {
  const all = M.directory(rank({ dimension: 'address' }), {}), filter = { address: ['192.0.2.0/24'] }, net = M.directory(rank({ dimension: 'address', filter }), filter);
  assert.ok(net.rows.length && net.rows.every(r => r.address.startsWith('192.0.2.'))); assert.ok(net.outside > 0);
  assert.deepEqual(net.rows, all.rows.filter(r => r.address.startsWith('192.0.2.')));
});
test('a counter nobody reported is unknown, and large ones are exact', () => {
  const bare = M.directory(rank({ dimension: 'address' }), {}).rows.find(r => r.address === '192.0.2.120');
  assert.ok(bare.records > 0n); assert.deepEqual(bare.bytes, { value: null, reported: 0n });
  const want = X.FLOWS.map((f, i) => i % 50 ? f : { ...f, packets: 2n ** 64n - 1n }).filter(f => f.src === '192.0.2.14' || f.dst === '192.0.2.14');
  const row = M.directory(rank({ dimension: 'address' }, 'large'), {}).rows.find(r => r.address === '192.0.2.14');
  assert.equal(row.packets.value, want.reduce((a, f) => a + f.packets, 0n)); assert.ok(row.packets.value > 2n ** 64n);
});
test('one device replaces the network and keeps the other filters', () => {
  assert.deepEqual(M.scope({ address: ['192.0.2.0/24'], protocol: [6] }, '192.0.2.14'), { filter: { protocol: [6], address: ['192.0.2.14'] }, dropped: false, narrowed: true });
  assert.equal(M.scope({ address: ['192.0.2.0/24'] }, '198.51.100.42').dropped, true); assert.equal(M.scope({}, '192.0.2.14').narrowed, false);
});
test('peers leave out the device itself, also in another spelling', () => {
  const p = M.peers(rank({ dimension: 'address', filter: { address: ['2001:db8::14'] } }), '2001:DB8:0::14');
  assert.ok(p.list.length); assert.ok(p.list.every(x => x.key !== '2001:db8::14')); assert.equal(p.more, 0n);
});
test('the timeline adds up, in every bucket size and direction', () => {
  for (const size of [60, 300, 3600]) for (const side of ['both', 'source', 'destination']) {
    const e = entity('192.0.2.14', 'named', size), t = M.timeline(e, HOUR, [X.SOURCE], side), sum = t.rows.reduce((a, r) => a + r.count, 0n), all = M.totals(e);
    assert.equal(sum, { both: all.records, source: all.sent, destination: all.received }[side]); assert.equal(t.rows.reduce((a, r) => a + r.seconds, 0), 3600);
  }
  // One record goes from the address to itself and counts for both directions.
  assert.equal(M.totals(entity('192.0.2.14')).records - BigInt(rank({ dimension: 'protocol', filter: { address: ['192.0.2.14'] } }).totals.records), 1n);
});
test('missing time is not idle time', () => {
  const e = entity('192.0.2.14', 'gaps', 300), t = M.timeline(e, HOUR, [X.SOURCE], 'both'), row = t.rows.find(r => r.start === at(15));
  assert.equal(row.seconds, 60); assert.deepEqual(t.missing, [{ start: at(15), end: at(19) }]);
  const fine = M.timeline(entity('192.0.2.14', 'gaps'), HOUR, [X.SOURCE], 'both'); assert.ok(!fine.rows.some(r => r.start >= at(15) && r.start < at(19)));
  const points = Chart.build(Chart.prepare(fine.rows), at(0), at(60), 0, HOUR); assert.deepEqual(points.filter(p => p.gap).map(p => [p.start, p.end]), [[at(15), at(19)]]);
  assert.ok(M.timeline(entity('192.0.2.130'), HOUR, [X.SOURCE], 'both').rows.some(r => r.count === 0n), 'measured idle stays zero');
});
test('with two sources, a hole in one is uneven and not unknown', () => {
  const e = entity('192.0.2.14', 'two-sources'), t = M.timeline(e, HOUR, [X.SOURCE, X.SECOND], 'both');
  assert.deepEqual(t.missing, []); assert.equal(t.uneven, true); assert.equal(t.rows.length, 60);
});
test('the newest minute may still be on its way, and edges are not missing', () => {
  const body = { range: { from_utc: X.iso(at(2)), to_utc: X.iso(at(61)) }, entity: { kind: 'address', value: '192.0.2.14' }, bucket_seconds: 300 }, span = { from: at(2), to: at(61) };
  const t = M.timeline(ask('named', 'entities/query', body), span, [X.SOURCE], 'both'); assert.equal(t.to, at(60)); assert.equal(t.rows[0].seconds, 180);
  const points = Chart.build(Chart.prepare(t.rows), t.from, t.to, 0, { from: t.from, to: t.to }); assert.ok(!points.some(p => p.gap || p.inside)); assert.equal(points[0].average, '5 min average');
  const late = ask('named', 'entities/query', body); late.freshness.state = 'stale'; assert.equal(M.timeline(late, span, [X.SOURCE], 'both').to, at(61));
});

test('a range is known fully, partly or not at all', () => {
  const whole = { shortened: false }, known = (state, reasons, range = whole) => M.known({ state, reasons }, range);
  assert.equal(known('complete', []), 'all');
  for (const r of ['not_yet', 'missing', 'expired', 'detail_loss']) assert.equal(known('partial', [r]), 'part');
  assert.equal(known('partial', []), 'part'); assert.equal(known('complete', ['not_yet']), 'part');
  assert.equal(known('complete', [], { shortened: true }), 'part'); // the chosen start is no longer kept
  for (const range of [whole, { shortened: true }]) assert.equal(known('none', ['missing'], range), 'none');
});
