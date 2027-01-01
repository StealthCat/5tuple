// The overview's rules. No DOM and no network. Times are ms, counters BigInt.
const OverviewModel = (() => {
  'use strict';
  const Decode = typeof FlowDecode === 'undefined' ? require('../../read-api/decode.js') : FlowDecode;
  const MIN = 60000, HOUR = 60 * MIN, DAY = 24 * HOUR;
  // Defaults, all configurable. They pick what to mention first and prove nothing.
  const DEFAULTS = { ...Decode.DEFAULTS, volumeRatio: 1.5, volumeRecords: 100, coverage: 0.9 };
  const DIMENSIONS = [
    { key: 'dst_port', title: 'Destination ports' },
    { key: 'protocol', title: 'Protocols' },
    { key: 'address', title: 'Addresses' }
  ];
  const PROTOCOLS = { 1: 'ICMP', 2: 'IGMP', 6: 'TCP', 17: 'UDP', 47: 'GRE', 50: 'ESP', 58: 'ICMPv6' };
  const utc = t => new Date(t).toISOString().replace('.000Z', 'Z');
  // Retention moves with the clock. Two minutes of room keep a request from losing its first window on the way.
  const oldest = (status, seconds) => Date.parse(status.now_utc) - seconds * 1000 + 2 * MIN;

  // The windows request for a range, always one page. fine: false asks for 5-minute rows even for a short range.
  function windowsQuery(from, to, source, status, fine = true) {
    const length = to - from, bucket = length > 7 * DAY ? 3600 : length > DAY || !fine ? 300 : 0;
    const step = bucket ? bucket * 1000 : MIN;
    let start = bucket ? Math.floor(from / step) * step : from; // a bucket is whole only if the range starts on its edge
    const first = oldest(status, status.retention.summary_seconds);
    if (start < first) start = Math.ceil(first / step) * step;
    if (start >= to) return null;
    const body = { range: { from_utc: utc(start), to_utc: utc(to) }, source_id: source, limit: status.limits.windows_page };
    if (bucket) body.bucket_seconds = bucket;
    return { body, from: start, to, bucket, step, shortened: start > from };
  }

  const COMPARE = { previous: 'Previous period', day: 'Day before', week: 'Week before', none: 'No comparison' };
  // The same request moved back. Returns {q, shift}, or {why} if there is nothing complete to compare with.
  function priorQuery(q, compare, status) {
    if (compare === 'none') return { why: 'off' };
    const length = q.to - q.from;
    const shift = compare === 'day' ? DAY : compare === 'week' ? 7 * DAY : Math.ceil(length / q.step) * q.step;
    if (shift < length) return { why: 'overlap' };
    const from = q.from - shift, to = q.to - shift;
    if (from < oldest(status, status.retention.summary_seconds)) return { why: 'expired' };
    return { shift, q: { ...q, from, to, body: { ...q.body, range: { from_utc: utc(from), to_utc: utc(to) } } } };
  }

  // Which rankings to ask for: {show: false}, {show: true, problem} or {show: true, range}.
  function rankings(status, from, to) {
    const state = status.capabilities.rankings;
    if (state === 'disabled' || state === 'not_permitted') return { show: false };
    if (state !== 'available') return { show: true, problem: 'unavailable' };
    if (to - from > status.limits.detail_range_seconds * 1000) return { show: true, problem: 'range' };
    const first = Math.ceil(oldest(status, status.retention.detail_seconds ?? 0) / MIN) * MIN, start = Math.max(from, first);
    if (start >= to) return { show: true, problem: 'expired' };
    return { show: true, range: { from_utc: utc(start), to_utc: utc(to) }, shortened: start > from };
  }

  const perSecond = t => t.covered_seconds > 0 ? Number(t.counts.records) / t.covered_seconds : null;
  const covered = ({ q, data }) => data.totals.covered_seconds * 1000 / (q.to - q.from);
  const idle = c => BigInt(c.records) === 0n && BigInt(c.datagrams) === 0n;

  // Change of the average rate as a ratio, or null and the reason a ratio would mislead.
  function change(now, before, o = DEFAULTS) {
    if (!before?.data) return { ratio: null, why: before?.why || 'failed' };
    if (covered(now) < o.coverage || covered(before) < o.coverage) return { ratio: null, why: 'coverage' };
    const records = x => BigInt(x.data.totals.counts.records), sampled = x => BigInt(x.data.totals.counts.sampling) > 0n;
    if (records(before) === 0n) return { ratio: null, why: records(now) === 0n ? 'both_idle' : 'was_idle' };
    if (records(before) < BigInt(o.volumeRecords)) return { ratio: null, why: 'too_little' };
    // Sampled against unsampled is no comparison. Equal sampling can't be proven from windows.
    if (records(now) > 0n && sampled(now) !== sampled(before)) return { ratio: null, why: 'sampling' };
    return { ratio: perSecond(now.data.totals) / perSecond(before.data.totals) };
  }

  /* The last sustained decode problem before the newest judgement, or null. It is confirmed as over only by enough evidence from
     after it. Silence, missing time and too little data confirm nothing. */
  function earlier(history, o) {
    const at = history.findLastIndex(d => d?.sustained);
    if (at < 0) return null;
    const ended = history[at].last;
    return { ended, over: history.slice(at + 1).some(d => d && !d.inconsistent && d.from >= ended && d.share < o.decodeShare) };
  }

  /* What to look at, most urgent first. The first entry leads the page.
     problem: why status or windows failed. now and before: {q, data}. live: the range follows the clock. */
  function findings({ problem, freshness, now, before, live }, o = DEFAULTS) {
    const out = [], add = (level, code, facts) => out.push({ level, code, ...facts });
    if (problem) { add('bad', problem); return out; }
    if (freshness.state === 'empty') { add('warn', 'nothing_stored'); return out; }
    if (freshness.state === 'stale') add('bad', 'data_stopped', { last: Date.parse(freshness.newest_window_end_utc) });
    if (!now) { add('warn', 'range_unknown'); return out; }
    const { data, q } = now;
    if (data.coverage.state === 'none') {
      if (!(live && freshness.state === 'stale')) add('warn', 'range_unknown');
      return out;
    }
    const history = Decode.history(data.rows, o), d = history.at(-1) ?? null, past = d?.sustained || d?.inconsistent ? null : earlier(history, o);
    // Evidence older than the newest window: nothing usable has arrived since, so it may or may not continue.
    if (d?.inconsistent) add('warn', 'inconsistent_counts', d);
    else if (d?.sustained) add('warn', d.templates ? 'missing_templates' : 'unreadable_input', { ...d, quiet: Date.parse(data.rows.at(-1).end_utc) > d.to });
    const reasons = data.coverage.reasons;
    if (reasons.includes('missing')) add('warn', 'time_missing', { seconds: Math.max(0, Math.round((q.to - q.from) / 1000 - data.totals.covered_seconds)) });
    if (idle(data.totals.counts)) add('info', 'idle');
    else {
      const c = change(now, before, o);
      if (c.why === 'was_idle' || c.ratio && (c.ratio >= o.volumeRatio || c.ratio <= 1 / o.volumeRatio)) add('info', 'volume_changed', c);
    }
    // An all-clear needs newest evidence of its own. Otherwise say what is not known.
    if (past && !(past.over && (d || out.length))) out.push({ level: 'warn', code: 'recovery_unknown', ended: past.ended });
    if (!out.length) add('good', 'nothing_unusual', past ? { ended: past.ended, from: d.from, to: d.to } : {});
    return out;
  }

  // The busiest row, for the drill-down. Null without traffic.
  function busiest(rows) {
    let best = null;
    for (const r of rows) {
      const rate = r.covered_seconds > 0 ? Number(r.counts.records) / r.covered_seconds : 0;
      if (rate > (best?.rate ?? 0)) best = { rate, from: Date.parse(r.start_utc), to: Date.parse(r.end_utc) };
    }
    return best;
  }

  // End of the range that can hold data. The newest minutes of a live range may simply not have arrived yet: the service
  // reports them as a not_yet gap at the end. Only that gap is left off, and only while it is short enough to be normal.
  // The end of the last row can't tell, because an average spans its whole bucket, also while that is still filling.
  function settled(data, q) {
    const last = data.rows.at(-1);
    if (!last || data.freshness.state !== 'fresh') return q.to;
    const gap = data.coverage.gaps.find(g => g.reason === 'not_yet' && g.source_id === last.source_id && Date.parse(g.end_utc) >= q.to);
    const start = gap ? Date.parse(gap.start_utc) : q.to;
    return start > Date.parse(last.start_utc) && start < q.to && q.to - start <= data.freshness.stale_after_seconds * 1000 ? start : q.to;
  }

  // Wait before retry number n, in ms.
  const backoff = (n, retryAfter) => Math.max(Math.min(15 * 2 ** n, 240), retryAfter || 0) * 1000;

  // A ranked item narrows the rankings. The same key and value twice changes nothing.
  const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);
  const { narrow, widen, memory } = typeof FlowHandoff === 'undefined' ? require('../../read-api/handoff.js') : FlowHandoff;
  function label(key, value) {
    if (key === 'protocol') return PROTOCOLS[value] ? PROTOCOLS[value] + ' (' + value + ')' : 'Protocol ' + value;
    return key === 'dst_port' ? 'Port ' + value : String(value);
  }

  return { MIN, HOUR, DAY, DEFAULTS, DIMENSIONS, COMPARE, utc, windowsQuery, priorQuery, rankings, change, findings, perSecond, busiest, settled, backoff, same, narrow, widen, label, memory };
})();
if (typeof module !== 'undefined') module.exports = OverviewModel;
