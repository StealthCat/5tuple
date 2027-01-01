// The sustained decode problem rule, shared by the overview and the collector page. No DOM, no network.
const FlowDecode = (() => {
  'use strict';
  // Configurable starting points. The formula is the one of services/alerts.
  const DEFAULTS = { decodeShare: 0.05, decodeDatagrams: 100, decodeSeconds: 600, decodeWindows: 3 };

  /* Judges, for every row, the newest stretch up to and including it that is long enough. Rows come oldest first. One pass, so a
     full answer of the API can be judged on each refresh. Each entry is one of
       null                                    too little evidence
       {inconsistent: true, from, to}          a row reports more problems than accepted datagrams
       {share, sustained, templates, seconds, from, to, last}
     from and to bound the evidence, last is the end of the newest row with a problem or null. Times are ms.
     Rows without accepted datagrams neither break a stretch nor add to it, so silence never extends a problem or proves recovery.
     Missing time and a change of source always end the stretch. */
  function history(rows, options) {
    const o = { ...DEFAULTS, ...options }, need = BigInt(o.decodeDatagrams), least = Math.round(o.decodeSeconds * 1e6), out = [];
    let used = [], head = 0, accepted = 0n, bad = 0n, missing = 0n, time = 0, affected = 0, last = null; // the stretch is used[head…]
    let before = null, was = null; // what stands until a stretch is long enough, and the last judgement
    const restart = why => { used = []; head = 0; accepted = bad = missing = 0n; time = affected = 0; last = null; before = was = why; };
    rows.forEach((r, i) => {
      const c = r.counts, from = Date.parse(r.start_utc), end = Date.parse(r.end_utc), p = rows[i - 1];
      if (p && (p.source_id !== r.source_id || from - Date.parse(p.end_utc) >= 1000)) restart(null);
      const good = BigInt(c.datagrams) - BigInt(c.rejected), templates = BigInt(c.missing_template), problems = BigInt(c.invalid) + templates;
      if (good < 0n || problems > good) restart({ inconsistent: true, from, to: end });
      else if (good > 0n) {
        const micros = Math.round(r.covered_seconds * 1e6); // whole numbers, so that taking rows off again leaves no remainder
        used.push({ from, good, problems, templates, micros });
        accepted += good; bad += problems; missing += templates; time += micros;
        if (problems > 0n) { affected++; last = { end, at: used.length - 1 }; }
        for (let x = used[head]; accepted - x.good >= need && time - x.micros >= least && used.length - head > Math.max(1, o.decodeWindows); x = used[head]) {
          accepted -= x.good; bad -= x.problems; missing -= x.templates; time -= x.micros; head++;
          if (x.problems > 0n) affected--;
        }
        if (accepted >= need && time >= least && used.length - head >= o.decodeWindows) {
          const share = Number(bad) / Number(accepted);
          was = { share, sustained: share >= o.decodeShare && affected >= o.decodeWindows, templates: missing * 2n >= bad, seconds: time / 1e6, from: used[head].from, to: end, last: last && last.at >= head ? last.end : null };
        } else was = before;
      }
      out.push(was);
    });
    return out;
  }

  // The judgement for the newest row. To judge an earlier time, read it from the history.
  const judge = (rows, options) => history(rows, options).at(-1) ?? null;
  return { DEFAULTS, history, judge };
})();
if (typeof module !== 'undefined') module.exports = FlowDecode;
