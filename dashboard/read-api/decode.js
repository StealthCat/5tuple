// The sustained decode problem rule, shared by the overview and the collector page. No DOM, no network.
const FlowDecode = (() => {
  'use strict';
  // Configurable starting points. The formula is the one of services/alerts.
  const DEFAULTS = { decodeShare: 0.05, decodeDatagrams: 100, decodeSeconds: 600, decodeWindows: 3 };

  /* Judges the newest stretch of window rows, oldest first, that is long enough. To judge an earlier time, pass only the rows up to it.
     Returns one of
       null                                    too little evidence
       {inconsistent: true, from, to}          a row reports more problems than accepted datagrams
       {share, sustained, templates, seconds, from, to, last}
     from and to bound the evidence, last is the end of the newest row with a problem or null. Times are ms.
     Rows without accepted datagrams neither break a stretch nor add to it, so silence never extends a problem or proves recovery.
     Missing time and a change of source always end the stretch. */
  function judge(rows, options) {
    const o = { ...DEFAULTS, ...options };
    let accepted = 0n, bad = 0n, missing = 0n, seconds = 0, n = 0, affected = 0, to = null, last = null;
    for (let i = rows.length - 1; i >= 0; i--) {
      const r = rows[i], next = rows[i + 1], c = r.counts, from = Date.parse(r.start_utc), end = Date.parse(r.end_utc);
      if (next && (next.source_id !== r.source_id || Date.parse(next.start_utc) - end >= 1000)) return null;
      const good = BigInt(c.datagrams) - BigInt(c.rejected), problems = BigInt(c.invalid) + BigInt(c.missing_template);
      if (good < 0n || problems > good) return { inconsistent: true, from, to: end };
      if (good === 0n) continue;
      to ??= end;
      accepted += good; bad += problems; missing += BigInt(c.missing_template); seconds += r.covered_seconds; n++;
      if (problems > 0n) { affected++; last ??= end; }
      if (accepted >= BigInt(o.decodeDatagrams) && seconds >= o.decodeSeconds && n >= o.decodeWindows) {
        const share = Number(bad) / Number(accepted);
        return { share, sustained: share >= o.decodeShare && affected >= o.decodeWindows, templates: missing * 2n >= bad, seconds, from, to, last };
      }
    }
    return null;
  }
  return { DEFAULTS, judge };
})();
if (typeof module !== 'undefined') module.exports = FlowDecode;
