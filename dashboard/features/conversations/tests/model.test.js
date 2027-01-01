const { test } = require('node:test');
const assert = require('node:assert/strict');
const { build, project, stats, MAX } = require('../model.js');
const { row, input, mixed, many, range, peer } = require('./fixtures.js');
test('a symmetric pair stays distinct from the same ports in a different source', () => {
  const a = row('left'),
    b = row('right', {}, true);
  const other = { ...row('other', {}, true), source_id: '3'.repeat(32) };
  const [pair, one] = build(input([other, b, a])).peers[0].groups;
  assert.equal(pair.twoWay, true);
  assert.equal(pair.totals.bytes, 200n);
  assert.equal(one.twoWay, false);
  assert.deepEqual(one.toFocus, [other]);
});
test('reverse sockets, asymmetric reports, exact IDs and unscaled deltas', () => {
  const model = build(mixed()),
    p = model.peers.find((p) => p.key === peer);
  assert.equal(p.groups.length, 4);
  const g = p.groups.find((g) => g.twoWay);
  assert.deepEqual(
    g.rows.map((r) => r.id),
    ['fixture-a', 'fixture-b', 'fixture-c']
  );
  assert.equal(g.fromFocus.length, 1);
  assert.equal(g.toFocus.length, 2);
  assert.deepEqual(g.totals, {
    records: 3,
    bytes: 18446744073709551617n,
    bytesReported: 2,
    packets: 2n,
    packetsReported: 2,
    sampled: 1
  });
  assert.equal(model.partial, true);
  assert.equal(p.groups.find((g) => g.caution).rows[0].id, 'fixture-f');
  assert.equal(p.groups.filter((g) => g.twoWay).length, 1);
});
test('port zero, unknown, absent, ICMP, protocol, source and NAT do not imply a pair', () => {
  const missing = row('missing', {}, true);
  delete missing.flow.dst_port;
  const icmp = row('icmp', { protocol: 1 });
  delete icmp.flow.src_port;
  delete icmp.flow.dst_port;
  const rows = [
    row('zero', { src_port: 0 }),
    row('unknown', { dst_port: 'unknown' }, true),
    missing,
    icmp,
    row('udp', { protocol: 17 }, true),
    row('nat', { nat_evidence: 'unknown' }, true),
    { ...row('other', {}, true), source_id: '2'.repeat(32) }
  ];
  const p = build(input(rows)).peers[0];
  assert.equal(p.groups.length, rows.length);
  assert.ok(p.groups.every((g) => !g.twoWay));
  assert.equal(p.groups.filter((g) => g.caution).length, 4);
  const exact = build(input([row('z', { src_port: 0 }), row('zr', { dst_port: 0 }, true)]));
  assert.ok(exact.peers[0].groups[0].twoWay);
});
test('inclusive start, exclusive end with nanosecond precision and late receipt', () => {
  const rows = ['2026-12-01T13:00:00Z', range.from_utc, '2026-12-01T13:59:59.999999999Z', range.to_utc].map(
    (t, i) => row(i, {}, i > 1, t)
  );
  const a = build(input(rows)),
    b = build(input(rows, { range: { from_utc: range.to_utc, to_utc: '2026-12-01T15:00:00Z' } }));
  assert.deepEqual(
    a.peers[0].rows.map((r) => r.id),
    ['fixture-1', 'fixture-2']
  );
  assert.deepEqual(
    b.peers[0].rows.map((r) => r.id),
    ['fixture-3']
  );
});
test('IPv6 canonical equivalents and caps on partial visibility', () => {
  const f = { family: 6, src_addr: '2001:db8::1', dst_addr: '2001:db8::2' };
  const r = { family: 6, src_addr: '2001:0db8::2', dst_addr: '2001:db8:0:0:0:0:0:1' };
  const m = build(input([row('a', f), row('b', r, true)], { focus: '2001:DB8::1', next_cursor: 'opaque' }));
  assert.ok(m.morePages && m.partial && m.peers[0].groups[0].twoWay);
});
test('no fabricated peer for a missing address or loopback, and no duplicate counting', () => {
  const a = row('a', { bytes_delta: 'unknown', bytes_total: '9000' });
  const m = build(input([a, a, row('b', { dst_addr: 'unknown' }), row('c', { dst_addr: a.flow.src_addr })]));
  assert.equal(m.totals.records, 1);
  assert.equal(m.unresolved.length, 2);
  assert.equal(m.totals.bytes, null);
  assert.throws(() => build(input([a, row('a')])), /Conflicting/);
});
test('4096 peers, deterministic top-N, stable list sort and exact remainder', () => {
  const data = many(),
    m = build(data),
    rev = build({ ...data, rows: data.rows.slice().reverse() });
  for (const field of ['records', 'bytes', 'packets']) {
    const coords = (p) => p.graph.map((n) => [n.peer.key, n.x, n.y]);
    const all = project(m, 999, field);
    assert.equal(all.graph.length, MAX);
    assert.equal(all.other.length, 4096 - MAX);
    assert.deepEqual(coords(all), coords(project(rev, MAX, field)));
    for (const n of [3, 6, 12]) {
      const p = project(m, n, field);
      assert.deepEqual(coords(p), coords(all).slice(0, n));
      for (const order of ['peer', 'bytes', 'packets', 'records']) {
        assert.deepEqual(stats(p.list(order, true).flatMap((x) => x.rows)), p.shown);
        assert.deepEqual(stats(p.graph.flatMap((x) => x.peer.rows)), p.shown);
      }
      assert.equal(p.shown.records + p.remaining.records, m.totals.records);
      assert.equal(p.shown.bytes + p.remaining.bytes, m.totals.bytes);
      assert.equal(p.shown.packets + p.remaining.packets, m.totals.packets);
    }
  }
});
