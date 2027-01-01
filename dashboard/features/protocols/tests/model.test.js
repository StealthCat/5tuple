'use strict';
const { test } = require('node:test'), assert = require('node:assert/strict');
const P = require('../model.js'), F = require('./fixtures.js');
const ask = (s, log) => (op, body) => s.api[op](body), request = (filter = {}) => ({ range: F.HOUR, filter });
const t = (records, bytes, reported, packets, counted = records) => ({ records: BigInt(records), bytes: { value: bytes === null ? null : BigInt(bytes), reported: BigInt(reported) }, packets: { value: BigInt(packets), reported: BigInt(counted) } });
const port = (o, protocol, n) => o.ports.find(g => g.protocol === protocol).items.find(i => i.key === n)?.totals;

test('totals by protocol and port, written by hand', async () => {
  const o = await P.overview(ask(F.service()), request()), by = Object.fromEntries(o.protocols.items.map(i => [i.key, i.totals]));
  assert.deepEqual(o.protocols.totals.records, 27n); assert.equal(o.changed, false);
  assert.deepEqual(Object.fromEntries(Object.entries(by).map(([k, v]) => [k, v.records])), { 1: 1n, 6: 10n, 17: 7n, 47: 1n, 50: 1n, 58: 2n, 132: 1n, 200: 1n });
  assert.deepEqual(o.protocols.none, { records: 3n, totals: t(3, 100, 2, 3) }); // absent, unknown and unsupported together
  // The same number on three transports stays three entries.
  assert.deepEqual(port(o, 6, 443), t(3, 3000, 2, 35)); assert.deepEqual(port(o, 17, 443), t(2, 1000, 2, 10)); assert.deepEqual(port(o, 132, 443), t(1, 30, 1, 1));
  assert.deepEqual(port(o, 6, 53), t(1, 90, 1, 2)); assert.deepEqual(port(o, 17, 53), t(2, 60, 2, 1));
  assert.deepEqual(port(o, 6, 2222), t(2, 18446744073709551615n + 9007199254740993n, 2, 18446744073709551616n));
  assert.equal(port(o, 6, 0).records, 1n); assert.equal(port(o, 6, 50001).records, 1n);
  assert.deepEqual(o.ports.map(g => [g.protocol, g.none.records]), [[6, 1n], [17, 2n], [132, 0n]]);
  assert.deepEqual(o.ports[1].none.totals, t(2, 83, 2, 2));
  assert.equal(by[200].bytes.value, null); // not reported, not zero
});

test('names: the protocol is reported, a port name is only tentative, an application never appears', () => {
  const levels = pick => P.evidence(pick).map(e => e.level + ' ' + e.code);
  assert.equal(P.label({ protocol: 58 }), 'ICMPv6'); assert.equal(P.label({ protocol: 200 }), 'Protocol 200'); assert.equal(P.label({ protocol: null }), 'Protocol not identified');
  assert.equal(P.label({ protocol: 6, port: 443 }), 'TCP 443'); assert.equal(P.label({ protocol: 17, port: null }), 'UDP, no port reported'); assert.equal(P.label({ protocol: 6, port: 0 }), 'TCP 0');
  assert.deepEqual([P.portName(6, 514), P.portName(17, 514)], ['shell', 'syslog']);
  for (const [a, b] of [[6, 2222], [17, 80], [6, 50001], [6, 0], [132, 443], [58, 443], [200, 443], [6, 'constructor'], ['constructor', 443]]) assert.equal(P.portName(a, b), null);
  assert.deepEqual(levels({ protocol: 6, port: 443 }), ['reported protocol', 'reported port', 'tentative name', 'unsupported application']);
  assert.deepEqual(levels({ protocol: 6, port: 2222 }), ['reported protocol', 'reported port', 'unsupported application']);
  assert.deepEqual(levels({ protocol: 58 }), ['reported protocol', 'unsupported application']);
  assert.deepEqual(levels({ protocol: 17, port: null }), ['reported protocol', 'missing port', 'unsupported application']);
  assert.deepEqual(levels({ protocol: null }), ['missing protocol', 'unsupported application']);
  assert.deepEqual(P.APPLICATION, { state: 'unsupported', name: null });
});

