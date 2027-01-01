/* Collector page. Needs ui/ui.js, shell/view.js, read-api/client.js, read-api/decode.js, pages/overview/model.js (request and
   trailing-time rules) and model.js. See README.md for the interface the shell uses. */
const FlowHealth = (() => {
  'use strict';
  const H = HealthModel, O = OverviewModel, UI = FlowUI, F = FlowUI.format;
  const GUIDE = 'https://github.com/StealthCat/FlowWatch/blob/main/docs/pilot.md';

  function el(tag, cls, ...children) {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    n.append(...children.filter(c => c !== null && c !== undefined && c !== ''));
    return n;
  }
  function button(text, act, cls = '') {
    const b = el('button', 'fw-button ' + cls, text);
    b.type = 'button';
    b.addEventListener('click', act);
    return b;
  }

  // --- Words. Each finding: [title, explanation]. c.at(t) writes a time in the chosen zone. ---
  const plural = (n, one, many = one + 's') => F.count(n) + ' ' + (n == 1 ? one : many);
  const span = (e, c) => c.at(e.from) + ' to ' + c.at(e.to);
  const what = e => e.templates ? 'Templates were missing' : 'Messages were invalid';
  const WARMUP = ' It directly follows missing time, so this may be warm-up after a restart. Nothing here proves a restart.';
  const AFTER = {
    recovered: (e, c) => 'Recovery was confirmed at ' + c.at(e.recovered) + ', after enough datagrams were decoded again.',
    continues: () => 'It continues up to the newest data.',
    again: () => 'Another problem period followed before recovery could be confirmed.',
    better: e => 'Better since, for ' + F.duration(e.good) + ' with data. That is too little to confirm recovery.',
    more: () => 'Problems were seen after it too, with too little unbroken data to judge them.',
    silent: () => 'No usable datagrams have arrived since, so it is unknown whether it continues.',
    unknown: () => 'Nothing is stored after it, so it is unknown whether it continued.'
  };
  const TEXT = {
    signed_out: () => ['Sign in to see your data', 'Your session has ended. Nothing from it is kept on this page.'],
    denied: () => ['You don’t have access to this page', 'Ask an administrator if you need it.'],
    unavailable: () => ['The service is not available', 'Collection may still be running. This page can’t tell.'],
    timeout: () => ['The service took too long', 'A shorter range may load faster.'],
    offline: () => ['Can’t reach the service', 'Check that it is running and that you are connected.'],
    throttled: () => ['Too many requests', 'The service asked this page to wait.'],
    expired: () => ['This data is no longer kept', 'Choose a more recent range.'],
    broken: () => ['The answer could not be read', 'The page and the service may be different versions.'],
    nothing_stored: () => ['No data has arrived yet', 'The service has stored nothing from the collector. Nothing is known about traffic.'],
    data_stopped: (f, c) => ['Data stopped arriving', 'The newest data ends at ' + c.at(f.last) + '. Since then, activity is unknown, not zero.'],
    range_unknown: () => ['Nothing is known about this range', 'No data covers it. That is not the same as no traffic.'],
    contradiction: (f, c) => ['Collector counts contradict each other', 'At ' + c.at(f.from) + ', more problems than datagrams were counted. Decoding can’t be judged for that time.'],
    problem: (f, c) => [f.after === 'continues' ? 'Datagrams are not being decoded' : 'A decode problem is not confirmed as over', what(f) + ' from ' + span(f, c) + '. ' + AFTER[f.after](f, c) + (f.warmup ? WARMUP : '')],
    recovered: (f, c) => ['Recovered after a decode problem', what(f) + ' from ' + span(f, c) + '. ' + AFTER.recovered(f, c) + (f.warmup ? WARMUP : '')],
    idle: () => ['No datagrams arrived', 'The collector ran and counted zero. That is a measurement, not missing data.'],
    all_refused: () => ['Only other senders were heard', 'Every datagram came from an address that is not the configured gateway, and was refused.'],
    silent: (f, c) => ['Nothing received since ' + c.at(f.from), 'The collector still runs and counts zero. No datagrams arrive from the gateway.'],
    refused: (f, c) => ['Only refused datagrams since ' + c.at(f.from), 'They come from an address that is not the configured gateway.'],
    no_records: () => ['Templates arrive, but no records', 'The gateway describes its data but has not sent any that could be decoded.'],
    nothing_decoded: () => ['Datagrams arrive, but nothing was decoded', 'Neither templates nor records were seen in this range.'],
    too_little: () => ['Too little data to judge decoding', 'That needs 10 minutes without a gap, 3 rows and 100 accepted datagrams.'],
    missing: f => ['Part of this range is missing', (f.truncated ? 'At least ' : '') + F.duration(f.seconds) + ' without data. Activity in that time is unknown.'],
    brief: (f, c) => [f.count > 1 ? plural(f.count, 'brief decode problem') : 'One brief decode problem', (f.count > 1 ? 'The newest was at ' : 'At ') + c.at(f.from) + '. Not enough to count as sustained.' + (f.warmup ? WARMUP : '')],
    no_problems: () => ['No decode problems seen', 'Every accepted datagram in this range was decoded. Losses before the collector are not visible.']
  };
  const EVENT = {
    problem: (e, c) => ['Decode problem', what(e) + '. ' + AFTER[e.after](e, c) + (e.warmup ? WARMUP : '')],
    brief: e => ['Brief decode problem', what(e) + ', but not for long enough to count as sustained.' + (e.warmup ? WARMUP : '')],
    contradiction: () => ['Contradicting counts', 'More problems than datagrams were counted. Shares can’t be given for this time.'],
    silent: () => ['No datagrams', 'The collector ran and counted zero.'],
    refused: () => ['Only refused datagrams', 'All of them came from an address that is not the configured gateway.'],
    missing: () => ['No data', 'Nothing is stored for this time. Activity is unknown, and a gap does not prove a restart.'],
    stopped: () => ['Nothing stored yet', 'No data has reached the service for this time. Activity is unknown.']
  };
  // Next checks, and the part of the pilot guide that covers them. None of them changes the gateway or existing monitoring.
  const CHECKS = {
    templates: [['Allow for warm-up. Templates must arrive before records can be decoded.', 'If it lasts, check the template refresh interval and that the sender’s port stays the same.'], '6-stop-conditions'],
    invalid: [['Check that the gateway sends IPFIX version 10 to this port.', 'Never publish raw captures.'], '6-stop-conditions'],
    sender: [['Compare the sender with your private network records.', 'Keep the allowed address narrow.'], '6-stop-conditions'],
    nothing: [['Check the exporter’s destination, the route and the host’s firewall counters.', 'Check the exporter status on the gateway without saving anything.'], '6-stop-conditions'],
    records: [['Allow sessions to finish, then look at several intervals.', 'Confirm how sampling is set.'], '6-stop-conditions'],
    collector: [['Check that the collector runs and prints one row per interval.', 'Check that its rows reach this service.'], '6-stop-conditions'],
    counts: [['Keep the time of the contradiction and report it. Don’t correct rows by hand.'], '8-figures']
  };
  const CHECK_FOR = { nothing_stored: 'collector', data_stopped: 'collector', missing: 'collector', stopped: 'collector', range_unknown: 'collector', contradiction: 'counts', idle: 'nothing', silent: 'nothing', all_refused: 'sender', refused: 'sender', no_records: 'records', nothing_decoded: 'records' };
  const checkOf = (code, e) => ['problem', 'brief', 'recovered'].includes(code) ? (e.templates ? 'templates' : 'invalid') : CHECK_FOR[code];
  const ICON = { good: 'check', warn: 'alert', bad: 'error', info: 'info' };
  const EVENT_ICON = { problem: 'alert', brief: 'info', contradiction: 'alert', silent: 'info', refused: 'alert', missing: 'alert', stopped: 'alert' };
  const FIELD = { ipv4: 'IPv4 addresses', ipv6: 'IPv6 addresses', vlan: 'VLAN', interfaces: 'Interfaces', sampling: 'Sampling information' };

  /* options: api (FlowApi.create()), now() (whole UTC minutes of the service clock, from the shell), handoff (the shell's shared private state, see #29),
     thresholds, ticks (elapsed ms), links {signin, guide} */
  function create(host, { api, now, handoff, thresholds, ticks = () => performance.now(), links = {} }) {
    const limits = { ...H.DEFAULTS, ...thresholds }, jobs = FlowApi.latest(), guide = links.guide ?? GUIDE, MOST = 8;
    let view = null, source = null, dead = false, shown = null, loaded = null, failures = 0, notBefore = 0, retry = 0, due = false;
    let open = null, all = false; // the opened timeline entry, {type, from, to}, and whether older ones are listed

    // --- Fixed structure, in reading order. The order is the same on a phone. ---
    const card = (id, name, mark) => { const h = el('h2', '', name), s = el('section', 'fw-card ' + id, mark ? el('div', 'fw-row fw-row--between', h, mark) : h); h.id = id + '-title'; h.tabIndex = -1; s.setAttribute('aria-labelledby', h.id); return s; };
    const lead = el('section', 'fw-notice he-lead'), leadBody = el('div', 'fw-notice__body'), leadAct = el('div', 'fw-row');
    lead.setAttribute('aria-label', 'Most important now'); leadBody.setAttribute('role', 'status');
    lead.append(leadBody, leadAct);
    const badge = el('span', 'fw-badge'), counts = card('he-counts', 'Received and decoded', badge), figures = el('dl', 'fw-metrics');
    const from = el('select', 'fw-input'), fromField = el('div', 'fw-field he-source', el('label', '', 'Source'), from);
    from.id = 'he-source'; fromField.firstChild.htmlFor = from.id; fromField.hidden = true;
    counts.append(fromField, figures);
    const fieldCard = card('he-fields', 'Fields seen in the records'), fieldList = el('dl', 'fw-metrics');
    fieldCard.append(fieldList, el('p', 'fw-muted', 'Not seen does not mean not supported. Without sampling information, it is unknown whether the gateway samples.'));
    const loss = card('he-loss', 'Queue and drops', el('span', 'fw-badge', UI.icon('info'), 'Not available')), drops = el('a', '', 'Pilot guide: check on the collector’s host');
    outside(drops, 'helper');
    loss.append(el('p', '', 'This service does not receive queue use, dropped output or datagrams dropped before the collector read them. That is not zero.'), el('p', '', drops));
    const time = card('he-time', 'Timeline'), plot = el('div', 'he-plot'), readout = el('p', 'fw-muted he-readout'), list = el('ol', 'he-events'), older = el('div');
    time.append(plot, readout, list, older);
    const table = card('he-table', 'Counts by interval'), note = el('p', 'fw-muted'), wrap = el('div', 'fw-table-wrap');
    wrap.tabIndex = 0; wrap.setAttribute('role', 'region'); wrap.setAttribute('aria-labelledby', 'he-table-title');
    table.dataset.density = 'compact';
    table.append(note, wrap);
    const page = el('div', 'fw-stack', lead, time, el('div', 'he-panels', counts, el('div', 'fw-stack', fieldCard, loss)), table);
    host.replaceChildren(page);

    function outside(a, part) { a.href = guide + '#' + part; a.target = '_blank'; a.rel = 'noopener noreferrer'; return a; }

    // --- Loading. One status and one windows request. Detail is never asked for. ---
    const key = v => [v.minutes, v.end ?? 'live', source].join('|');
    const visible = () => document.visibilityState !== 'hidden';

    // The shell calls this for every new view, and each minute while live.
    function draw(next) {
      const zone = view?.zone;
      view = { ...next };
      source = handoff?.get().source ?? source;
      if (shown && shown.key === key(view)) {
        // A retry or the last refresh is still to come and will use the newest time, or this minute is already shown.
        const waiting = view.end === null && (retry || jobs.busy);
        if (waiting || shown.complete && (view.end !== null || loaded === now())) return zone !== view.zone && render();
      }
      load();
    }

    // The shell calls this when another page is shown. Coming back asks again, so access is checked again.
    function leave() {
      clearTimeout(retry); retry = 0; jobs.stop();
      shown = null; due = false; failures = 0;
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
      render();
      jobs.run(job).catch(() => failed({ kind: 'broken', retryAfter: null }));
    }

    async function job(signal, still) {
      const asked = view, s = await api.status(signal);
      if (!still()) return;
      if (!s.ok) return failed(s);
      const status = s.data, state = status.capabilities.summary_windows;
      if (state !== 'available') return failed({ kind: state === 'not_permitted' ? 'denied' : 'unavailable', retryAfter: null });
      const sources = status.sources.map(x => x.source_id);
      if (!sources.includes(source)) { source = sources[0] ?? null; keepSource(true); }
      const origin = status.sources.find(x => x.source_id === source), end = asked.end ?? now(), to = end * H.MIN, start = to - asked.minutes * H.MIN;
      const mine = { key: key(asked), sources, freshness: origin?.freshness ?? status.freshness, live: asked.end === null };
      const done = () => { shown = mine; mine.complete = true; loaded = end; failures = 0; render(); };
      if (!origin || mine.freshness.state === 'empty') return done();
      let q = O.windowsQuery(start, to, source, status);
      if (!q) return done();
      let r = await api.windows(q.body, signal);
      if (!still()) return;
      if (r.ok && r.data.next_cursor) {               // unusually short windows: one page of 5-minute rows instead
        q = O.windowsQuery(start, to, source, status, false);
        r = await api.windows(q.body, signal);
        if (!still()) return;
      }
      if (!r.ok) return failed(r);
      if (r.data.next_cursor) return failed({ kind: 'broken', retryAfter: null }); // never a part as the whole
      Object.assign(mine, { q, data: r.data, end: O.settled(r.data, q) });
      mine.total = H.sum(r.data.rows);
      mine.events = H.events(r.data, mine.end, limits).list;
      mine.parts = H.intervals(r.data.rows, q.from, mine.end, q.bucket ? q.step : H.MIN);
      done();
    }

    // Losing access counts for every page, whichever one notices it. Nothing stays here, also when this page is not shown.
    function clear(kind = 'signed_out') {
      if (dead) return;
      jobs.stop(); clearTimeout(retry); retry = 0; open = null; source = null;
      if (shown) shown = { key: view && key(view), problem: kind };
      render();
    }
    const unsubscribe = handoff?.onClear(() => clear());

    function failed({ kind, retryAfter }) {
      if (kind === 'signed_out' || kind === 'denied') { handoff?.clear(); clear(kind); return; }
      if (retryAfter) notBefore = ticks() + retryAfter * 1000;
      shown = !shown?.data ? { key: view && key(view), problem: kind } : { ...shown, problem: kind, complete: false }; // older data stays, marked
      const wait = O.backoff(failures++, retryAfter), again = view?.end === null;
      shown.wait = again ? wait / 1000 : null;
      clearTimeout(retry);
      retry = again ? setTimeout(load, wait) : 0;
      render();
    }
    function onVisible() { if (visible() && due) load(); }
    document.addEventListener('visibilitychange', onVisible);
    from.addEventListener('change', () => { source = from.value; open = null; keepSource(false); load(); });
    // The chosen source follows to the other pages. It stays in memory, like the filters that are passed on unchanged.
    function keepSource(replace) { if (handoff && source) handoff.set({ ...handoff.get(), source }, { replace }); }

    // --- Rendering ---
    function put(node, ...children) { // leaves unchanged parts alone, so focus stays and screen readers are quiet
      const next = el(node.tagName, '', ...children);
      if (next.innerHTML !== node.innerHTML) node.replaceChildren(...next.childNodes);
    }
    function render() {
      const zone = view?.zone ?? 'UTC', day = { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' };
      const full = FlowView.formatter(zone, day), short = FlowView.formatter(zone, { hour: '2-digit', minute: '2-digit' });
      const date = FlowView.formatter(zone, { day: 'numeric', month: 'short', year: 'numeric' }), s = shown;
      // Only the time where the whole range is within one day.
      const one = s?.q && date.format(s.q.from) === date.format(s.q.to - 1);
      const c = { at: t => t === null || Number.isNaN(t) ? 'an unknown time' : one && date.format(t) === date.format(s.q.from) ? short.format(t) : full.format(t), full: t => full.format(t) + (zone === 'UTC' ? ' UTC' : '') };
      page.setAttribute('aria-busy', String(!!s?.loading));
      drawLead(c); drawCounts(c); drawFields(); drawTime(c); drawTable(c);
    }

    function steps(code, e) {
      const check = CHECKS[checkOf(code, e)];
      if (!check) return [];
      const a = outside(el('a', '', 'Pilot guide: what to check'), check[1]);
      return [el('h3', '', 'Next checks'), el('ul', '', ...check[0].map(x => el('li', '', x))), el('p', '', a)];
    }

    function drawLead(c) {
      const s = shown ?? { loading: true };
      if (s.loading) { lead.className = 'fw-notice he-lead'; put(leadBody, el('h2', '', 'Loading')); leadAct.replaceChildren(); return; }
      const found = H.findings(s, limits), first = found[0], [title, body] = TEXT[first.code](first, c);
      lead.className = 'fw-notice he-lead ' + ({ good: 'fw-good', warn: 'fw-warn', bad: 'fw-bad' }[first.level] ?? '');
      const rest = found.slice(1).map(f => { const [a, b] = TEXT[f.code](f, c); return el('li', '', el('strong', '', a + '. '), b); });
      const check = s.problem || first.level === 'info' && first.code !== 'idle' ? [] : steps(first.code, first); // what is over keeps its checks in its entry
      put(leadBody, el('h2', '', UI.icon(ICON[first.level]), title), el('p', '', body),
        s.problem && s.data ? el('p', '', 'Showing data loaded up to ' + c.full(s.q.to) + '.') : null,
        s.wait ? el('p', '', 'Trying again in ' + F.duration(s.wait) + '.') : null,
        ...check, rest.length ? el('h3', '', 'Also in this range') : null, rest.length ? el('ul', '', ...rest) : null);
      const focused = leadAct.contains(document.activeElement);
      const act = first.code === 'signed_out' && links.signin ? Object.assign(el('a', 'fw-button', 'Sign in'), { href: links.signin })
        : s.problem && first.code !== 'denied' && first.code !== 'signed_out' && notBefore <= ticks() ? button('Try again', load) : null;
      leadAct.replaceChildren(...act ? [act] : []);
      if (focused) { leadBody.tabIndex = -1; (act ?? leadBody).focus(); }
    }

    const row = (name, value, hint) => el('div', '', el('dt', '', name, hint ? el('span', 'he-of', hint) : null), el('dd', '', value));
    // A share needs enough datagrams to mean anything. Below that, both numbers are given instead.
    function share(part, whole) {
      if (part === null || whole === null) return 'Counts contradict';
      if (whole === 0n) return F.count(part);
      return F.count(part) + (whole < BigInt(limits.decodeDatagrams) ? ' of ' + F.count(whole) : ' (' + F.percent(part, whole) + ')');
    }
    function figuresOf(t) {
      const none = t.datagrams === 0n, unusable = t.accepted === 0n, of = (zero, text) => zero ? 'No share: nothing to divide by' : text;
      return [
        row('Datagrams received', F.count(t.datagrams)),
        row('Refused', share(t.rejected, t.datagrams), of(none, 'Another sender. Share of datagrams received')),
        row('Invalid', t.contradicts ? F.count(t.invalid) : share(t.invalid, t.accepted), of(unusable, 'Could not be read. Share of accepted datagrams')),
        row('Missing templates', t.contradicts ? F.count(t.missing_template) : share(t.missing_template, t.accepted), of(unusable, 'Decoded in part or not at all. Share of accepted datagrams')),
        row('Fully decoded', share(t.decoded, t.accepted), of(unusable, 'Share of accepted datagrams')),
        row('Records decoded', F.count(t.records))
      ];
    }

    function drawCounts(c) {
      const s = shown, f = s?.freshness, t = s?.total;
      const [cls, icon, text] = !f || s.problem ? ['', 'info', s?.loading || !s ? 'Loading' : 'Unknown'] : { fresh: ['fw-good', 'check', 'Up to date'], stale: ['fw-bad', 'error', 'Stopped'], empty: ['fw-warn', 'alert', 'No data yet'] }[f.state];
      badge.className = 'fw-badge ' + cls; put(badge, UI.icon(icon), text);
      fromField.hidden = !(s?.sources?.length > 1);
      if (!fromField.hidden && (from.options.length !== s.sources.length || s.sources.some((x, i) => from.options[i].value !== x)))
        from.replaceChildren(...s.sources.map((x, i) => new Option('Source ' + (i + 1) + ' (' + x.slice(0, 8) + '…)', x)));
      if (source) from.value = source;
      const receipt = !f ? F.count(null) : f.last_receipt_utc === null ? 'None stored' : c.full(Date.parse(f.last_receipt_utc));
      const length = s?.q ? (s.end - s.q.from) / 1000 : 0, measured = t && s.data.rows.length;
      put(figures,
        row('Last accepted datagram', receipt, 'In all stored data, to the end of its interval'),
        row('Time covered', s?.q ? F.percent(Math.min(t.seconds, length), length) : F.count(null), 'Share of this range with stored data'),
        ...measured ? figuresOf(t) : ['Datagrams received', 'Refused', 'Invalid', 'Missing templates', 'Fully decoded', 'Records decoded'].map(x => row(x, F.count(null))));
    }

    function drawFields() {
      const t = shown?.data?.rows.length ? shown.total : null;
      put(fieldList, ...Object.keys(FIELD).map(k => {
        const f = t && H.fields(t).find(x => x.key === k);
        const value = !f ? F.count(null) : f.state === 'unmeasurable' ? 'Not measurable' : f.state === 'not_seen' ? 'Not seen in this range' : f.seen > f.whole ? 'Counts contradict' : 'Seen in ' + F.percent(f.seen, f.whole);
        return row(FIELD[k], value, f ? (f.state === 'unmeasurable' ? 'No ' + f.unit + ' to look at' : 'Share of ' + f.unit) : null);
      }));
    }

    // --- Timeline ---
    const width = ms => F.duration(ms / 1000);
    function words(x) { // one interval, in words
      if (!x.known) return 'No data. Activity is unknown.';
      return [plural(x.datagrams, 'datagram') + ' received', x.contradicts ? 'counts contradict' : F.count(x.bad) + ' not decoded', F.count(x.rejected) + ' refused',
        x.covered < .99 ? F.percent(x.covered, 1) + ' of the time covered' : ''].filter(Boolean).join(', ') + '.';
    }
    function drawTime(c) {
      const s = shown, parts = s?.parts;
      if (!parts) {
        readout.textContent = ''; list.replaceChildren(); older.replaceChildren(); older.hidden = true;
        plot.replaceChildren(!s ? '' : s.loading ? el('div', 'fw-loading', 'Loading the timeline') : el('p', 'fw-empty', s.problem ? 'Nothing to show until the service answers.' : 'Nothing is stored for this range.'));
        return;
      }
      drawPlot(s, c);
      drawEvents(s, c);
    }
    function drawPlot(s, c) {
      const { list: bars, step } = s.parts, most = bars.reduce((m, x) => x.datagrams > m ? x.datagrams : m, 0n);
      const usual = 'Each column covers ' + width(step) + '. The tallest has ' + plural(most, 'datagram') + '. Point at a column for its counts, or use the table below.';
      const cols = bars.map((x, i) => {
        const col = el('i', x.known ? '' : 'he-gap'), part = (n, cls) => { if (n > 0n) { const b = el('b', cls); b.style.flexGrow = Number(n); col.firstChild.append(b); } };
        if (x.known) {
          const stack = el('span'); col.append(stack); stack.style.height = most ? Math.max(3, 100 * Number(x.datagrams) / Number(most)) + '%' : '0';
          part(x.rejected, 'he-refused');
          if (x.contradicts) part(x.datagrams, 'he-bad'); else { part(x.bad, 'he-bad'); part(x.decoded, 'he-good'); }
          if (x.covered < .99) col.classList.add('he-part');
        }
        col.dataset.n = i;
        return col;
      });
      const strip = el('div', 'he-strip', ...cols), axis = el('div', 'he-axis fw-muted'), label = s.events.length ? plural(s.events.length, 'entry', 'entries') + ' listed below' : 'nothing to list';
      strip.setAttribute('role', 'img');
      strip.setAttribute('aria-label', 'Datagrams received from ' + c.at(s.q.from) + ' to ' + c.at(s.end) + ', ' + bars.length + ' columns, ' + label + '. The same counts are in the table.');
      axis.append(el('span', '', c.at(s.q.from)), el('span', '', c.at(s.end)));
      const named = [['he-good', 'Decoded'], ['he-bad', 'Not decoded'], ['he-refused', 'Refused'], ['he-gap', 'No data']].map(([cls, text]) => el('li', '', el('i', cls), text));
      const legend = el('ul', 'he-legend', ...named);
      plot.replaceChildren(legend, strip, axis);
      readout.textContent = usual;
      strip.addEventListener('pointermove', e => {
        const n = e.target.closest('[data-n]')?.dataset.n;
        if (n !== undefined) readout.textContent = c.at(bars[n].from) + ' to ' + c.at(bars[n].to) + ': ' + words(bars[n]);
      });
      strip.addEventListener('pointerleave', () => { readout.textContent = usual; });
    }

    const same = (a, b) => a && a.type === b.type && a.from < b.to && b.from < a.to; // the edge of a live range moves, the entry stays itself
    function drawEvents(s, c) {
      const focus = list.contains(document.activeElement) ? document.activeElement : null, id = focus?.closest('li')?.event, link = focus?.tagName === 'A';
      let n = s.events.findIndex(e => same(open, e));
      if (n >= 0) open = { type: open.type, from: s.events[n].from, to: s.events[n].to };
      const some = all || n >= MOST ? s.events : s.events.slice(0, MOST);
      const rows = some.map((e, i) => {
        const li = el('li'), now = i === n, [title, text] = EVENT[e.type](e, c), b = el('button', 'he-event', UI.icon(EVENT_ICON[e.type]), el('span', 'he-name', title), el('span', 'he-when', c.at(e.from) + ' to ' + c.at(e.to) + ' · ' + width(e.to - e.from)));
        b.type = 'button'; b.setAttribute('aria-expanded', String(now));
        b.addEventListener('click', () => { open = now ? null : { type: e.type, from: e.from, to: e.to }; drawEvents(shown, c); });
        li.event = { type: e.type, from: e.from, to: e.to };
        li.append(b);
        if (now) li.append(details(e, text, s));
        return li;
      });
      const empty = el('li', 'fw-muted', 'No problems, silence or missing time of note in this range.');
      const wasFocus = id && (some.findIndex(e => same(id, e)));
      list.replaceChildren(...rows.length ? rows : [empty]);
      if (focus) { const li = rows[wasFocus]; (li ? (link && li.querySelector('a')) || li.querySelector('button') : time.querySelector('h2')).focus(); }
      const left = s.events.length - some.length, had = older.contains(document.activeElement);
      older.replaceChildren(...left ? [button('Show ' + F.count(left) + ' older', () => { all = true; drawEvents(shown, c); list.children[MOST]?.querySelector('button').focus(); }, 'fw-button--quiet')] : []);
      older.hidden = !left;
      if (had && left) older.firstChild.focus();
    }
    function details(e, text, s) {
      const rows = s.data.rows.filter(r => Date.parse(r.start_utc) < e.to && Date.parse(r.end_utc) > e.from), box = el('div', 'he-details', el('p', '', text));
      if (rows.length && e.type !== 'missing' && e.type !== 'stopped') box.append(el('dl', 'fw-metrics', ...figuresOf(H.sum(rows))));
      box.append(...steps(e.type, e));
      // A plain link to a fixed range. The browser's Back button returns to the range it came from.
      const a = Math.floor(e.from / H.MIN), b = Math.ceil(e.to / H.MIN), wide = s.q.to - s.q.from;
      if (b > a && (b - a) * H.MIN < wide) {
        const near = Math.max(5, Math.ceil((b - a) / 2)), last = Math.min(b + near, Math.floor(s.q.to / H.MIN)), to = el('a', 'fw-button', 'Show only this time', UI.icon('arrow'));
        to.href = FlowView.link({ ...view, end: last, minutes: last - (a - near) });
        if ((last - (a - near)) * H.MIN < wide) box.append(to);
      }
      return box;
    }

    // --- The same counts as a table ---
    function drawTable(c) {
      const s = shown, parts = s?.parts;
      table.hidden = !parts;
      if (!parts) { wrap.replaceChildren(); return; }
      const coarse = s.q.bucket ? ' The service gave averages of ' + width(s.q.step) + ', so shorter problems are spread out and may not be listed.' : '';
      put(note, 'Newest first, one row per ' + width(parts.step) + '. “Unknown” means no data, never zero.' + coarse);
      const head = el('tr', '', ...['From', 'Covered', 'Received', 'Refused', 'Invalid', 'Missing templates', 'Fully decoded', 'Records'].map((x, i) => { const th = el('th', i ? 'fw-num' : '', x); th.scope = 'col'; return th; }));
      const body = [...parts.list].reverse().map(x => {
        const th = el('th', '', c.at(x.from)); th.scope = 'row';
        const n = v => el('td', 'fw-num', x.known ? v === null ? 'Contradict' : F.count(v) : F.count(null));
        return el('tr', '', th, el('td', 'fw-num', F.percent(x.covered, 1)), n(x.datagrams), n(x.rejected), n(x.invalid), n(x.missing_template), n(x.decoded), n(x.records));
      });
      put(wrap, el('table', 'fw-table', el('thead', '', head), el('tbody', '', ...body)));
    }

    render();
    return {
      draw, leave,
      destroy() { dead = true; unsubscribe?.(); jobs.stop(); clearTimeout(retry); document.removeEventListener('visibilitychange', onVisible); host.replaceChildren(); }
    };
  }
  return { create };
})();
