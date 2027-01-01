// The page for protocols and ports. Text from outside goes in through textContent only.
const FlowProtocolsPage = (() => {
  'use strict';
  const P = FlowProtocols, F = FlowUI.format, SHOWN = 8;
  const ACCESS = {
    disabled: ['Traffic detail is switched off', 'This site keeps summary counts only. They hold no protocols or ports.'],
    not_permitted: ['Summary access only', 'This account can see summary counts. Protocols and ports need access to flow detail.'],
    unavailable: ['Traffic detail is not available now', 'The flow store is not answering. This says nothing about traffic.']
  };
  const FAIL = { signed_out: 'You are signed out.', denied: 'This account cannot see flow detail.', offline: 'The service cannot be reached.', timeout: 'The service took too long. Please try again.', unavailable: 'The service could not answer. Please try again later.',
    throttled: 'The service is busy.', broken: 'The answer contradicts itself, so nothing is shown.' };
  const LEVEL = { reported: ['Reported', ''], tentative: ['Tentative', 'fw-warn'], missing: ['Missing', 'fw-warn'], unsupported: ['Not available', ''] };
  const PROOF = {
    protocol: e => e.value === undefined ? 'These records have no usable protocol number. A port alone does not say which protocol it belongs to.' : 'The records carry IP protocol number ' + e.value + '.',
    port: e => e.value === undefined ? 'These records have no usable destination port.' : 'The records carry destination port ' + e.value + '.',
    name: e => '“' + e.value + '” is the registered name of this port. Anything can use the port, and its content was not inspected.',
    application: () => 'The flow records hold no application field, so no application is shown.'
  };
  const NOLINK = { protocol_missing: 'The flow list has no filter for a missing protocol.', port_missing: 'The flow list has no filter for a missing port.' };
  const el = (tag, cls, ...kids) => { const n = document.createElement(tag); if (cls) n.className = cls; n.append(...kids.filter(k => k !== null && k !== undefined && k !== '')); return n; };
  const notice = (kind, ...kids) => el('div', 'fw-notice' + (kind ? ' fw-' + kind : ''), FlowUI.icon(kind ? 'alert' : 'info'), el('div', 'fw-notice__body', ...kids));
  const button = (text, run, cls = 'fw-button') => { const b = el('button', cls, text); b.type = 'button'; b.onclick = run; return b; };
  const amount = (v, m) => v === null ? 'Not reported' : m === 'bytes' ? F.bytes(v) : F.count(v);
  const show = (t, m) => t === null ? 'Not separable' : amount(P.measured(t, m), m);
  const records = n => F.count(n) + (n === 1n ? ' record' : ' records');

  /* The same interface as the other live pages: draw(view, end) and leave(). revalidate() checks access again, for the shell's timer.
     handoff: the shared FlowHandoff. investigate({range, filter, source, reason}) opens the explorer. links {signin}. wait(ms) is for tests. */
  function create(root, { api, handoff, investigate, links = {}, wait = ms => new Promise(r => setTimeout(r, ms)) }) {
    const main = FlowApi.latest(), side = FlowApi.latest(), checks = FlowApi.latest();
    let request = null, latest = null, shown = '', data = null, measure = 'records', pick = null, chart = null;
    const status = el('p', 'fw-sr'), body = el('div', 'fw-stack');
    status.setAttribute('role', 'status'); root.replaceChildren(status, body);
    const open = filter => investigate({ range: request.range, filter, source: request.source, reason: '' }); // exact, so nothing to explain

    // Busy answers are repeated a few times, never sooner than the service allows.
    const asker = (signal, still) => async (op, query) => {
      for (let n = 0; ; n++) {
        const r = await api[op](query, signal);
        if (!still()) return { ok: false, kind: 'superseded' };
        if (r.kind !== 'throttled' || n === 3) return r;
        await wait(Math.max(r.retryAfter ?? 1, 2 ** n) * 1000);
        if (!still()) return { ok: false, kind: 'superseded' };
      }
    };
    const kindOf = e => e?.answer?.kind ?? 'broken';
    function wipe() { main.stop(); side.stop(); checks.stop(); chart?.destroy(); chart = null; data = null; pick = null; }
    function message(title, text, ...extra) { body.replaceChildren(el('section', 'fw-card fw-empty', el('h2', '', title), el('p', '', text), ...extra)); status.textContent = title; }
    function failed(kind, title = 'Protocols could not be loaded') {
      if (kind === 'superseded') return;
      wipe();
      if (kind === 'signed_out' || kind === 'denied') {
        handoff.clear(); // also empties this page
        const link = kind === 'signed_out' && links.signin ? Object.assign(el('a', 'fw-button', 'Sign in'), { href: links.signin }) : '';
        return message(kind === 'signed_out' ? 'Signed out' : 'No access', FAIL[kind], link);
      }
      message(title, FAIL[kind] ?? FAIL.broken, button('Try again', renew, 'fw-button pp-retry'));
    }

    // Asks again. While the shell follows live data, that means the newest range. The filter stays.
    async function renew() {
      if (request.live) request.range = latest;
      await reload('.pp-refresh');
    }
    /* Loading removes the control that someone just used. Focus goes to its replacement, or to what the page shows instead,
       but only for the request that is still shown, and only if nobody used anything else in the meantime. */
    async function reload(control) {
      const mine = request, moved = new AbortController(), { signal } = moved, away = () => moved.abort();
      for (const type of ['focusin', 'pointerdown']) document.addEventListener(type, away, { signal, capture: true });
      await load();
      const left = signal.aborted || request !== mine || main.busy || document.activeElement !== document.body;
      away();
      if (!left) for (const at of [control, '.pp-refresh', '.pp-retry', '#pp-measure', '.fw-empty h2']) { const n = body.querySelector(at); if (n) { if (n.tagName === 'H2') n.tabIndex = -1; n.focus(); return; } }
    }
    // What the page is about, also when there is nothing to list.
    function scope() {
      const used = Object.entries(request.filter).map(([k, v]) => FlowFilters.fields[k] + ' ' + v.join(' or '));
      return el('div', 'fw-row fw-row--between', el('p', 'fw-muted pp-scope', 'Until ' + F.time(Date.parse(request.range.to_utc)).replace(':00 UTC', ' UTC') + '. ' + (used.length ? 'Filtered by ' + used.join(', ') + '.' : 'No filter.'), request.lost ? ' The previous filter was cleared. Filters are kept only in memory.' : ''),
        request.live ? button('Refresh', renew, 'fw-button pp-refresh') : '');
    }
    function nothing(title, text, notes) { body.replaceChildren(...notes, scope(), el('section', 'fw-card fw-empty', el('h2', '', title), el('p', '', text))); status.textContent = title; }

    // Without access nothing stays here, and nothing still on its way is shown.
    function allowed(s) {
      if (!s.ok) { failed(s.kind, 'Access could not be checked'); return false; }
      const can = s.data.capabilities.rankings;
      if (can === 'available') return true;
      wipe(); if (can === 'not_permitted') handoff.clear();
      message(...ACCESS[can] ?? ACCESS.unavailable); return false;
    }
    /* The shell calls this while it checks the session, also for a fixed range: access can be withdrawn while someone reads.
       It reads the status only. With access, the page and its requests go on untouched. */
    async function revalidate() {
      if (!data && !main.busy || checks.busy) return;
      await checks.run(async (signal, still) => { const s = await api.status(signal); if (still()) allowed(s); });
    }

    async function load() {
      const { range, filter } = request;
      wipe();
      body.replaceChildren(el('section', 'fw-card', el('div', 'fw-loading', 'Loading protocols')));
      if (Date.parse(range.to_utc) - Date.parse(range.from_utc) > 1440 * P.MIN) return message('Choose at most 24 hours', 'Protocols and ports come from detailed records, which can be read for one day at a time.');
      const unknown = FlowFilters.unsupported(filter);
      if (unknown.length) return message('A filter cannot be used here', 'Remove it in the flow list first: ' + unknown.join(', ') + '.');
      await main.run(async (signal, still) => {
        const s = await api.status(signal);
        if (!still() || !allowed(s)) return;
        try { const d = await P.overview(asker(signal, still), request, measure); if (still()) { data = d; render(); } } catch (e) { if (still()) failed(kindOf(e)); }
      });
    }

    const key = p => JSON.stringify([p.protocol, p.port === undefined ? 'all' : p.port]);
    const share = (t, whole) => { const a = t && P.measured(t, measure), b = P.measured(whole, measure); return a === null || a === undefined || !b ? null : Number(a * 10000n / b) / 100; };
    const percent = s => s === null ? '' : s > 0 && s < 0.1 ? '< 0.1%' : s.toFixed(1) + '%';

    // One line of a list. Without totals only the record count is known.
    function line(p, name, totals, count, whole) {
      const s = measure === 'records' && !totals ? Number(count * 10000n / whole.records) / 100 : share(totals, whole);
      const value = measure === 'records' ? F.count(count) : show(totals, measure), b = button('', () => choose(p), 'pp-line');
      const bar = el('span', 'pp-bar'); bar.style.setProperty('--pp-share', (s ?? 0) + '%'); bar.setAttribute('aria-hidden', 'true');
      b.dataset.key = key(p); b.append(el('span', 'pp-name', ...name), el('span', 'pp-value', value, el('span', 'fw-muted', percent(s))), bar);
      return el('li', '', b);
    }
    const plain = (name, count, totals) => el('li', 'pp-rest', el('span', 'pp-name', name), el('span', 'pp-value', measure === 'records' ? F.count(count) : show(totals, measure)));
    const named = (p, n) => { const t = P.portName(p, n); return ['', P.protocolName(p) + ' ' + n, t && el('span', 'fw-muted', t + '?')]; };
    const compare = (a, b) => { const x = P.measured(a.totals, measure) ?? -1n, y = P.measured(b.totals, measure) ?? -1n; return x < y ? 1 : x > y ? -1 : a.pick.protocol - b.pick.protocol || a.pick.port - b.pick.port; };

    function render() {
      const { protocols: p, ports, coverage, sampling } = data, whole = p.totals, notes = [];
      if (data.changed) notes.push(notice('warn', 'Records arrived or expired while this was loading, so the lists may not add up to each other.'));
      if (coverage.state === 'partial') notes.push(notice('warn', el('strong', '', 'Part of this range is missing. '), 'Totals count stored records only.', coverage.reasons.includes('detail_loss') ? ' Some records were dropped.' : ''));
      if (data.freshness.state === 'stale') notes.push(notice('warn', 'Data stopped arriving. This is not live.'));
      if (coverage.state === 'none') return nothing('Traffic is unknown for this range', 'Nothing is stored for this time. That is not the same as no traffic.', notes);
      if (!whole.records) return nothing('No records observed', 'Nothing matched in the stored time.', notes);
      const choice = el('select', 'fw-input'), field = el('div', 'fw-field pp-measure', el('label', '', 'Show'), choice);
      choice.id = 'pp-measure'; field.firstChild.htmlFor = choice.id;
      for (const [v, t] of [['records', 'Records'], ['bytes', 'Bytes'], ['packets', 'Packets']]) choice.add(new Option(t, v, false, v === measure));
      choice.onchange = () => { measure = choice.value; return reload('#pp-measure'); };

      const left = el('section', 'fw-card', el('h2', '', 'Protocols'), el('p', 'fw-muted', F.count(whole.records) + ' records' + (measure === 'records' ? '' : ', ' + show(whole, measure) + ' from ' + F.count(whole[measure].reported) + ' that report it') + '. Each counts once.'));
      left.append(el('ol', 'pp-list', ...p.items.map(i => line({ protocol: i.key }, [P.protocolName(i.key)], i.totals, i.totals.records, whole)),
        ...p.other.records ? [plain('Other protocols', p.other.records, p.other.totals)] : [], ...p.none.records ? [line({ protocol: null }, ['Not identified'], p.none.totals, p.none.records, whole)] : []));

      const entries = ports.flatMap(g => g.items.map(i => ({ pick: { protocol: g.protocol, port: i.key }, totals: i.totals }))).sort(compare), few = entries.slice(0, SHOWN), row = i => line(i.pick, named(i.pick.protocol, i.pick.port), i.totals, i.totals.records, whole);
      const right = el('section', 'fw-card', el('h2', '', 'Destination ports'), el('p', 'fw-muted', 'The same number on TCP and UDP is listed apart. A name with “?” is only the registered name of the port. Replies often go to high, temporary ports.'));
      const list = el('ol', 'pp-list', ...few.map(row));
      if (entries.length > few.length) {
        // Only the list grows. An open detail and what it still waits for stay as they are.
        const more = button('Show all ' + entries.length + ' ports', () => { list.append(...entries.slice(SHOWN).map(row)); mark(); list.children[SHOWN].firstChild.focus(); more.remove(); }, 'fw-button fw-button--quiet');
        right.append(list, more);
      }
      else right.append(entries.length ? list : el('p', '', 'No destination ports were reported.'));
      const gaps = el('ol', 'pp-list', ...ports.flatMap(g => [...g.other.records ? [plain('Other ' + P.protocolName(g.protocol) + ' ports', g.other.records, g.other.totals)] : [], ...g.none.records ? [line({ protocol: g.protocol, port: null }, [P.protocolName(g.protocol) + ', no port reported'], g.none.totals, g.none.records, whole)] : []]));
      if (gaps.children.length) right.append(el('h3', '', 'Not in the list above'), gaps);
      const portless = p.items.filter(i => !P.hasPorts(i.key)).reduce((n, i) => n + i.totals.records, 0n);
      if (portless) right.append(el('p', 'fw-muted', records(portless) + ' use other protocols, such as ICMP. No ports are listed for them.'));
      right.classList.add('pp-ports');

      const detail = el('section', 'fw-card pp-detail'); detail.id = 'pp-detail'; detail.hidden = true; detail.tabIndex = -1;
      body.replaceChildren(...notes, scope(), field, el('div', 'pp-columns', left, right), detail,
        el('p', 'fw-muted', 'All values are as observed by the exporter.' + (['mixed', 'reported'].includes(sampling.state) ? ' Some records carried sampling information. Nothing is scaled up.' : '')));
      status.textContent = F.count(whole.records) + ' records in ' + p.items.length + ' protocols';
    }
    function mark() { for (const b of body.querySelectorAll('.pp-line')) b.setAttribute('aria-pressed', String(!!pick && b.dataset.key === key(pick))); }
    function expected(p) {
      if (p.protocol === null) return data.protocols.none.records;
      if (p.port === undefined) return data.protocols.items.find(i => i.key === p.protocol).totals.records;
      const g = data.ports.find(x => x.protocol === p.protocol);
      return p.port === null ? g.none.records : g.items.find(i => i.key === p.port).totals.records;
    }

    function choose(p) {
      pick = p; mark(); chart?.destroy(); chart = null;
      const detail = document.getElementById('pp-detail'), n = expected(p), target = P.pivot(p, request.filter), { range } = request;
      const proof = el('ul', 'pp-proof', ...P.evidence(p).map(e => { const [text, cls] = LEVEL[e.level]; return el('li', '', el('span', 'fw-badge ' + cls, text), el('span', '', PROOF[e.code](e))); }));
      const plot = el('div', '', el('div', 'fw-loading', 'Loading trend')), ends = el('div', 'pp-ends'), title = el('h2', '', P.label(p));
      detail.hidden = false; detail.setAttribute('aria-labelledby', title.id = 'pp-title');
      detail.replaceChildren(title, el('h3', '', 'What this label rests on'), proof, plot, ends,
        target.filter ? button(n === 1n ? 'Show this record' : 'Show these ' + records(n), () => open(target.filter), 'fw-button fw-button--primary pp-open') : el('p', 'fw-muted pp-nolink', NOLINK[target.why]));
      detail.focus({ preventScroll: true }); detail.scrollIntoView({ block: 'nearest' });
      status.textContent = P.label(p) + ', ' + records(n);
      return side.run(async (signal, still) => {
        const ask = asker(signal, still);
        try {
          const t = await P.trend(ask, request, p, n);
          if (!still()) return;
          drawTrend(plot, t, range, P.label(p));
          const e = await P.endpoints(ask, request, p, measure);
          if (still()) drawEnds(ends, e, p);
        } catch (e) {
          if (!still()) return;
          const kind = kindOf(e);
          if (['signed_out', 'denied'].includes(kind)) return failed(kind);
          const again = button('Try again', () => choose(p)); (chart ? ends : plot).replaceChildren(notice('warn', FAIL[kind] ?? FAIL.broken), again);
        }
      });
    }
    function drawTrend(plot, t, range, name) {
      const rows = t.points.filter(b => b.records !== null && b.seconds > 0).map(b => ({ start: b.from, end: b.to, seconds: b.seconds, windows: Math.max(2, Math.round(b.seconds / 60)), count: b.records, sampled: b.sampled }));
      plot.replaceChildren();
      if (t.changed) plot.append(notice('warn', 'Records arrived or expired while this was loading, so the trend may not add up to the total.'));
      if (t.points.some(b => b.lossy)) plot.append(notice('warn', 'Some records were dropped. The trend shows the stored ones.'));
      const box = el('div'); plot.append(box);
      if (!rows.length) return box.append(el('p', '', 'Nothing is stored for this time.'));
      chart = FlowChart.create(box, { title: name + ' over time', name, rows, from: Date.parse(range.from_utc), to: Date.parse(range.to_utc) });
    }
    function drawEnds(box, e, p) {
      if (e.why) return box.replaceChildren(el('p', 'fw-muted', 'Addresses can’t be listed for these records, because no filter selects them.'));
      const column = (title, s, sideName) => {
        const list = el('ol', 'pp-list', ...s.items.map(i => { const b = button('', () => open(P.pivot(p, request.filter, { side: sideName, address: i.key }).filter), 'pp-line pp-end'); b.append(el('span', 'pp-name', i.key), el('span', 'pp-value', show(i.totals, measure))); return el('li', '', b); }));
        if (s.other.records) list.append(plain(F.count(s.keysLeft) + ' more', s.other.records, s.other.totals));
        if (s.none.records) list.append(plain('No usable address', s.none.records, s.none.totals));
        return el('div', '', el('h3', '', title), list);
      };
      box.replaceChildren(column('Sources', e.src_addr, 'src_addr'), column('Destinations', e.dst_addr, 'dst_addr'));
    }
    function leave() { wipe(); request = null; shown = ''; body.replaceChildren(); status.textContent = ''; }
    /* The shell draws again every minute while it follows live data. That alone never reloads this page: it would close what someone reads,
       and each load asks several questions. Refresh uses the newest range. */
    function draw(view, end) {
      const { filter, source, lost } = handoff.restore(), iso = m => new Date(m * P.MIN).toISOString().replace('.000Z', 'Z');
      latest = { from_utc: iso(end - view.minutes), to_utc: iso(end) };
      const key = JSON.stringify([view.minutes, view.end, filter]);
      if (request && key === shown) return;
      shown = key; request = { range: latest, filter, source, lost, live: view.end === null };
      return load();
    }
    handoff.onClear(leave);
    return { draw, leave, revalidate };
  }
  return { create };
})();
