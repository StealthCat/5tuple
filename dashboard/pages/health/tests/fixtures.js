'use strict';
/* Synthetic read API v1 answers for the collector page. No server, clock or private data.
   node pages/health/tests/fixtures.js   prints every case as JSON, for the contract check */
const M = 60000, FROM = Date.UTC(2026, 11, 1, 13), TO = FROM + 60 * M, NOW = TO + 20000;
const ID = '0'.repeat(31) + '1', KEYS = ['datagrams', 'rejected', 'invalid', 'missing_template', 'templates',
  'options', 'records', 'ipv4', 'ipv6', 'vlan', 'interfaces', 'sampling', 'octets'];
const iso = t => new Date(t).toISOString();
const row = (o = {}) => ({ datagrams: 20, records: 200, ipv4: 150, ipv6: 50, vlan: 80, interfaces: 200, octets: 100000, ...o });
const ok = i => row(i % 10 ? {} : { templates: 3, options: 1, sampling: 41 });
const idle = { }, lost = row({ missing_template: 8, records: 120, ipv4: 90, ipv6: 30, vlan: 48, interfaces: 120 });
const warm = { datagrams: 20, missing_template: 20 };

// Each case gives the counts of minute i after 13:00, or null when no window is stored. Any minute can be asked for.
const cases = {
  healthy: ok,
  idle: () => idle,
  silent: i => i < 35 ? ok(i) : idle,
  stale: i => i < 30 ? ok(i) : null,
  warmup: i => i < 5 ? null : i < 8 ? warm : ok(i),
  blip: i => i === 30 ? lost : ok(i),
  failing: i => i < 30 ? ok(i) : lost,
  recovered: i => i >= 20 && i < 35 ? lost : ok(i),
  unproven: i => i >= 35 && i < 55 ? lost : ok(i),
  split: i => i === 28 ? null : i >= 20 && i < 36 ? lost : ok(i),
  nosampling: i => row(i % 10 ? {} : { templates: 3 }),
  norecords: () => ({ datagrams: 1, templates: 3 }),
  wrongsender: () => ({ datagrams: 5, rejected: 5 }),
  little: i => i % 6 ? idle : row({ datagrams: 5, missing_template: 2 }),
  contradictory: i => i === 30 ? row({ datagrams: 5, rejected: 3, invalid: 4 }) : ok(i),
  mixed: i => i >= 20 && i < 40 ? row({ missing_template: i % 2 ? 4 : 0 }) : ok(i),
  boundary: i => i >= 20 && i < 40 ? row({ invalid: 1 }) : row(),
  under: i => i >= 20 && i < 40 && i % 4 ? row({ invalid: 1 }) : row(),
  idleafter: i => i < 20 ? ok(i) : i < 40 ? lost : idle,
  rejectedafter: i => i < 20 ? ok(i) : i < 40 ? lost : { datagrams: 5, rejected: 5 },
  gapafter: i => i < 20 ? ok(i) : i < 40 ? lost : i < 45 ? ok(i) : i < 50 ? null : ok(i),
  large: i => i ? ok(i) : row({ octets: 2n ** 64n - 1n, records: 2n ** 53n + 1n }),
  empty: () => null
};

// A windows answer. Without options: one row per minute, 13:00 to 14:00, asked at 14:00:20.
function build(name, { from = FROM, to = TO, bucket = 0, now = NOW, source = ID } = {}) {
  const rows = [], gaps = [], total = Object.fromEntries(KEYS.map(k => [k, 0n])), step = bucket * 1000;
  const late = t => t + M > now || name === 'stale' || name === 'empty';
  let windows = 0;
  for (let start = from; start < to; start += M) {
    const c = start + M > now ? null : cases[name]((start - FROM) / M);
    if (!c) {
      const reason = late(start) ? 'not_yet' : 'missing', g = gaps.at(-1);
      if (g && g.end_utc === iso(start) && g.reason === reason) g.end_utc = iso(start + M);
      else gaps.push({ source_id: source, start_utc: iso(start), end_utc: iso(start + M), reason });
      continue;
    }
    const edge = step ? Math.floor(start / step) * step : start, last = rows.at(-1);
    const row = last && last.start_utc === iso(edge) ? last : { source_id: source, start_utc: iso(edge), end_utc: iso(edge + (step || M)), windows: 0, covered_seconds: 0, counts: Object.fromEntries(KEYS.map(k => [k, 0n])) };
    if (row !== last) rows.push(row);
    row.windows++; row.covered_seconds += 60; windows++;
    for (const k of KEYS) { row.counts[k] += BigInt(c[k] ?? 0); total[k] += BigInt(c[k] ?? 0); }
  }
  const text = counts => Object.fromEntries(KEYS.map(k => [k, String(counts[k])]));
  for (const r of rows) r.counts = text(r.counts);
  return { range: { from_utc: iso(from), to_utc: iso(to) }, rows, freshness: freshness(name, now), next_cursor: null,
    totals: { windows, covered_seconds: windows * 60, counts: text(total) },
    coverage: { state: !rows.length ? 'none' : gaps.length ? 'partial' : 'complete', reasons: [...new Set(gaps.map(g => g.reason))], gaps, gaps_truncated: false } };
}

// Freshness describes everything stored up to now, not one range.
function freshness(name, now = NOW) {
  let end = null, receipt = null;
  for (let t = Math.floor(now / M) * M; t > FROM - 60 * M && !(end && receipt); t -= M) {
    const c = cases[name]((t - FROM) / M - 1);
    if (!c) continue;
    end ??= t;
    if (BigInt(c.datagrams ?? 0) > BigInt(c.rejected ?? 0)) receipt ??= t;
  }
  const lag = end && (now - end) / 1000;
  return { state: !end ? 'empty' : lag > 180 ? 'stale' : 'fresh', newest_window_end_utc: end && iso(end), last_receipt_utc: receipt && iso(receipt), lag_seconds: lag, stale_after_seconds: 180 };
}

function status(name, now = NOW) {
  const f = freshness(name, now);
  return { now_utc: iso(now), sources: [{ source_id: ID, freshness: f }], freshness: f,
    capabilities: { summary_windows: 'available', rankings: 'disabled', flows: 'disabled', entities: 'disabled', identity: 'disabled', export: 'disabled' },
    limits: { summary_range_seconds: 2592000, detail_range_seconds: 86400, windows_page: 5000, rankings: 100, flows_page: 200 }, retention: { summary_seconds: 2592000, detail_seconds: null } };
}
// The parts of docs/pilot.md that the page links to. The unit test compares them with the guide.
const GUIDE = ['6-stop-conditions', '8-figures', 'helper'];
module.exports = { GUIDE, cases, build, status, FROM, TO, NOW, ID };
if (require.main === module) console.log(JSON.stringify(Object.fromEntries(Object.keys(cases).map(n => [n, build(n)]))));
