// FlowWatch traffic chart. Load after ../ui/ui.js. See README.md.
var FlowChart = (function () {
  'use strict';
  var format = (typeof FlowUI !== 'undefined' ? FlowUI : require('../ui/ui.js')).format;

  // Counts that make sense per second. Octets are left out on purpose: per second they would read as bandwidth.
  var METRICS = {
    records: 'records', options: 'options records', datagrams: 'datagrams', rejected: 'rejected datagrams', invalid: 'invalid datagrams',
    missing_template: 'datagrams missing a template', templates: 'template records', ipv4: 'IPv4 records', ipv6: 'IPv6 records',
    vlan: 'records with a VLAN', interfaces: 'records with an interface', sampling: 'records with sampling metadata'
  };
  var MIN = 60000, HOUR = 60 * MIN, DAY = 24 * HOUR;
  var STEPS = [1, 2, 5, 10, 15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 10800, 21600, 43200, 86400, 172800, 604800].map(function (s) { return s * 1000; });
  var GAP = 1000; // the offline viewer and the history service also start a gap at one second

  function stepFor(ms) { return STEPS.find(function (s) { return s >= ms; }) || Math.ceil(ms / DAY) * DAY; }
  function metric(name) {
    if (!Object.prototype.hasOwnProperty.call(METRICS, name)) throw new Error('Not a rate that can be plotted: ' + name);
    return METRICS[name];
  }

  // --- Input. A window is { start, end, seconds, value, sampled }, with times in milliseconds.
  // value is a whole number or BigInt, or null when the count is unavailable. ---

  // Rows from the offline viewer's FlowWatch.parse.
  function fromSummary(rows, name) {
    metric(name);
    return rows.map(function (r) {
      return { start: r.start, end: r.end, seconds: r.seconds, value: r[name], sampled: r.sampling > 0 };
    });
  }
  // Rows from the read API's windows query. Its counters are exact decimal text.
  function fromApi(rows, name) {
    metric(name);
    return rows.map(function (r) {
      return { start: Date.parse(r.start_utc), end: Date.parse(r.end_utc), seconds: r.covered_seconds,
        value: BigInt(r.counts[name]), sampled: r.counts.sampling !== '0' };
    });
  }

  function clean(windows) {
    return windows.filter(function (w) { return w.end > w.start && w.seconds > 0; })
      .sort(function (a, b) { return a.start - b.start || a.end - b.end; });
  }

  // Every part of the range without a usable window. reasons is an optional list of { start, end, reason }.
  function findGaps(windows, range, reasons) {
    var out = [], at = range.start;
    function gap(a, b, unavailable) {
      a = Math.max(a, range.start); b = Math.min(b, range.end);
      if (b - a < Math.min(GAP, range.end - range.start)) return;
      var why = unavailable ? 'unavailable' : 'missing';
      (reasons || []).some(function (r) { var hit = r.start < b && r.end > a; if (hit && !unavailable) why = r.reason; return hit; });
      out.push({ gap: true, start: a, end: b, reason: why });
    }
    windows.forEach(function (w) {
      if (w.end <= range.start || w.start >= range.end) return;
      gap(at, w.start);
      if (w.value === null || w.value === undefined) gap(w.start, w.end, true);
      at = Math.max(at, w.end);
    });
    gap(at, range.end);
    return out;
  }

  // Turns windows into at most about max points. A point never spans a gap, so nothing can join across one.
  function build(windows, range, max, reasons, forced) {
    var seen = windows.filter(function (w) { return w.end > range.start && w.start < range.end; });
    var gaps = findGaps(seen, range, reasons), usable = seen.filter(function (w) { return w.value !== null && w.value !== undefined; });
    var step = forced !== undefined ? forced : usable.length > max ? stepFor((range.end - range.start) / max) : 0;
    var points = [], p = null, g = 0, overlaps = 0, prevEnd = -Infinity;
    usable.forEach(function (w) {
      if (prevEnd - w.start >= GAP) overlaps++;
      prevEnd = Math.max(prevEnd, w.end);
      while (g < gaps.length && gaps[g].start < w.start) { g++; }
      var slot = step ? Math.floor(w.start / step) : null, rate = Number(w.value) / w.seconds;
      if (!p || !step || p.slot !== slot || p.gapsBefore !== g) {
        p = { start: w.start, end: w.end, seconds: 0, value: 0n, windows: 0, sampled: 0, low: Infinity, high: -Infinity, slot: slot, gapsBefore: g, partial: false };
        points.push(p);
      }
      p.end = Math.max(p.end, w.end);
      p.seconds += w.seconds;
      p.value += BigInt(w.value);
      p.windows++;
      if (w.sampled) p.sampled++;
      if (rate < p.low) p.low = rate;
      if (rate > p.high) { p.high = rate; p.highAt = w.start; }
      if (w.seconds < (w.end - w.start) / 1000 - 1) p.partial = true; // a server bucket with missing time
    });
    g = 0;
    points.forEach(function (q) {
      q.rate = Number(q.value) / q.seconds;
      if (!step) return;
      var a = q.slot * step, b = a + step;
      while (g < gaps.length && gaps[g].end <= a) g++;
      for (var i = g; i < gaps.length && gaps[i].start < b; i++) if (gaps[i].end > a) q.partial = true;
    });
    var runs = [], last = null;
    points.forEach(function (q) {
      if (last && last.gapsBefore === q.gapsBefore) runs[runs.length - 1].push(q); else runs.push([q]);
      last = q;
    });
    var items = points.concat(gaps).sort(function (a, b) { return a.start - b.start || a.end - b.end; });
    return { range: range, step: step, points: points, gaps: gaps, runs: runs, items: items, windows: usable.length, overlaps: overlaps,
      sampled: points.reduce(function (n, q) { return n + q.sampled; }, 0),
      unknown: gaps.reduce(function (n, q) { return n + q.end - q.start; }, 0) };
  }

  // --- Scales ---
  function niceStep(raw) {
    var p = Math.pow(10, Math.floor(Math.log10(raw))), f = raw / p;
    return (f <= 1 ? 1 : f <= 2 ? 2 : f <= 2.5 && p >= 10 ? 2.5 : f <= 5 ? 5 : 10) * p;
  }
  // Always linear from zero.
  function yTicks(max) {
    max = max > 0 ? max : 1;
    var step = niceStep(max / 4), n = Math.max(1, Math.ceil(max / step - 1e-9)), out = [];
    for (var i = 0; i <= n; i++) out.push(Number((i * step).toPrecision(12)));
    return out;
  }
  function yLabel(v, top) {
    return v !== 0 && top >= 10000 ? v.toLocaleString('en-US', { notation: 'compact', maximumFractionDigits: 2 }) : v.toLocaleString('en-US', { maximumSignificantDigits: 6 });
  }
  var MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
  function day(ms) { var d = new Date(ms); return d.getUTCDate() + ' ' + MONTHS[d.getUTCMonth()]; }
  function clock(ms, seconds) { return new Date(ms).toISOString().slice(11, seconds ? 19 : 16); }
  function xTicks(range, room) {
    var step = stepFor((range.end - range.start) / Math.max(2, room)), out = [];
    for (var t = Math.ceil(range.start / step) * step; t <= range.end; t += step) {
      out.push({ at: t, text: step >= DAY || t % DAY === 0 ? day(t) : clock(t, step < MIN) });
    }
    return out;
  }
  // "1 Dec 13:40 to 13:45 UTC". Seconds appear only when they matter.
  function span(a, b) {
    var s = a % MIN !== 0 || b % MIN !== 0, same = Math.floor(a / DAY) === Math.floor((b - 1) / DAY) && b % DAY !== 0;
    return day(a) + ' ' + clock(a, s) + ' to ' + (same ? '' : day(b) + ' ') + clock(b, s) + ' UTC';
  }

  // The top of the axis when a few values dwarf the rest, or null when none do.
  function typicalTop(points) {
    if (points.length < 20) return null;
    var v = points.map(function (p) { return p.high; }).sort(function (a, b) { return a - b; });
    var usual = v[Math.floor(v.length * 0.95)];
    return usual > 0 && v[v.length - 1] > 4 * usual ? usual * 1.2 : null;
  }

  // --- Words. The tooltip, the screen reader text and the table all use these. ---
  var REASONS = {
    missing: 'no window was received', expired: 'past its retention', not_yet: 'after the newest window',
    unavailable: 'the count could not be read exactly'
  };
  function number(r) { return r > 0 && r < 0.01 ? '<0.01' : r.toLocaleString('en-US', { maximumFractionDigits: 2 }); }
  function describe(it, unit) {
    if (it.gap) return ['Unknown', span(it.start, it.end), format.duration((it.end - it.start) / 1000) + ' unknown: ' + (REASONS[it.reason] || REASONS.missing)];
    var out = [(it.windows > 1 ? 'Average ' : '') + number(it.rate) + ' ' + unit + '/s', span(it.start, it.end),
      format.count(it.value) + ' ' + unit + ' in ' + format.duration(it.seconds) + (it.windows > 1 ? ', ' + format.count(it.windows) + ' windows' : '')];
    if (it.value === 0n) out.push('Measured zero, not a gap');
    if (it.windows > 1 && it.high > it.low) out.push('Lowest ' + number(it.low) + '/s, highest ' + number(it.high) + '/s at ' + (it.end - it.start > DAY ? day(it.highAt) + ' ' : '') + clock(it.highAt));
    if (it.partial) out.push('Partial: some of this interval is unknown');
    if (it.sampled) out.push('Sampling metadata seen. Not scaled up.');
    return out;
  }

  var core = { fromSummary: fromSummary, fromApi: fromApi, clean: clean, findGaps: findGaps, build: build, yTicks: yTicks, yLabel: yLabel, xTicks: xTicks,
    span: span, typicalTop: typicalTop, describe: describe };
  if (typeof document === 'undefined') return core;

  // --- Drawing ---
  var NS = 'http://www.w3.org/2000/svg', count = 0;
  function svg(tag, attrs, text) {
    var n = document.createElementNS(NS, tag);
    for (var k in attrs) n.setAttribute(k, attrs[k]);
    if (text !== undefined) n.textContent = text;
    return n;
  }
  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text !== undefined) n.textContent = text;
    return n;
  }
  function button(text) { var b = el('button', 'fw-button fw-chart__button', text); b.type = 'button'; return b; }
  var T = 14, H = 220, STRIP = 10, R = 14;

  // options: { label, metric, onZoom }. label names the chart for screen readers.
  // onZoom(range or null) lets a page fetch finer windows and call update again.
  function create(root, options) {
    var unit = metric(options.metric), id = 'fw-chart-' + (++count);
    var data = null, zoom = null, view = null, prior = null, geo = null, active = null, anchor = null, capped = false, picking = false, drag = null, late = false, frame = 0;

    var bar = el('div', 'fw-chart__bar'), legend = el('ul', 'fw-legend'), tools = el('div', 'fw-chart__tools');
    var pick = button('Select range'), into = button('Zoom to selection'), reset = button('Reset zoom'), cap = button('Focus on typical values');
    pick.setAttribute('aria-pressed', 'false'); cap.setAttribute('aria-pressed', 'false');
    tools.append(cap, pick, into, reset);
    bar.append(legend, tools);
    var plot = el('div', 'fw-chart__plot'), drawing = svg('svg', { 'aria-hidden': 'true' }), tip = el('div', 'fw-chart__tip');
    plot.tabIndex = 0;
    plot.setAttribute('role', 'slider');
    plot.setAttribute('aria-label', options.label);
    plot.setAttribute('aria-describedby', id + '-keys');
    tip.setAttribute('aria-hidden', 'true');
    tip.hidden = true;
    plot.append(drawing, tip);
    var notes = el('div', 'fw-chart__notes fw-muted'), status = el('p', 'fw-sr');
    status.setAttribute('role', 'status');
    var keys = el('p', 'fw-sr', 'Left and Right move between points, Home and End jump to the ends. Hold Shift to select, then press Enter to zoom. Escape clears the selection, then the zoom.');
    keys.id = id + '-keys';
    var details = el('details', 'fw-chart__data'), table = el('table', 'fw-table'), wrap = el('div', 'fw-table-wrap');
    details.append(el('summary', '', 'Show as table'), wrap);
    wrap.tabIndex = 0;
    wrap.setAttribute('role', 'region');
    wrap.setAttribute('aria-label', options.label + ', table');
    wrap.append(table);
    root.classList.add('fw-chart');
    root.replaceChildren(bar, plot, notes, keys, status, details);

    function range() { return zoom || data.range; }
    function key(cls, text) { var li = el('li', cls, text); legend.append(li); }

    function draw() {
      frame = 0;
      var W = plot.clientWidth;
      if (!data || !W) return;
      var keep = active && !tip.hidden ? (active.start + active.end) / 2 : null, held = anchor ? (anchor.start + anchor.end) / 2 : null;
      // The label width depends only on the text length, so the plot does not move with the font.
      var r = range(), max = Math.max(24, Math.floor((W - 70) / 2));
      view = build(data.windows, r, max, data.gaps);
      prior = data.prior ? build(data.prior, r, max, null, view.step) : null;
      var top = Math.max.apply(null, view.points.map(function (p) { return p.high; }).concat(prior ? prior.points.map(function (p) { return p.rate; }) : [], 0));
      var typical = typicalTop(view.points);
      cap.hidden = typical === null;
      var limited = capped && typical !== null, ticks = yTicks(limited ? typical : top);
      top = ticks[ticks.length - 1];
      var labels = ticks.map(function (v) { return yLabel(v, top); });
      var L = Math.max(34, 14 + 7 * Math.max.apply(null, labels.map(function (s) { return s.length; }))), base = T + H, height = base + STRIP + 34;
      function x(t) { return L + (t - r.start) / (r.end - r.start) * (W - L - R); }
      function y(v) { return base - Math.min(v, top) / top * H; }
      function f(n) { return n.toFixed(2); }

      drawing.replaceChildren();
      drawing.setAttribute('viewBox', '0 0 ' + W + ' ' + height);
      drawing.setAttribute('height', height);
      var defs = svg('defs'), clip = svg('clipPath', { id: id + '-clip' }), hatch = svg('pattern', { id: id + '-hatch', width: 6, height: 6, patternUnits: 'userSpaceOnUse', patternTransform: 'rotate(35)' });
      clip.append(svg('rect', { x: L, y: T - 10, width: W - L - R, height: H + 12 }));
      hatch.append(svg('line', { x1: 0, y1: 0, x2: 0, y2: 6, class: 'fw-chart__hatch' }));
      defs.append(clip, hatch);
      drawing.append(defs);
      ticks.forEach(function (v, i) {
        drawing.append(svg('line', { x1: L, x2: W - R, y1: f(y(v)), y2: f(y(v)), class: i ? 'fw-chart__grid' : 'fw-chart__axis' }),
          svg('text', { x: L - 8, y: f(y(v) + 4), 'text-anchor': 'end' }, labels[i]));
      });
      var shown = -Infinity;
      xTicks(r, Math.floor((W - L - R) / 80)).forEach(function (t) {
        var half = t.text.length * 3.5, at = Math.min(x(t.at), W - half - 1);
        if (at - half < shown + 10) return;
        shown = at + half;
        drawing.append(svg('text', { x: f(at), y: base + STRIP + 26, 'text-anchor': 'middle' }, t.text));
      });

      var marks = svg('g', { 'clip-path': 'url(#' + id + '-clip)' }), strip = svg('g');
      function block(a, b, least) {
        a = Math.max(L, x(a)); b = Math.min(W - R, x(b));
        var w = Math.max(least, b - a);
        return { x: f(Math.min(a, W - R - w)), width: f(w) };
      }
      function rect(box, yy, h, cls, extra) { return svg('rect', Object.assign({ x: box.x, width: box.width, y: yy, height: h, class: cls }, extra)); }
      view.gaps.forEach(function (g) {
        // Narrower gaps only break the line; the strip and the notes still show them.
        if (x(g.end) - x(g.start) >= 2) marks.append(rect(block(g.start, g.end, 2), T, H, 'fw-chart__gap', { fill: 'url(#' + id + '-hatch)' }));
      });
      function trace(run) {
        var first = run[0], last = run[run.length - 1];
        return 'M' + f(x(first.start)) + ' ' + f(y(first.rate)) + run.map(function (p) { return 'L' + f(x((p.start + p.end) / 2)) + ' ' + f(y(p.rate)); }).join('') + 'L' + f(x(last.end)) + ' ' + f(y(last.rate));
      }
      var area = '', band = '', line = '';
      view.runs.forEach(function (run) {
        var t = trace(run);
        line += t;
        area += t + 'V' + base + 'H' + f(x(run[0].start)) + 'Z';
        if (!view.step) return;
        var up = [], down = [];
        run.forEach(function (p, i) {
          var at = i === 0 && run.length > 1 ? p.start : i === run.length - 1 && run.length > 1 ? p.end : (p.start + p.end) / 2;
          (run.length === 1 ? [p.start, p.end] : [at]).forEach(function (t2) { up.push(f(x(t2)) + ' ' + f(y(p.high))); down.unshift(f(x(t2)) + ' ' + f(y(p.low))); });
        });
        band += 'M' + up.concat(down).join('L') + 'Z';
      });
      if (view.step) marks.append(svg('path', { d: band, class: 'fw-chart__band' }));
      else marks.append(svg('path', { d: area, class: 'fw-chart__area' }));
      if (prior) marks.append(svg('path', { d: prior.runs.map(trace).join(''), class: 'fw-trace fw-trace--prior' }));
      marks.append(svg('path', { d: line, class: 'fw-trace' }));
      drawing.append(marks);

      var over = limited ? view.points.filter(function (p) { return p.high > top; }) : [];
      over.forEach(function (p) {
        var at = f(Math.min(W - R - 5, Math.max(L + 5, x((p.start + p.end) / 2))));
        drawing.append(svg('path', { d: 'M' + at + ' ' + (T - 12) + 'l5 8h-10z', class: 'fw-chart__over' }));
      });
      view.runs.forEach(function (run) { strip.append(rect(block(run[0].start, run[run.length - 1].end, 1), base + 6, STRIP, 'fw-chart__have')); });
      view.points.forEach(function (p) { if (p.partial) strip.append(rect(block(p.start, p.end, 3), base + 6, STRIP / 2, 'fw-chart__part')); });
      view.gaps.forEach(function (g) { strip.append(rect(block(g.start, g.end, 3), base + 6.5, STRIP - 1, 'fw-chart__lost')); });
      drawing.append(strip);
      if (!view.points.length) drawing.append(svg('text', { x: (L + W - R) / 2, y: T + H / 2, 'text-anchor': 'middle', class: 'fw-chart__empty' }, 'No data in this range'));

      var select = svg('rect', { y: T, height: H, class: 'fw-chart__select' });
      var hair = svg('line', { y1: T - 4, y2: base + 6 + STRIP, class: 'fw-chart__hair' }), dot = svg('circle', { r: 5, class: 'fw-chart__dot' });
      [select, hair, dot].forEach(function (n) { n.setAttribute('visibility', 'hidden'); });
      drawing.append(select, hair, dot);
      geo = { x: x, y: y, W: W, L: L, r: r, top: top, select: select, hair: hair, dot: dot };

      legend.replaceChildren();
      key('', view.step ? 'Average ' + unit + '/s' : unit.charAt(0).toUpperCase() + unit.slice(1) + '/s');
      if (view.step) key('fw-chart__key--band', 'Lowest to highest window');
      if (prior) key('fw-legend--prior', data.priorLabel);
      if (view.gaps.length) key('fw-chart__key--gap', 'Unknown');
      if (view.points.some(function (p) { return p.partial; })) key('fw-chart__key--part', 'Partly unknown');
      say(over, limited);
      reset.hidden = !zoom;
      plot.setAttribute('aria-valuemin', 1);
      plot.setAttribute('aria-valuemax', Math.max(1, view.items.length));
      function inside(t) { return t !== null && t >= r.start && t < r.end && view.items.length > 0; }
      if (inside(keep)) { // new data keeps the reader's place and selection
        anchor = inside(held) ? view.items[find(held)] : null;
        show(find(keep));
      } else hide();
      if (details.open) fill();
    }

    function say(over, limited) {
      var out = [span(view.range.start, view.range.end) + (view.step ? '. Each point covers up to ' + format.duration(view.step / 1000) + '; zoom in for more detail.' : '.')];
      if (view.gaps.length) out.push(format.count(view.gaps.length) + (view.gaps.length === 1 ? ' gap' : ' gaps') + ', ' + format.duration(view.unknown / 1000) + ' in total. Activity then is unknown, not zero.');
      if (limited) {
        var peak = Math.max.apply(null, over.map(function (p) { return p.high; }));
        out.push('The axis stops at ' + number(geo.top) + '. Arrows mark ' + format.count(over.length) + ' higher ' + (over.length === 1 ? 'point' : 'points') + ', up to ' + number(peak) + ' ' + unit + '/s.');
      }
      if (view.sampled) out.push('Sampling metadata seen in ' + format.count(view.sampled) + ' of ' + format.count(view.windows) + ' windows. Values are as observed, not scaled up.');
      if (view.overlaps) out.push(format.count(view.overlaps) + (view.overlaps === 1 ? ' window overlaps' : ' windows overlap') + ' another, so some traffic may be counted twice.');
      notes.replaceChildren.apply(notes, out.map(function (t) { return el('p', '', t); }));
    }

    function find(t) {
      var lo = 0, hi = view.items.length - 1;
      while (lo < hi) { var m = (lo + hi + 1) >> 1; if (view.items[m].start <= t) lo = m; else hi = m - 1; }
      return lo;
    }
    function at(it) { var g = geo; return Math.max(g.L, Math.min(g.W - R, g.x((Math.max(it.start, g.r.start) + Math.min(it.end, g.r.end)) / 2))); }

    function show(i) {
      var it = view.items[i], g = geo;
      if (!it) return;
      active = it;
      var px = at(it), words = describe(it, unit);
      if (prior) {
        var mid = (it.start + it.end) / 2, was = prior.points.find(function (p) { return p.start <= mid && p.end > mid; });
        words.splice(1, 0, data.priorLabel + ': ' + (was ? number(was.rate) + ' ' + unit + '/s' : 'unknown'));
      }
      g.hair.setAttribute('x1', px); g.hair.setAttribute('x2', px); g.hair.setAttribute('visibility', 'visible');
      g.dot.setAttribute('visibility', it.gap ? 'hidden' : 'visible');
      if (!it.gap) { g.dot.setAttribute('cx', px); g.dot.setAttribute('cy', g.y(it.rate)); }
      tip.replaceChildren(el('strong', '', words[0]));
      words.slice(1).forEach(function (w) { tip.append(el('span', '', w)); });
      tip.hidden = false;
      var w = tip.offsetWidth, left = px + 14 + w > g.W ? px - 14 - w : px + 14;
      tip.style.left = Math.max(0, Math.min(left, g.W - w)) + 'px';
      var chosen = selection();
      if (chosen) {
        var a = Math.max(g.L, g.x(chosen.start)), b = Math.min(g.W - R, g.x(chosen.end));
        g.select.setAttribute('x', a); g.select.setAttribute('width', Math.max(1, b - a));
      }
      g.select.setAttribute('visibility', chosen ? 'visible' : 'hidden');
      into.hidden = !chosen || !!drag;
      plot.setAttribute('aria-valuenow', i + 1);
      plot.setAttribute('aria-valuetext', words.join('. ') + (chosen ? '. Selected ' + span(chosen.start, chosen.end) : ''));
    }
    function hide() {
      active = null;
      tip.hidden = true;
      if (geo) [geo.hair, geo.dot, geo.select].forEach(function (n) { n.setAttribute('visibility', 'hidden'); });
      anchor = null;
      into.hidden = true;
      plot.setAttribute('aria-valuenow', 1);
      plot.setAttribute('aria-valuetext', view && view.items.length ? describe(view.items[0], unit).join('. ') : 'No data');
    }
    // Whole points only, so a selection never cuts one.
    function selection() {
      if (!anchor || !active || anchor === active) return null;
      return { start: Math.max(geo.r.start, Math.min(anchor.start, active.start)), end: Math.min(geo.r.end, Math.max(anchor.end, active.end)) };
    }
    function setZoom(next) {
      if (next && next.end - next.start < 2 * GAP) return;
      zoom = next;
      active = anchor = null;
      tip.hidden = true;
      if (picking) togglePick();
      draw();
      status.textContent = next ? 'Zoomed to ' + span(next.start, next.end) : 'Zoom reset. ' + span(data.range.start, data.range.end);
      if (options.onZoom) options.onZoom(next ? { start: next.start, end: next.end } : null);
    }
    function togglePick() {
      picking = !picking;
      pick.setAttribute('aria-pressed', String(picking));
      plot.classList.toggle('fw-chart__plot--pick', picking);
    }

    function under(e) { return find(geo.r.start + (e.clientX - plot.getBoundingClientRect().left - geo.L) / (geo.W - geo.L - R) * (geo.r.end - geo.r.start)); }
    function selects(e) { return picking || e.pointerType === 'mouse'; }
    plot.addEventListener('pointerdown', function (e) {
      if (!geo || !view.items.length || e.button !== 0) return;
      anchor = null;
      if (selects(e)) { drag = e.pointerId; plot.setPointerCapture(e.pointerId); anchor = view.items[under(e)]; }
      show(under(e));
    });
    plot.addEventListener('pointermove', function (e) {
      if (!geo || !view.items.length || (drag !== null && drag !== e.pointerId)) return;
      if (drag === null && selection()) return; // keep a finished selection in place
      show(under(e));
    });
    plot.addEventListener('pointerup', function (e) {
      if (drag !== e.pointerId) return;
      drag = null;
      var chosen = selection();
      anchor = null;
      if (chosen) setZoom(chosen); else if (late) draw(); else if (active) show(view.items.indexOf(active));
      late = false;
    });
    plot.addEventListener('pointercancel', function () { drag = null; hide(); if (late) draw(); late = false; });
    plot.addEventListener('pointerleave', function (e) { if (e.pointerType === 'mouse' && drag === null && !selection() && document.activeElement !== plot) hide(); });
    plot.addEventListener('blur', function (e) { if (drag === null && !root.contains(e.relatedTarget)) hide(); });
    plot.addEventListener('focus', function () { if (geo && !active && view.items.length && plot.matches(':focus-visible')) show(0); });
    plot.addEventListener('keydown', function (e) {
      if (!geo || !view.items.length || e.ctrlKey || e.metaKey || e.altKey) return;
      var last = view.items.length - 1, i = active ? view.items.indexOf(active) : -1, to = null;
      if (e.key === 'ArrowRight' || e.key === 'ArrowUp') to = Math.min(last, i + 1);
      else if (e.key === 'ArrowLeft' || e.key === 'ArrowDown') to = i < 0 ? last : Math.max(0, i - 1);
      else if (e.key === 'PageDown') to = Math.min(last, i + 10);
      else if (e.key === 'PageUp') to = Math.max(0, i - 10);
      else if (e.key === 'Home') to = 0;
      else if (e.key === 'End') to = last;
      if (to !== null) {
        e.preventDefault();
        if (!e.shiftKey) anchor = null; else if (!anchor) anchor = active || view.items[to];
        show(to);
      } else if (e.key === 'Enter' && selection()) { e.preventDefault(); setZoom(selection()); show(0); }
      else if (e.key === 'Escape' && (selection() || zoom)) {
        e.preventDefault();
        if (selection()) { anchor = null; show(view.items.indexOf(active)); } else { setZoom(null); show(0); }
      }
    });
    pick.addEventListener('click', togglePick);
    into.addEventListener('click', function () { var s = selection(); if (s) { plot.focus(); setZoom(s); show(0); } });
    reset.addEventListener('click', function () { plot.focus(); setZoom(null); });
    cap.addEventListener('click', function () { capped = !capped; cap.setAttribute('aria-pressed', String(capped)); draw(); });

    function fill() {
      var head = el('tr'), body = el('tbody'), top = el('thead');
      var names = ['Time (UTC)', view.step ? 'Average/s' : 'Rate/s'].concat(view.step ? ['Lowest/s', 'Highest/s'] : [], ['Count', 'Measured'], prior ? [data.priorLabel + '/s'] : [], ['Notes']);
      names.forEach(function (n, i) { var th = el('th', i && i < names.length - 1 ? 'fw-num' : '', n); th.scope = 'col'; head.append(th); });
      top.append(head);
      var j = 0;
      view.items.forEach(function (it) {
        var tr = el('tr'), th = el('th', '', span(it.start, it.end).replace(' UTC', '')), mid = (it.start + it.end) / 2, was;
        th.scope = 'row';
        tr.append(th);
        function cell(text) { tr.append(el('td', 'fw-num', text)); }
        if (it.gap) cell('Unknown'); else cell(number(it.rate));
        if (view.step) { cell(it.gap ? '' : number(it.low)); cell(it.gap ? '' : number(it.high)); }
        cell(it.gap ? 'Unknown' : format.count(it.value));
        cell(it.gap ? 'None' : format.duration(it.seconds));
        if (prior) {
          while (j < prior.points.length && prior.points[j].end <= mid) j++;
          was = prior.points[j];
          cell(was && was.start <= mid ? number(was.rate) : 'Unknown');
        }
        tr.append(el('td', '', it.gap ? describe(it, unit)[2] : [it.partial ? 'Partly unknown' : '', it.sampled ? 'Sampling seen, not scaled' : '', it.value === 0n ? 'Measured zero' : ''].filter(Boolean).join(', ')));
        body.append(tr);
      });
      table.replaceChildren(el('caption', 'fw-sr', options.label), top, body);
    }
    details.addEventListener('toggle', function () { if (details.open && view) fill(); });

    var watch = new ResizeObserver(function () { if (!frame && data && (!geo || plot.clientWidth !== geo.W)) frame = requestAnimationFrame(draw); });
    watch.observe(plot);

    return {
      // next: { range: {start, end}, windows, gaps, prior: { windows, shift, label } }. shift moves the prior windows onto this range.
      update: function (next) {
        if (!(next.range.end > next.range.start)) throw new Error('The range must end after it starts');
        data = { range: { start: next.range.start, end: next.range.end }, windows: clean(next.windows), gaps: next.gaps };
        if (next.prior) {
          data.prior = clean(next.prior.windows.map(function (w) { return Object.assign({}, w, { start: w.start + next.prior.shift, end: w.end + next.prior.shift }); }));
          data.priorLabel = next.prior.label;
        }
        if (zoom && (zoom.end <= data.range.start || zoom.start >= data.range.end)) zoom = null;
        root.removeAttribute('aria-busy');
        if (drag !== null) late = true; else draw(); // never move the chart under a drag
      },
      // Keeps the old drawing, dimmed, while a page fetches.
      loading: function () { root.setAttribute('aria-busy', 'true'); },
      resetZoom: function () { if (zoom) setZoom(null); },
      destroy: function () { watch.disconnect(); cancelAnimationFrame(frame); root.replaceChildren(); root.classList.remove('fw-chart'); }
    };
  }

  core.create = create;
  return core;
})();
if (typeof module !== 'undefined') module.exports = FlowChart;
