// Synthetic contract matrix: documentation addresses only. Each row is one flow v1 case with its hand-written expectation.
// [case, from, to, flow fields, source]
(() => {
  const A = '0'.repeat(31) + '1', B = '0'.repeat(31) + '2';
  const config = [
    { label: 'Clients', prefixes: ['192.0.2.0/24', '2001:db8:10::/48'], vlan: 10 },
    { label: 'Cameras', prefixes: ['192.0.2.128/26', '2001:db8:10:20::/64'] },             // nested in Clients, both families
    { label: 'Servers', prefixes: ['198.51.100.0/24', '2001:db8:20::/64'], vlan: 20 },
    { label: 'Lab A', prefixes: ['203.0.113.192/26'] }, { label: 'Lab B', prefixes: ['203.0.113.192/26'] } // the same prefix twice
  ];
  const C = 'n0', K = 'n1', S = 'n2', O = 'outside', U = 'unknown', X = 'conflict';
  const r = (src, dst, bytes, packets, more = {}) => Object.fromEntries(Object.entries({
    family: src?.includes(':') || dst?.includes(':') ? 6 : 4, src_addr: src, dst_addr: dst, bytes_delta: bytes, packets_delta: packets, ...more
  }).filter(([, v]) => v !== undefined));
  const cases = [
    ['request with both VLAN tags', C, S, r('192.0.2.10', '198.51.100.5', '1000', '10', { ingress_vlan: 10, egress_vlan: 20, direction: 'ingress', ingress_interface: 1, egress_interface: 2 }), A],
    ['reply is its own record, not a duplicate', S, C, r('198.51.100.5', '192.0.2.10', '5000', '20', { ingress_vlan: 20, egress_vlan: 10, direction: 'egress', ingress_interface: 2, egress_interface: 1 }), A],
    ['IPv6 with no VLAN tag, uint64 maximum', C, S, r('2001:db8:10::7', '2001:db8:20::5', '18446744073709551615', '1'), A],
    ['IPv6 above 2^53', C, S, r('2001:db8:10:1f::7', '2001:db8:20::5', '9007199254740993', '1'), A],
    ['nested IPv4 prefix wins, first address', K, S, r('192.0.2.128', '198.51.100.5', '300', '3', { ingress_vlan: 30 }), A],
    ['last address of the nested prefix', K, S, r('192.0.2.191', '198.51.100.255', '1', '1'), A],
    ['first address after the nested prefix', C, S, r('192.0.2.192', '198.51.100.0', '2', '1'), A],
    ['nested IPv6 prefix, bytes absent', K, O, r('2001:db8:10:20::9', '2001:db8:ffff::1', undefined, '3'), A],
    ['NAT evidence keeps the observed pair', C, O, r('192.0.2.11', '203.0.113.9', '700', '7', { nat_evidence: 'post_translation_fields' }), A],
    ['observed zero', O, C, r('203.0.113.9', '192.0.2.11', '0', '0'), A],
    ['same network, seen at the gateway', C, C, r('192.0.2.10', '192.0.2.11', '64', '1', { ingress_vlan: 10, egress_vlan: 10 }), A],
    ['prefix claimed by two networks', X, S, r('203.0.113.200', '198.51.100.5', '90', '1'), A],
    ['VLAN tag disagrees with the configured one', X, S, r('192.0.2.12', '198.51.100.5', '80', '1', { ingress_vlan: 30, egress_vlan: 20 }), A],
    ['VLAN 0 is reported but names no VLAN', C, S, r('192.0.2.12', '198.51.100.5', '11', '1', { ingress_vlan: 0, egress_vlan: 20 }), A],
    ['unusable VLAN states contradict nothing', C, S, r('192.0.2.12', '198.51.100.5', '13', '1', { ingress_vlan: 'unknown', egress_vlan: 'unsupported' }), A],
    ['address absent and unknown', U, U, { bytes_delta: '42' , dst_addr: 'unknown' }, A],
    ['address unsupported', C, U, r('192.0.2.13', 'unsupported', '7', '1'), A],
    ['multicast names no network', C, U, r('192.0.2.13', '233.252.0.1', '5', '1'), A],
    ['link-local names no network', U, U, r('fe80::1', 'ff02::1', '6', '1'), A],
    ['outside on both sides, sampled', O, O, r('203.0.113.9', '203.0.113.70', '900', '9', { sampling: { source: 'record', packet_interval: 1, packet_space: 99 } }), A],
    ['another exporter, same VLAN number', S, K, r('198.51.100.5', '192.0.2.130', '17', '1', { ingress_vlan: 20, egress_vlan: 10, ingress_interface: 1 }), B],
    ['only running totals', C, S, r('192.0.2.14', '198.51.100.5', undefined, undefined, { bytes_total: '999999', packets_total: '9' }), A]
  ];
  const at = i => new Date(Date.UTC(2026, 11, 1, 13, 59 - i)).toISOString();
  const rows = cases.map(([, , , flow, source_id], i) => ({ id: 'case-' + String(i).padStart(4, '0'), observed_utc: at(i), observed_from: 'export', received_utc: at(i), source_id, flow }));
  const range = { from_utc: '2026-12-01T13:00:00Z', to_utc: '2026-12-01T14:00:00Z' };
  const add = (list, f) => list.reduce((n, x) => n + BigInt(x[f]), 0n).toString();
  const measure = f => { const has = rows.map(x => x.flow).filter(x => f in x); return { value: add(has, f), reported_records: String(has.length) }; };
  const response = { range, flows: rows, totals: { records: String(rows.length), bytes: measure('bytes_delta'), packets: measure('packets_delta') },
    sampling: { state: 'mixed', records_with_evidence: '1' },
    coverage: { state: 'partial', reasons: ['missing', 'detail_loss'], gaps: [{ source_id: A, start_utc: '2026-12-01T13:10:00Z', end_utc: '2026-12-01T13:14:00Z', reason: 'missing' }], gaps_truncated: false },
    freshness: { state: 'fresh', newest_window_end_utc: '2026-12-01T14:00:00Z', last_receipt_utc: '2026-12-01T14:00:00Z', lag_seconds: 20, stale_after_seconds: 180 }, next_cursor: null };
  const text = config.map(n => n.label + ' = ' + [...n.prefixes, ...(n.vlan ? ['VLAN ' + n.vlan] : [])].join(', ')).join('\n'); // as typed on the page
  const all = { config, text, cases, rows, response, A, B };
  if (typeof module !== 'undefined') module.exports = all; else globalThis.NetworkMatrix = all;
})();