test('ports are only asked for where they exist, one request at a time', async () => {
  const s = F.service(), o = await P.overview(ask(s), request({ family: [4, 6] }), 'bytes');
  assert.deepEqual(s.log.map(c => [c.body.dimension, c.body.filter.protocol?.[0], c.body.order_by]), [['protocol', undefined, 'bytes'], ['dst_port', 6, 'bytes'], ['dst_port', 17, 'bytes'], ['dst_port', 132, 'bytes']]);
  assert.ok(s.log.every(c => c.body.filter.family)); assert.equal(s.most, 1);
  assert.deepEqual(o.ports[0].items.slice(0, 2).map(i => i.key), [2222, 50001]);
});

test('every entry and its drill-down match the explorer exactly', async () => {
  for (const filter of [{}, { family: [6] }, { protocol: [6, 17], dst_port: [443, 53] }, { address: [F.A] }, { port: [443] }]) {
    const s = F.service(), o = await P.overview(ask(s), request(filter)), flows = async f => P.read((await s.api.flows({ range: F.HOUR, ...Object.keys(f).length && { filter: f } })).data.totals);
    assert.ok(P.same(await flows(filter), o.protocols.totals));
    for (const g of [{ items: o.protocols.items.map(i => ({ ...i, pick: { protocol: i.key } })) }, ...o.ports.map(g => ({ items: g.items.map(i => ({ ...i, pick: { protocol: g.protocol, port: i.key } })) }))])
      for (const i of g.items) assert.ok(P.same(await flows(P.pivot(i.pick, filter).filter), i.totals), P.label(i.pick) + JSON.stringify(filter));
  }
  const active = { protocol: [6, 17], port: [443] }, out = P.pivot({ protocol: 6, port: 53 }, active, { side: 'dst_addr', address: F.X });
  assert.deepEqual(out, { filter: { protocol: [6], port: [443], dst_port: [53], dst_addr: [F.X] } }); assert.deepEqual(active, { protocol: [6, 17], port: [443] });
  assert.deepEqual(P.pivot({ protocol: null }), { filter: null, why: 'protocol_missing' }); assert.deepEqual(P.pivot({ protocol: 6, port: null }), { filter: null, why: 'port_missing' });
});

test('a list that is cut off keeps its remainder, without guessing', async () => {
  const o = await P.overview(ask(F.service(F.flows(), { cap: 2 })), request()), [tcp, udp] = o.ports;
  assert.deepEqual([tcp.keysLeft, tcp.other.records, tcp.none.records], [4n, 4n, 1n]);
  assert.equal(tcp.none.totals, null); assert.equal(tcp.other.totals, null); // the service gives no bytes for them apart
  assert.deepEqual(tcp.rest.records, 5n); assert.equal(tcp.rest.bytes.value, 9000n + 90n + 11n + 5n + 40n);
  assert.deepEqual([udp.keysLeft, udp.other.records, udp.none.records], [1n, 1n, 2n]);
  assert.deepEqual([o.protocols.other.records, o.protocols.none.records], [7n, 3n]);
  const only = F.flows().filter(f => f.flow.protocol === 6 && typeof f.flow.dst_port === 'number'), cut = (await P.overview(ask(F.service(only, { cap: 2 })), request())).ports[0];
  assert.equal(cut.none.records, 0n); assert.deepEqual(cut.other.totals, cut.rest); // nothing without a port, so "other" is exact
});

test('a remainder without reported bytes is not reported, not zero', async () => {
  const o = await P.overview(ask(F.service(F.flows([[1, F.A, F.X, { protocol: 6, dst_port: 443, bytes_delta: '9', packets_delta: '1' }], [2, F.A, F.X, { protocol: 'unknown', packets_delta: '1' }]]))), request());
  assert.deepEqual(o.protocols.none.totals, t(1, null, 0, 1));
});

test('answers that contradict themselves are refused', async () => {
  const good = (await F.service().api.rankings({ range: F.HOUR, dimension: 'protocol', limit: 100 })).data, bad = change => { const r = structuredClone(good); change(r); assert.throws(() => P.split(r), TypeError); };
  P.split(good);
  bad(r => { r.without_key = '4'; }); bad(r => { r.without_key = '2'; }); bad(r => { r.total_keys = '3'; }); bad(r => { r.total_keys = '9'; }); bad(r => { r.totals.records = '20'; });
  bad(r => { r.items[1].key = r.items[0].key; }); bad(r => { r.totals.bytes.value = '1'; }); bad(r => { r.totals.bytes.value = null; }); bad(r => { r.totals.records = 27; }); bad(r => { r.items[0].totals.packets.reported_records = '99'; });
});

