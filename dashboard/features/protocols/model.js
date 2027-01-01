// Protocols, observed ports and what each label rests on. No DOM, no storage, no requests of its own.
const FlowProtocols = (() => {
  'use strict';
  const MIN = 60000, LIMIT = 100, BUCKETS = 12, STEPS = [1, 2, 5, 10, 15, 30, 60, 120];
  const MEASURES = ['bytes', 'packets'];

  // --- Labels ---
  // IP protocol numbers as assigned. The number itself is reported, so these names are certain.
  const PROTOCOLS = { 1: 'ICMP', 2: 'IGMP', 4: 'IPv4 in IP', 6: 'TCP', 17: 'UDP', 33: 'DCCP', 41: 'IPv6 in IP', 47: 'GRE', 50: 'ESP', 51: 'AH', 58: 'ICMPv6', 89: 'OSPF', 103: 'PIM', 112: 'VRRP', 132: 'SCTP', 136: 'UDP-Lite' };
  const WITH_PORTS = new Set([6, 17, 33, 132, 136]);
  // Registered names of common ports, per transport. A name says what a port is meant for, never what used it.
  const both = { 53: 'domain', 123: 'ntp', 161: 'snmp', 389: 'ldap', 443: 'https', 853: 'domain-s', 1194: 'openvpn', 5060: 'sip' };
  const PORTS = {
    6: { ...both, 21: 'ftp', 22: 'ssh', 23: 'telnet', 25: 'smtp', 80: 'http', 110: 'pop3', 143: 'imap', 179: 'bgp', 445: 'microsoft-ds', 514: 'shell', 554: 'rtsp', 587: 'submission', 631: 'ipp', 636: 'ldaps', 993: 'imaps', 995: 'pop3s', 1883: 'mqtt', 3306: 'mysql', 3389: 'ms-wbt-server', 5432: 'postgresql', 8883: 'secure-mqtt' },
    17: { ...both, 67: 'bootps', 68: 'bootpc', 69: 'tftp', 162: 'snmptrap', 500: 'isakmp', 514: 'syslog', 546: 'dhcpv6-client', 547: 'dhcpv6-server', 1900: 'ssdp', 4500: 'ipsec-nat-t', 5353: 'mdns', 5355: 'llmnr' }
  };
  const own = (o, k) => o !== undefined && Object.hasOwn(o, k) ? o[k] : null;
  const protocolName = n => own(PROTOCOLS, n) ?? 'Protocol ' + n;
  const hasPorts = n => WITH_PORTS.has(n);
  const portName = (protocol, port) => own(own(PORTS, protocol) ?? undefined, port);
  // Flow v1 has no application field, so there is nothing a page may show as an application.
  const APPLICATION = Object.freeze({ state: 'unsupported', name: null });

  // A choice on the page: {protocol} | {protocol, port} | {protocol, port: null} (none reported) | {protocol: null} (not identified).
  function label(pick) {
    if (pick.protocol === null) return 'Protocol not identified';
    const name = protocolName(pick.protocol);
    return pick.port === undefined ? name : pick.port === null ? name + ', no port reported' : name + ' ' + pick.port;
  }
  function evidence(pick) {
    const out = [];
    if (pick.protocol === null) out.push({ level: 'missing', code: 'protocol' });
    else {
      out.push({ level: 'reported', code: 'protocol', value: pick.protocol });
      if (pick.port === null) out.push({ level: 'missing', code: 'port' });
      else if (pick.port !== undefined) {
        out.push({ level: 'reported', code: 'port', value: pick.port });
        const name = portName(pick.protocol, pick.port);
        if (name) out.push({ level: 'tentative', code: 'name', value: name });
      }
    }
    return [...out, { level: 'unsupported', code: 'application' }];
  }

  // --- Exact totals. value is null when no record reported it, which is not zero. ---
  const counter = v => { if (typeof v !== 'string' || !/^(0|[1-9]\d*)$/.test(v)) throw new TypeError('broken counter'); return BigInt(v); };
  function read(t) {
    const out = { records: counter(t.records) };
    for (const m of MEASURES) {
      out[m] = { value: t[m].value === null ? null : counter(t[m].value), reported: counter(t[m].reported_records) };
      if ((out[m].value === null) !== (out[m].reported === 0n) || out[m].reported > out.records) throw new TypeError('broken totals');
    }
    return out;
  }
  const empty = () => ({ records: 0n, bytes: { value: null, reported: 0n }, packets: { value: null, reported: 0n } });
  function plus(a, b) {
    const t = { records: a.records + b.records };
    for (const m of MEASURES) t[m] = { value: a[m].value === null ? b[m].value : a[m].value + (b[m].value ?? 0n), reported: a[m].reported + b[m].reported };
    return t;
  }
  function minus(a, b) {
    const t = { records: a.records - b.records };
    for (const m of MEASURES) {
      const reported = a[m].reported - b[m].reported, value = (a[m].value ?? 0n) - (b[m].value ?? 0n);
      if (reported < 0n || value < 0n || reported === 0n && value !== 0n) throw new TypeError('broken remainder');
      t[m] = { value: reported === 0n ? null : value, reported };
    }
    if (t.records < 0n || MEASURES.some(m => t[m].reported > t.records)) throw new TypeError('broken remainder');
    return t;
  }
  const same = (a, b) => a.records === b.records && MEASURES.every(m => a[m].value === b[m].value && a[m].reported === b[m].reported);
  const measured = (t, m) => m === 'records' ? t.records : t[m].value;

  /* What a ranking lists and what it leaves out. The service counts records without the field, but gives no bytes for them.
     Everything listed: none is exact. List cut off: bytes of "other" and "none" can only be given together, as rest. */
  function split(r) {
    const totals = read(r.totals), items = r.items.map(i => ({ key: i.key, totals: read(i.totals), last: i.last_seen_utc }));
    if (new Set(items.map(i => i.key)).size !== items.length) throw new TypeError('repeated key');
    const rest = minus(totals, items.reduce((t, i) => plus(t, i.totals), empty())), without = counter(r.without_key), left = counter(r.total_keys) - BigInt(items.length);
    if (left < 0n || without > rest.records || (left === 0n) !== (rest.records === without)) throw new TypeError('broken ranking');
    return { totals, items, rest, keysLeft: left, none: { records: without, totals: left === 0n ? rest : without === 0n ? empty() : null },
      other: { records: rest.records - without, totals: left === 0n ? empty() : without === 0n ? rest : null } };
  }

  // --- Requests. ask(op, body) resolves like FlowApi. One at a time: the service has few places, shared by everybody. ---
  const filled = f => f && Object.keys(f).length ? { filter: f } : {};
  const stop = r => { throw Object.assign(new Error(r.kind), { answer: r }); };
  async function rank(ask, body) { const r = await ask('rankings', body); return r.ok ? r.data : stop(r); }

  async function overview(ask, { range, filter = {} }, order = 'records') {
    for (let again = false; ; again = true) {
      const top = await rank(ask, { range, dimension: 'protocol', order_by: order, limit: LIMIT, ...filled(filter) }), p = split(top), ports = [];
      let changed = false;
      for (const i of p.items) {
        if (!hasPorts(i.key)) continue;
        const s = split(await rank(ask, { range, dimension: 'dst_port', order_by: order, limit: LIMIT, filter: { ...filter, protocol: [i.key] } }));
        if (!same(s.totals, i.totals)) changed = true; // late or expired records between two answers
        ports.push({ protocol: i.key, ...s });
      }
      if (!changed || again) return { range, filter, order, protocols: p, ports, changed, sampling: top.sampling, coverage: top.coverage, freshness: top.freshness };
    }
  }

  // --- Choices, filters and drill-down ---
  // The v1 filter that matches exactly the records of a choice, or why there is none. Keys already set only ever get narrower.
  function pivot(pick, filter = {}, end) {
    if (pick.protocol === null) return { filter: null, why: 'protocol_missing' };
    if (pick.port === null) return { filter: null, why: 'port_missing' };
    const out = { ...filter, protocol: [pick.protocol] };
    if (pick.port !== undefined) out.dst_port = [pick.port];
    if (end) out[end.side] = [end.address];
    return { filter: out };
  }

  // Equal buckets from the start of the range. The last one can be shorter.
  function buckets({ from_utc, to_utc }) {
    const from = Date.parse(from_utc), to = Date.parse(to_utc), step = MIN * (STEPS.find(s => (to - from) / (s * MIN) <= BUCKETS) ?? Math.ceil((to - from) / MIN / BUCKETS)), out = [];
    for (let t = from; t < to; t += step) out.push({ from: t, to: Math.min(t + step, to) });
    return out;
  }
  // Time in [from, to) that holds data. Gaps of several sources can overlap.
  function covered({ state, gaps }, from, to) {
    if (state === 'none') return 0;
    let missing = 0, at = from;
    for (const [a, b] of gaps.map(g => [Date.parse(g.start_utc), Date.parse(g.end_utc)]).sort((x, y) => x[0] - y[0])) { const s = Math.max(a, at), e = Math.min(b, to); if (e > s) { missing += e - s; at = e; } }
    return to - from - missing;
  }
  const utc = t => new Date(t).toISOString().replace('.000Z', 'Z');

  /* Records over time. v1 has no series by protocol, so each bucket is one ranking request, and they must add up to expected.
     records is null when nothing is stored for a bucket: unknown, not zero. */
  async function trend(ask, { range, filter = {} }, pick, expected) {
    const exact = pivot(pick, filter), out = [];
    const body = exact.filter ? { dimension: 'protocol', filter: exact.filter } : pick.protocol === null ? { dimension: 'protocol', ...filled(filter) } : { dimension: 'dst_port', filter: { ...filter, protocol: [pick.protocol] } };
    for (const b of buckets(range)) {
      const r = await rank(ask, { range: { from_utc: utc(b.from), to_utc: utc(b.to) }, limit: 1, ...body });
      const time = covered(r.coverage, b.from, b.to), n = counter(exact.filter ? r.totals.records : r.without_key);
      out.push({ ...b, seconds: time / 1000, records: time > 0 || n > 0n ? n : null, lossy: r.coverage.reasons.includes('detail_loss'), sampled: r.sampling.records_with_evidence !== '0' });
    }
    return { points: out, changed: out.reduce((n, b) => n + (b.records ?? 0n), 0n) !== expected };
  }

  // Both ends, each counted once per record. "address" would count a record twice.
  async function endpoints(ask, { range, filter = {} }, pick, order = 'records', limit = 5) {
    const exact = pivot(pick, filter);
    if (!exact.filter) return { why: exact.why };
    const out = {};
    for (const side of ['src_addr', 'dst_addr']) out[side] = split(await rank(ask, { range, dimension: side, order_by: order, limit, filter: exact.filter }));
    return out;
  }

  return { MIN, LIMIT, PROTOCOLS, PORTS, APPLICATION, protocolName, portName, hasPorts, label, evidence, read, split, measured, same, overview, pivot, buckets, covered, trend, endpoints };
})();
if (typeof module !== 'undefined') module.exports = FlowProtocols;
