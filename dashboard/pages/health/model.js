// The collector page's rules. No DOM and no network. Times are ms, counters BigInt.
const HealthModel = (() => {
  'use strict';
  const Decode = typeof FlowDecode === 'undefined' ? require('../../read-api/decode.js') : FlowDecode;
  const MIN = 60000, KEYS = ['datagrams', 'rejected', 'invalid', 'missing_template', 'templates', 'options', 'records', 'ipv4', 'ipv6', 'vlan', 'interfaces', 'sampling', 'octets'];
  // quietSeconds: how long nothing usable must arrive before the page mentions it. warmupSeconds: the pilot guide's limit.
  const DEFAULTS = { ...Decode.DEFAULTS, quietSeconds: 600, warmupSeconds: 1800 };
  const from = r => Date.parse(r.start_utc), to = r => Date.parse(r.end_utc);

  // Sums of any rows, as BigInt. bad is unknown (null) when the counts contradict each other in any row.
  function sum(rows) {
    const t = Object.fromEntries(KEYS.map(k => [k, 0n]));
    let seconds = 0, contradicts = false;
    for (const r of rows) {
      for (const k of KEYS) t[k] += BigInt(r.counts[k]);
      seconds += r.covered_seconds;
      contradicts ||= contradicting(r);
    }
    const accepted = t.datagrams - t.rejected, bad = t.invalid + t.missing_template;
    return { ...t, seconds, contradicts, accepted: contradicts ? null : accepted, bad: contradicts ? null : bad, decoded: contradicts ? null : accepted - bad };
  }
  const accepted = r => BigInt(r.counts.datagrams) - BigInt(r.counts.rejected);
  const problems = r => BigInt(r.counts.invalid) + BigInt(r.counts.missing_template);
  const contradicting = r => accepted(r) < 0n || problems(r) > accepted(r);

  /* Rows that can count as evidence. An average with missing time inside it can't show on which side of that time its problems
     were. Without it, FlowDecode sees a hole there and joins nothing across it. The newest average may still be filling. */
  function evidence(rows, gaps = []) {
    return rows.filter((r, i) => to(r) - from(r) - r.covered_seconds * 1000 < 1000 ||
      i === rows.length - 1 && !gaps.some(g => g.reason !== 'not_yet' && Date.parse(g.start_utc) < to(r) && Date.parse(g.end_utc) > from(r)));
  }

  /* Times with a sustained decode problem, by the shared rule, each from its first to its last row with a problem.
     recovered: when enough good evidence had arrived after it, or null. after: what is known since.
       recovered   enough evidence below the limit
       continues   still there in the newest row
       again       another such period follows first
       better      below the limit, but not for long enough
       more        still at or above the limit, but too little unbroken data to call it sustained
       silent      nothing accepted since, so unknown
       unknown     nothing stored since */
  // Rows come oldest first. The rows that start from a on, and before b.
  function first(rows, t) { let a = 0, b = rows.length; while (a < b) { const m = (a + b) >> 1; if (from(rows[m]) < t) a = m + 1; else b = m; } return a; }
  const between = (rows, a, b) => rows.slice(first(rows, a), first(rows, b));

  function periods(rows, gaps, o = DEFAULTS) {
    const found = [], whole = evidence(rows, gaps), history = Decode.history(whole, o);
    let judged = false, last = null;
    whole.forEach((r, i) => {
      if (accepted(r) === 0n) return;                      // adds no evidence
      const d = history[i];
      if (d && !d.inconsistent) judged = true;
      if (!d?.sustained) return;
      if (last && d.from < last.to) last.to = Math.max(last.to, d.last);
      else found.push(last = { from: from(whole.slice(first(whole, d.from), i + 1).find(x => problems(x) > 0n)), to: d.last });
    });
    const newest = rows.length ? to(rows.at(-1)) : 0;
    found.forEach((p, n) => {
      const limit = found[n + 1]?.from ?? Infinity, start = first(whole, p.to), stop = first(whole, limit);
      let good = 0;
      p.recovered = null;
      for (let i = start; i < stop && p.recovered === null; i++) {
        if (accepted(whole[i]) === 0n) continue;
        good += whole[i].covered_seconds;
        const d = history[i];                                // only evidence from after the period counts
        if (d && !d.inconsistent && d.from >= p.to && d.share < o.decodeShare) p.recovered = d.to;
      }
      p.good = good;
      const since = sum(between(rows, p.to, limit).filter(r => !contradicting(r)));
      const still = since.bad > 0n && Number(since.bad) / Number(since.accepted) >= o.decodeShare;
      p.after = p.recovered !== null ? 'recovered' : limit < Infinity ? 'again' : p.to >= newest ? 'continues' : still ? 'more' : good ? 'better' : first(rows, p.to) < rows.length ? 'silent' : 'unknown';
    });
    return { periods: found, judged };
  }

  // Joins neighboring rows that match, without bridging missing time.
  function runsOf(rows, match) {
    const out = [];
    let last = null;
    for (const r of rows) {
      if (match(r)) {
        if (last && out.length && last === out.at(-1).row && from(r) - to(last) < 1000 && last.source_id === r.source_id) { out.at(-1).to = to(r); out.at(-1).row = r; }
        else out.push({ from: from(r), to: to(r), row: r });
      }
      last = r;
    }
    return out.map(({ from, to }) => ({ from, to }));
  }

  /* Everything worth a line on the timeline, newest first. data: a windows answer. end: where the range that can hold data ends.
     Types: problem, brief, contradiction, silent, refused, missing, stopped. */
  function events(data, end, o = DEFAULTS) {
    const { rows } = data, gaps = data.coverage.gaps.filter(g => Date.parse(g.start_utc) < end);
    const { periods: found, judged } = periods(rows, gaps, o), out = [], add = (type, list) => list.forEach(x => out.push({ type, ...x }));
    const inside = x => found.some(p => x.from < p.to && x.to > p.from);
    const templates = x => { const t = sum(between(rows, x.from, x.to)); return t.missing_template * 2n >= t.invalid + t.missing_template; };
    // Right after missing time, and nothing was wrong before it. That fits a restart, and proves none.
    const warmup = x => {
      const before = rows[first(rows, x.from) - 1];
      const gap = gaps.some(g => g.reason === 'missing' && Math.abs(Date.parse(g.end_utc) - x.from) < 1000);
      return gap && templates(x) && x.to - x.from <= o.warmupSeconds * 1000 && !(before && problems(before) > 0n);
    };
    const describe = x => ({ ...x, templates: templates(x), warmup: warmup(x) });
    add('problem', found.map(describe));
    add('contradiction', runsOf(rows, contradicting));
    add('brief', runsOf(rows, r => problems(r) > 0n && !contradicting(r)).filter(x => !inside(x)).map(describe));
    const long = x => x.to - x.from >= o.quietSeconds * 1000;
    add('silent', runsOf(rows, r => BigInt(r.counts.datagrams) === 0n).filter(long));
    add('refused', runsOf(rows, r => BigInt(r.counts.datagrams) > 0n && accepted(r) === 0n).filter(long));
    add('missing', gaps.filter(g => g.reason !== 'not_yet').map(g => ({ from: Date.parse(g.start_utc), to: Date.parse(g.end_utc) })));
    add('stopped', gaps.filter(g => g.reason === 'not_yet').map(g => ({ from: Date.parse(g.start_utc), to: Math.min(end, Date.parse(g.end_utc)) })));
    out.sort((a, b) => b.from - a.from || b.to - a.to);
    return { list: out, judged };
  }

  /* What the page leads with, most urgent first. problem: why status or windows failed. live: the range follows the clock. */
  function findings({ problem, freshness, data, end, live }, o = DEFAULTS) {
    const out = [], add = (level, code, facts) => out.push({ level, code, ...facts });
    if (problem) { add('bad', problem); return out; }
    if (freshness.state === 'empty') { add('warn', 'nothing_stored'); return out; }
    if (freshness.state === 'stale') add('bad', 'data_stopped', { last: Date.parse(freshness.newest_window_end_utc) });
    if (!data || data.coverage.state === 'none' || !data.rows.length) {
      if (!(live && freshness.state === 'stale')) add('warn', 'range_unknown');
      return out;
    }
    const { list, judged } = events(data, end, o), all = sum(data.rows), newest = to(data.rows.at(-1));
    const first = type => list.find(e => e.type === type), atEnd = type => list.find(e => e.type === type && e.to >= newest);
    const contradiction = first('contradiction'), problem1 = first('problem');
    if (contradiction) add('warn', 'contradiction', contradiction);
    if (problem1 && problem1.after !== 'recovered') add('warn', 'problem', problem1);
    if (all.datagrams === 0n) add('info', 'idle');
    else if (!all.contradicts && all.accepted === 0n) add('warn', 'all_refused');
    else {
      if (atEnd('silent')) add('warn', 'silent', atEnd('silent'));
      if (atEnd('refused')) add('warn', 'refused', atEnd('refused'));
      if (all.records === 0n) add('warn', all.templates > 0n ? 'no_records' : 'nothing_decoded');
      if (!judged && !contradiction) add('info', 'too_little');
    }
    if (first('missing')) add('warn', 'missing', { seconds: list.filter(e => e.type === 'missing').reduce((n, e) => n + (e.to - e.from) / 1000, 0), truncated: data.coverage.gaps_truncated });
    if (problem1?.after === 'recovered') add('info', 'recovered', problem1);
    if (first('brief')) add('info', 'brief', { ...first('brief'), count: list.filter(e => e.type === 'brief').length });
    if (!out.length) add('good', 'no_problems');
    return out;
  }

  // Equal intervals for the chart and the table, at most `most` of them. Edges are whole UTC multiples of the step.
  const STEPS = [1, 5, 10, 15, 30, 60, 120, 180, 360, 720, 1440].map(n => n * MIN);
  function intervals(rows, start, end, least = MIN, most = 30) {
    const step = STEPS.find(s => s >= least && Math.ceil(end / s) - Math.floor(start / s) <= most) ?? STEPS.at(-1), out = [];
    for (let t = Math.floor(start / step) * step; t < end; t += step) out.push({ from: Math.max(t, start), to: Math.min(t + step, end), rows: [] });
    const zero = Math.floor(start / step);
    for (const r of rows) out[Math.min(out.length - 1, Math.max(0, Math.floor(from(r) / step) - zero))]?.rows.push(r);
    return { step, list: out.map(({ rows: own, ...x }) => ({ ...x, known: own.length > 0, covered: Math.min(1, own.reduce((n, r) => n + r.covered_seconds, 0) * 1000 / (x.to - x.from)), ...sum(own) })) };
  }

  // How many records carried each optional field. Not seen never means not supported.
  function fields(t) {
    const of = (key, whole, unit) => ({ key, unit, seen: t[key], whole, state: whole === 0n ? 'unmeasurable' : t[key] > 0n ? 'seen' : 'not_seen' });
    return [of('ipv4', t.records, 'records'), of('ipv6', t.records, 'records'), of('vlan', t.records, 'records'), of('interfaces', t.records, 'records'), of('sampling', t.records + t.options, 'records and options')];
  }

  return { MIN, DEFAULTS, sum, evidence, periods, events, findings, intervals, fields };
})();
if (typeof module !== 'undefined') module.exports = HealthModel;
