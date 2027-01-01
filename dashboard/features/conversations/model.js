'use strict';

// #18 FlowRow observations. Never infer sessions or translated endpoints.
const Conversations = (() => {
  const MAX = 12;
  const compare = (a, b) => (a < b ? -1 : a > b ? 1 : 0);
  function instant(text) {
    const m = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z$/.exec(text);
    if (!m || !Number.isFinite(Date.parse(m[1] + 'Z'))) throw Error('Invalid UTC time');
    return BigInt(Date.parse(m[1] + 'Z')) * 1000000n + BigInt((m[2] || '').padEnd(9, '0'));
  }

  function address(s) {
    if (typeof s !== 'string') return null;
    if (
      /^\d{1,3}(?:\.\d{1,3}){3}$/.test(s) &&
      s.split('.').every((v) => Number(v) <= 255 && String(+v) === v)
    )
      return s;
    if (!s.includes(':') || !/^[\da-f:.]+$/i.test(s)) return null;
    try {
      const a = new URL('http://[' + s + ']/').hostname.slice(1, -1);
      return /^::ffff:[0-9a-f]+:[0-9a-f]+$/.test(a) ? null : a;
    } catch {
      return null;
    }
  }

  function stats(rows) {
    const counts = { records: rows.length, sampled: 0 };
    for (const field of ['bytes', 'packets']) {
      let sum = 0n,
        reported = 0;
      for (const { flow } of rows) {
        const value = flow[field + '_delta'];
        if (typeof value === 'string' && /^(0|[1-9]\d*)$/.test(value)) {
          sum += BigInt(value);
          reported++;
        }
      }
      counts[field] = reported ? sum : null;
      counts[field + 'Reported'] = reported;
    }
    counts.sampled = rows.filter((r) => ['record', 'options'].includes(r.flow.sampling?.source)).length;
    return counts;
  }
  function byMetric(metric) {
    return (a, b) => {
      const left = a.totals[metric],
        right = b.totals[metric];
      return compare(right ?? -1, left ?? -1) || compare(a.key, b.key);
    };
  }
  const valid = (x, max) => Number.isInteger(x) && x >= 0 && x <= max;
  function build({ rows, range, focus, coverage, next_cursor }) {
    focus = address(focus);
    const start = instant(range.from_utc),
      end = instant(range.to_utc);
    if (!focus || start >= end) throw Error('Focus and a positive time range required');
    const peers = new Map(),
      seen = new Map(),
      unresolved = [],
      included = [];
    for (const row of rows) {
      const at = instant(row.observed_utc);
      if (at < start || at >= end) continue;
      if (!row.id || !row.source_id) throw Error('Missing provenance');
      const prior = seen.get(row.id);
      if (prior) {
        if (JSON.stringify(prior) !== JSON.stringify(row)) throw Error('Conflicting record IDs');
        continue;
      }
      seen.set(row.id, row);
      const f = row.flow,
        a = address(f.src_addr),
        b = address(f.dst_addr);
      if (a !== focus && b !== focus) continue;
      const outbound = a === focus;
      const peer = outbound ? b : a;
      if (
        !peer ||
        a === b ||
        (a.includes(':') ? 6 : 4) !== f.family ||
        (b.includes(':') ? 6 : 4) !== f.family
      ) {
        unresolved.push(row);
        continue;
      }
      included.push(row);
      if (!peers.has(peer)) peers.set(peer, { key: peer, rows: [], groups: new Map() });
      const p = peers.get(peer);
      p.rows.push(row);
      const ports = outbound ? [f.src_port, f.dst_port] : [f.dst_port, f.src_port];
      // Only observed sockets can match in reverse. Unknowns stay inspectable.
      const caution =
        f.nat_evidence !== undefined
          ? 'NAT evidence unresolved'
          : !valid(f.protocol, 255) || !ports.every((n) => valid(n, 65535))
            ? 'Incomplete tuple'
            : null;
      const tuple = [row.source_id, f.family, focus, ports[0], peer, ports[1], f.protocol];
      const key = JSON.stringify(caution ? ['isolated', row.id] : tuple);
      if (!p.groups.has(key))
        p.groups.set(key, { key, tuple, caution, rows: [], fromFocus: [], toFocus: [] });
      const g = p.groups.get(key);
      g.rows.push(row);
      g[outbound ? 'fromFocus' : 'toFocus'].push(row);
    }
    for (const p of peers.values()) {
      p.totals = stats(p.rows);
      p.groups = [...p.groups.values()].sort(
        (a, b) => b.rows.length - a.rows.length || compare(a.key, b.key)
      );
      for (const g of p.groups) {
        g.twoWay = !!(g.fromFocus.length && g.toFocus.length);
        g.totals = stats(g.rows);
        g.rows.sort(
          (a, b) => compare(instant(a.observed_utc), instant(b.observed_utc)) || compare(a.id, b.id)
        );
      }
    }
    return {
      focus,
      range,
      peers: [...peers.values()],
      totals: stats(included),
      unresolved,
      partial: !!next_cursor || coverage?.state !== 'complete',
      morePages: !!next_cursor
    };
  }

  function project(model, cap = 6, metric = 'records') {
    if (!['records', 'bytes', 'packets'].includes(metric) || !Number.isInteger(cap) || cap < 1)
      throw Error('Bad projection');
    const sorted = model.peers.slice().sort(byMetric(metric));
    const n = Math.min(cap, MAX),
      visible = sorted.slice(0, n),
      other = sorted.slice(n);
    const shown = stats(visible.flatMap((p) => p.rows)),
      remaining = stats(other.flatMap((p) => p.rows));
    // Fixed slots for this ranking. Changing list sort has no effect on the graph.
    const graph = visible.map((peer, i) => {
      const slot = (i * 5) % MAX;
      const t = (2 * Math.PI * slot) / MAX;
      return { peer, x: Math.round(50 + 41 * Math.cos(t)), y: Math.round(50 + 41 * Math.sin(t)) };
    });
    return {
      graph,
      shown,
      remaining,
      other,
      visible,
      metric,
      list(field = 'records', ascending = false) {
        const cmp = field === 'peer' ? (a, b) => compare(a.key, b.key) : byMetric(field);
        return visible.slice().sort((a, b) => cmp(a, b) * (ascending ? -1 : 1));
      }
    };
  }
  return { build, project, stats, address, MAX };
})();
if (typeof module !== 'undefined') module.exports = Conversations;
