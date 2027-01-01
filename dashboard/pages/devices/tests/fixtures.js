'use strict';
/* A synthetic read API for the device pages. Documentation addresses and .invalid names only.
   Every answer is counted from one list of flows, so rankings, entities and totals agree. */
const M = require('../model.js');
const MIN = 60000, NOW = Date.parse('2026-12-01T14:00:20Z'), T = Date.parse('2026-12-01T13:00:00Z');
const SOURCE = '00000000000000000000000000000001', SECOND = '00000000000000000000000000000002';
const at = m => T + m * MIN, iso = t => M.utc(t);
const name = (text, evidence, confidence, from, to) => ({ name: text, evidence, confidence, valid_from_utc: from === null ? null : iso(from), valid_to_utc: to === null ? null : iso(to) });
const is = (state, ...names) => ({ state, names });
const DAY = Date.parse('2026-12-01T00:00:00Z'), TEMP = '2001:db8::a1b2:c3d4:e5f6:1234';

// address: [busy minutes, identity]
const DEVICES = {
  '192.0.2.14': [[0, 60, 4], is('resolved', name('studio-mac.invalid', 'dhcp', 'high', DAY, at(600)))],
  '2001:db8::14': [[0, 60, 2], is('resolved', name('studio-mac.invalid', 'ptr', 'low', NOW, NOW + 5 * MIN))],                                       // dual stack, same name, no proof
  '192.0.2.32': [[0, 60, 2], is('conflict', name('media-server.invalid', 'dhcp', 'medium', DAY, at(600)), name('old-printer.invalid', 'ptr', 'low', NOW, NOW + 5 * MIN))],
  '192.0.2.61': [[2, 58, 2], is('conflict', name('tablet-a.invalid', 'dhcp', 'medium', DAY, at(25)), name('tablet-b.invalid', 'dhcp', 'medium', at(30), at(600)))], // reused by DHCP
  '192.0.2.98': [[5, 55, 1], is('resolved', name('living-room-tv.invalid', 'dhcp', 'high', at(20), at(600)))],                                         // earlier holder unknown
  '192.0.2.120': [[10, 50, 1], is('resolved', name('nas.example.invalid', 'ptr', 'low', NOW, NOW + 5 * MIN))],
  '192.0.2.130': [[3, 40, 1], is('resolved', name('old-laptop.invalid', 'dhcp', 'high', DAY, at(0)))],                                                  // lease ended before the traffic
  '192.0.2.140': [[0, 30, 1], is('unavailable')],
  '192.0.2.150': [[20, 45, 1], is('resolved', name('<img src=x onerror=alert(1)>', 'dhcp', 'high', DAY, at(600)))],                                        // untrusted text
  '192.0.2.160': [[30, 42, 1], is('resolved', name('kiosk.invalid', 'dhcp', 'medium', DAY, at(600)), name('kiosk-front.invalid', 'ptr', 'low', NOW, NOW + 5 * MIN))],
  [TEMP]: [[35, 50, 1], is('none')],
  '192.0.2.170': [[36, 44, 1], is('resolved', name('thermostat.invalid', 'dhcp', 'high', DAY, null))]                                                   // no end reported
};
const PEERS4 = ['198.51.100.42', '198.51.100.72', '203.0.113.19'], PEERS6 = ['2001:db8:1::3', '2001:db8:1::9'];

function build() {
  const out = [];
  Object.entries(DEVICES).forEach(([address, [[from, to, n]]], d) => {
    for (let m = from; m < to; m++) for (let i = 0; i < n * (address === '192.0.2.14' && m >= 40 && m < 45 ? 6 : 1); i++) {
      const k = m * 7 + i * 3 + d, peers = address.includes(':') ? PEERS6 : PEERS4, peer = peers[k % peers.length], back = k % 3 === 0;
      const packets = BigInt(1 + k % 40), bare = address === '192.0.2.120';                  // 192.0.2.120 never reports counters
      out.push({ t: at(m) + 1000 * (k % 59), src: back ? peer : address, dst: back ? address : peer, proto: k % 10 < 6 ? 6 : k % 10 < 9 ? 17 : 1,
        bytes: bare || k % 11 === 0 ? null : packets * 100n, packets: bare ? null : packets, sampled: k % 5 === 0 });
    }
  });
  out.push({ t: at(33), src: '192.0.2.14', dst: '192.0.2.14', proto: 1, bytes: 84n, packets: 1n, sampled: false });
  return out;
}
const FLOWS = build();

