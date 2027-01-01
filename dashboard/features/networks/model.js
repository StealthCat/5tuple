// Routed networks: who talked to whom, by configured prefix. No DOM, no storage, no requests of its own.
// Three kinds of evidence stay apart: the prefix match is inferred, VLAN tags and interfaces are reported.
const FlowNetworks = (() => {
  'use strict';
  const LIMITS = { networks: 64, prefixes: 256, label: 64, values: 20, records: 5000, page: 200 };
  const MEASURES = ['bytes', 'packets'];

  // --- Addresses. Same rules as the read API: no zones, no IPv4-mapped IPv6, no host bits in a prefix. ---
  function ipv4(text) {
    const parts = text.split('.');
    if (parts.length !== 4 || !parts.every(p => /^(0|[1-9]\d{0,2})$/.test(p) && p < 256)) return null;
    return parts.reduce((n, p) => n << 8n | BigInt(p), 0n);
  }
  function parseAddress(text) {
    if (typeof text !== 'string') return null;
    if (!text.includes(':')) { const value = ipv4(text); return value === null ? null : { family: 4, bits: 32, value }; }
    let s = text;
    const dotted = s.slice(s.lastIndexOf(':') + 1);
    if (dotted.includes('.')) {
      const v = ipv4(dotted);
      if (v === null) return null;
      s = s.slice(0, -dotted.length) + (v >> 16n).toString(16) + ':' + (v & 0xffffn).toString(16);
    }
    const halves = s.split('::');
    if (halves.length > 2) return null;
    const [head, tail] = halves.map(h => h ? h.split(':') : []);
    const fill = halves.length === 2 ? 8 - head.length - tail.length : 0;
    const groups = halves.length === 2 ? [...head, ...Array(Math.max(fill, 0)).fill('0'), ...tail] : head;
    if (groups.length !== 8 || halves.length === 2 && fill < 1 || !groups.every(g => /^[0-9a-f]{1,4}$/i.test(g))) return null;
    const value = groups.reduce((n, g) => n << 16n | BigInt('0x' + g), 0n);
    return value >> 32n === 0xffffn ? null : { family: 6, bits: 128, value };
  }
  function parsePrefix(text) {
    const m = typeof text === 'string' && /^([^/]+)\/(0|[1-9]\d{0,2})$/.exec(text), a = m && parseAddress(m[1]);
    if (!a || +m[2] > a.bits) return null;
    const host = BigInt(a.bits - m[2]);
    return a.value >> host << host === a.value ? { family: a.family, bits: a.bits, length: +m[2], value: a.value, text } : null;
  }
  const holds = (p, a) => p.family === a.family && (p.value ^ a.value) >> BigInt(p.bits - p.length) === 0n;

  // Addresses that say nothing about a routed network, whatever is configured.
  const SPECIAL = [['0.0.0.0/32', 'unspecified'], ['::/128', 'unspecified'], ['127.0.0.0/8', 'loopback'], ['::1/128', 'loopback'],
    ['169.254.0.0/16', 'link_local'], ['fe80::/10', 'link_local'], ['224.0.0.0/4', 'group'], ['ff00::/8', 'group'], ['255.255.255.255/32', 'group']]
    .map(([p, why]) => ({ ...parsePrefix(p), why }));

  // --- Configuration: [{ label, prefixes: [..], vlan? }]. Any error refuses all of it. ---
  function configure(list) {
    const errors = [], notices = [], networks = [], table = new Map(), labels = new Set();
    let count = 0;
    const fail = (i, code) => errors.push({ entry: i, code });
    if (!Array.isArray(list)) return { ok: false, errors: [{ entry: null, code: 'not_a_list' }] };
    if (list.length > LIMITS.networks) fail(null, 'too_many_networks');
    list.slice(0, LIMITS.networks).forEach((n, i) => {
      const label = typeof n?.label === 'string' ? n.label.trim() : '';
      if (!label || label.length > LIMITS.label || /[\p{Cc}\p{Cf}]/u.test(label)) return fail(i, 'bad_label');
      if (labels.has(label.toLowerCase())) return fail(i, 'label_used_twice');
      labels.add(label.toLowerCase());
      const vlan = n.vlan ?? null;
      if (vlan !== null && !(Number.isInteger(vlan) && vlan >= 1 && vlan <= 4094)) return fail(i, 'bad_vlan');
      if (!Array.isArray(n.prefixes) || !n.prefixes.length) return fail(i, 'no_prefix');
      const net = { id: i, label, vlan, prefixes: [] };
      for (const text of n.prefixes) {
        const p = parsePrefix(text);
        if (!p) { fail(i, 'bad_prefix'); continue; }
        if (SPECIAL.some(s => s.family === p.family && p.length >= s.length && holds(s, p))) { fail(i, 'not_a_network'); continue; }
        const key = p.family + '/' + p.value + '/' + p.length, held = table.get(key) ?? { ...p, owners: [] };
        if (held.owners.includes(i)) { notices.push({ entry: i, code: 'repeated' }); continue; } // harmless
        if (held.owners.length) notices.push({ entry: i, code: 'claimed_twice', other: held.owners[0] }); // matches become conflicts
        held.owners.push(i); table.set(key, held); net.prefixes.push(held); count++;
      }
      networks.push(net);
    });
    if (count > LIMITS.prefixes) fail(null, 'too_many_prefixes');
    if (errors.length) return { ok: false, errors };
    const routes = [...table.values()].sort((a, b) => b.length - a.length);
    return { ok: true, networks, notices, routes, match: a => routes.find(p => holds(p, a)) ?? null }; // longest first
  }

  // What a person types: one network a line, "Name = prefix, prefix, VLAN 10". lines[i] is the line that entry i came from.
  function parseList(text) {
    const list = [], lines = [];
    text.split(/\r?\n/).forEach((line, i) => {
      if (!line.trim()) return;
      const at = line.indexOf('='), net = { label: at < 0 ? '' : line.slice(0, at), prefixes: [] };
      for (const item of at < 0 ? [] : line.slice(at + 1).split(',').map(s => s.trim())) {
        const vlan = /^vlan\s+(\S+)$/i.exec(item);
        if (!vlan) net.prefixes.push(item);
        else net.vlan = 'vlan' in net || !/^\d{1,4}$/.test(vlan[1]) ? NaN : +vlan[1]; // NaN is refused below
      }
      list.push(net); lines.push(i + 1);
    });
    return { list, lines };
  }

  // --- One side of one record ---
  const state = v => v === undefined ? 'absent' : v === 'unknown' || v === 'unsupported' ? v : 'observed';
  function network(text, vlan, config) {
    const s = state(text);
    if (s !== 'observed') return { key: 'unknown', why: s };
    const a = parseAddress(text);
    if (!a) throw new TypeError('broken address'); // never echo the value
    const special = SPECIAL.find(p => holds(p, a));
    if (special) return { key: 'unknown', why: special.why };
    const route = config.match(a);
    if (!route) return { key: 'outside', why: 'no_prefix' };
    if (route.owners.length > 1) return { key: 'conflict', why: 'claimed_twice' };
    const net = config.networks[route.owners[0]];
    // VLAN 0 is a real value but names no VLAN, and a missing tag is no evidence. Neither can contradict.
    if (net.vlan !== null && state(vlan) === 'observed' && vlan !== 0 && vlan !== net.vlan) return { key: 'conflict', why: 'vlan_differs' };
    return { key: 'n' + net.id, why: 'prefix' };
  }
  // VLANs and interface numbers mean something only at one exporter.
  const tag = (v, source) => state(v) === 'observed' ? { key: source + ':' + v, why: 'reported' } : { key: state(v), why: state(v) };
  const SIDES = {
    network: (r, c) => [network(r.flow.src_addr, r.flow.ingress_vlan, c), network(r.flow.dst_addr, r.flow.egress_vlan, c)],
    vlan: r => [tag(r.flow.ingress_vlan, r.source_id), tag(r.flow.egress_vlan, r.source_id)],
    interface: r => [tag(r.flow.ingress_interface, r.source_id), tag(r.flow.egress_interface, r.source_id)]
  };

  // --- Exact totals. value is null when no record reported it, which is not zero. ---
  const empty = () => ({ records: 0n, bytes: { value: null, reported: 0n }, packets: { value: null, reported: 0n },
    sampled: 0n, nat: 0n, ingress: 0n, egress: 0n, v4: 0n, v6: 0n });
  const FLAGS = ['sampled', 'nat', 'ingress', 'egress', 'v4', 'v6'];
  function plus(a, b) {
    const t = { records: a.records + b.records };
    for (const m of MEASURES) t[m] = { value: a[m].value === null ? b[m].value : a[m].value + (b[m].value ?? 0n), reported: a[m].reported + b[m].reported };
    for (const f of FLAGS) t[f] = a[f] + b[f];
    return t;
  }
  const sum = list => list.reduce(plus, empty());
  function single({ flow }) {
    const t = empty(), flag = on => on ? 1n : 0n;
    t.records = 1n;
    for (const m of MEASURES) {
      const v = flow[m + '_delta']; // bytes_total and packets_total are running totals and are never added
      if (state(v) !== 'observed') continue;
      if (typeof v !== 'string' || !/^(0|[1-9]\d{0,19})$/.test(v)) throw new TypeError('broken counter');
      t[m] = { value: BigInt(v), reported: 1n };
    }
    t.sampled = flag(flow.sampling && typeof flow.sampling === 'object');
    t.nat = flag(flow.nat_evidence === 'post_translation_fields');
    t.ingress = flag(flow.direction === 'ingress'); t.egress = flag(flow.direction === 'egress');
    t.v4 = flag(flow.family === 4); t.v6 = flag(flow.family === 6);
    return t;
  }

  // Each record lands in exactly one cell, source side to destination side. So A to B and B to A stay apart, and cells add up once.
  function aggregate(rows, by, config) {
    const cells = new Map(), seen = new Set(), why = {};
    for (const row of rows) {
      if (seen.has(row.id)) continue;
      seen.add(row.id);
      const [src, dst] = SIDES[by](row, config), id = src.key + '>' + dst.key;
      for (const s of [src, dst]) if (['unknown', 'conflict'].includes(s.key)) why[s.why] = (why[s.why] ?? 0n) + 1n; // sides, not records
      const cell = cells.get(id) ?? { from: src.key, to: dst.key, totals: empty() };
      cell.totals = plus(cell.totals, single(row)); cells.set(id, cell);
    }
    const list = [...cells.values()];
    return { by, cells: list, totals: sum(list.map(c => c.totals)), ends: ends(list), why };
  }
  // within is counted once, so an endpoint's total never holds a record twice.
  function ends(cells) {
    const keys = [...new Set(cells.flatMap(c => [c.from, c.to]))];
    return keys.map(key => {
      const pick = test => sum(cells.filter(test).map(c => c.totals));
      const sent = pick(c => c.from === key && c.to !== key), received = pick(c => c.to === key && c.from !== key), within = pick(c => c.from === key && c.to === key);
      return { key, sent, received, within, total: sum([sent, received, within]) };
    });
  }
  const isNetwork = key => /^n\d+$/.test(key);
  // Five classes that never overlap. Together they are every record.
  function crossings(agg) {
    const out = { between: [], outside: [], within: [], transit: [], unattributed: [] };
    for (const c of agg.cells) {
      const nets = isNetwork(c.from) + isNetwork(c.to), vague = [c.from, c.to].some(k => k === 'unknown' || k === 'conflict');
      out[vague ? 'unattributed' : nets === 0 ? 'transit' : nets === 1 ? 'outside' : c.from === c.to ? 'within' : 'between'].push(c.totals);
    }
    return Object.fromEntries(Object.entries(out).map(([k, v]) => [k, sum(v)]));
  }
  const measured = (t, m) => m === 'records' ? t.records : t[m].value;
  const order = m => (a, b) => {
    const x = measured(a.total ?? a.totals, m), y = measured(b.total ?? b.totals, m);
    return (x === null) - (y === null) || (x < y ? 1 : x > y ? -1 : 0) || ((a.key ?? a.from + a.to) < (b.key ?? b.from + b.to) ? -1 : 1);
  };
  // Keeps the matrix small: the top networks stay, the rest become one row and column with the same sums.
  function fold(agg, size, measure) {
    const real = agg.ends.filter(e => !['outside', 'conflict', 'unknown', 'absent', 'unsupported'].includes(e.key)).sort(order(measure));
    if (real.length <= size) return { ...agg, folded: 0 };
    const gone = new Set(real.slice(size - 1).map(e => e.key)), name = k => gone.has(k) ? 'other' : k, cells = new Map();
    for (const c of agg.cells) {
      const from = name(c.from), to = name(c.to), old = cells.get(from + '>' + to);
      cells.set(from + '>' + to, { from, to, totals: old ? plus(old.totals, c.totals) : c.totals });
    }
    const list = [...cells.values()];
    return { ...agg, cells: list, ends: ends(list), folded: gone.size };
  }

  // What the service counted minus what was loaded. null means the answers contradict each other.
  function remainder(api, got) {
    const records = BigInt(api.records) - got.records, out = { records };
    let bad = records < 0n;
    for (const m of MEASURES) {
      const reported = BigInt(api[m].reported_records) - got[m].reported, value = BigInt(api[m].value ?? 0) - (got[m].value ?? 0n);
      bad ||= reported < 0n || value < 0n || reported === 0n && value !== 0n || reported > records;
      out[m] = { value: reported === 0n ? null : value, reported };
    }
    return bad || records === 0n && MEASURES.some(m => out[m].reported) ? null : out;
  }

  // --- Opening the flow list. A filter can only include, so many of these show more than the cell. ---
  function pivot(from, to, config, access, base = {}) {
    if (access !== 'available') return { filter: null, why: 'access' };
    const filter = { ...base }, wider = new Set();
    for (const [key, name] of [[from, 'src_addr'], [to, 'dst_addr']]) {
      if (key === 'outside') { wider.add('outside'); continue; }
      if (!isNetwork(key)) return { filter: null, why: key }; // nothing to ask for
      const net = config.networks[+key.slice(1)];
      if (net.prefixes.length > LIMITS.values) return { filter: null, why: 'too_many_prefixes' };
      if (base[name]) return { filter: null, why: 'already_filtered' };
      filter[name] = net.prefixes.map(p => p.text);
      if (config.routes.some(r => (r.owners.length > 1 || r.owners[0] !== net.id) && net.prefixes.some(p => p.length <= r.length && holds(p, r))) ||
        SPECIAL.some(s => net.prefixes.some(p => p.length <= s.length && holds(p, s)))) wider.add('nested');
      if (net.vlan !== null) wider.add('vlan');
    }
    if (from === 'outside' && to === 'outside') return { filter: null, why: 'outside' };
    return { filter, wider: [...wider] };
  }

  // --- Reading the records. access() first: without the right to detail nothing is asked. ---
  const access = status => status.capabilities.flows;
  const pause = (seconds, signal) => new Promise(done => { const t = setTimeout(done, seconds * 1000); signal?.addEventListener('abort', () => { clearTimeout(t); done(); }, { once: true }); });
  // The service answers few requests at once and says when to come back. Waits at most five times for one load, across all its requests.
  function patient({ signal, wait = pause, waits = 5 } = {}) {
    return async ask => {
      for (;;) {
        const r = await ask();
        if (signal?.aborted) return { ok: false, kind: 'superseded' };
        if (r.kind !== 'throttled' || waits-- <= 0 || (r.retryAfter ?? 1) > 30) return r;
        await wait(r.retryAfter ?? 1, signal);
        if (signal?.aborted) return { ok: false, kind: 'superseded' };
      }
    };
  }
  // One cursor chain, one page at a time. halt() ends it early; what was read so far is then an honest part, like the limit.
  async function collect(api, request, { signal, max = LIMITS.records, halt = () => false, progress = () => {}, ask = patient({ signal }) } = {}) {
    for (let attempt = 0; ; attempt++) {
      const rows = new Map(), tokens = new Set(); // a restart begins with none
      let cursor = null, data, kind = null;
      do {
        const r = await ask(() => api.flows({ ...request, limit: LIMITS.page, ...(cursor && { cursor }) }, signal));
        if (r.kind === 'superseded') return { ok: false, kind: 'superseded' };
        if (!r.ok) { kind = r.kind; break; }
        if (data && JSON.stringify(data.totals) !== JSON.stringify(r.data.totals)) { kind = 'expired'; break; } // mixed snapshots
        data = r.data; cursor = data.next_cursor;
        const before = rows.size;
        for (const f of data.flows) rows.set(f.id, f);
        if (cursor && (rows.size === before || tokens.has(cursor))) { kind = 'broken'; break; } // no progress, or a circle: this would never end
        tokens.add(cursor);
        progress(rows.size, BigInt(data.totals.records));
      } while (cursor && rows.size < max && !halt());
      if (!kind) return { ok: true, rows: [...rows.values()], complete: !cursor, totals: data.totals, sampling: data.sampling, coverage: data.coverage, freshness: data.freshness };
      if (kind !== 'expired' || attempt) return { ok: false, kind }; // never a partial answer after a failure
    }
  }
  return { LIMITS, parseAddress, parsePrefix, parseList, configure, aggregate, crossings, fold, remainder, pivot, access, patient, collect, sum, measured, order, isNetwork };
})();
if (typeof module !== 'undefined') module.exports = FlowNetworks;
