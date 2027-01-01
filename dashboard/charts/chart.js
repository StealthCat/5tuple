// Interactive time-series chart. Needs ui/ui.js and model.js. See README.md.
var FlowChart = (function (UI, M) {
  'use strict';
  var NS = 'http://www.w3.org/2000/svg', serial = 0, PAGE = 100;

  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text !== undefined) n.textContent = text;
    return n;
  }
  function svg(tag, attrs, text) {
    var n = document.createElementNS(NS, tag);
    Object.keys(attrs || {}).forEach(function (k) { n.setAttribute(k, attrs[k]); });
    if (text !== undefined) n.textContent = text;
    return n;
  }
  function px(n) { return String(Math.round(n * 10) / 10); }
  function plural(n, one) { return UI.format.count(n) + ' ' + one + (n === 1 ? '' : 's'); }

  /* options: title, rows, measure ('records' or 'datagrams'), name, from, to, missing [{start, end}],
     prior {name, rows, shift}, onrange(range or null) */
  function create(host, options) {
    var o, data, prior, domain, view = null, focus = false, id = 'fc' + (++serial);
    var items = [], priorItems = [], step = 0, geo = null, cursor = -1, page = 0, frame = 0;

    // A selection is held as two spans of UTC time, not as points: a refresh renumbers points and can change their size.
    // anchor is where it started, tail is where the cursor is. half: one end was chosen by click or tap, so selecting never needs a drag.
    var anchor = null, tail = null, half = false, dragging = false;

    // --- Fixed structure ---
    var root = el('div', 'fc'), head = el('div', 'fc-head'), title = el('h3'), legend = el('ul', 'fw-legend');
    var when = el('p', 'fw-muted'), box = el('div', 'fc-box'), plot = el('div', 'fc-plot'), tip = el('div', 'fc-tip');
    var note = el('p', 'fw-muted fc-note'), help = el('p', 'fw-muted', 'Drag across the chart to zoom, or press Select range and choose two points. With the keyboard: arrows move, Shift+arrows select, Enter zooms, Escape cancels.');
    var tools = el('div', 'fw-row'), details = el('details', 'fc-data'), tableBox = el('div'), wrap = el('div', 'fw-table-wrap fc-table'), status = el('p', 'fw-sr');
    title.id = id + '-title'; help.id = id + '-help';
    plot.tabIndex = 0;
    plot.setAttribute('role', 'slider');
    plot.setAttribute('aria-describedby', help.id);
    plot.setAttribute('aria-valuemin', '1');
    tip.hidden = true;
    tip.setAttribute('aria-hidden', 'true'); // the slider's value text says the same
    status.setAttribute('role', 'status');
    // The region stays in place and only its rows come and go. So Tab reaches it as soon as the details are open, and a redraw keeps its focus.
    wrap.tabIndex = 0;
    wrap.setAttribute('role', 'region');
    details.append(el('summary', '', 'Data table'), tableBox);
    function button(text, act) {
      var b = el('button', 'fw-button', text);
      b.type = 'button';
      b.addEventListener('click', act);
      tools.append(b);
      return b;
    }
    var zoomIn = button('Zoom in', function () { zoomAround(); });
    var reset = button('Reset zoom', function () { setView(null); });
    var pick = button('Select range', function () {
      var on = pick.getAttribute('aria-pressed') !== 'true';
      hide(); press(pick, on);
      tell(on ? 'Choose the first point of the range.' : '');
    });
    var fit = button('Focus on usual values', function () { focus = !focus; draw(); });
    press(pick, false);
    head.append(title, legend);
    box.append(plot, tip);
    root.append(head, when, box, note, status, tools, help, details);
    host.replaceChildren(root);

    // aria-disabled keeps focus on a button that has just switched itself off. ui.js ignores its clicks.
    function able(b, on) { if (on) b.removeAttribute('aria-disabled'); else b.setAttribute('aria-disabled', 'true'); }
    function press(b, on) { b.setAttribute('aria-pressed', String(on)); if (b === pick) plot.classList.toggle('fc-plot--select', on); }

    // Always spoken. Also on screen when the chart changed something the reader was doing.
    function tell(text, seen) { status.className = seen ? 'fc-status' : 'fw-sr'; status.textContent = text; }

    function shown() { return view || domain; }
    function visible() { return items.filter(function (p) { return p.visible; }); }
    function name() { return o.name || (o.measure === 'datagrams' ? 'Datagrams' : 'Decoded records'); }

    function update(next) {
      o = Object.assign({ title: 'Traffic', rows: [], measure: 'records', missing: [] }, o, next);
      M.checkMeasure(o.measure);
      data = M.prepare(o.rows);
      prior = o.prior ? M.prepare(o.prior.rows, o.prior.shift) : null;
      var rows = data.rows, last = rows.reduce(function (m, r) { return Math.max(m, r.end); }, -Infinity);
      domain = { from: o.from !== undefined ? o.from : rows.length ? rows[0].start : NaN, to: o.to !== undefined ? o.to : last };
      if (!(domain.to > domain.from)) domain = null;
      // Keep the part of a zoom that is still in range, so live updates do not throw the reader out.
      if (view) {
        var from = domain ? Math.max(view.from, domain.from) : 0, to = domain ? Math.min(view.to, domain.to) : 0;
        if (from !== view.from || to !== view.to) { view = to > from ? { from: from, to: to } : null; if (o.onrange) o.onrange(view && { from: from, to: to }); }
      }
      title.textContent = o.title;
      wrap.setAttribute('aria-label', o.title + ', data table');
      draw();
    }

    // --- Drawing ---
    // resized: only the width changed, so the table stays where the reader left it.
    function draw(resized) {
      cancelAnimationFrame(frame); frame = 0;
      var first = resized ? visible()[page * PAGE] : null;
      var keep = cursor >= 0 ? middle(tail) : null, held = anchor && geo ? selection() : null, drawn = !!chosen(), measured = !!held && covers(held);
      tip.hidden = true;
      if (!domain) {
        items = []; geo = null; cursor = -1;
        if (anchor) cancel('Selection canceled. There is no data left on the chart.');
        plot.replaceChildren(el('p', 'fw-muted', 'No usable windows. Nothing is known about this period.'));
        plot.setAttribute('aria-label', name() + ', no data'); plot.setAttribute('aria-valuemax', '1'); plot.setAttribute('aria-valuenow', '1'); plot.setAttribute('aria-valuetext', 'No usable windows');
        when.textContent = ''; note.textContent = ''; legend.replaceChildren(); tools.hidden = help.hidden = details.hidden = true;
        return;
      }
      tools.hidden = help.hidden = details.hidden = false;
      var width = plot.clientWidth, height = plot.clientHeight, size = parseFloat(getComputedStyle(plot).fontSize), v = shown();
      if (!width) return; // hidden; the resize observer draws it when it appears
      cursor = -1;
      var top = Math.round(size), bottom = Math.round(size * 2), maxPoints = Math.max(40, Math.floor((width - size * 4) / 3));
      step = M.pickStep(data, v.from, v.to, maxPoints);
      items = M.build(data, v.from, v.to, step, domain);
      priorItems = prior ? M.build(prior, v.from, v.to, step, domain) : [];

      var seen = visible(), points = seen.filter(function (p) { return !p.gap; }), peak = null, max = 0;
      points.forEach(function (p) { if (!peak || p.high > peak.high) peak = p; });
      priorItems.forEach(function (p) { if (!p.gap && p.visible) max = Math.max(max, p.rate); });
      var limit = M.outlierLimit(items);
      max = Math.max(max, peak ? peak.high : 0);
      var scale = M.niceScale(focus && limit ? limit : max, height < 200 ? 3 : 4), labels = [];
      for (var i = 0; i * scale.step <= scale.max * (1 + 1e-9); i++) labels.push(M.tickValue(i * scale.step, scale.max));
      var left = Math.ceil(Math.max.apply(null, labels.map(function (s) { return s.length; })) * size * 0.6 + 10), right = Math.ceil(size * 1.5);
      var w = Math.max(10, width - left - right), h = height - top - bottom;
      function x(t) { return left + (t - v.from) / (v.to - v.from) * w; }
      function y(r) { return top + h - Math.min(r, scale.max * 2) / scale.max * h; }
      geo = { x: x, y: y, left: left, top: top, w: w, h: h, from: v.from, to: v.to, width: width, max: scale.max };

      var s = svg('svg', { width: width, height: height, 'aria-hidden': 'true', focusable: 'false' }), defs = svg('defs');
      var clip = svg('clipPath', { id: id + '-clip' }), hatch = svg('pattern', { id: id + '-hatch', width: 7, height: 7, patternUnits: 'userSpaceOnUse', patternTransform: 'rotate(35)' });
      clip.append(svg('rect', { x: left, y: top - 3, width: px(w), height: px(h + 6) }));
      hatch.append(svg('path', { d: 'M0 0V7', 'class': 'fc-hatch' }));
      defs.append(clip, hatch);
      s.append(defs);
      labels.forEach(function (text, i) {
        var at = px(y(i * scale.step));
        s.append(svg('path', { d: 'M' + left + ' ' + at + 'H' + px(left + w), 'class': 'fc-grid' }), svg('text', { x: left - 8, y: at, dy: '.35em', 'text-anchor': 'end' }, text));
      });
      var ticks = M.timeTicks(v.from, v.to, Math.max(1, Math.floor(w / (size * 6))));
      ticks.at.forEach(function (t) { s.append(svg('text', { x: px(x(t)), y: height - Math.round(size * 0.5), 'text-anchor': 'middle' }, M.tickTime(t, ticks.step))); });

      var marks = svg('g', { 'clip-path': 'url(#' + id + '-clip)' });
      if (prior) { marks.append(svg('path', { d: line(priorItems), 'class': 'fw-trace fw-trace--prior' })); breaks(marks, priorItems, false); }
      marks.append(svg('path', { d: area(items, step), 'class': step ? 'fc-band' : 'fc-wash' }), svg('path', { d: line(items), 'class': 'fw-trace' }));
      // Data missing inside a window at an unknown time: part the line on both sides, without saying when.
      // A marker wider than its window would hide that, so leave clear space around it instead.
      function part(from, to) { marks.append(svg('rect', { 'class': 'fc-cover', x: px(from), y: top - 3, width: px(to - from), height: h + 6 })); }
      items.forEach(function (p) {
        if (p.gap || !p.holed) return;
        var a = x(p.start), b = x(p.end), mid = (a + b) / 2;
        if (b - a < 14) part(mid - 7, mid + 7); else { part(a - 1.5, a + 1.5); part(b - 1.5, b + 1.5); }
      });
      // Above the markers, or a marker beside a thin gap would close it.
      var holes = svg('g', { 'clip-path': 'url(#' + id + '-clip)' });
      breaks(holes, items, true);
      // Holes the source reports inside a point it still returned.
      o.missing.forEach(function (g) { if (g.end > v.from && g.start < v.to && items.some(function (p) { return !p.gap && p.holed && p.start < g.end && p.end > g.start; })) hole(holes, g, true); });
      var dots = svg('g'); // not clipped, so a marker at the edge stays whole
      var partial = points.filter(function (p) { return p.partial; });
      partial.forEach(function (p) {
        var c = x((p.start + p.end) / 2);
        // Move a marker that would overlap a gap to the edge of that gap, on its own side.
        items.forEach(function (g) {
          if (!g.gap) return;
          var e = extent(g);
          if (p.start >= g.end && c < e[1] + 5) c = e[1] + 5; else if (p.end <= g.start && c > e[0] - 5) c = e[0] - 5;
        });
        if (p.rate <= scale.max && c >= left && c <= left + w) dots.append(svg('circle', { cx: px(c), cy: px(y(p.rate)), r: 3.5, 'class': 'fc-partial' }));
      });
      var over = points.filter(function (p) { return p.high > scale.max; });
      over.forEach(function (p) { var c = x((p.start + p.end) / 2); marks.append(svg('path', { d: 'M' + px(c - 6) + ' ' + (top + 10) + 'L' + px(c) + ' ' + top + 'L' + px(c + 6) + ' ' + (top + 10) + 'z', 'class': 'fc-over' })); });
      geo.brush = svg('rect', { y: top, height: h, x: left, width: 0, 'class': 'fc-brush' });
      geo.cross = svg('path', { 'class': 'fc-cross' });
      geo.dot = svg('circle', { r: 4.5, 'class': 'fc-dot' });
      [geo.brush, geo.cross, geo.dot].forEach(function (n) { n.setAttribute('visibility', 'hidden'); });
      marks.append(geo.brush);
      s.append(marks, dots, holes, geo.cross, geo.dot);
      plot.replaceChildren(s);

      // --- Words around the plot ---
      var keys = [[name(), '']];
      if (prior) keys.push([o.prior.name, 'fw-legend--prior']);
      if (step) keys.push(['Lowest to highest ' + (data.average || 'window'), 'fc-key-band']);
      if (partial.length) keys.push(['Partial', 'fc-key-partial']);
      if (holes.childNodes.length) keys.push(['Missing, value unknown', 'fc-key-gap']);
      legend.hidden = keys.length === 1; // the title already names a lone series
      legend.replaceChildren.apply(legend, keys.map(function (k) { return el('li', k[1], k[0]); }));
      when.textContent = M.MEASURES[o.measure] + ', ' + M.range(v.from, v.to, true) + (view ? ' (zoomed)' : '');
      var words = [];
      if (points.length) {
        var each = data.average || 'window';
        words.push(step ? 'Each point averages up to ' + UI.format.duration(step / 1000) + '.' : 'One point per ' + each + '.');
        words.push(max > 0 && peak.high > 0 ? 'Highest ' + each + ': ' + M.rate(peak.high, o.measure) + ', from ' + M.moment(peak.highAt) + (data.average && peak.highPartial ? ', partly covered.' : '.') : 'Every ' + each + ' here was idle.');
        if (data.average) words.push('Shorter changes are not visible at this detail.');
      } else words.push('No usable windows in this range. That is unknown, not zero.');
      if (points.some(function (p) { return p.sampled; })) words.push('Some records carried sampling metadata. Values are as observed, not scaled up.');
      if (over.length) words.push('The scale stops at ' + M.rate(scale.max, o.measure) + '. ' + plural(over.length, 'point') + ' marked with a triangle ' + (over.length === 1 ? 'goes' : 'go') + ' higher.');
      if (data.skipped) words.push(plural(data.skipped, 'unusable row') + ' left out.');
      note.textContent = words.join(' ');
      able(zoomIn, canZoom()); able(reset, !!view);
      fit.hidden = !limit && !focus; press(fit, focus);
      plot.setAttribute('aria-label', o.title);
      plot.setAttribute('aria-valuemax', String(seen.length));
      page = first ? Math.floor((at(first.start) - edges()[0]) / PAGE) : 0;
      if (details.open) table(resized);
      if (held) resume(held, drawn, measured);
      if (anchor) show(at(middle(tail)));
      else if (keep !== null && keep >= v.from && keep < v.to && document.activeElement === plot) move(at(keep)); else describe();

      function line(list) {
        var d = '', run = null;
        list.forEach(function (p, i) {
          if (p.gap) return;
          var next = list[i + 1], ends = !next || next.gap || !next.joined, a = x(p.start), b = x(p.end), yy = px(y(p.rate));
          if (!run || !p.joined) { run = true; d += 'M' + px(ends ? Math.min(a, (a + b) / 2 - 1.5) : a) + ' ' + yy; }
          d += 'L' + px((a + b) / 2) + ' ' + yy;
          if (ends) { d += 'H' + px(Math.max(b, (a + b) / 2 + 1.5)); run = null; }
        });
        return d;
      }
      // Under one window per point, a wash down to zero. Otherwise the spread of the windows behind each point.
      function area(list, spread) {
        var d = '', up = [], down = [];
        list.forEach(function (p, i) {
          if (p.gap) return;
          var next = list[i + 1], ends = !next || next.gap || !next.joined, hi = px(y(spread ? p.high : p.rate)), lo = px(y(spread ? p.low : 0)), a = px(x(p.start)), b = px(x(p.end)), m = px(x((p.start + p.end) / 2));
          if (!up.length) { up.push(a + ' ' + hi); down.push(a + ' ' + lo); }
          up.push(m + ' ' + hi); down.push(m + ' ' + lo);
          if (ends) {
            up.push(b + ' ' + hi); down.push(b + ' ' + lo);
            d += 'M' + up.join('L') + 'L' + down.reverse().join('L') + 'z';
            up = []; down = [];
          }
        });
        return d;
      }
      function breaks(g, list, hatched) { list.forEach(function (p) { if (p.gap) hole(g, p, hatched); }); }
      function extent(p) {
        var a = Math.max(left, x(p.start)), b = Math.min(left + w, x(p.end)), mid = (a + b) / 2, wide = Math.max(5, b - a), from = Math.max(left, Math.min(mid, left + w - 2.5) - wide / 2);
        return [from, from + wide];
      }
      // At least 5 px wide and painted over the trace, so a short gap still visibly breaks the line.
      function hole(g, p, hatched) {
        var e = extent(p), box = { x: px(e[0]), y: top - 3, width: px(e[1] - e[0]), height: h + 6 };
        g.append(svg('rect', Object.assign({ 'class': 'fc-cover' }, box)));
        if (!hatched) return;
        g.append(svg('rect', Object.assign({ fill: 'url(#' + id + '-hatch)' }, box)), svg('path', { d: 'M' + box.x + ' ' + (top + h) + 'h' + box.width, 'class': 'fc-gap-foot' }));
      }
    }

    // --- Point navigation ---
    function at(t) {
      var best = -1, far = Infinity;
      items.forEach(function (p, i) {
        if (!p.visible) return;
        var d = t < p.start ? p.start - t : t >= p.end ? t - p.end + 1 : 0;
        if (d < far) { far = d; best = i; }
      });
      return best;
    }
    function priorAt(p) {
      var mid = (p.start + p.end) / 2;
      return priorItems.find(function (q) { return !q.gap && mid >= q.start && mid < q.end; }) || null;
    }
    function edges() { var a = items.findIndex(function (p) { return p.visible; }), b = items.length - 1; while (b > a && !items[b].visible) b--; return [a, b]; }
    function describe() {
      if (!geo) return;
      var e = edges(), i = cursor < 0 ? e[1] : cursor, p = items[i];
      plot.setAttribute('aria-valuenow', String(i - e[0] + 1));
      plot.setAttribute('aria-valuetext', say(p) + (chosen() ? '. Selected ' + M.range(selection().from, selection().to) : ''));
    }
    function say(p) {
      var q = prior ? priorAt(p) : null;
      return (p.gap ? 'Unknown' : M.rate(p.rate, o.measure)) + ', ' + M.range(p.start, p.end) + [''].concat(about(p)).join('. ') +
        (prior ? '. ' + o.prior.name + ': ' + (q ? M.rate(q.rate, o.measure) : 'Unknown') : '');
    }
    // Everything unusual about a point, with the time of holes the source reported.
    function about(p) {
      var known = p.holed ? o.missing.filter(function (g) { return g.start < p.end && g.end > p.start; }) : [];
      return M.notes(p).concat(known.slice(0, 3).map(function (g) { return 'Missing ' + M.range(g.start, g.end); }), known.length > 3 ? [known.length - 3 + ' more missing intervals'] : []);
    }
    function hide() {
      if (anchor) tell('');
      cursor = -1; anchor = null; half = false; tip.hidden = true;
      if (geo) [geo.brush, geo.cross, geo.dot].forEach(function (n) { n.setAttribute('visibility', 'hidden'); });
    }
    function span(i) { return { start: items[i].start, end: items[i].end }; }
    function middle(s) { return (s.start + s.end) / 2; }
    function move(i) { if (geo && i >= 0) { tail = span(i); show(i); } }
    function show(i) {
      if (!geo || i < 0) return;
      cursor = i;
      var p = items[i], a = Math.max(p.start, geo.from), b = Math.min(p.end, geo.to), cx = geo.x((a + b) / 2), q = prior ? priorAt(p) : null;
      geo.cross.setAttribute('d', 'M' + px(cx) + ' ' + geo.top + 'V' + (geo.top + geo.h));
      geo.cross.setAttribute('visibility', 'visible');
      geo.dot.setAttribute('visibility', p.gap || p.rate > geo.max ? 'hidden' : 'visible');
      if (!p.gap) { geo.dot.setAttribute('cx', px(cx)); geo.dot.setAttribute('cy', px(geo.y(p.rate))); }
      var sel = chosen();
      geo.brush.setAttribute('visibility', sel ? 'visible' : 'hidden');
      if (sel) { var l = Math.max(geo.left, geo.x(sel.from)); geo.brush.setAttribute('x', px(l)); geo.brush.setAttribute('width', px(Math.min(geo.left + geo.w, geo.x(sel.to)) - l)); }

      tip.replaceChildren(el('strong', '', p.gap ? 'Unknown' : M.rate(p.rate, o.measure)), el('span', '', M.range(p.start, p.end)));
      if (!p.gap && p.windows > 1) tip.append(el('span', '', (data.average ? 'Lowest to highest ' + data.average + ': ' : 'Windows from ') + M.rate(p.low, o.measure) + ' to ' + M.rate(p.high, o.measure)));
      about(p).forEach(function (t) { tip.append(el('span', '', t)); });
      if (prior) tip.append(el('span', 'fc-tip-prior', o.prior.name + ': ' + (q ? M.rate(q.rate, o.measure) : 'Unknown')));
      tip.hidden = false;
      // Beside the crosshair, on whichever side has room.
      var tw = tip.offsetWidth, room = geo.width - tw, want = cx + 14 <= room ? cx + 14 : cx - 14 - tw;
      tip.style.left = Math.max(0, Math.min(room, want)) + 'px';
      tip.style.top = geo.top + 'px';
      describe();
    }

    // --- Zoom ---
    function selection() {
      return { from: Math.max(Math.min(anchor.start, tail.start), geo.from), to: Math.min(Math.max(anchor.end, tail.end), geo.to) };
    }
    // The selection once it holds more than the point it started on. A refresh can change the size of that point.
    function chosen() {
      function inside(a, b) { return a.end > a.start && a.start >= b.start && a.end <= b.end; }
      return anchor && geo && (half || !(inside(anchor, tail) || inside(tail, anchor))) ? selection() : null;
    }
    function covers(sel) { return items.some(function (p) { return !p.gap && p.end > sel.from && p.start < sel.to; }); }
    function cancel(why) { anchor = null; half = false; press(pick, false); tell(why, true); }
    // After a redraw: keep what is left of a selection, and say so if that is not all of it.
    function resume(old, drawn, measured) {
      var from = Math.max(old.from, geo.from), to = Math.min(old.to, geo.to);
      if (!(to > from)) return cancel('Selection canceled. Its time is no longer on the chart.');
      if (measured && !covers({ from: from, to: to })) return cancel('Selection canceled. There is no data left in it.');
      if (from === old.from && to === old.to) return;
      function within(t) { return Math.min(to, Math.max(from, t)); }
      anchor = { start: within(anchor.start), end: within(anchor.end) }; tail = { start: within(tail.start), end: within(tail.end) };
      if (drawn) tell('Part of the selection is no longer on the chart. It was shortened to ' + M.range(from, to) + '.', true);
    }
    function canZoom() { return step > 0 || visible().length > 1; }
    function zoomAround() {
      if (!canZoom()) return;
      var v = shown(), p = cursor >= 0 ? items[cursor] : null, mid = p ? (Math.max(p.start, v.from) + Math.min(p.end, v.to)) / 2 : (v.from + v.to) / 2, half = (v.to - v.from) / 4;
      mid = Math.max(v.from + half, Math.min(v.to - half, mid));
      setView({ from: Math.round(mid - half), to: Math.round(mid + half) });
    }
    function setView(range) {
      if (!domain) return;
      if (range) {
        range = { from: Math.max(domain.from, range.from), to: Math.min(domain.to, range.to) };
        if (!(range.to > range.from)) return;
        if (range.from === domain.from && range.to === domain.to) range = null;
      }
      var keep = cursor >= 0 ? items[cursor] : null;
      view = range;
      anchor = null; half = false;
      draw();
      if (keep && document.activeElement === plot) move(at(Math.max(shown().from, Math.min(shown().to - 1, (keep.start + keep.end) / 2))));
      tell('Showing ' + M.range(shown().from, shown().to) + ', ' + plural(visible().filter(function (p) { return !p.gap; }).length, 'point') + '.');
      if (o.onrange) o.onrange(view && { from: view.from, to: view.to });
    }

    plot.addEventListener('keydown', function (e) {
      if (!geo || e.ctrlKey || e.metaKey || e.altKey) return;
      var end = edges(), i = cursor < 0 ? end[1] : cursor, to = null, jump = Math.max(1, Math.round((end[1] - end[0]) / 10));
      if (e.key === 'ArrowLeft' || e.key === 'ArrowDown') to = i - 1;
      else if (e.key === 'ArrowRight' || e.key === 'ArrowUp') to = i + 1;
      else if (e.key === 'PageDown') to = i - jump;
      else if (e.key === 'PageUp') to = i + jump;
      else if (e.key === 'Home') to = end[0];
      else if (e.key === 'End') to = end[1];
      else if (e.key === 'Enter') { e.preventDefault(); if (chosen()) setView(selection()); else zoomAround(); return; }
      else if (e.key === 'Escape') { if (anchor) { anchor = null; half = false; tell(''); move(i); } else hide(); return; }
      else return;
      e.preventDefault();
      if (e.shiftKey) { if (!anchor) { anchor = span(i); tell(''); } } else { anchor = null; half = false; tell(''); }
      move(Math.max(end[0], Math.min(end[1], to)));
    });
    plot.addEventListener('focus', function () { if (cursor < 0 && plot.matches(':focus-visible')) move(edges()[1]); });
    plot.addEventListener('blur', function () { if (!half) hide(); });

    function under(e) { return geo ? at(geo.from + (e.clientX - plot.getBoundingClientRect().left - geo.left) / geo.w * (geo.to - geo.from)) : -1; }
    plot.addEventListener('pointerdown', function (e) {
      if (e.button || !geo) return;
      var i = under(e);
      dragging = e.pointerType !== 'touch' || pick.getAttribute('aria-pressed') === 'true';
      if (dragging) plot.setPointerCapture(e.pointerId);
      if (!half) { anchor = dragging && i >= 0 ? span(i) : null; tell(''); }
      move(i);
    });
    plot.addEventListener('pointermove', function (e) { if (geo) { if (!dragging && !half && e.pointerType === 'mouse') anchor = null; move(under(e)); } });
    plot.addEventListener('pointerup', function (e) {
      if (!dragging) return;
      dragging = false;
      if (chosen()) { press(pick, false); setView(selection()); if (e.pointerType === 'mouse') move(under(e)); } else if (anchor && pick.getAttribute('aria-pressed') === 'true') {
        half = true; move(cursor);
        tell('Start chosen. Choose the last point.');
      } else { anchor = null; tell(''); }
    });
    plot.addEventListener('pointercancel', function () { dragging = false; hide(); });
    plot.addEventListener('pointerleave', function (e) { if (e.pointerType === 'mouse' && !dragging && !half && !plot.matches(':focus-visible')) hide(); });

    // --- Table: the same points as the plot, built only when opened ---
    function table(stay) {
      var list = visible(), pages = Math.max(1, Math.ceil(list.length / PAGE)), t = el('table', 'fw-table'), thead = el('thead'), tbody = el('tbody'), tr = el('tr');
      t.setAttribute('data-density', 'compact');
      page = Math.max(0, Math.min(page, pages - 1));
      var unit = M.MEASURES[o.measure], cols = [['Start (UTC)'], ['End (UTC)'], [unit, 1], ['Total ' + o.measure, 1], [(data.average ? 'Lowest ' + data.average + ', ' : 'Lowest ') + unit, 1], [(data.average ? 'Highest ' + data.average + ', ' : 'Highest ') + unit, 1]];
      if (prior) cols.push([o.prior.name + ', ' + unit, 1]);
      cols.push(['Notes']);
      cols.forEach(function (c) { var th = el('th', c[1] ? 'fw-num' : '', c[0]); th.scope = 'col'; tr.append(th); });
      thead.append(tr);
      function bare(r) { return M.rate(r, o.measure).replace(' ' + unit, ''); }
      function stamp(ms) { return UI.format.time(ms).replace(' UTC', ''); }
      list.slice(page * PAGE, (page + 1) * PAGE).forEach(function (p) {
        var row = el('tr'), th = el('th', '', stamp(p.start)), q = prior ? priorAt(p) : null;
        th.scope = 'row';
        row.append(th, el('td', '', stamp(p.end)));
        (p.gap ? ['Unknown', 'Unknown', 'Unknown', 'Unknown'] : [bare(p.rate), UI.format.count(p.count), bare(p.low), bare(p.high)]).concat(prior ? [q ? bare(q.rate) : 'Unknown'] : [])
          .forEach(function (c) { row.append(el('td', 'fw-num', c)); });
        row.append(el('td', 'fw-long', about(p).join('. ')));
        tbody.append(row);
      });
      t.append(el('caption', 'fw-sr', o.title), thead, tbody);
      if (!wrap.firstChild) stay = false;
      wrap.replaceChildren(t);
      if (!stay) {
        if (document.activeElement !== wrap) tableBox.prepend(wrap); // inserting it again also ends a scroll that is still moving
        wrap.scrollTop = wrap.scrollLeft = 0;
      }
      pager.hidden = pages === 1;
      where.textContent = 'Page ' + (page + 1) + ' of ' + pages;
      able(back, page > 0); able(on, page < pages - 1);
    }
    var pager = el('div', 'fw-row fc-pager'), where = el('span', 'fw-muted');
    var back = button('Previous page', function () { page--; table(); }), on = button('Next page', function () { page++; table(); });
    where.setAttribute('role', 'status');
    pager.append(back, where, on);
    pager.hidden = true;
    tableBox.append(wrap, pager);
    // The toggle event comes late. A reader who is faster gets the rows on arrival.
    wrap.addEventListener('focus', function () { if (geo && !wrap.firstChild) table(); });
    details.addEventListener('toggle', function () { if (details.open && geo) table(true); else { wrap.replaceChildren(); pager.hidden = true; } });

    var seenWidth = 0, watch = new ResizeObserver(function () {
      if (plot.clientWidth === seenWidth) return;
      seenWidth = plot.clientWidth;
      if (!frame) frame = requestAnimationFrame(function () { draw(true); });
    });
    update(options);
    seenWidth = plot.clientWidth;
    watch.observe(plot);
    return {
      update: update,
      zoom: setView,
      range: function () { return view && { from: view.from, to: view.to }; },
      destroy: function () { watch.disconnect(); cancelAnimationFrame(frame); host.replaceChildren(); }
    };
  }
  return { create: create, fromSummary: M.fromSummary, fromQuery: M.fromQuery };
})(FlowUI, FlowChartModel);
