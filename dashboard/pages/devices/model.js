// The device pages' rules. No DOM and no network. Times are ms, counters BigInt.
const DevicesModel = (() => {
  'use strict';
  const MIN = 60000, HOUR = 60 * MIN;
  const ORDERS = { records: 'Records', bytes: 'Bytes', packets: 'Packets', peers: 'Peers', last_seen: 'Last activity' };
  const PROTOCOLS = { 1: 'ICMP', 2: 'IGMP', 6: 'TCP', 17: 'UDP', 47: 'GRE', 50: 'ESP', 58: 'ICMPv6' };
  const utc = t => new Date(t).toISOString().replace('.000Z', 'Z');
  const time = s => { const t = typeof s === 'string' ? Date.parse(s) : NaN; return Number.isFinite(t) ? t : null; };

  // --- Addresses. Compared as numbers, never as text. The contract allows no zones and no IPv4-mapped IPv6. ---
  function parseAddress(text) {
    if (typeof text !== 'string') return null;
    if (/^\d{1,3}(\.\d{1,3}){3}$/.test(text)) {
      const p = text.split('.');
      if (p.some(x => +x > 255 || x.length > 1 && x[0] === '0')) return null;
      return { family: 4, bits: 32, value: p.reduce((a, x) => a << 8n | BigInt(x), 0n) };
    }
    if (!/^[0-9a-f:.]{2,45}$/i.test(text) || !text.includes(':')) return null;
    let s = text;
    const tail = s.slice(s.lastIndexOf(':') + 1);
    if (tail.includes('.')) {                         // 2001:db8::192.0.2.1
      const four = parseAddress(tail);
      if (four?.family !== 4) return null;
      s = s.slice(0, -tail.length) + (four.value >> 16n).toString(16) + ':' + (four.value & 0xffffn).toString(16);
    }
    const halves = s.split('::');
    if (halves.length > 2) return null;
    const [a, b] = halves.map(h => h === '' ? [] : h.split(':')), all = [...a, ...b ?? []];
    if (all.some(x => !/^[0-9a-f]{1,4}$/i.test(x)) || (b ? all.length > 7 : all.length !== 8)) return null;
    const words = b ? [...a, ...Array(8 - all.length).fill('0'), ...b] : a;
    const value = words.reduce((v, x) => v << 16n | BigInt('0x' + x), 0n);
    return value >> 32n === 0xffffn ? null : { family: 6, bits: 128, value };
  }
  // An address, or a prefix without host bits. Null for anything the service would refuse.
  function parsePrefix(text) {
    const m = /^([^/]+)(?:\/(0|[1-9]\d{0,2}))?$/.exec(text ?? ''), a = m && parseAddress(m[1]);
    if (!a) return null;
    const length = m[2] === undefined ? a.bits : +m[2];
    if (length > a.bits || a.value & (1n << BigInt(a.bits - length)) - 1n) return null;
    return { ...a, length };
  }
  function contains(prefix, text) {
    const p = parsePrefix(prefix), a = parseAddress(text);
    return !!p && !!a && p.family === a.family && p.value >> BigInt(p.bits - p.length) === a.value >> BigInt(p.bits - p.length);
  }
  const sameAddress = (a, b) => { const x = parseAddress(a), y = parseAddress(b); return !!x && !!y && x.family === y.family && x.value === y.value; };

  // --- What this account can see ---
  // 'available', or why not: 'disabled' (aggregate only), 'not_permitted' or 'unavailable'. Only 'available' may send a detail request.
  function access(status) {
    const states = [status.capabilities.rankings, status.capabilities.entities];
    return ['not_permitted', 'disabled', 'unavailable'].find(x => states.includes(x)) ?? (states.every(x => x === 'available') ? 'available' : 'unavailable');
  }

  // How much of a range is known: 'none', 'part' or 'all'. Only with 'all' is nothing seen the same as no traffic.
  // Time that is still on its way is not known yet, and neither is a start that is no longer kept. The chart handles the newest minute by itself.
  const known = (coverage, range) => coverage.state === 'none' ? 'none' : coverage.state === 'complete' && !coverage.reasons.length && !range.shortened ? 'all' : 'part';

  // The exact range for every request of a view, so the numbers on it agree. {problem} if nothing can be asked.
  function range(status, from, to) {
    if (to - from > status.limits.detail_range_seconds * 1000) return { problem: 'range' };
    // Retention moves with the clock. Two minutes of room keep a request from losing its start on the way.
    const first = Math.ceil((time(status.now_utc) - (status.retention.detail_seconds ?? 0) * 1000) / MIN + 2) * MIN, start = Math.max(from, first);
    if (start >= to) return { problem: 'expired' };
    return { from: start, to, shortened: start > from, bucket: to - start <= 6 * HOUR ? 60 : 300, body: { from_utc: utc(start), to_utc: utc(to) } };
  }

  // --- Identity ---
  /* What the names prove about the half-open range from..to.
     heading is set only if approved evidence of high confidence has both dates and covers all of it. Otherwise the address is the heading.
     A PTR name says what an address is called now, so it is never a heading. Names never join two addresses. */
  function assess(identity, { from, to }, now) {
    const names = (Array.isArray(identity?.names) ? identity.names : []).filter(n => typeof n?.name === 'string' && n.name.trim()).map(n => ({
      name: n.name, evidence: n.evidence, confidence: n.confidence, from: time(n.valid_from_utc), to: time(n.valid_to_utc)
    }));
    for (const n of names) n.applies = applies(n, from, to, now);
    const out = (code, extra) => ({ code, heading: null, names, ...extra });
    switch (identity?.state) {
      case 'disabled': return out('off', { names: [] });
      case 'unavailable': return out('failed');
      case 'none': return out('unnamed', { names: [] });
      case 'conflict': return out(reassigned(names) ? 'reassigned' : 'conflict');
      case 'resolved': break;
      default: return out('unreadable', { names: [] });
    }
    const held = names.filter(n => n.evidence === 'dhcp' || n.evidence === 'inventory'), whole = held.filter(n => n.applies === 'all');
    const proof = whole.find(n => n.confidence === 'high');
    if (proof) return out('held', { heading: proof.name, main: proof });
    if (whole.length) return out('likely', { main: whole[0] });
    const part = held.find(n => n.applies === 'part');
    if (part) return out('partly', { main: part });
    const undated = held.find(n => n.applies === 'unknown');
    if (undated) return out('undated', { main: undated });
    if (held.length) return out('other_time', { main: held[0] });
    return names.length ? out('current_label', { main: names[0] }) : out('unreadable');
  }
  // all, part, none or unknown. A missing date was not reported, so it can rule a name out but never prove that it covers the range.
  function applies(n, from, to, now) {
    if (n.evidence !== 'dhcp' && n.evidence !== 'inventory') return n.to !== null && n.to <= now ? 'ended' : 'now';
    if (n.to !== null && n.to <= from || n.from !== null && n.from >= to) return 'none';
    if (n.from === null || n.to === null) return 'unknown';
    return n.from <= from && n.to >= to ? 'all' : 'part';
  }
  // Different leases one after the other, not two at the same time.
  function reassigned(names) {
    const held = names.filter(n => n.evidence === 'dhcp' && n.from !== null).sort((a, b) => a.from - b.from);
    return held.length > 1 && new Set(held.map(n => n.name)).size > 1 && held.length === names.length &&
      held.every((n, i) => !i || held[i - 1].to !== null && held[i - 1].to <= n.from);
  }

  // --- Directory ---
  /* A filter on addresses picks records where either side matches, so the answer also ranks the other sides.
     All records of an address inside the network match, so its counts are complete and its order is right. Only the list can be short. */
  function directory(data, filter) {
    const nets = filter.address, rows = data.items.filter(x => !nets || nets.some(n => contains(n, x.key))).map(x => ({
      address: x.key, family: parseAddress(x.key)?.family ?? null, records: BigInt(x.totals.records), bytes: measure(x.totals.bytes), packets: measure(x.totals.packets),
      peers: x.peers === null ? null : BigInt(x.peers), last: time(x.last_seen_utc)
    }));
    return { rows, outside: data.items.length - rows.length, unlisted: BigInt(data.total_keys) - BigInt(data.items.length), records: BigInt(data.totals.records) };
  }
  // value is null when no record reported it, which is not zero.
  const measure = m => ({ value: m.value === null ? null : BigInt(m.value), reported: BigInt(m.reported_records) });

  /* The filter for one device. Address prefixes are alternatives in the contract, so the device replaces them.
     dropped: the device lies outside the chosen network, so its own view can't respect it. */
  function scope(filter, address) {
    const { address: nets, ...rest } = filter;
    return { filter: { ...rest, address: [address] }, dropped: !!nets && !nets.some(n => contains(n, address)), narrowed: Object.keys(rest).length > 0 };
  }

  // Peers of one address, from a ranking by address. The address itself is in that ranking too.
  function peers(data, address) {
    const self = data.items.find(x => sameAddress(x.key, address)), list = data.items.filter(x => x !== self);
    return { list, more: BigInt(data.total_keys) - BigInt(data.items.length), total: BigInt(data.totals.records) };
  }

  // --- Timeline ---
  const length = list => list.reduce((n, [a, b]) => n + b - a, 0);
  const cut = (list, from, to) => list.map(([a, b]) => [Math.max(a, from), Math.min(b, to)]).filter(([a, b]) => b > a);
  function join(list) {
    const out = [];
    for (const [a, b] of [...list].sort((x, y) => x[0] - y[0])) if (out.length && a <= out.at(-1)[1]) out.at(-1)[1] = Math.max(out.at(-1)[1], b); else out.push([a, b]);
    return out;
  }
  const both = (x, y) => x.flatMap(([a, b]) => cut(y, a, b));
  // Time that no source covers. Where only some do, the counts are incomplete but the time is not unknown.
  function holes(coverage, sources) {
    const by = sources.map(id => join(coverage.gaps.filter(g => g.source_id === id).map(g => [time(g.start_utc), time(g.end_utc)])));
    return { none: by.length ? by.reduce(both) : [], some: join(by.flat()) };
  }
  /* Chart rows for FlowChart. The entity answer has no covered time per bucket, so it comes from the gaps.
     Each bucket adds up many records, so it is an average and never called a window. */
  function timeline(data, { from, to }, sources, side) {
    const { none, some } = holes(data.coverage, sources), size = data.bucket_seconds * 1000;
    const last = data.coverage.gaps.filter(g => g.reason === 'not_yet').map(g => time(g.start_utc));
    const waiting = data.freshness.state === 'fresh' && last.length ? Math.min(...last) : to;
    const end = waiting > from && waiting < to && to - waiting <= data.freshness.stale_after_seconds * 1000 ? waiting : to; // the newest minute may still be on its way
    const rows = [];
    for (const r of data.series) {
      const start = time(r.start_utc), stop = time(r.end_utc), a = Math.max(start, from), b = Math.min(stop, end);
      const seconds = b > a ? (b - a - length(cut(none, a, b))) / 1000 : 0;
      if (seconds <= 0) continue;
      const count = (side !== 'destination' ? BigInt(r.as_source.records) : 0n) + (side !== 'source' ? BigInt(r.as_destination.records) : 0n);
      rows.push({ start, end: stop, seconds, count, windows: 2, sampled: false }); // windows: 2 tells the chart that this is an average
    }
    return { rows, from, to: end, size, missing: none.filter(([a]) => a < end).map(([start, stop]) => ({ start, end: Math.min(stop, end) })),
      uneven: length(cut(some, from, end)) > length(cut(none, from, end)), truncated: data.coverage.gaps_truncated };
  }
  // Records of both directions. one: records from the address to itself count twice here, if total is from the same data.
  function totals(data) {
    const add = k => { const a = measure(data.as_source[k]), b = measure(data.as_destination[k]); return { value: a.value === null && b.value === null ? null : (a.value ?? 0n) + (b.value ?? 0n), reported: a.reported + b.reported }; };
    return { sent: BigInt(data.as_source.records), received: BigInt(data.as_destination.records), records: BigInt(data.as_source.records) + BigInt(data.as_destination.records), bytes: add('bytes'), packets: add('packets') };
  }

  const protocol = n => PROTOCOLS[n] ? PROTOCOLS[n] + ' (' + n + ')' : 'Protocol ' + n;
  return { MIN, ORDERS, utc, time, parseAddress, parsePrefix, contains, sameAddress, access, known, range, assess, directory, scope, peers, timeline, totals, measure, protocol };
})();
if (typeof module !== 'undefined') module.exports = DevicesModel;
