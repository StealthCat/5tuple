/* Device directory and one address over time. Needs ui/ui.js, shell/view.js, charts/model.js, charts/chart.js, read-api/client.js, read-api/handoff.js,
   pages/flows/model.js and model.js. Addresses and names stay in memory: never in a URL, a title, storage or the console. */
const FlowDevices = (() => {
  'use strict';
  const M = DevicesModel, UI = FlowUI, F = FlowUI.format, PAGE = 10;

  function el(tag, cls, ...children) {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    n.append(...children.filter(c => c !== null && c !== undefined));
    return n;
  }
  function button(text, act, cls = '') {
    const b = el('button', 'fw-button ' + cls, text);
    b.type = 'button'; b.addEventListener('click', act);
    return b;
  }
  const PROBLEM = {
    signed_out: ['Sign in to see devices', 'Your session has ended. Nothing from it is kept on this page.'],
    not_permitted: ['You don’t have access to devices', 'Addresses and names are for administrators. Traffic totals stay on the overview.'],
    denied: ['You don’t have access to devices', 'Your access has changed, or detail is switched off. Nothing is kept on this page.'],
    disabled: ['Device details are switched off', 'This site offers totals only, so this page has asked for no address or name. Traffic totals stay on the overview.'],
    unavailable: ['Devices are not available right now', 'The service can’t read detailed records. This says nothing about the traffic.'],
    timeout: ['The service took too long', 'A shorter range may load faster.'],
    unverified: ['Devices are not available right now', 'Your access could not be confirmed, so no address is kept on this page. The time range is unchanged.'],
    offline: ['Can’t reach the service', 'Check that it is running and that you are connected.'],
    throttled: ['Too many requests', 'The service asked this page to wait.'],
    expired: ['Detailed records of this time are no longer kept', 'Choose a more recent range.'],
    range: ['Devices cover at most 24 hours', 'Choose a shorter range.'],
    filter: ['These filters can’t be used here', 'Clear them to see addresses.'],
    broken: ['The answer could not be read', 'The page and the service may be different versions.']
  };
  const CLEAR = ['signed_out', 'denied', 'not_permitted', 'disabled'];
  const NOTHING = 'Nothing is known about this range. That is not the same as no traffic.';
  const EVIDENCE = { dhcp: 'DHCP lease', ptr: 'DNS name (PTR)', inventory: 'Inventory' }, CONFIDENCE = { high: 'High', medium: 'Medium', low: 'Low' };
  const has = (o, k, other) => Object.hasOwn(o, k) ? o[k] : other;
  const exact = (m, one) => m.value === null ? 'Not reported' : F.count(m.value) + (one ? ' ' + one : '');

  // options: api (FlowApi.create()), session {status(signal), now()}, the shell's handoff and investigate, links {signin}
  function create(host, { api, session, handoff, investigate, links = {}, ticks = () => performance.now() }) {
    const jobs = FlowApi.latest(), checks = FlowApi.latest();
    let picked = handoff.get(), rank = 'records', sheet = 0;     // the shared selection, and this page's own order and page of the list
    let expanded = null, found = null;                          // the one row whose name was asked for, and the one entity answer kept
    let view = null, shown = null, side = 'both', notBefore = 0, back = null, chart = null, chartKey = '', using = false, held = false, retry = 0;

    // --- Fixed structure ---
    const lead = el('section', 'fw-notice dv-lead'), leadBody = el('div', 'fw-notice__body'), leadAct = el('div', 'fw-row');
    leadBody.setAttribute('role', 'status'); lead.tabIndex = -1; lead.append(leadBody, leadAct);
    const spoken = el('p', 'fw-sr'); spoken.setAttribute('role', 'status');
    const list = el('section', 'fw-card dv-list'), one = el('div', 'fw-stack dv-one');
    const page = el('div', 'fw-stack', lead, spoken, list, one);
    host.replaceChildren(page);

    // Directory controls
    const listTitle = el('h2', '', 'Addresses'), order = el('select', 'fw-input'), family = el('select', 'fw-input'), net = el('input', 'fw-input');
    listTitle.id = 'dv-list'; list.setAttribute('aria-labelledby', 'dv-list');
    for (const [k, v] of Object.entries(M.ORDERS)) order.add(new Option(v, k));
    for (const [k, v] of [['', 'IPv4 and IPv6'], ['4', 'IPv4'], ['6', 'IPv6']]) family.add(new Option(v, k));
    order.id = 'dv-order'; family.id = 'dv-family'; net.id = 'dv-net';
    net.autocomplete = 'off'; net.spellcheck = false; net.placeholder = 'Any';
    const field = (label, input, hint) => { const l = el('label', '', label); l.htmlFor = input.id; return el('div', 'fw-field', l, input, hint); };
    const form = el('form', 'dv-choices', field('Rank by', order), field('Address family', family), field('Network or address', net), el('button', 'fw-button', 'Apply'));
    form.noValidate = true; form.autocomplete = 'off';
    const note = el('p', 'fw-muted'), wrap = el('div', 'dv-rows'), foot = el('div', 'fw-row fw-row--between'), small = el('p', 'fw-muted');
    list.append(listTitle, form, note, wrap, foot, small);

    // --- State. The handoff keeps addresses and filters in memory and gives history a random key only. ---
    function change(next) { handoff.set({ ...picked, ...next }); picked = handoff.get(); load(); }
    function refilter(filter) { sheet = 0; expanded = null; change({ filter, reason: '' }); }
    const key = () => [view.minutes, view.end ?? 'live', picked.device, rank, JSON.stringify(picked.filter)].join('|');
    const span = () => view.minutes + '|' + view.end;

    // The shell calls this for every new view, and each minute while live.
    function draw(next) {
      const before = picked.device;
      view = { ...next };
      picked = handoff.restore();
      if (shown?.key === key() && cleared()) return; // nothing on the page changes, so the focus stays
      if (shown && shown.key === key() && !shown.problem && shown.done === session.now()) return render();
      load();
      if (before !== picked.device) focusTop(before);
    }
    // Access is gone or not confirmed, and the page is empty. It stays so through live minutes, until a person asks again or changes the view.
    const cleared = () => CLEAR.includes(shown?.problem) || shown?.problem === 'unverified';
    // Back, Forward and links are a person's choice too, also to the same range. This runs before the shell draws.
    window.addEventListener('popstate', () => { if (view && cleared()) shown = null; }, { capture: true });
    // Drops everything private. Also runs when any page clears the handoff.
    function empty() {
      jobs.stop(); checks.stop(); drop(); clearTimeout(retry);
      picked = handoff.get(); rank = 'records'; sheet = 0; side = 'both'; expanded = back = shown = null; focusNext = false;
      net.value = ''; UI.setError(net, ''); spoken.textContent = '';
    }
    function leave() { const keep = [rank, sheet]; empty(); [rank, sheet] = keep; view = null; render(); }
    handoff.onClear(() => { const problem = cleared() && shown.problem; empty(); if (view) shown = problem ? { key: key(), problem } : { key: null, loading: true }; render(); });
    function forget(kind) { handoff.clear(); shown = { key: view && key(), problem: kind, done: session.now() }; render(); }

    // Anything but a clear yes ends here. What is on its way no longer counts.
    function barred(s) {
      const kind = s.ok ? M.access(s.data) : s.kind;
      if (kind === 'available') return false;
      if (s.retryAfter) notBefore = ticks() + s.retryAfter * 1000;
      const inside = page.contains(document.activeElement);
      forget(CLEAR.includes(kind) ? kind : 'unverified');
      if (inside && !leadAct.contains(document.activeElement)) lead.focus({ preventScroll: true });
      return true;
    }
    // The shell calls this with its own look at the session, also for a paused range. It reads only the status. A yes changes nothing.
    function revalidate() {
      if (!view || checks.busy || cleared()) return;
      checks.run(async (signal, still) => { const s = await session.status(signal); if (still()) barred(s); }).catch(() => barred({ ok: false, kind: 'broken' }));
    }

    function load() {
      clearTimeout(retry);
      if (!view) return;
      const k = key(), wanted = picked.device ?? expanded;
      if (found && (found.address !== wanted || found.span !== span())) drop();
      if (shown?.key !== k) shown = { key: k, loading: true };
      if (notBefore > ticks()) { jobs.stop(); shown.loading = false; shown.problem = 'throttled'; again(); return render(); }
      render();
      jobs.run(job).catch(() => failed({ kind: 'broken' }));
    }
    const again = () => { clearTimeout(retry); retry = setTimeout(load, Math.max(0, notBefore - ticks()) + 50); };
    function failed({ kind, retryAfter }) {
      if (retryAfter) notBefore = ticks() + retryAfter * 1000;
      if (CLEAR.includes(kind)) return forget(kind);
      if (retryAfter) again();
      shown = { ...shown, loading: false, problem: kind };  // older numbers of the same view stay, marked
      render();
    }

    /* The entity answer of one address. Only asked for when someone opens or expands it. The list and the address page
       share it, also while it is on its way. A question for another address or range cancels it. */
    function drop() { found?.stop.abort(); found = null; }
    function entity(address, range) {
      const k = address + '|' + range.body.from_utc + '|' + range.body.to_utc;
      if (found?.key === k && (!found.answer || found.answer.ok)) return found.promise;
      const old = found?.address === address ? found : null, stop = new AbortController();
      const mine = { key: k, address, span: span(), range, stop, old: old?.answer?.ok ? old : old?.old };
      drop(); found = mine;
      mine.promise = api.entities({ entity: { kind: 'address', value: address }, range: range.body, bucket_seconds: range.bucket }, stop.signal).then(r => { mine.answer = r; mine.old = null; return r; });
      return mine.promise;
    }
    async function evidence() {
      const asked = entity(expanded, shown.range), mine = found;
      render();
      const r = await asked;
      if (found !== mine || expanded !== mine.address) return;
      if (['signed_out', 'denied'].includes(r.kind)) return failed(r);
      if (r.retryAfter) { notBefore = ticks() + r.retryAfter * 1000; again(); }
      spoken.textContent = r.ok ? verdict(judge(r.data.identity, mine.range), fmt())[2] : 'The name could not be looked up.';
      render();
    }
    function toggle(address) {
      expanded = expanded === address ? null : address;
      spoken.textContent = '';
      if (found?.address !== expanded) drop();
      if (!expanded || shown.names !== 'available') return render();
      if (notBefore > ticks()) return load();
      evidence();
    }

    async function job(signal, still) {
      // A lost session counts at once, whichever request notices it.
      const ask = p => p.then(r => { if (!r.ok && ['signed_out', 'denied'].includes(r.kind) && still()) failed(r); return r; });
      const { device: address, filter } = picked, asked = view, mine = { key: key() };
      const s = await ask(session.status(signal));
      if (!still()) return;
      if (barred(s)) return;
      if (FlowFilters.unsupported(filter).length) return failed({ kind: 'filter' });
      const end = asked.end ?? session.now(), r = M.range(s.data, (end - asked.minutes) * M.MIN, end * M.MIN);
      if (r.problem) { shown = { ...mine, problem: r.problem, done: session.now() }; return render(); }
      Object.assign(mine, { range: r, done: session.now(), sources: s.data.sources.map(x => x.source_id), names: s.data.capabilities.identity });
      if (address) {
        const q = M.scope(filter, address), top = dimension => ask(api.rankings({ range: r.body, dimension, filter: q.filter, limit: dimension === 'address' ? 9 : 6 }, signal));
        const [one, peers, protocols] = await Promise.all([ask(entity(address, r)), top('address'), top('protocol')]);
        if (!still()) return;
        if (!one.ok) return failed(one);
        for (const x of [peers, protocols]) if (x.retryAfter) notBefore = ticks() + x.retryAfter * 1000;
        shown = { ...mine, entity: one.data, scope: q, peers, protocols };
        return render();
      }
      const got = await ask(api.rankings({ range: r.body, dimension: 'address', order_by: rank, limit: s.data.limits.rankings, ...Object.keys(filter).length && { filter } }, signal));
      if (!still()) return;
      if (!got.ok) return failed(got);
      shown = { ...mine, data: got.data, table: M.directory(got.data, filter) };
      if (expanded && mine.names === 'available' && shown.table.rows.some(x => x.address === expanded)) evidence(); else { expanded = null; drop(); render(); }
    }
    const judge = (identity, range) => M.assess(identity, range, session.now() * M.MIN);
    const visibleRows = () => shown?.table ? shown.table.rows.slice(sheet * PAGE, sheet * PAGE + PAGE) : [];

    // --- Words ---
    const fmt = () => { const z = view?.zone ?? 'UTC', f = FlowView.formatter(z, { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' }); return t => t === null || !Number.isFinite(t) ? 'Unknown' : f.format(t) + (z === 'UTC' ? ' UTC' : ''); };
    // [icon, color, short label, explanation]
    function verdict(a, stamp) {
      const m = a.main, who = m && '“' + m.name + '”';
      return {
        off: ['info', '', 'Not looked up', 'Name lookup is switched off, or this address is outside the approved networks. Nothing was asked.'],
        failed: ['alert', 'fw-warn', 'Name unknown', 'The name could not be looked up. There may be one.'],
        unnamed: ['info', '', 'No name', 'The sources answered but had no name for this time.'],
        unreadable: ['alert', 'fw-warn', 'Name unknown', 'The name information could not be understood.'],
        held: ['check', 'fw-good', m && has(EVIDENCE, m.evidence, 'Name') + ' covers this range', m && has(EVIDENCE, m.evidence, 'A source') + ' covers this whole range. The device chose its own name.'],
        likely: ['info', '', 'Likely ' + who, 'The evidence covers this range, but with less than high confidence.'],
        partly: ['alert', 'fw-warn', 'Part of the time ' + who, m && 'Known from ' + stamp(m.from) + ' to ' + stamp(m.to) + '. Traffic outside that time may belong to another device.'],
        other_time: ['alert', 'fw-warn', 'Not ' + who + ' at this time', 'The name belongs to another time. Who had the address during this traffic is unknown.'],
        undated: ['alert', 'fw-warn', 'Undated name ' + who, 'The source did not report ' + (m?.from === null ? 'when this began' : 'an end') + ', so it can’t show who had the address for this whole range.'],
        current_label: ['info', '', 'Called ' + who + ' now', 'DNS gives the name of today. It does not say who had the address during this traffic.'],
        conflict: ['alert', 'fw-warn', 'Names disagree', 'The sources name different devices, so only the address is shown.'],
        reassigned: ['alert', 'fw-warn', 'Changed hands', 'Different devices held this address one after the other. Its traffic is not one device’s.']
      }[a.code];
    }
    function badge([icon, cls, text]) { return el('span', 'fw-badge ' + cls, UI.icon(icon), el('span', '', text)); }

    // --- Rendering ---
    function render() {
      const s = shown, stamp = fmt();
      page.setAttribute('aria-busy', String(!!s?.loading));
      const text = s?.problem && PROBLEM[s.problem], old = s?.problem && (s.table || s.entity);
      const acting = leadAct.contains(document.activeElement);
      lead.hidden = !text && !picked.lost;
      lead.className = 'fw-notice dv-lead ' + (text && !['disabled', 'not_permitted', 'range', 'expired'].includes(s.problem) ? 'fw-bad' : '');
      if (text) leadBody.replaceChildren(el('h2', '', text[0]), el('p', '', text[1] + (old ? ' Showing the last data that loaded.' : '')));
      else if (picked.lost) leadBody.replaceChildren(el('p', '', 'Your selection and filters were cleared, because addresses are never stored.'));
      else leadBody.replaceChildren();
      const acts = [];
      if (s?.problem === 'signed_out' && links.signin) { const a = el('a', 'fw-button', 'Sign in'); a.href = links.signin; acts.push(a); }
      else if (s?.problem === 'filter') acts.push(button('Clear filters', () => refilter({})));
      else if (s?.problem === 'range') { const a = el('a', 'fw-button', 'Show the last 24 hours of this range'); a.href = FlowView.link({ ...view, minutes: 1440 }); acts.push(a); }
      else if (text && !['signed_out', 'expired'].includes(s.problem)) acts.push(button('Try again', load));
      // The same button stays in place, so a redraw does not take the focus from it. If it goes, the focus moves to what replaced the notice.
      if (acts.length !== leadAct.childNodes.length || acts.some((a, i) => !a.isEqualNode(leadAct.childNodes[i]))) leadAct.replaceChildren(...acts);
      const gone = s?.problem && !old;
      list.hidden = !view || gone || !!picked.device; one.hidden = !view || gone || !picked.device;
      if (list.hidden) { rowsKey = ''; wrap.replaceChildren(); foot.replaceChildren(); note.textContent = small.textContent = ''; }
      if (one.hidden) { dropChart(); one.replaceChildren(); }
      if (!list.hidden) drawList(stamp);
      if (!one.hidden) drawOne(stamp);
      if (acting && !leadAct.firstChild) { const h = picked.device ? one.querySelector('h2') : listTitle; if (h) { h.tabIndex = -1; h.focus({ preventScroll: true }); } }
    }

    function caveats(d, r) {
      const out = ['Counts are exactly as observed.'];
      if (['reported', 'mixed'].includes(d.sampling.state)) out.push('Some records are sampled, and nothing is scaled up.');
      else if (d.sampling.state === 'unresolved') out.push('Whether the traffic was sampled is unknown.');
      if (d.coverage.reasons.includes('detail_loss')) out.push('Some detailed records were lost, so counts are too low.');
      if (d.coverage.reasons.includes('missing')) out.push('Part of the range is missing. Traffic in that time is unknown.');
      if (r.shortened) out.push('Older records are no longer kept, so the range starts later.');
      if (d.freshness.state === 'stale') out.push('New data has stopped arriving.');
      return out.join(' ');
    }

    // The list holds still while it is in use.
    wrap.addEventListener('pointerenter', () => { using = true; });
    wrap.addEventListener('pointerleave', () => { using = false; settle(); });
    wrap.addEventListener('focusout', () => settle());
    const settle = () => setTimeout(() => { if (held && !using && !wrap.contains(document.activeElement)) render(); });
    let rowsKey = '';

    function drawList(stamp) {
      const s = shown, t = s.table;
      order.value = rank; family.value = picked.filter.family?.length === 1 ? picked.filter.family[0] : '';
      if (document.activeElement !== net && !net.hasAttribute('aria-invalid')) net.value = picked.filter.address?.join(', ') ?? '';
      if (!t) { note.textContent = ''; wrap.replaceChildren(el('div', 'fw-loading', 'Loading addresses')); foot.replaceChildren(); small.textContent = ''; rowsKey = ''; return; }
      sheet = Math.min(sheet, Math.max(0, Math.ceil(t.rows.length / PAGE) - 1));
      const same = rowsKey === s.key + sheet;
      if (same && (using || wrap.contains(document.activeElement))) { held = true; drawNames(stamp); return; }
      held = false; rowsKey = s.key + sheet;
      const know = M.known(s.data.coverage, s.range), rows = visibleRows(), others = Object.keys(picked.filter).filter(k => !['address', 'family'].includes(k));
      note.replaceChildren('One row per address seen in traffic, on your network or the internet. Covers all sources. ' + (s.names === 'available' ? 'A name is looked up only when you ask for it.' : s.names === 'unavailable' ? 'Names are not available right now.' : 'Names are switched off.'));
      if (others.length) note.append(' Also filtered by ' + others.map(k => FlowFilters.fields[k].toLowerCase() + ' ' + picked.filter[k].join(', ')).join(' and ') + '. ', button('Clear these filters', () => { const { address, family } = picked.filter; refilter({ ...address && { address }, ...family && { family } }); listTitle.tabIndex = -1; listTitle.focus(); }, 'fw-button--quiet'));
      if (!rows.length) wrap.replaceChildren(el('p', 'fw-empty', know === 'none' ? NOTHING : picked.filter.address && t.unlisted > 0n ? 'None of the ' + F.count(s.data.items.length) + ' highest addresses is in this network. Others may be.' : know === 'part' ? 'No matching traffic was seen in the part that is known.' : 'No matching traffic was seen.'));
      else {
        const head = el('tr', '', ...['Address', 'Records', 'Bytes', 'Packets', 'Peers', 'Last activity'].map((x, i) => { const th = el('th', i && i < 5 ? 'fw-num' : '', x); th.scope = 'col'; if (M.ORDERS[rank] === x) th.setAttribute('aria-sort', 'descending'); return th; }));
        const body = el('tbody', '', ...rows.map(x => {
          const open = button(x.address, () => { back = x.address; expanded = null; change({ device: x.address }); focusTop(null); }, 'fw-button--quiet dv-name'), who = el('div', 'dv-who', el('span', '', 'IPv' + x.family)), proof = el('div', 'dv-proof');
          open.dataset.address = x.address;
          if (s.names === 'available') { const more = button('', () => toggle(x.address), 'fw-button--quiet dv-more'); who.append(more); }
          const th = el('th', '', open, who, proof); th.scope = 'row';
          const cell = (label, value, num = true) => { const td = el('td', num ? 'fw-num' : '', el('span', value === 'Not reported' ? 'fw-muted' : '', value)); td.dataset.label = label; return td; };
          return el('tr', '', th, cell('Records', F.count(x.records)), cell('Bytes', exact(x.bytes)), cell('Packets', exact(x.packets)), cell('Peers', F.count(x.peers)), cell('Last activity', stamp(x.last), false));
        }));
        const caption = el('caption', 'fw-sr', 'Addresses by ' + M.ORDERS[rank].toLowerCase() + ', highest first');
        const table = el('table', 'fw-table dv-table', caption, el('thead', '', head), body);
        wrap.replaceChildren(table);
      }
      const start = sheet * PAGE, total = t.rows.length, turn = by => { sheet += by; expanded = null; drop(); using = false; rowsKey = ''; render(); (wrap.querySelector('.dv-name') ?? listTitle).focus(); };
      const prev = button('Previous', () => turn(-1)), next = button('Next', () => turn(1));
      prev.disabled = !sheet; next.disabled = start + PAGE >= total;
      foot.replaceChildren(el('p', 'fw-muted', total ? (start + 1) + '–' + Math.min(total, start + PAGE) + ' of ' + F.count(total) + (t.unlisted > 0n ? '. ' + F.count(t.unlisted) + ' lower addresses are not listed.' : '') : ''), ...total > PAGE ? [el('div', 'fw-row', prev, next)] : []);
      small.textContent = caveats(s.data, s.range) + ' A record counts for both of its addresses.';
      drawNames(stamp);
    }
    // The name of the expanded row, below its address. The address stays the heading of the row.
    function drawNames(stamp) {
      for (const open of wrap.querySelectorAll('.dv-name')) {
        const more = open.nextSibling.querySelector('.dv-more'), proof = open.parentNode.querySelector('.dv-proof'), on = !!more && open.dataset.address === expanded;
        if (more) { more.textContent = on ? 'Hide name' : 'Show name'; more.setAttribute('aria-label', more.textContent + ' of ' + open.dataset.address); more.setAttribute('aria-expanded', String(on)); }
        const got = on && found?.address === expanded ? found.answer ? found : found.old : null;
        if (!on) proof.replaceChildren();
        else if (!got) proof.replaceChildren(el('p', 'fw-muted', notBefore > ticks() ? 'The service asked this page to wait.' : 'Looking up the name'));
        else if (!got.answer.ok) proof.replaceChildren(el('p', '', badge(verdict({ code: 'failed' }, stamp))), el('p', 'fw-muted', 'The name could not be looked up. There may be one.'), button('Try again', load));
        else { const a = judge(got.answer.data.identity, got.range), v = verdict(a, stamp); proof.replaceChildren(el('p', '', badge(v)), el('p', '', v[3]), nameList(a, stamp)); }
      }
    }
    const nameList = (a, stamp) => el('ul', 'dv-names', ...a.names.map(n => el('li', '', el('strong', '', n.name),
      el('span', '', has(EVIDENCE, n.evidence, 'Unknown source') + ' · ' + has(CONFIDENCE, n.confidence, 'Unknown') + ' confidence'),
      el('span', 'fw-muted', n.applies === 'now' || n.applies === 'ended' ? 'Current DNS label, looked up ' + stamp(n.from) + (n.applies === 'ended' ? ', since expired' : '') : (n.from === null ? 'Start not reported' : 'From ' + stamp(n.from)) + (n.to === null ? ', end not reported' : ' to ' + stamp(n.to))))));

    function dropChart() { chart?.destroy(); chart = null; chartKey = ''; }
    let parts = null;
    function drawOne(stamp) {
      const s = shown;
      if (!s.entity) {
        dropChart(); parts = null;
        one.replaceChildren(el('div', 'fw-card', backButton(), heading(picked.device), el('div', 'fw-loading', 'Loading traffic')));
        return;
      }
      const d = s.entity, a = judge(d.identity, s.range), v = verdict(a, stamp), t = M.totals(d), know = M.known(d.coverage, s.range), unseen = { none: 'Unknown', part: 'Not in the known part', all: 'Not seen' }[know];
      if (!parts || !one.contains(parts.plot)) {
        dropChart();
        parts = { top: el('div', 'fw-card dv-top'), plot: el('div', 'dv-plot'), total: el('div', 'fw-total'), sub: el('p', 'fw-muted'), pick: el('select', 'fw-input'), id: el('section', 'fw-card'), peers: el('section', 'fw-card'), proto: el('section', 'fw-card'), under: el('p', 'fw-muted') };
        parts.pick.id = 'dv-side';
        for (const [k, x] of [['both', 'Sent and received'], ['source', 'Sent by this address'], ['destination', 'Received by this address']]) parts.pick.add(new Option(x, k));
        parts.pick.addEventListener('change', () => { side = parts.pick.value; drawOne(fmt()); });
        const traffic = el('section', 'fw-card', el('div', 'fw-row fw-row--between', el('div', '', el('h3', '', 'Traffic'), parts.total), field('Direction', parts.pick)), parts.sub, parts.plot);
        traffic.setAttribute('aria-label', 'Traffic'); parts.id.setAttribute('aria-label', 'Identity'); parts.peers.setAttribute('aria-label', 'Top peers'); parts.proto.setAttribute('aria-label', 'Protocols');
        one.replaceChildren(parts.top, el('div', 'dv-panels', traffic, parts.id), el('div', 'dv-panels', parts.peers, parts.proto), parts.under);
      }
      // Heading. Rebuilt only if its words change, so focus stays.
      const title = a.heading ?? picked.device, flows = button('View matching flows', () => investigate({ range: shown.range.body, source: picked.source, filter: shown.scope.filter, reason: shown.scope.dropped ? 'The open address replaces the network filter.' : '' }), 'fw-button--primary');
      if (parts.title !== title) { const focused = parts.top.contains(document.activeElement) || !parts.title && focusNext; parts.title = title; parts.top.replaceChildren(backButton(), el('div', 'fw-row fw-row--between', el('div', '', heading(title), el('p', 'dv-who')), flows)); if (focused) { focusNext = false; parts.top.querySelector('h2').focus({ preventScroll: true }); } }
      parts.top.querySelector('.dv-who').replaceChildren(...[a.heading ? el('span', '', picked.device) : null, badge(v)].filter(Boolean));

      // Identity
      const row = (k, x) => el('div', '', el('dt', '', k), el('dd', '', x));
      const first = M.time(d.first_seen_utc), last = M.time(d.last_seen_utc);
      parts.id.replaceChildren(el('h3', '', 'Who had this address?'), el('p', '', v[3]),
        el('dl', 'fw-metrics', row('Address', picked.device), row('Family', 'IPv' + d.entity.family), row('First seen in this range', first === null ? unseen : stamp(first)), row('Last seen in this range', last === null ? unseen : stamp(last))),
        ...a.names.length ? [el('h4', '', a.names.length > 1 ? 'Names and aliases' : 'Name'), nameList(a, stamp)] : [],
        d.entity.family === 6 ? el('p', 'fw-muted', 'A device can use several IPv6 addresses and change them. Each is listed on its own.') : '');

      // Traffic
      const line = M.timeline(d, s.range, s.sources, side), count = side === 'source' ? t.sent : side === 'destination' ? t.received : t.records;
      parts.pick.value = side; parts.total.textContent = count || know === 'all' ? F.count(count) + (count === 1n ? ' record' : ' records') : know === 'none' ? 'Unknown' : 'None seen';
      const part = side === 'source' ? d.as_source : side === 'destination' ? d.as_destination : null, bytes = part ? M.measure(part.bytes) : t.bytes, packets = part ? M.measure(part.packets) : t.packets;
      const reported = (m, one) => m.value === null ? one + ' not reported' : F.count(m.value) + ' ' + one + (m.reported < count ? ', reported by ' + F.count(m.reported) + ' of ' + F.count(count) + ' records' : '');
      parts.sub.textContent = (count ? reported(bytes, 'bytes') + '. ' + reported(packets, 'packets') + '.' : know === 'none' ? NOTHING : know === 'part' ? 'None in the part of the range that is known. The rest is unknown.' : 'This range is fully known.') + (line.uneven ? ' One source has missing time, so some points are too low.' : '') + (line.truncated ? ' More time is missing than is marked.' : '') + (s.scope.narrowed ? ' The chart shows all traffic of this address. Filters can’t narrow it.' : '');
      const options = { title: 'Records', rows: line.rows, from: line.from, to: line.to, missing: line.missing }, k = picked.device + '|' + side + '|' + view.minutes + '|' + view.end;
      if (chart && chartKey === k) chart.update(options); else { dropChart(); chart = FlowChart.create(parts.plot, options); chartKey = k; }

      ranked(parts.peers, 'Top peers', s.peers, x => x.key, () => M.peers(s.peers.data, picked.device), 'No peers were seen.');
      ranked(parts.proto, 'Protocols', s.protocols, x => M.protocol(x.key), () => { const p = s.protocols.data; return { list: p.items, more: BigInt(p.total_keys) - BigInt(p.items.length), total: BigInt(p.totals.records) }; }, 'No protocols were seen.');
      parts.under.textContent = caveats(d, s.range) + (side === 'both' && !s.scope.narrowed && s.peers.ok && t.records > BigInt(s.peers.data.totals.records) ? ' Records from this address to itself count twice in “Sent and received”.' : '') + (s.scope.narrowed ? ' Peers and protocols follow the filters from the flow explorer.' : '') + (s.scope.dropped ? ' This address is outside the chosen network.' : '');
    }
    function ranked(box, title, answer, label, get, none) {
      if (!answer.ok) return box.replaceChildren(el('h3', '', title), el('p', 'fw-muted', has(PROBLEM, answer.kind, PROBLEM.broken)[0] + '.'), button('Try again', load));
      const { list, more, total } = get();
      box.replaceChildren(el('h3', '', title), list.length ? el('ol', 'dv-bars', ...list.map(x => {
        const n = BigInt(x.totals.records), bar = el('progress'); bar.max = 100; bar.value = total > 0n ? Number(n * 10000n / total) / 100 : 0; bar.setAttribute('aria-hidden', 'true');
        return el('li', '', el('span', 'dv-key', label(x)), el('span', '', F.count(n) + ' · ' + F.percent(n, total)), bar);
      })) : el('p', 'fw-muted', { none: 'Unknown for this range.', part: none.replace(/\.$/, ' in the part that is known.'), all: none }[M.known(answer.data.coverage, shown.range)]), ...total > 0n ? [el('p', 'fw-muted', 'Share of ' + F.count(total) + ' records.' + (more > 0n ? ' ' + F.count(more) + ' more not listed.' : ''))] : []);
    }
    function heading(text) { const h = el('h2', 'dv-title', text); h.tabIndex = -1; return h; }
    function backButton() { return button('All addresses', () => { const was = picked.device; change({ device: null }); focusTop(was); }, 'fw-button--quiet dv-back'); }

    // After opening or closing an address, focus moves there. The heading may still be loading.
    let focusNext = false;
    function focusTop(was) {
      window.scrollTo(0, 0);
      if (picked.device) { focusNext = true; one.querySelector('h2')?.focus({ preventScroll: true }); spoken.textContent = 'Showing one address.'; return; }
      spoken.textContent = 'Showing all addresses.';
      listTitle.tabIndex = -1; listTitle.focus({ preventScroll: true });
      const target = was ?? back, find = n => { const b = [...wrap.querySelectorAll('.dv-name')].find(x => x.dataset.address === target); if (b && document.activeElement === listTitle) b.focus(); else if (!b && n) setTimeout(find, 50, n - 1); };
      if (target) find(40);
    }

    order.addEventListener('change', () => { rank = order.value; sheet = 0; expanded = null; load(); });
    const apply = () => {
      const nets = net.value.split(',').map(x => x.trim()).filter(Boolean), filter = { ...picked.filter };
      if (nets.length > 20 || nets.some(x => !M.parsePrefix(x))) { UI.setError(net, 'Enter an address, or a network without host bits such as 192.0.2.0/24.'); net.focus(); return; }
      UI.setError(net, '');
      if (nets.length) filter.address = nets; else delete filter.address;
      if (family.value) filter.family = [+family.value]; else delete filter.family;
      refilter(filter);
    };
    family.addEventListener('change', apply);
    form.addEventListener('submit', e => { e.preventDefault(); apply(); });

    render();
    return { draw, leave, revalidate };
  }
  return { create };
})();
