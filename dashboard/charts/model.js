// Turns collector windows into chart points. No DOM, so the rules here can be tested in Node.
var FlowChartModel = (function (UI) {
  'use strict';
  var MIN = 60000, HOUR = 60 * MIN, DAY = 24 * HOUR;
  // Same tolerance as the offline viewer: smaller holes are timer drift, not missing data.
  var DRIFT = 1000;
  var STEPS = [1000, 2000, 5000, 10000, 15000, 30000, MIN, 2 * MIN, 5 * MIN, 10 * MIN, 15 * MIN, 30 * MIN, HOUR, 2 * HOUR, 3 * HOUR, 6 * HOUR, 12 * HOUR,
    DAY, 2 * DAY, 5 * DAY, 10 * DAY, 30 * DAY, 90 * DAY, 365 * DAY];
  // Only counts whose rate means something. Octets are left out on purpose: octets per second would read as bandwidth.
  var MEASURES = { records: 'records/s', datagrams: 'datagrams/s' };

  function checkMeasure(measure) {
    if (!Object.prototype.hasOwnProperty.call(MEASURES, measure)) throw new Error('A chart can show records or datagrams, not ' + measure);
    return measure;
  }

  // Rows from the summary v1 parser in ../index.html: {start, end, seconds, records, datagrams, sampling}.
  function fromSummary(rows, measure) {
    checkMeasure(measure);
    return rows.map(function (r) { return { start: r.start, end: r.end, seconds: r.seconds, count: r[measure], sampled: r.sampling > 0 }; });
  }

  // Rows from the draft read API. Counts are decimal strings there because they can exceed what a number holds.
  function fromQuery(rows, measure) {
    checkMeasure(measure);
    var source = rows.length ? rows[0].source_id : null;
    return rows.map(function (r) {
      if (r.source_id !== source) throw new Error('Chart one source at a time. Windows from different sources overlap.');
      return { start: Date.parse(r.start_utc), end: Date.parse(r.end_utc), seconds: r.covered_seconds,
        windows: r.windows, count: BigInt(r.counts[measure]), sampled: BigInt(r.counts.sampling) > 0n };
    });
  }

  function usable(r) {
    return isFinite(r.start) && isFinite(r.end) && r.end > r.start && r.seconds > 0 && isFinite(r.seconds) &&
      (typeof r.count === 'bigint' ? r.count >= 0n : Number.isSafeInteger(r.count) && r.count >= 0);
  }

  // Sorts rows and drops unusable ones. A dropped row leaves a gap, never a zero.
  function prepare(rows, shift) {
    shift = shift || 0;
    var out = [];
    rows.forEach(function (r) {
      if (usable(r)) out.push({ start: r.start + shift, end: r.end + shift, seconds: r.seconds, count: r.count, sampled: !!r.sampled, partial: !!r.partial, windows: r.windows });
    });
    out.sort(function (a, b) { return a.start - b.start || a.end - b.end; });
    var seconds = out.map(function (r) { return r.seconds; }).sort(function (a, b) { return a - b; });
    // Rows that already add up several collector windows are averages. Length alone cannot tell: a collector may use long windows.
    // '' for windows, otherwise what to call one row, such as '1 h average'.
    var size = out.length ? out[0].end - out[0].start : 0, average = '';
    if (out.some(function (r) { return r.windows > 1; })) average = (out.every(function (r) { return r.end - r.start === size; }) ? UI.format.duration(size / 1000) + ' ' : '') + 'average';
    return { rows: out, average: average, skipped: rows.length - out.length, typical: seconds.length ? seconds[seconds.length >> 1] : 0 };
  }

  // Exact sums: switch to BigInt before a number would round.
  function add(a, b) {
    if (typeof a === 'number' && typeof b === 'number' && Number.isSafeInteger(a + b)) return a + b;
    return BigInt(a) + BigInt(b);
  }

  // 0 means one point per window.
  function pickStep(data, from, to, maxPoints) {
    var n = 0;
    data.rows.forEach(function (r) { if (r.end > from && r.start < to) n++; });
    if (n <= maxPoints) return 0;
    for (var i = 0; i < STEPS.length; i++) if ((to - from) / STEPS[i] <= maxPoints && STEPS[i] > data.typical * 1000) return STEPS[i];
    return STEPS[STEPS.length - 1];
  }

  /* Points and gaps that touch [from, to), in time order.
     A window belongs to the bucket holding its start and is counted whole. A bucket is cut wherever data is missing,
     so no point, and no line between joined points, ever spans a missing interval.
     The range [from, to) must be the full range when finding gaps before the first or after the last row: pass it as domain. */
  function build(data, from, to, step, domain) {
    var items = [], cur = null, reached = null, next = null, rows = data.rows, i;
    // One extra bucket each side gives edge buckets their full contents and lets lines run off the edge.
    var pad = step || 2000 * data.typical;
    var lo = from - pad, hi = to + pad;
    if (step) { lo = Math.floor(lo / step) * step; hi = Math.ceil(hi / step) * step; }

    function close(openRight) {
      if (!cur) return;
      if (step) {
        var b = cur.key * step;
        cur.span = cur.holed ? cur.end - cur.start : step;
        if ((cur.openLeft && cur.start > b + DRIFT) || (openRight && cur.end < b + step - DRIFT)) cur.partial = true;
      }
      cur.rate = Number(cur.count) / cur.seconds;
      items.push(cur);
      cur = null;
    }
    for (i = 0; i < rows.length; i++) {
      var r = rows[i];
      if (step ? r.start < lo : r.end <= lo) { reached = Math.max(reached === null ? r.end : reached, r.end); continue; }
      if (r.start >= hi) { next = r; break; }
      var first = reached === null, hole = !first && r.start - reached >= DRIFT;
      // A second or more short of its own span: data is missing somewhere inside, so it cannot join its neighbors.
      // Rounded to a microsecond, or a fractional covered time could fall just under the limit.
      // An average at the edge of the range can reach past it. That part was not asked for, so it is not missing.
      var beyond = data.average && domain ? Math.max(0, domain.from - r.start) + Math.max(0, r.end - domain.to) : 0;
      var inside = Math.round((r.end - r.start - beyond - r.seconds * 1000) * 1000) / 1000, holed = inside >= DRIFT;
      var part = holed || beyond > 0 || r.partial;
      var key = step ? Math.floor(r.start / step) : i, rate = Number(r.count) / r.seconds;
      if (!cur || hole || holed || cur.holed || key !== cur.key) {
        var before = cur ? cur.holed : false;
        close(hole);
        if (hole) items.push({ gap: true, start: reached, end: r.start });
        cur = { key: key, start: r.start, end: r.end, seconds: 0, count: 0, low: rate, high: -1, highAt: 0, highPartial: false, windows: 0,
          span: r.end - r.start, partial: holed, sampled: false, overlap: false, holed: holed, inside: holed ? inside : 0, openLeft: first || hole,
          joined: !first && !hole && !holed && !before };
        if (!step && !data.average && r.seconds < 0.9 * data.typical) { cur.partial = true; cur.span = data.typical * 1000; }
      }
      if (reached !== null && reached - r.start >= DRIFT) cur.overlap = true;
      cur.end = Math.max(cur.end, r.end);
      cur.seconds += r.seconds; cur.count = add(cur.count, r.count); cur.windows++;
      cur.low = Math.min(cur.low, rate);
      if (rate > cur.high) { cur.high = rate; cur.highAt = r.start; cur.highPartial = part; }
      cur.sampled = cur.sampled || r.sampled; cur.partial = cur.partial || part;
      reached = Math.max(reached === null ? r.end : reached, r.end);
    }
    var lost = next !== null && reached !== null && next.start - reached >= DRIFT;
    close(next === null || lost);
    if (lost) items.push({ gap: true, start: reached, end: next.start });

    // Unknown time at either end of the full range.
    domain = domain || { from: from, to: to };
    if (!rows.length) items.push({ gap: true, start: domain.from, end: domain.to });
    else {
      if (rows[0].start - domain.from >= DRIFT) items.unshift({ gap: true, start: domain.from, end: rows[0].start });
      if (next === null && domain.to - reached >= DRIFT) items.push({ gap: true, start: reached, end: domain.to });
    }
    items.forEach(function (p) { p.average = data.average; p.visible = p.end > from && p.start < to; });
    return items;
  }

  function niceScale(max, count) {
    if (!(max > 0)) return { max: 1, step: 1 };
    var raw = max / count, mag = Math.pow(10, Math.floor(Math.log10(raw))), step = 10 * mag;
    [1, 2, 2.5, 5].some(function (m) { if (m * mag >= raw * (1 - 1e-9)) { step = m * mag; return true; } return false; });
    return { max: step * Math.ceil(max / step - 1e-9), step: step };
  }

  // A scale limit when a few points tower over the rest, otherwise null.
  function outlierLimit(items) {
    var v = items.filter(function (p) { return !p.gap && p.visible; }).map(function (p) { return p.high; }).sort(function (a, b) { return a - b; });
    if (v.length < 20) return null;
    var usual = v[Math.floor(0.95 * (v.length - 1))];
    return usual > 0 && v[v.length - 1] > 5 * usual ? usual * 1.1 : null;
  }

  function timeTicks(from, to, count) {
    var step = STEPS[STEPS.length - 1], out = [];
    STEPS.some(function (s) { if ((to - from) / s <= count) { step = s; return true; } return false; });
    for (var t = Math.ceil(from / step) * step; t <= to; t += step) out.push(t);
    return { step: step, at: out };
  }

  // --- Text ---
  var MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
  function day(t) { var d = new Date(t); return MONTHS[d.getUTCMonth()] + ' ' + d.getUTCDate(); }
  function clock(t, seconds) { return new Date(t).toISOString().slice(11, seconds ? 19 : 16); }
  function range(a, b, year) {
    a = Math.round(a / 1000) * 1000; b = Math.round(b / 1000) * 1000;
    var s = a % MIN !== 0 || b % MIN !== 0, y = function (t) { return year ? ', ' + new Date(t).getUTCFullYear() : ''; };
    var same = Math.floor(a / DAY) === Math.floor(b / DAY);
    return day(a) + y(a) + ', ' + clock(a, s) + ' to ' + (same ? '' : day(b) + y(b) + ', ') + clock(b, s) + ' UTC';
  }
  function moment(t) { t = Math.round(t / 1000) * 1000; return day(t) + ', ' + clock(t, t % MIN !== 0) + ' UTC'; }
  function tickTime(t, step) { return step >= DAY || t % DAY === 0 ? day(t) : clock(t, step < MIN); }
  function tickValue(v, max) {
    var units = max >= 1e9 ? [1e9, 'B'] : max >= 1e6 ? [1e6, 'M'] : max >= 1e4 ? [1e3, 'K'] : [1, ''];
    // Significant digits, so a scale far below one record per second still has distinct labels.
    return (v / units[0]).toLocaleString('en-US', { maximumSignificantDigits: 6 }) + (v ? units[1] : '');
  }
  function rate(v, measure) { return UI.format.rate(v).replace('records/s', MEASURES[measure]); }

  // Plain words for everything unusual about a point.
  function notes(p) {
    var d = function (ms) { return UI.format.duration(ms / 1000); }, out = [];
    if (p.gap) return [(p.average ? 'No usable data for ' : 'No usable window for ') + d(p.end - p.start)];
    if (p.average) out.push(p.windows > 1 ? 'Combines ' + p.windows + ' rows, each a ' + p.average : 'A ' + p.average);
    if (p.partial) out.push('Partial: covers ' + UI.format.duration(p.seconds) + ' of ' + d(p.span));
    if (p.inside) out.push(d(p.inside) + ' missing within this ' + (p.average ? 'average' : 'window'));
    if (Number(p.count) === 0) out.push('Idle: measured, nothing seen');
    if (p.sampled) out.push('Sampling metadata seen, value as observed');
    if (p.overlap) out.push((p.average ? 'Averages' : 'Windows') + ' overlap, average shown');
    return out;
  }

  return { MEASURES: MEASURES, checkMeasure: checkMeasure, fromSummary: fromSummary, fromQuery: fromQuery, prepare: prepare, pickStep: pickStep, build: build,
    niceScale: niceScale, outlierLimit: outlierLimit, timeTicks: timeTicks, range: range, moment: moment, tickTime: tickTime, tickValue: tickValue, rate: rate, notes: notes };
})(typeof FlowUI !== 'undefined' ? FlowUI : require('../ui/ui.js'));
if (typeof module !== 'undefined') module.exports = FlowChartModel;