test('data that changes between answers is read again once, then marked', async () => {
  const late = F.flows([[30, F.A, F.X, { protocol: 6, dst_port: 443, packets_delta: '1' }]]).map(f => ({ ...f, id: 'late-0001' }));
  for (const [times, changed] of [[1, false], [9, true]]) {
    const s = F.service(), more = F.service([...F.flows(), ...late]);
    let n = 0;
    const o = await P.overview((op, body) => (body.dimension === 'dst_port' && body.filter.protocol[0] === 6 && n++ < times ? more : s).api[op](body), request());
    assert.equal(o.changed, changed); assert.equal(n, 2);
  }
});

test('trend: buckets add up, missing time is not zero', async () => {
  const s = F.service(F.flows().filter(f => !/T13:3[0-9]/.test(f.observed_utc)), { gaps: [[30, 37], [40, 45]] }), go = (pick, n) => P.trend(ask(s), request(), pick, n);
  const tcp = await go({ protocol: 6 }, 10n);
  assert.deepEqual(tcp.points.map(p => p.records), [3n, 3n, 4n, 0n, 0n, 0n, null, 0n, null, 0n, 0n, 0n]); assert.equal(tcp.changed, false); assert.equal(s.most, 1);
  assert.deepEqual([tcp.points[6].seconds, tcp.points[7].seconds, tcp.points[0].seconds], [0, 180, 300]);
  assert.deepEqual((await go({ protocol: 6, port: 443 }, 3n)).points.map(p => p.records).slice(0, 3), [2n, 0n, 1n]);
  assert.deepEqual((await go({ protocol: null }, 3n)).points.map(p => p.records), [0n, 0n, 0n, 0n, 3n - 1n, 0n, null, 0n, null, 0n, 0n, 1n]); // no filter exists, so counted from without_key
  assert.equal((await go({ protocol: 17, port: null }, 2n)).points[2].records, 2n); assert.equal((await go({ protocol: 6 }, 11n)).changed, true);
  const r = (from, to) => P.buckets({ from_utc: from, to_utc: to }), day = r('2026-12-01T00:00:00Z', '2026-12-02T00:00:00Z'), odd = r('2026-12-01T00:00:00Z', '2026-12-01T00:13:00Z');
  assert.equal(day.length, 12); assert.deepEqual(odd.map(b => (b.to - b.from) / P.MIN), [2, 2, 2, 2, 2, 2, 1]);
  const gap = (a, b) => ({ start_utc: new Date(a * P.MIN).toISOString(), end_utc: new Date(b * P.MIN).toISOString() });
  assert.equal(P.covered({ state: 'partial', gaps: [gap(1, 3), gap(2, 4), gap(8, 20)] }, 0, 10 * P.MIN), 5 * P.MIN); // two sources, overlapping
});

test('endpoints: each side adds up by itself', async () => {
  const s = F.service(), e = await P.endpoints(ask(s), request(), { protocol: 6, port: 443 });
  assert.deepEqual(e.src_addr.items.map(i => [i.key, i.totals.records]), [[F.A, 1n], [F.B, 1n], [F.C, 1n]]); assert.deepEqual(e.dst_addr.items.map(i => [i.key, i.totals.records]), [[F.X, 2n], [F.Z, 1n]]);
  assert.equal(s.most, 1); assert.deepEqual(await P.endpoints(ask(s), request(), { protocol: null }), { why: 'protocol_missing' }); assert.equal(s.log.length, 2);
});

test('failures stop the sequence and keep their kind', async () => {
  const s = F.service(F.flows(), { before: (op, b) => b.dimension === 'dst_port' ? { ok: false, kind: 'signed_out', retryAfter: null } : undefined });
  await assert.rejects(P.overview(ask(s), request()), e => e.answer.kind === 'signed_out'); assert.equal(s.log.length, 2);
});
