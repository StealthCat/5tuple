/* Live overview. Needs ui/ui.js, shell/view.js, charts/model.js, charts/chart.js, read-api/client.js, read-api/decode.js and model.js.
   See README.md for the interface the shell uses. */
const FlowOverview = (() => {
  'use strict';
  const M = OverviewModel, UI = FlowUI, F = FlowUI.format, CLEAR = ['signed_out', 'denied'];

  function el(tag, cls, ...children) {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    n.append(...children.filter(c => c !== null && c !== undefined));
    return n;
  }
  function svg(tag, attrs, ...children) {
    const node = document.createElementNS('http://www.w3.org/2000/svg', tag);
    for (const [key, value] of Object.entries(attrs)) node.setAttribute(key, value);
    node.append(...children);
    return node;
  }
  function button(text, act, cls = '') {
    const b = el('button', 'fw-button ' + cls, text);
    b.type = 'button';
    b.addEventListener('click', act);
    return b;
  }
  function link(text, view, id) {
    const a = el('a', 'fw-button fw-button--quiet', text, ' ', UI.icon('arrow'));
    a.href = FlowView.link(view); // a plain fragment link. The shell rewrites every [data-page] link to its own range.
    if (id) a.id = id;
    return a;
  }
  const ago = seconds => F.duration(seconds) + ' ago';

  // --- Words for each finding: [title, explanation] ---
  const TEXT = {
    signed_out: () => ['Sign in to see your data', 'Your session has ended. Nothing from it is kept on this page.'],
    denied: () => ['You don’t have access to this page', 'Ask an administrator if you need it.'],
    unavailable: () => ['The service is not available', 'Collection may still be running. This page can’t tell.'],
    timeout: () => ['The service took too long', 'A shorter range may load faster.'],
    offline: () => ['Can’t reach the service', 'Check that it is running and that you are connected.'],
    throttled: () => ['Too many requests', 'The service asked this page to wait.'],
    expired: () => ['This data is no longer kept', 'Choose a more recent range.'],
    broken: () => ['The answer could not be read', 'The page and the service may be different versions.'],
    nothing_stored: () => ['No data has arrived yet', 'Nothing is stored. Check that the collector is running and receives traffic.'],
    data_stopped: (f, c) => ['Data stopped arriving', 'The newest window ended ' + c.stamp(f.last) + '. The time since then is unknown, not idle.'],
    range_unknown: () => ['Nothing is known about this range', 'No window covers it. That is not the same as no traffic.'],
    missing_templates: (f, c) => ['Some datagrams could not be decoded', evidence(f, c, 'had no template yet')],
    unreadable_input: (f, c) => ['Some datagrams could not be read', evidence(f, c, 'were invalid')],
    inconsistent_counts: (f, c) => ['Collector counts contradict each other', 'A window from ' + c.stamp(f.from) + ' reports more problems than datagrams. Decoding can’t be judged.'],
    time_missing: f => ['Part of this range is missing', F.duration(f.seconds) + ' without data. Traffic in that time is unknown.'],
    coverage_unknown: () => ['Time coverage is unknown', 'The available intervals do not establish how much of this range was covered.'],
    idle: () => ['No traffic was exported', 'The collector ran and received no datagrams in the covered time.'],
    volume_changed: (f, c) => f.why === 'was_idle' ? ['Traffic resumed', c.compare + ' had no records.']
      : [f.ratio > 1 ? 'Traffic is ' + times(f.ratio) + ' the ' + c.compare.toLowerCase() : 'Traffic is down to ' + F.percent(f.ratio, 1) + ' of the ' + c.compare.toLowerCase(), 'This can be normal. Changed sampling can cause it too.'],
    recovery_unknown: (f, c) => ['A decode problem is not confirmed as over', 'Too many datagrams could not be decoded, the last by ' + c.stamp(f.ended) + '. There is not enough data since then to judge.'],
    nothing_unusual: (f, c) => f.ended ? ['Nothing unusual at the end of this range', 'No limit was crossed between ' + c.stamp(f.from) + ' and ' + c.stamp(f.to)
      + '. Earlier, too many datagrams could not be decoded, the last by ' + c.stamp(f.ended) + '. That does not prove the network is safe.'] : ['No warning from the latest evidence', 'The newest data in this range did not trigger an overview warning. See Collection details for earlier events. That does not prove the network is safe.']
  };
  const evidence = (f, c, what) => F.percent(f.share, 1) + ' of datagrams between ' + c.stamp(f.from) + ' and ' + c.stamp(f.to) + ' ' + what + '. Records in them are not counted.' +
    (f.quiet ? ' No accepted datagrams have arrived since, so it is unknown whether this continues.' : '');
  const times = r => r.toLocaleString('en-US', { maximumFractionDigits: 1 }) + ' times';
  const NO_CHANGE = {
    off: '', overlap: 'The range is too long for this comparison.', expired: 'The earlier period is no longer fully kept.', failed: 'The earlier period could not be loaded.',
    coverage: 'Too little of the range is covered to compare.', coverage_unknown: 'Time coverage is unknown for at least one period. Comparison unavailable.',
    both_idle: 'Both periods were idle.', was_idle: 'The earlier period was idle.',
    too_little: 'The earlier period has too few records to compare.', sampling: 'Only one of the periods carries sampling information, so they can’t be compared.'
  };
  const ICON = { good: 'check', warn: 'alert', bad: 'error', info: 'info' };

  /* options: api (FlowApi.create()), thresholds, ticks (elapsed ms), links {signin, setup} */
  function create(host, { api, thresholds, ticks = () => performance.now(), links = {}, handoff = FlowHandoff.create() }) {
    const limits = { ...M.DEFAULTS, ...thresholds }, clock = FlowApi.clock(ticks), jobs = FlowApi.latest();
    let view = null, filter = {}, lost = false, source = null, compare = 'previous', dead = false;
    let shown = null, loaded = null, failures = 0, notBefore = 0, retry = 0, due = false, begin = null;
    let status = null, statusAt = -Infinity, chart = null, chartKey = '', zoom = null;

    // --- Fixed structure, in reading order. The order is the same on a phone. ---
    const lead = el('section', 'fw-notice ov-lead'), leadBody = el('div', 'fw-notice__body'), leadAct = el('div', 'fw-row');
    lead.setAttribute('aria-label', 'Most important now'); leadBody.setAttribute('role', 'status');
    const ribbons = svg('svg', { class: 'ov-ribbons', 'aria-hidden': true, viewBox: '0 0 600 360', preserveAspectRatio: 'none' });
    flowRibbons(ribbons);
    lead.append(leadBody, leadAct, ribbons);
    const card = (name, id, mark) => { const h = el('h2', '', name), s = el('section', 'fw-card ' + id, mark ? el('div', 'fw-row fw-row--between', h, mark) : h); h.id = 'ov-' + id; s.setAttribute('aria-labelledby', h.id); return s; };
    const badge = el('span', 'fw-badge');
    const traffic = card('Observed traffic', 'traffic'), collector = card('Collector', 'collector', badge), top = card('Top traffic', 'top');
    const total = el('div', 'fw-total'), delta = el('p'), plot = el('div', 'ov-plot'), notes = el('p', 'fw-muted'), go = el('div', 'fw-row');
    const pick = el('select', 'fw-input'), from = el('select', 'fw-input'), fromField = el('div', 'fw-field', el('label', '', 'Source'), from);
    pick.id = 'ov-compare'; from.id = 'ov-source';
    const pickField = el('div', 'fw-field', el('label', '', 'Compare with'), pick);
    pickField.firstChild.htmlFor = pick.id; fromField.firstChild.htmlFor = from.id;
    for (const [value, text] of Object.entries(M.COMPARE)) pick.add(new Option(text, value));
    traffic.append(el('div', 'ov-choices', pickField, fromField), el('div', 'ov-summary', total, delta), notes, plot, go);
    const facts = el('dl', 'fw-metrics'), more = el('div'), coverage = el('div', 'ov-coverage'), arrivals = el('div', 'ov-arrivals');
    collector.append(coverage, facts, arrivals, more);
    const chips = el('div', 'fw-row'), topNote = el('p', 'fw-muted'), lists = el('div', 'ov-lists');
    top.append(chips, topNote, lists);
    const page = el('div', 'fw-stack ov-page', lead, el('div', 'ov-panels', traffic, collector), top,
      el('p', 'fw-muted', 'All values are as observed by the exporter. Nothing is estimated or scaled up for sampling.'));
    host.replaceChildren(page);

    // --- Loading ---
    const now = () => { const t = clock.now(); return t === null ? null : Math.floor(t / M.MIN); };
    const key = v => [v.minutes, v.end ?? 'live', source, compare].join('|');
    const visible = () => document.visibilityState !== 'hidden';

    // Resolves once the server's clock is known. Until then the page says why it can't start.
    function start() {
      return new Promise(done => {
        begin = () => jobs.run(async (signal, still) => {
          const r = await readStatus(signal);
          if (!still()) return;
          if (!r.ok) return failed(r);
          begin = null; failures = 0;
          done();
        });
        begin();
      });
    }

    async function readStatus(signal, fresh = false) {
      if (!fresh && status && ticks() - statusAt < 5000) return { ok: true, data: status };
      const r = await api.status(signal);
      if (signal?.aborted) return { ok: false, kind: 'superseded' };
      if (r.ok && Number.isNaN(Date.parse(r.data.now_utc))) return { ok: false, kind: 'broken', retryAfter: null };
      if (r.ok) { status = r.data; statusAt = ticks(); clock.set(status.now_utc); }
      return r;
    }

    // The shell calls this for every new view, and each minute while live.
    function draw(next) {
      const zone = view?.zone;
      view = { ...next };
      const restored = restore();
      const same = shown && shown.key === key(view);
      if (same && !restored && view.end === null) {
        // A retry or the last refresh is still to come and will use the newest time, or this minute is already shown.
        if (retry || jobs.busy || shown.complete && loaded === now()) return zone !== view.zone && render();
      } else if (same && !restored && shown.complete) return zone !== view.zone && render();
      load();
    }

    // The shell calls this when another page is shown. Coming back asks again, so access is checked again.
    function leave() {
      clearTimeout(retry); retry = 0; jobs.stop();
      shown = null; due = false; failures = 0; statusAt = -Infinity;
      render();
    }

    function load() {
      clearTimeout(retry); retry = 0;
      if (dead || !view) return;
      if (!visible()) { due = true; return; }
      due = false;
      const wait = notBefore - ticks();
      if (wait > 0) {                                 // the service asked for a pause, whatever the view is now
        if (!shown || shown.key !== key(view)) shown = { key: key(view), problem: 'throttled' };
        jobs.stop(); retry = setTimeout(load, wait); render();
        return;
      }
      if (!shown || shown.key !== key(view)) shown = { key: key(view), loading: true }; // never the last range's numbers under a new heading
      shown.filter = filter;
      render();
      jobs.run(job).catch(() => failed({ kind: 'broken', retryAfter: null }));
    }

    async function job(signal, still) {
      // Signing out counts at once, whichever request notices it and whatever the others return.
      const asking = [], ask = promise => { const p = promise.then(r => { if (r.kind === 'signed_out' && still()) failed(r); return r; }); asking.push(p); return p; };
      // After another failure, stay the current job until every request has ended, so a later sign-out still counts.
      const fail = async r => { failed(r); await Promise.all(asking); };
      const mine = { key: key(view), filter }, asked = view;
      const s = await ask(readStatus(signal));
      if (!still()) return;
      if (!s.ok) return failed(s);
      const state = status.capabilities.summary_windows;
      if (state !== 'available') return failed({ kind: state === 'not_permitted' ? 'denied' : 'unavailable', retryAfter: null });
      const sources = status.sources.map(x => x.source_id);
      if (!sources.includes(source)) {
        source = sources[0] ?? null;
        if (source) handoff.set({ ...handoff.get(), source }, { replace: true });
        mine.key = key(asked);
      }
      const origin = status.sources.find(x => x.source_id === source);
      Object.assign(mine, { sources, freshness: origin?.freshness ?? status.freshness, live: asked.end === null });
      const end = asked.end ?? now(), to = end * M.MIN, start = to - asked.minutes * M.MIN;
      if (!origin || mine.freshness.state === 'empty') return done(mine, end);

      let q = M.windowsQuery(start, to, source, status);
      const wanted = M.rankings(status, start, to);
      mine.ranks = { ...wanted, lists: [] };
      if (!q) return done(mine, end);
      const before = x => { const p = M.priorQuery(x, compare, status); return p.q ? { ...p, answer: ask(api.windows(p.q.body, signal)) } : p; };
      const lists = !wanted.range ? [] : M.DIMENSIONS.map(d => ask(api.rankings({ range: wanted.range, dimension: d.key, limit: 5, ...(Object.keys(filter).length && { filter }) }, signal)));
      let prior = before(q), r = await ask(api.windows(q.body, signal));
      if (!still()) return;
      if (r.ok && r.data.next_cursor) {               // unusually short windows: one page of 5-minute rows instead
        q = M.windowsQuery(start, to, source, status, false);
        prior = before(q);
        r = await ask(api.windows(q.body, signal));
        if (!still()) return;
      }
      if (!r.ok) return fail(r);
      mine.now = { q, data: r.data };
      mine.before = prior.answer ? { why: 'loading' } : { why: prior.why };
      if (shown.key === mine.key && shown.ranks?.lists.length && M.same(shown.filter, mine.filter)) mine.ranks.lists = shown.ranks.lists;
      shown = mine; render();

      if (prior.answer) {
        const p = await prior.answer;
        if (!still()) return;
        if (p.kind === 'denied') return fail(p);
        mine.before = p.ok && !p.data.next_cursor ? { q: prior.q, data: p.data, shift: prior.shift } : { why: 'failed' };
      }
      const got = await Promise.all(lists);
      if (!still()) return;
      const refused = got.some(x => x.kind === 'denied');
      mine.ranks = refused ? { show: false, lists: [] } : { ...wanted, lists: got.map((x, i) => ({ ...M.DIMENSIONS[i], ...x })) };
      for (const x of got) if (x.retryAfter) notBefore = Math.max(notBefore, ticks() + x.retryAfter * 1000);
      done(mine, end);
    }

    function done(mine, end) { shown = mine; mine.complete = true; loaded = end; failures = 0; render(); }

    function failed({ kind, retryAfter }) {
      const clear = CLEAR.includes(kind);
      if (kind === 'signed_out') jobs.stop(); // cancels the other requests, and nothing they return counts
      if (clear) {
        // A denied window can still have a sibling request reporting sign-out.
        draining = kind === 'denied';
        handoff.clear();
        draining = false;
      }
      if (retryAfter) notBefore = ticks() + retryAfter * 1000;
      statusAt = -Infinity;
      shown = clear || !shown?.now ? { key: view && key(view), filter, problem: kind } : { ...shown, problem: kind, complete: false }; // older data stays, marked
      const wait = M.backoff(failures++, retryAfter);
      const again = !clear && (begin || view?.end === null);
      shown.wait = again ? wait / 1000 : null;
      clearTimeout(retry);
      retry = again ? setTimeout(begin || load, wait) : 0;
      render();
    }
    function tryNow() {
      const wait = notBefore - ticks();
      if (wait > 0) return;
      clearTimeout(retry); retry = 0; statusAt = -Infinity;
      if (begin) begin(); else load();
    }
    function onVisible() { if (visible() && due) load(); }
    document.addEventListener('visibilitychange', onVisible);

    // --- Filters. Only a random number goes into history. ---
    let draining = false;
    const unsubscribe = handoff.onClear(() => {
      status = null; filter = {}; source = null; zoom = null; lost = false;
      from.replaceChildren();
      if (!draining) leave();
    });
    function restore() {
      const old = filter;
      ({ filter, source, lost } = handoff.restore());
      return !M.same(old, filter);
    }
    function setFilter(next) {
      if (M.same(next, filter)) return;
      filter = next; lost = false;
      handoff.set({ ...handoff.get(), filter });
      load();
      (chips.querySelector('button') || top.querySelector('h2')).focus();
    }

    // --- Rendering ---
    function render() {
      const zone = view?.zone ?? 'UTC', minute = FlowView.formatter(zone, { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' });
      const c = { stamp: t => t === null || Number.isNaN(t) ? 'at an unknown time' : minute.format(t) + (zone === 'UTC' ? ' UTC' : ''), compare: M.COMPARE[compare] };
      page.setAttribute('aria-busy', String(!!shown?.loading));
      drawLead(c); drawTraffic(c); drawCollector(c); drawTop(c);
    }

    function put(node, ...children) { // leaves unchanged words alone, so screen readers stay quiet
      const next = el(node.tagName);
      next.append(...children.filter(c => c !== null && c !== undefined && c !== ''));
      if (next.innerHTML !== node.innerHTML) node.replaceChildren(...next.childNodes);
    }

    function drawLead(c) {
      const s = shown ?? { loading: true };
      if (s.loading) {
        lead.className = 'fw-notice ov-lead'; put(leadBody, el('h2', '', 'Loading')); leadAct.replaceChildren();
        return;
      }
      const list = M.findings(s, limits);
      if (s.before?.why === 'loading' && list[0].level === 'good') return; // not yet known
      const first = list[0], [title, body] = TEXT[first.code](first, c);
      lead.className = 'fw-notice ov-lead ' + ({ good: 'fw-good', warn: 'fw-warn', bad: 'fw-bad' }[first.level] ?? '');
      const rest = list.slice(1).map(f => {
        const [label, detail] = TEXT[f.code](f, c);
        return el('li', '', label + (label.endsWith('.') ? ' ' : '. ') + detail);
      });
      put(leadBody, el('h2', '', UI.icon(ICON[first.level]), title), el('p', '', body),
        s.problem && s.now ? el('p', '', 'Showing data loaded up to ' + c.stamp(s.now.q.to) + '.') : null,
        s.wait ? el('p', '', 'Trying again in ' + F.duration(s.wait) + '.') : null, rest.length ? el('ul', '', ...rest) : null);
      const focused = leadAct.contains(document.activeElement);
      leadAct.replaceChildren(...action(first, s));
      if (focused) (leadAct.querySelector('a, button') || leadBody).focus();
    }
    function action(f, s) {
      const outside = (text, href) => { if (!href) return []; const a = el('a', 'fw-button', text); a.href = href; return [a]; };
      if (f.code === 'signed_out') return outside('Sign in', links.signin);
      if (f.code === 'nothing_stored') return outside('Open setup', links.setup);
      if (s.problem) return f.code === 'denied' || notBefore > ticks() ? [] : [button('Try again', tryNow)];
      if (f.code === 'data_stopped' && Number.isFinite(f.last)) return [link('Show the last data', { ...view, end: Math.floor(f.last / M.MIN) })];
      if (['missing_templates', 'unreadable_input', 'inconsistent_counts', 'time_missing', 'nothing_unusual'].includes(f.code) || f.ended) return [link('Collection details', { ...view, page: 'collector' })];
      if (f.code === 'volume_changed') return [link('Investigate', target())];
      return [];
    }

    // Where a drill-down leads: the zoom, or the busiest time, frozen and in whole minutes.
    function target() {
      const range = zoom ?? M.busiest(shown.now.data.rows), next = { ...view, page: 'investigate', end: view.end ?? loaded ?? now() };
      if (!range) return next;
      const a = Math.floor(range.from / M.MIN), b = Math.min(next.end, Math.ceil(range.to / M.MIN));
      return b > a ? { ...next, minutes: b - a, end: b } : next;
    }

    // --- Traffic ---
    function drawTraffic(c) {
      const s = shown, data = s?.now?.data;
      pick.value = compare;
      const many = s?.sources?.length > 1;
      fromField.hidden = !many;
      if (many && (from.options.length !== s.sources.length || s.sources.some((x, i) => from.options[i].value !== x)))
        from.replaceChildren(...s.sources.map((x, i) => new Option('Source ' + (i + 1) + ' (' + x.slice(0, 8) + '…)', x)));
      if (many) from.value = source;
      if (!data) {
        chart?.destroy(); chart = null; chartKey = ''; zoom = null;
        total.textContent = s?.loading || !s ? 'Loading' : F.rate(null);
        put(delta); notes.textContent = ''; go.replaceChildren();
        plot.replaceChildren(s?.loading || !s ? el('div', 'fw-loading', 'Loading traffic') : el('p', 'fw-empty', s.problem ? 'Nothing to show until the service answers.' : 'No windows are stored for this range.'));
        return;
      }
      const { q } = s.now, rate = M.perSecond(data.totals), change = M.change(s.now, s.before, limits);
      total.textContent = F.rate(rate);
      put(delta, 'Average of ' + F.count(BigInt(data.totals.counts.records)) + ' decoded records. ',
        change.ratio ? el('strong', '', difference(change.ratio, c.compare)) : s.before.why === 'loading' ? '' : NO_CHANGE[change.why] ?? '');
      const to = M.settled(data, q), words = [];
      const options = {
        title: 'Decoded records', rows: FlowChart.fromQuery(data.rows, 'records'), from: q.from, to,
        missing: data.coverage.gaps.filter(g => g.source_id === q.body.source_id)
          .map(g => ({ start: Math.max(q.from, Date.parse(g.start_utc)), end: Math.min(to, Date.parse(g.end_utc)) })).filter(g => g.start < g.end),
        prior: s.before.data ? { name: c.compare, rows: FlowChart.fromQuery(s.before.data.rows, 'records'), shift: s.before.shift } : null,
        onrange: r => { zoom = r; drawGo(); }
      };
      if (chart && chartKey === s.key) chart.update(options);
      else { chart?.destroy(); zoom = null; chart = FlowChart.create(plot, options); chartKey = s.key; }
      if (q.shortened) words.push('Starts ' + c.stamp(q.from) + ', because older data is no longer kept.');
      if (data.coverage.gaps_truncated) words.push('The gap list is truncated. Only reported gaps are marked.');
      notes.textContent = words.join(' ');
      drawGo();
    }
    function difference(ratio, name) {
      const p = Math.abs(ratio - 1);
      if (p < 0.005) return 'About the same as the ' + name.toLowerCase() + '.';
      return (ratio >= 2 ? times(ratio) + ' the ' : F.percent(p, 1) + (ratio > 1 ? ' above the ' : ' below the ')) + name.toLowerCase() + '.';
    }
    function drawGo() {
      const focused = go.contains(document.activeElement), busy = zoom ?? M.busiest(shown.now.data.rows);
      go.replaceChildren(...busy ? [link(zoom ? 'Investigate this selection' : 'Investigate the busiest time', target(), 'drill')] : []);
      if (focused) go.querySelector('a')?.focus();
    }
    pick.addEventListener('change', () => { compare = pick.value; load(); });
    from.addEventListener('change', () => { source = from.value; handoff.set({ ...handoff.get(), source }); load(); });

    // Coverage uses the queried period, even when a still-filling bucket shortens the plot.
    function drawCoverage(s, c) {
      const data = s?.now?.data;
      coverage.hidden = !data;
      arrivals.hidden = true;
      if (!data) { coverage.replaceChildren(); arrivals.replaceChildren(); return; }
      const time = M.timeCoverage(s.now);
      if (!time) {
        put(coverage, el('p', '', 'Time covered · Unknown'));
        arrivals.replaceChildren();
        return;
      }
      const { q } = s.now, { covered, duration, pending } = time;
      const arc = { cx: 50, cy: 50, r: 41, pathLength: 100 };
      put(coverage,
        svg('svg', { viewBox: '0 0 100 100', 'aria-hidden': true },
          svg('circle', arc),
          svg('circle', { ...arc, 'stroke-dasharray': (100 * covered / duration) + ' 100', transform: 'rotate(-90 50 50)' }),
          svg('circle', { class: 'ov-ticks', cx: 50, cy: 50, r: 29, pathLength: 60, 'stroke-dasharray': '0.4 4.6' }),
          svg('path', { d: 'M50 32V50L62 57', 'stroke-linecap': 'round', 'stroke-linejoin': 'round' })),
        el('div', '', el('strong', '', F.percent(covered, duration)), el('p', '', 'Time covered'),
          el('p', 'fw-muted', F.duration(covered) + ' of ' + F.duration(duration)),
          pending > 0 ? el('p', 'fw-muted', F.duration(pending) + ' not yet received') : null));

      // A partial average cannot locate a gap inside the bucket. Leave it to the full chart.
      const rows = FlowChart.fromQuery(data.rows, 'datagrams');
      const complete = !q.bucket && !data.coverage.gaps_truncated && rows.length <= 2000 &&
        rows.every(r => r.start >= q.from && r.end <= q.to && Math.abs(r.end - r.start - r.seconds * 1000) < 1);
      const trace = complete && windowTrace(rows, q.from, q.to, r => Number(r.count) / r.seconds);
      if (!trace) { arrivals.replaceChildren(); return; }
      arrivals.hidden = false;
      const peak = rows.find(r => Number(r.count) / r.seconds === trace.peak);
      put(arrivals, el('h3', '', 'Datagrams per second'),
        svg('svg', { class: 'fw-spark', viewBox: '0 0 100 30', preserveAspectRatio: 'none', 'aria-hidden': true },
          svg('path', { d: trace.path })),
        el('p', 'fw-muted', 'Window peak · ' + F.rate(trace.peak).replace('records/s', 'datagrams/s')),
        el('p', 'fw-muted', F.count(peak.count) + ' datagrams in ' + F.duration(peak.seconds) + ' from ' + c.stamp(peak.start)));
    }

    // --- Collector. Freshness is about stored data, whatever range is shown. ---
    function drawCollector(c) {
      const s = shown, f = s?.freshness, data = s?.now?.data;
      const [cls, icon, text] = !f || s.problem ? ['', 'info', s?.loading || !s ? 'Loading' : 'Unknown'] : { fresh: ['fw-good', 'check', 'Up to date'], stale: ['fw-bad', 'error', 'Stopped'], empty: ['fw-warn', 'alert', 'No data yet'] }[f.state];
      badge.className = 'fw-badge ' + cls;
      put(badge, UI.icon(icon), text);
      drawCoverage(s, c);
      const counts = data?.totals.counts, accepted = counts && BigInt(counts.datagrams) - BigInt(counts.rejected), bad = counts && BigInt(counts.invalid) + BigInt(counts.missing_template);
      const judged = data && FlowDecode.judge(data.rows, limits), row = (name, value) => el('div', '', el('dt', '', name), el('dd', '', value));
      put(facts,
        row('Newest data', !f ? F.count(null) : f.lag_seconds === null ? 'None' : ago(f.lag_seconds)),
        !data ? row('Time covered', F.count(null)) : null,
        row('Datagrams', F.count(counts ? BigInt(counts.datagrams) : null)),
        row('Refused by sender check', F.count(counts ? BigInt(counts.rejected) : null)),
        row('Not decoded', !counts ? F.count(null) : bad > accepted || judged?.inconsistent ? 'Counts contradict' : F.count(bad) + (accepted > 0n ? ' (' + F.percent(bad, accepted) + ')' : '')),
        data && !judged && data.coverage.state !== 'none' ? row('Decoding check', 'Too little recent data') : null);
      if (view && !more.firstChild) more.append(link('Collection details', { ...view, page: 'collector' }));
      if (view) more.firstChild.href = FlowView.link({ ...view, page: 'collector' });
    }

    // --- Rankings. The list holds still while it is in use. ---
    let using = false, stale = false, topKey = '';
    const release2 = () => setTimeout(() => { if (stale && !using && !lists.contains(document.activeElement) && !dead) render(); });
    lists.addEventListener('pointerenter', () => { using = true; });
    lists.addEventListener('pointerleave', () => { using = false; release2(); });
    lists.addEventListener('focusout', release2);

    function drawTop(c) {
      const s = shown, r = s?.ranks;
      top.hidden = !(r?.show) || !!s.problem && !r.lists.length;
      if (top.hidden) { lists.replaceChildren(); chips.replaceChildren(); chips.dataset.for = ''; topKey = ''; return; }
      const wanted = JSON.stringify([s.key, filter]);
      const active = Object.entries(filter);
      put(topNote, [
        lost ? 'The filter was cleared, because filters are never stored.' : '',
        active.length ? 'The filter applies to this section and to the investigation. The chart above shows all traffic.' : r.problem ? '' : 'Choose an entry to narrow these lists.',
        s.sources.length > 1 ? 'Covers all sources.' : ''
      ].filter(Boolean).join(' '));
      if (chips.dataset.for !== wanted) {
        chips.dataset.for = wanted; chips.hidden = !active.length;
        chips.replaceChildren(...active.map(([k, v]) => button(v.map(value => M.label(k, value)).join(', ') + ' ✕', () => setFilter(M.widen(filter, k)), 'ov-chip')));
        for (const b of chips.children) b.setAttribute('aria-label', 'Remove filter ' + b.textContent.slice(0, -2));
      }
      if (r.problem) {
        topKey = '';
        const text = { range: 'Rankings cover at most 24 hours.', expired: 'Detailed records of this time are no longer kept.', unavailable: 'Rankings are not available right now. The rest of the page is not affected.' }[r.problem];
        lists.replaceChildren(el('p', '', text), ...r.problem === 'range' ? [link('Show the last 24 hours of this range', { ...view, minutes: 1440 })] : []);
        return;
      }
      if (topKey === wanted && (using || lists.contains(document.activeElement))) { stale = true; return; }
      stale = false;
      if (!M.same(s.filter, filter) || !r.lists.length) { topKey = ''; lists.replaceChildren(el('div', 'fw-loading', 'Loading rankings')); return; }
      topKey = wanted;
      lists.replaceChildren(...r.lists.map(x => list(x, r, c)));
    }
    function list(x, r) {
      const box = el('div', '', el('h3', '', x.title));
      if (!x.ok) { box.append(el('p', 'fw-muted', TEXT[x.kind]()[0] + '.'), button('Try again', tryNow)); return box; }
      const d = x.data, all = BigInt(d.totals.records), ol = el('ol');
      for (const item of d.items) {
        const n = BigInt(item.totals.records), name = M.label(x.key, item.key), chosen = filter[x.key]?.includes(item.key);
        const bar = svg('svg', { viewBox: '0 0 100 6', preserveAspectRatio: 'none', 'aria-hidden': true },
          svg('rect', { width: all > 0n ? 100 * Number(n) / Number(all) : 0, height: 6 }));
        const parts = [el('span', 'ov-name', name), el('span', 'ov-value', F.count(n) + ' · ' + F.percent(n, all)), bar];
        let node;
        if (chosen) node = el('div', 'ov-item', ...parts);
        else { node = button('', () => setFilter(M.narrow(filter, x.key, item.key))); node.className = 'ov-item'; node.append(...parts); }
        ol.append(el('li', '', node));
      }
      if (d.items.length) box.append(ol); else box.append(el('p', 'fw-muted', d.coverage.state === 'none' ? 'Unknown for this range.' : 'No matching records.'));
      const notes = [], left = BigInt(d.without_key), others = BigInt(d.total_keys) - BigInt(d.items.length);
      if (others > 0n) notes.push(F.count(others) + ' more.');
      if (left > 0n) notes.push(F.count(left) + ' records without this field.');
      if (x.key === 'address' && d.items.length) notes.push('A record counts for both of its addresses.');
      if (d.coverage.reasons.includes('detail_loss')) notes.push('Some detailed records were lost, so counts are too low.');
      else if (d.coverage.state === 'partial') notes.push('Part of the range is missing.');
      if (r.shortened) notes.push('Starts slightly later than the chart, because older records are no longer kept.');
      if (d.sampling.state === 'reported' || d.sampling.state === 'mixed') notes.push('Some records are sampled.');
      if (notes.length) box.append(el('p', 'fw-muted', notes.join(' ')));
      return box;
    }

    render();
    return {
      start, now, draw, leave, readStatus,
      filter: () => filter, // for the investigation page. Never put it in a URL or in storage.
      destroy() {
        dead = true; jobs.stop(); clearTimeout(retry); chart?.destroy(); unsubscribe();
        document.removeEventListener('visibilitychange', onVisible);
       
        host.replaceChildren();
      }
    };
  }
  return { create };
})();