function sum(list) {
  const one = k => { const got = list.filter(f => f[k] !== null); return { value: got.length ? String(got.reduce((a, f) => a + f[k], 0n)) : null, reported_records: String(got.length) }; };
  return { records: String(list.length), bytes: one('bytes'), packets: one('packets') };
}
const sampling = list => { const n = list.filter(f => f.sampled).length; return { state: !list.length ? 'none' : !n ? 'unresolved' : n === list.length ? 'reported' : 'mixed', records_with_evidence: String(n) }; };

/* scenario: named (default), unnamed, names-off, aggregate, viewer, gaps, large, two-sources, error, signed-out, throttled */
function service(scenario = 'named', now = NOW) {
  const end = Math.floor(now / MIN) * MIN, sources = scenario === 'two-sources' ? [SOURCE, SECOND] : [SOURCE];
  let flows = FLOWS;
  if (scenario === 'large') flows = FLOWS.map((f, i) => i % 50 ? f : { ...f, bytes: 2n ** 53n + 1n, packets: 2n ** 64n - 1n });
  const hole = t => scenario === 'gaps' && t >= at(15) && t < at(19);
  const stored = flows.filter(f => !hole(f.t));
  const freshness = { state: 'fresh', newest_window_end_utc: iso(end), last_receipt_utc: iso(end), lag_seconds: (now - end) / 1000, stale_after_seconds: 180 };
  function coverage(from, to) {
    const gaps = [], add = (id, a, b, reason) => { a = Math.max(a, from); b = Math.min(b, to); if (b > a) gaps.push({ source_id: id, start_utc: iso(a), end_utc: iso(b), reason }); };
    if (scenario === 'gaps') add(SOURCE, at(15), at(19), 'missing');
    if (scenario === 'two-sources') add(SECOND, at(15), at(19), 'missing');
    for (const id of sources) add(id, end, Infinity, 'not_yet');
    const reasons = [...new Set(gaps.map(g => g.reason)), ...scenario === 'gaps' ? ['detail_loss'] : []];
    return { state: reasons.length ? 'partial' : 'complete', reasons, gaps, gaps_truncated: false };
  }
  function status() {
    const detail = { aggregate: 'disabled', viewer: 'not_permitted', error: 'unavailable' }[scenario] ?? 'available';
    return { now_utc: iso(now), freshness, sources: sources.map(source_id => ({ source_id, freshness })),
      capabilities: { summary_windows: 'available', rankings: detail, flows: detail, entities: detail, identity: scenario === 'names-off' ? 'disabled' : detail, export: scenario === 'viewer' ? 'not_permitted' : 'disabled' },
      retention: { summary_seconds: 2592000, detail_seconds: detail === 'available' ? 86400 : null },
      limits: { summary_range_seconds: 2592000, detail_range_seconds: 86400, windows_page: 5000, flows_page: 200, rankings: 100 } };
  }
  function match(body) {
    const from = Date.parse(body.range.from_utc), to = Date.parse(body.range.to_utc), q = body.filter ?? {}, hit = (nets, ...a) => !nets || a.some(x => nets.some(n => M.contains(n, x)));
    return stored.filter(f => f.t >= from && f.t < to && hit(q.address, f.src, f.dst) && hit(q.src_addr, f.src) && hit(q.dst_addr, f.dst) &&
      (!q.family || q.family.includes(f.src.includes(':') ? 6 : 4)) && (!q.protocol || q.protocol.includes(f.proto)));
  }
  function rankings(body) {
    const list = match(body), keys = new Map(), from = Date.parse(body.range.from_utc), to = Date.parse(body.range.to_utc);
    const put = (key, peer, f) => { const x = keys.get(key) ?? { flows: [], peers: new Set() }; x.flows.push(f); if (peer) x.peers.add(peer); keys.set(key, x); };
    for (const f of list) if (body.dimension === 'protocol') put(f.proto, null, f); else { put(f.src, f.dst, f); if (f.src !== f.dst) put(f.dst, f.src, f); }
    const items = [...keys].map(([key, x]) => ({ key, totals: sum(x.flows), peers: x.peers.size ? String(x.peers.size) : null, last_seen_utc: iso(Math.max(...x.flows.map(f => f.t))) }));
    const value = { records: i => BigInt(i.totals.records), bytes: i => i.totals.bytes.value === null ? -1n : BigInt(i.totals.bytes.value), packets: i => i.totals.packets.value === null ? -1n : BigInt(i.totals.packets.value),
      peers: i => BigInt(i.peers), last_seen: i => BigInt(Date.parse(i.last_seen_utc)) }[body.order_by ?? 'records'];
    items.sort((a, b) => { const x = value(a), y = value(b); return x > y ? -1 : x < y ? 1 : String(a.key) < String(b.key) ? -1 : 1; });
    return { range: body.range, dimension: body.dimension, items: items.slice(0, body.limit ?? 10), total_keys: String(items.length), totals: sum(list), without_key: '0', sampling: sampling(list), coverage: coverage(from, to), freshness };
  }
  function entities(body) {
    const a = body.entity.value, list = match({ range: body.range, filter: { address: [a] } }), from = Date.parse(body.range.from_utc), to = Date.parse(body.range.to_utc), size = (body.bucket_seconds ?? 300) * 1000;
    const series = [];
    for (let t = Math.floor(from / size) * size; t < Math.min(to, end); t += size) {
      let any = false;
      for (let m = Math.max(t, from); m < Math.min(t + size, to, end); m += MIN) any = any || !hole(m);
      const here = list.filter(f => f.t >= t && f.t < t + size);
      if (any) series.push({ start_utc: iso(t), end_utc: iso(t + size), as_source: sum(here.filter(f => f.src === a)), as_destination: sum(here.filter(f => f.dst === a)) });
    }
    const identity = scenario === 'names-off' ? is('disabled') : scenario === 'unnamed' ? is('none') : DEVICES[a]?.[1] ?? is('disabled'); // peers are outside the approved networks
    return { range: body.range, entity: { kind: 'address', value: a, family: a.includes(':') ? 6 : 4 }, identity, first_seen_utc: list.length ? iso(Math.min(...list.map(f => f.t))) : null,
      last_seen_utc: list.length ? iso(Math.max(...list.map(f => f.t))) : null, as_source: sum(list.filter(f => f.src === a)), as_destination: sum(list.filter(f => f.dst === a)), series,
      bucket_seconds: body.bucket_seconds ?? 300, sampling: sampling(list), coverage: coverage(from, to), freshness };
  }
  // {status, data, retry} for one request
  return function answer(op, body) {
    if (scenario === 'signed-out') return { status: 401, data: { error: 'sign_in_required' } };
    if (scenario === 'throttled') return { status: 429, data: { error: 'too_many_requests' }, retry: '30' };
    if (op === 'status') return { status: 200, data: status() };
    if (scenario === 'aggregate' || scenario === 'viewer') return { status: 403, data: { error: 'forbidden' } };
    if (scenario === 'error') return { status: 503, data: { error: 'unavailable' } };
    return { status: 200, data: op === 'rankings/query' ? rankings(body) : entities(body) };
  };
}
module.exports = { service, DEVICES, FLOWS, NOW, T, TEMP, SOURCE, SECOND, at, iso, name, is };
