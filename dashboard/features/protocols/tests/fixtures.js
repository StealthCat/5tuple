// Synthetic flow v1 records, documentation addresses only, and a small stand-in for the v1 service that answers from them.
// It shares no code with the model.
const FlowFixtures = (() => {
  'use strict';
  const T = Date.UTC(2026, 11, 1, 13), MIN = 60000, SOURCE = '0'.repeat(31) + '1', HOUR = { from_utc: '2026-12-01T13:00:00Z', to_utc: '2026-12-01T14:00:00Z' };
  const A = '192.0.2.14', B = '192.0.2.32', C = '2001:db8::8', X = '198.51.100.42', Y = '203.0.113.19', Z = '2001:db8:1::3';
  const BIG = '18446744073709551615', ODD = '9007199254740993';
  // minute, source, destination, fields. Omitted means absent.
  const LIST = [
    [1, A, X, { protocol: 6, src_port: 50001, dst_port: 443, bytes_delta: '1000', packets_delta: '10' }],
    [2, B, X, { protocol: 6, src_port: 50002, dst_port: 443, bytes_delta: '2000', packets_delta: '20' }],
    [14, C, Z, { protocol: 6, src_port: 50003, dst_port: 443, packets_delta: '5' }], // bytes not reported
    [3, A, X, { protocol: 17, src_port: 50004, dst_port: 443, bytes_delta: '700', packets_delta: '7' }], // same port, other transport
    [31, C, Z, { protocol: 17, src_port: 50005, dst_port: 443, bytes_delta: '300', packets_delta: '3' }],
    [4, A, Y, { protocol: 6, src_port: 50006, dst_port: 53, bytes_delta: '90', packets_delta: '2' }],
    [5, A, Y, { protocol: 17, src_port: 50007, dst_port: 53, bytes_delta: '60', packets_delta: '1' }],
    [6, B, Y, { protocol: 17, src_port: 50008, dst_port: 53, bytes_delta: '0', packets_delta: '0' }], // measured zero
    [7, A, Y, { protocol: 6, src_port: 50009, dst_port: 514, bytes_delta: '11', packets_delta: '1' }], // shell, not syslog
    [7, A, Y, { protocol: 17, src_port: 50010, dst_port: 514, bytes_delta: '12', packets_delta: '1' }],
    [8, B, Y, { protocol: 6, src_port: 50011, dst_port: 2222, bytes_delta: BIG, packets_delta: BIG }], // custom port, huge counters
    [9, B, Y, { protocol: 6, src_port: 50012, dst_port: 2222, bytes_delta: ODD, packets_delta: '1' }],
    [10, X, A, { protocol: 6, src_port: 443, dst_port: 50001, bytes_delta: '9000', packets_delta: '9' }], // the reply
    [11, A, Y, { protocol: 6, src_port: 50013, dst_port: 0, bytes_delta: '5', packets_delta: '1' }], // port 0 is a value
    [12, A, Y, { protocol: 6, src_port: 50014, dst_port: 'unknown', bytes_delta: '40', packets_delta: '1' }],
    [13, A, Y, { protocol: 17, dst_port: 'unsupported', bytes_delta: '41', packets_delta: '1' }],
    [13, B, Y, { protocol: 17, bytes_delta: '42', packets_delta: '1' }],
    [15, C, Z, { protocol: 58, bytes_delta: '64', packets_delta: '1' }],
    [16, Z, C, { protocol: 58, dst_port: 443, bytes_delta: '65', packets_delta: '1' }], // a stray port on ICMPv6 means nothing
    [17, A, Y, { protocol: 1, bytes_delta: '84', packets_delta: '1' }],
    [18, A, Y, { protocol: 50, bytes_delta: '500', packets_delta: '4' }],
    [19, A, Y, { protocol: 47, bytes_delta: '400', packets_delta: '3' }],
    [20, B, Y, { protocol: 200, dst_port: 443, packets_delta: '2' }],
    [21, B, Y, { protocol: 132, src_port: 50015, dst_port: 443, bytes_delta: '30', packets_delta: '1' }],
    [22, A, X, { src_port: 50016, dst_port: 443, bytes_delta: '77', packets_delta: '1' }], // a port without a protocol
    [23, B, X, { protocol: 'unknown', dst_port: 53, packets_delta: '1' }],
    [59, 'unknown', X, { protocol: 'unsupported', bytes_delta: '23', packets_delta: '1' }]
  ];
  const iso = t => new Date(t).toISOString().replace('.000Z', 'Z');
  function flows(list = LIST) {
    return list.map(([minute, src, dst, f], n) => ({ id: 'flow-' + String(n).padStart(4, '0'), observed_utc: iso(T + minute * MIN + 1000), observed_from: 'end', received_utc: iso(T + minute * MIN + 2000), source_id: SOURCE,
      flow: { end_utc: iso(T + minute * MIN + 1000), family: src.includes(':') || dst.includes(':') ? 6 : 4, src_addr: src, dst_addr: dst, ...(n % 9 === 0 && { sampling: { source: 'record', packet_interval: 1, packet_space: 99 } }), ...f } }));
  }

  /* options: gaps [[fromMinute, toMinute]], loss, freshness, state for rankings, cap for listed items, before(op, body, n): replace an answer. */
  function service(all = flows(), { gaps = [], loss = false, fresh = 'fresh', state = 'available', cap = Infinity, before } = {}) {
    const log = [];
    let busy = 0, most = 0;
    const freshness = { state: fresh, newest_window_end_utc: HOUR.to_utc, last_receipt_utc: HOUR.to_utc, lag_seconds: 20, stale_after_seconds: 180 };
    const num = v => typeof v === 'number';
    const inside = (r, v) => ({ src_addr: f => v.includes(f.src_addr), dst_addr: f => v.includes(f.dst_addr), address: f => v.includes(f.src_addr) || v.includes(f.dst_addr), protocol: f => num(f.protocol) && v.includes(f.protocol),
      dst_port: f => num(f.dst_port) && v.includes(f.dst_port), src_port: f => num(f.src_port) && v.includes(f.src_port), port: f => [f.src_port, f.dst_port].some(p => num(p) && v.includes(p)), family: f => v.includes(f.family) })[r];
    const match = b => all.filter(r => r.observed_utc >= b.range.from_utc && r.observed_utc < b.range.to_utc && Object.entries(b.filter ?? {}).every(([k, v]) => inside(k, v)(r.flow)));
    const add = rows => { const m = k => { const seen = rows.map(r => r.flow[k]).filter(v => /^\d+$/.test(v ?? '')); return { value: seen.length ? String(seen.reduce((n, v) => n + BigInt(v), 0n)) : null, reported_records: String(seen.length) }; }; return { records: String(rows.length), bytes: m('bytes_delta'), packets: m('packets_delta') }; };
    const sampling = rows => { const n = rows.filter(r => r.flow.sampling).length; return { state: !rows.length ? 'none' : !n ? 'unresolved' : n === rows.length ? 'reported' : 'mixed', records_with_evidence: String(n) }; };
    function coverage({ from_utc, to_utc }) {
      const a = Date.parse(from_utc), b = Date.parse(to_utc), cut = gaps.map(([x, y]) => [Math.max(a, T + x * MIN), Math.min(b, T + y * MIN)]).filter(([x, y]) => y > x), lost = cut.reduce((n, [x, y]) => n + y - x, 0);
      return { state: lost >= b - a ? 'none' : lost || loss ? 'partial' : 'complete', reasons: [...lost ? ['missing'] : [], ...loss ? ['detail_loss'] : []], gaps: cut.map(([x, y]) => ({ source_id: SOURCE, start_utc: iso(x), end_utc: iso(y), reason: 'missing' })), gaps_truncated: false };
    }
    const ops = {
      status: () => ({ now_utc: '2026-12-01T14:00:20Z', capabilities: { summary_windows: 'available', rankings: state, flows: state, entities: state, identity: state, export: state === 'available' ? 'disabled' : state }, freshness, sources: [{ source_id: SOURCE, freshness }],
        retention: { summary_seconds: 2592000, detail_seconds: state === 'available' ? 86400 : null }, limits: { summary_range_seconds: 2592000, detail_range_seconds: 86400, windows_page: 5000, flows_page: 200, rankings: 100 } }),
      rankings(b) {
        const rows = match(b), by = new Map(), address = b.dimension.endsWith('addr');
        for (const r of rows) { const k = r.flow[b.dimension]; if (address ? /[.:]/.test(k ?? '') : num(k)) by.set(k, [...by.get(k) ?? [], r]); }
        const size = t => b.order_by && b.order_by !== 'records' ? t[b.order_by].value === null ? -1n : BigInt(t[b.order_by].value) : BigInt(t.records);
        const items = [...by].map(([key, list]) => ({ key, totals: add(list), peers: address ? String(new Set(list.map(r => r.flow[b.dimension === 'src_addr' ? 'dst_addr' : 'src_addr']).filter(x => /[.:]/.test(x ?? ''))).size) : null, last_seen_utc: list.map(r => r.observed_utc).sort().at(-1) }))
          .sort((x, y) => { const p = size(x.totals), q = size(y.totals); return p < q ? 1 : p > q ? -1 : x.key < y.key ? -1 : 1; });
        return { range: b.range, dimension: b.dimension, items: items.slice(0, Math.min(b.limit ?? 10, cap)), total_keys: String(items.length), totals: add(rows), without_key: String(rows.length - items.reduce((n, i) => n + +i.totals.records, 0)), sampling: sampling(rows), coverage: coverage(b.range), freshness };
      },
      flows(b) { const rows = match(b); return { range: b.range, flows: rows.slice(0, b.limit ?? 50), totals: add(rows), sampling: sampling(rows), coverage: coverage(b.range), freshness, next_cursor: null }; }
    };
    async function call(op, body, signal) {
      const n = log.push({ op, body }); most = Math.max(most, ++busy);
      try {
        const real = () => ({ ok: true, data: structuredClone(ops[op](body)) }), r = before ? await before(op, body, n, real) : undefined;
        await null;
        return signal?.aborted ? { ok: false, kind: 'superseded', retryAfter: null } : r ?? real();
      } finally { busy--; }
    }
    return { log, get most() { return most; }, call, api: { status: s => call('status', null, s), rankings: (b, s) => call('rankings', b, s), flows: (b, s) => call('flows', b, s) } };
  }
  return { T, MIN, SOURCE, HOUR, LIST, flows, service, A, B, C, X, Y, Z };
})();
if (typeof module !== 'undefined') module.exports = FlowFixtures;
