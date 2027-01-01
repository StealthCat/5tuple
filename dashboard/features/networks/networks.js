// The page for routed networks. Text from outside goes in through textContent only.
const FlowNetworksPage = (() => {
  'use strict';
  const N = FlowNetworks, F = FlowUI.format, SHOWN = 7, DAY = 1440, GAPS = 20;
  const NOTE = { outside: 'Outside listed networks', unknown: 'Unknown', conflict: 'Conflicting', absent: 'Not reported', unsupported: 'Unsupported', other: 'Other networks' };
  const LAST = ['other', 'outside', 'conflict', 'unsupported', 'unknown', 'absent']; // shown after the networks, in this order
  const WHY = { absent: 'no address reported', unknown: 'address unknown', unsupported: 'address unsupported', group: 'multicast or broadcast', link_local: 'link-local',
    loopback: 'loopback', unspecified: 'unspecified address', claimed_twice: 'prefix listed for two networks', vlan_differs: 'VLAN tag differs from the list' };
  // Fixed texts behind allowlisted codes, because this text travels with the filter.
  const WIDER = { outside: '“Outside” cannot be filtered, so other peers are included.',
    nested: 'Networks nested inside this prefix, or addresses that name no network, are included.',
    vlan: 'Records whose VLAN tag differs from the list are included.', later: 'Records that the networks page did not load are included.' };
  const reason = codes => codes.length ? 'Shows more than the chosen networks. ' + codes.map(c => WIDER[c]).join(' ') : '';
  const NOPE = { unknown: 'The flow list has no filter for unknown addresses.', conflict: 'The flow list has no filter for conflicting records.', outside: 'The flow list has no filter for “outside”.',
    too_many_prefixes: 'This network has more prefixes than a filter can hold.', already_filtered: 'An address filter is already set.', by: 'The flow list cannot filter VLAN tags or interfaces by side.' };
  const ACCESS = {
    disabled: ['Network detail is switched off', 'This site keeps summary counts only. Networks need addresses, which are not stored.'],
    not_permitted: ['Summary access only', 'This account can see summary counts. Networks need access to flow detail.'],
    unavailable: ['Network detail is not available now', 'The flow store is not answering. This says nothing about traffic.']
  };
  const WITHDRAWN = ['disabled', 'not_permitted'], LOST = ['signed_out', 'denied'];
  const FAIL = { signed_out: 'You are signed out. Nothing from the session is kept on this page.', denied: 'This account cannot see flow detail.', offline: 'The service cannot be reached.',
    timeout: 'The service took too long. A shorter range may work.', unavailable: 'The service is not answering, or this range holds too many records for one request.',
    throttled: 'Too many requests. Wait a little.', expired: 'Records expired while loading. Try again.', broken: 'The answer could not be read, so nothing is shown.' };
  const COVER = { detail_loss: 'Some records were dropped.', missing: 'Some minutes hold no record. That can be a quiet time or missing data.', expired: 'Some data has expired.', not_yet: 'The newest minutes are not stored yet.' };
  const GAP = { missing: 'no record', expired: 'expired', not_yet: 'not stored yet' };
  const WRONG = { bad_label: 'needs a name of up to 64 characters before “=”', label_used_twice: 'uses a name that is already taken', bad_vlan: 'has a VLAN that is not one number from 1 to 4094', no_prefix: 'has no prefix',
    bad_prefix: 'has a prefix that is not valid, or has host bits set', not_a_network: 'has a prefix that cannot be a routed network, such as multicast', too_many_networks: 'The list holds at most 64 networks.', too_many_prefixes: 'The list holds at most 256 prefixes.' };

  const el = (tag, cls, ...kids) => { const n = document.createElement(tag); if (cls) n.className = cls; n.append(...kids.filter(k => k !== null && k !== undefined && k !== '')); return n; };
  const button = (text, run, cls = '') => { const b = el('button', 'fw-button ' + cls, text); b.type = 'button'; b.onclick = run; return b; };
  const notice = (kind, ...kids) => el('div', 'fw-notice' + (kind ? ' fw-' + kind : ''), FlowUI.icon(kind ? 'alert' : 'info'), el('div', 'fw-notice__body', ...kids));
  const heading = (text, scope, cls) => { const n = el('th', cls, text); n.scope = scope; return n; };
  const facts = list => el('dl', 'fw-metrics', ...list.map(([k, v]) => el('div', '', el('dt', '', k), el('dd', '', v))));
  const records = n => F.count(n) + (n === 1n ? ' record' : ' records');
  const value = (v, m) => v === null ? 'Not reported' : m === 'bytes' ? F.bytes(v) : F.count(v);
  const show = (t, m) => t.records ? value(N.measured(t, m), m) : 'none seen';
  const exact = (t, m) => t[m].value === null ? 'Not reported' : F.count(t[m].value) + (t[m].reported < t.records ? ' from ' + F.count(t[m].reported) + ' of ' + F.count(t.records) + ' records' : '');
  const iso = m => new Date(m * 60000).toISOString().replace('.000Z', 'Z');
  const clock = text => text.slice(0, 16).replace('T', ' ');
  const minutes = range => (Date.parse(range.to_utc) - Date.parse(range.from_utc)) / 60000;

  /* options: api and handoff from the shell, investigate (FlowLive.investigate), links {signin}, networks (list as text), max (records) */
  function create(root, { api, handoff, investigate, links = {}, networks = '', max = N.LIMITS.records }) {
    const runs = FlowApi.latest(), checks = FlowApi.latest(), body = el('div', 'fw-stack'), status = el('p', 'fw-sr'), dialog = el('dialog', 'fw-dialog nw-detail'), editor = el('dialog', 'fw-dialog nw-editor');
    let by = 'network', measure = 'bytes', typed = networks, config = read(typed).config; // the list lives here only
    let data = null, can = null, request = null, latest = null, shown = null;
    status.setAttribute('role', 'status');
    dialog.setAttribute('aria-labelledby', 'nw-title'); editor.setAttribute('aria-labelledby', 'nw-editor-title');
    root.replaceChildren(status, body, dialog, editor);

    // --- The list of networks ---
    function read(text) {
      const { list, lines } = N.parseList(text), c = N.configure(list);
      return c.ok ? { config: c } : { error: [...new Set(c.errors.map(e => e.entry === null ? WRONG[e.code] : 'Line ' + lines[e.entry] + ' ' + WRONG[e.code] + '.'))].slice(0, 3).join(' ') };
    }
    function edit(opener) {
      const input = el('textarea', 'fw-input'), hint = el('p', 'fw-field__hint', 'One network a line: name = prefixes, and its VLAN if you want tags checked. For example: Cameras = 192.0.2.128/26, 2001:db8:10::/64, VLAN 30');
      const label = el('label', '', 'Networks'), title = el('h2', '', 'List your networks');
      input.id = 'nw-list'; input.rows = 8; input.spellcheck = false; input.autocomplete = 'off'; input.value = typed; label.htmlFor = input.id;
      hint.id = 'nw-list-hint'; input.setAttribute('aria-describedby', hint.id); title.id = 'nw-editor-title';
      const use = () => {
        const next = read(input.value);
        FlowUI.setError(input, next.error ?? '');
        if (next.error) return input.focus();
        typed = input.value; config = next.config; editor.close();
        if (data) { draw(); status.textContent = F.count(config.networks.length) + ' networks listed'; }
      };
      editor.replaceChildren(title, el('p', '', 'The longest matching prefix wins. The list stays in this tab and is never sent or saved. Reloading or signing out clears it.'),
        el('div', 'fw-field', label, hint, input), el('div', 'fw-dialog__actions', button('Cancel', () => editor.close()), button('Use this list', use, 'fw-button--primary')));
      FlowUI.openDialog(editor, opener); input.focus();
    }
    const listButton = () => button(config.networks.length ? 'Edit networks' : 'List networks', e => edit(e.currentTarget));

    // --- Loading ---
    // The shell calls this every minute of a live range. Reading up to 25 pages each time would strain the service, so only a changed view loads.
    function follow(view, end) {
      latest = { minutes: view.minutes, end, fixed: view.end };
      if (key() === shown) return data && recheck();
      shown = key(); load();
    }
    // Detail on screen is not read again, but it must go when the right to it goes. One small request a minute.
    function recheck() {
      checks.run(async (signal, still) => {
        const s = await api.status(signal);
        if (!still() || !data) return;
        if (LOST.includes(s.kind)) return failed(s.kind);
        if (s.ok && WITHDRAWN.includes(N.access(s.data))) return fallback(N.access(s.data));
      });
    }
    // Access is gone: the list, filters and detail go, here and on every page. The new key stops a live range from asking again each minute.
    function revoke() { handoff.clear(); shown = key(); }
    function key() { const { filter, source } = handoff.get(); return JSON.stringify([latest.minutes, latest.fixed, filter, source]); }
    // A plain link: the shell follows the address, so its range, title and Back stay right.
    function shorter(length) {
      const end = Date.parse(request.range.to_utc) / 60000, a = el('a', 'fw-button', 'Show the newest ' + F.duration(length * 60));
      a.href = FlowView.link({ ...FlowView.parse(location.hash), minutes: length, end }); return a;
    }
    function unfilter() { handoff.set({}); shown = key(); load(); }
    function message(title, text, ...extra) { body.replaceChildren(el('section', 'fw-card fw-empty', el('h2', '', title), el('p', '', text), ...extra)); status.textContent = title; }
    function wipe() { data = null; for (const d of [dialog, editor]) { if (d.open) d.close(); d.replaceChildren(); } }
    function loading(...more) { body.replaceChildren(el('section', 'fw-card', el('div', 'fw-loading', 'Loading networks'), ...more)); }

    async function load() {
      const { filter } = handoff.get(), range = { from_utc: iso(latest.end - latest.minutes), to_utc: iso(latest.end) };
      checks.stop();
      request = { range, ...(Object.keys(filter).length && { filter }) };
      wipe(); loading(); status.textContent = 'Loading networks';
      await runs.run(async (signal, still) => {
        const ask = N.patient({ signal }), s = await ask(() => api.status(signal));
        if (!still()) return;
        if (!s.ok) return failed(s.kind);
        can = N.access(s.data);
        if (can !== 'available') return fallback(can);
        if (minutes(range) > DAY) return message('Networks cover at most 24 hours', 'Flow detail is not kept longer.', shorter(DAY));
        if (request.filter && FlowFilters.unsupported(filter).length) return message('This filter cannot be used here', 'Nothing was loaded.', button('Remove the filter', unfilter));
        let stop = false;
        const count = el('p', 'fw-muted'), early = button('Stop and show these', () => { stop = true; early.disabled = true; });
        early.hidden = true; loading(count, early);
        const progress = (n, all) => { early.hidden = false; count.textContent = F.count(n) + ' of ' + records(all); };
        const r = await N.collect(api, request, { signal, max, ask, halt: () => stop, progress });
        if (!still() || r.kind === 'superseded') return;
        if (!r.ok) return failed(r.kind);
        try { N.aggregate(r.rows, 'network', config); data = { ...r, many: new Set(r.rows.map(x => x.source_id)).size > 1 }; draw(); } catch { failed('broken'); } // never half a page
      });
    }
    function failed(kind) {
      wipe();
      if (LOST.includes(kind)) revoke();
      const half = Math.floor(minutes(request.range) / 2), signin = kind === 'signed_out' && links.signin && el('a', 'fw-button fw-button--primary', 'Sign in');
      if (signin) signin.href = links.signin;
      message('Networks could not be loaded', FAIL[kind] ?? FAIL.broken, el('div', 'nw-actions', signin || button('Try again', load),
        ['unavailable', 'timeout', 'expired'].includes(kind) && half >= 5 ? shorter(half) : null));
    }
    // Without detail the page still says what the gateway reports, from summary counts that every signed-in role may read.
    // Its own run, because revoke() stops the one that found out. An outage withdraws nothing, so the list and filters stay.
    function fallback(state) {
      wipe();
      if (WITHDRAWN.includes(state)) revoke();
      can = state; loading();
      return runs.run((signal, still) => summary(signal, still, N.patient({ signal })));
    }
    async function summary(signal, still, ask) {
      const [title, text] = ACCESS[can] ?? ACCESS.unavailable, r = await ask(() => api.windows({ range: request.range, bucket_seconds: 3600, limit: 1 }, signal));
      if (!still()) return;
      if (LOST.includes(r.kind)) return failed(r.kind);
      if (!r.ok || !r.data.totals.windows) return message(title, text, el('p', 'fw-muted', 'Summary counts are unknown for this range.'));
      const c = r.data.totals.counts;
      message(title, text, facts([['Records in this range', F.count(BigInt(c.records))], ['With a VLAN field', F.count(BigInt(c.vlan))], ['With an interface field', F.count(BigInt(c.interfaces))]]),
        r.data.coverage.state === 'complete' ? null : el('p', 'fw-muted', 'Some of this time is not covered, so these counts are partial.'));
    }

    // --- Drawing ---
    const label = key => {
      if (N.isNetwork(key)) return config.networks[+key.slice(1)].label;
      if (!key.includes(':')) return NOTE[key];
      const [source, n] = key.split(':');
      return (by === 'vlan' ? 'VLAN ' : 'Interface ') + n + (by === 'vlan' && n === '0' ? ' (no VLAN named)' : '') + (data.many ? ' · source ' + source.slice(-4) : '');
    };
    function pick(name, text, options, now, change) {
      const s = el('select', 'fw-input'), l = el('label', 'fw-field', text, s); s.id = l.htmlFor = 'nw-' + name;
      for (const [v, t] of options) s.append(new Option(t, v));
      s.value = now; s.onchange = () => { change(s.value); draw(); document.getElementById(s.id).focus(); };
      return l;
    }
    function coverage({ state, reasons, gaps, gaps_truncated: cut }) {
      if (state !== 'partial') return null;
      const list = gaps.slice(0, GAPS).map(g => el('li', '', clock(g.start_utc) + ' – ' + clock(g.end_utc) + ' · ' + (GAP[g.reason] ?? 'unknown')));
      return notice('warn', el('strong', '', 'Coverage is partial. '), reasons.map(r => COVER[r]).filter(Boolean).join(' ') + ' Totals count stored records only.',
        list.length ? el('details', 'nw-gaps', el('summary', '', 'Times without data, UTC'), el('ul', '', ...list), gaps.length > GAPS || cut ? el('p', '', 'There are more. Choose a shorter range to see them.') : null) : null);
    }
    function notes(full, left) {
      const { filter = {}, source } = handoff.get(), names = Object.keys(request.filter ?? filter).map(k => FlowFilters.fields[k] ?? k);
      return [coverage(data.coverage),
        left.records ? notice('warn', el('strong', '', 'Newest ' + F.count(full.totals.records) + ' of ' + records(full.totals.records + left.records) + '. '),
          'Not loaded: ' + records(left.records) + (left.bytes.value === null ? '' : ' with ' + F.bytes(left.bytes.value)) + '. Everything below describes the loaded records only. Choose a shorter range to include all.') : null,
        names.length ? notice('', 'Only records that match the filter from the flow list are counted: ' + names.join(', ') + '. ', button('Remove the filter', unfilter)) : null,
        source ? notice('', 'All sources are counted. This page cannot limit them to one.') : null,
        handoff.get().lost ? notice('', 'The previous filter was cleared. Filters are kept only in memory.') : null,
        data.freshness.state === 'stale' ? notice('warn', 'Summary data stopped arriving. This is not live.') : null,
        by === 'network' && config.notices.some(n => n.code === 'claimed_twice') ? notice('warn', 'One prefix is listed for two networks. Its records are shown as conflicting.') : null].filter(Boolean);
    }
    function draw() {
      const full = N.aggregate(data.rows, by, config), agg = N.fold(full, SHOWN, measure), left = N.remainder(data.totals, full.totals);
      if (!left) return failed('broken'); // the answers contradict each other
      const again = button('Refresh', load), when = el('p', 'fw-muted nw-when', 'Loaded for ' + clock(request.range.from_utc) + ' – ' + clock(request.range.to_utc) + ' UTC. It does not update by itself.');
      if (data.coverage.state === 'none') return message('Traffic is unknown for this range', 'Nothing is stored for this time. That is not the same as no traffic.', again);
      const said = notes(full, left);
      if (!full.totals.records) { body.replaceChildren(...said, el('section', 'fw-card fw-empty', el('h2', '', 'No records observed'), el('p', '', 'Nothing matched in the stored time.'), again)); status.textContent = 'No records observed'; return; }
      const empty = by === 'network' && !config.networks.length; // without a list everything would be "outside", which says nothing
      const tools = el('div', 'nw-tools', pick('by', 'Group by', [['network', 'Network'], ['vlan', 'VLAN tag'], ['interface', 'Interface']], by, v => { by = v; }),
        pick('measure', 'Show', [['bytes', 'Bytes'], ['packets', 'Packets'], ['records', 'Records']], measure, v => { measure = v; }), empty ? null : listButton(), again);
      const part = left.records ? ' · partial' : '';
      body.replaceChildren(...said, tools, when, ...(empty ? [el('section', 'fw-card fw-empty', el('h2', '', 'No networks listed yet'),
        el('p', '', 'FlowWatch does not know your networks. List their prefixes to see traffic between them, or group by the VLAN tag or interface that the gateway reports.'), listButton())]
        : [...(by === 'network' ? [classes(full, left)] : []), el('div', 'nw-columns', matrix(agg, part), ranked(full, part)), pairs(full, part)]), limits(full));
      status.textContent = records(full.totals.records) + ' grouped';
    }

    function classes(agg, left) {
      const c = N.crossings(agg), line = (t, v) => [t, measure === 'records' ? v : v + ' · ' + records(t.records)];
      const rows = [['between', 'Between listed networks'], ['outside', 'To or from outside'], ['within', 'Within one network, seen at the gateway'], ['transit', 'Outside on both sides'], ['unattributed', 'Unknown or conflicting']]
        .map(([k, name]) => [name, line(c[k], show(c[k], measure))[1]]);
      if (left.records) rows.push(['Not loaded', line(left, value(N.measured(left, measure), measure))[1]]);
      return el('section', 'fw-card nw-classes', el('h2', '', 'What crossed a boundary'), facts(rows),
        el('p', 'fw-muted', 'Each record is counted in one line only. ' + (left.records ? 'Loaded' : 'All') + ' lines add up to ' + show(agg.totals, measure) + (measure === 'records' ? ' records.' : ' and ' + records(agg.totals.records) + '.')));
    }
    const rank = key => LAST.indexOf(key); // networks, VLANs and interfaces are -1 and come first
    function matrix(agg, part) {
      const keys = agg.ends.slice().sort((a, b) => rank(a.key) - rank(b.key) || N.order(measure)(a, b)).map(e => e.key);
      const cells = new Map(agg.cells.map(c => [c.from + '>' + c.to, c])), top = agg.cells.reduce((n, c) => { const v = N.measured(c.totals, measure) ?? 0n; return v > n ? v : n; }, 0n);
      const cell = (a, b) => {
        const c = cells.get(a + '>' + b);
        if (!c) return el('td', 'fw-num', el('span', 'fw-muted', a === b && N.isNetwork(a) ? 'Not visible' : 'None seen'));
        const v = N.measured(c.totals, measure), go = el('button', 'nw-cell', show(c.totals, measure));
        go.dataset.level = v === null || !top ? 0 : Number(v * 4n / top); // a tint beside the number, never alone
        go.setAttribute('aria-label', label(a) + ' to ' + label(b) + ': ' + show(c.totals, measure) + ' ' + measure + '. Details');
        if (a === 'other' || b === 'other') go.disabled = true; else go.onclick = () => detail(c, go);
        return el('td', 'fw-num', go);
      };
      const table = el('table', 'fw-table nw-matrix', el('caption', 'fw-sr', 'Traffic from each row to each column, in ' + measure),
        el('thead', '', el('tr', '', heading('From ↓  To →', 'col'), ...keys.map(k => heading(label(k), 'col')))),
        el('tbody', '', ...keys.map(a => el('tr', '', heading(label(a), 'row'), ...keys.map(b => cell(a, b))))));
      const wrap = el('div', 'fw-table-wrap', table); wrap.tabIndex = 0; wrap.setAttribute('role', 'region'); wrap.setAttribute('aria-label', 'Traffic matrix, scrolls sideways');
      return el('section', 'fw-card nw-grid', el('h2', '', 'From and to' + part), wrap, el('p', 'fw-muted', 'Rows send, columns receive. “None seen” means no stored record, not proof of no traffic.' +
        (agg.folded ? ' ' + agg.folded + ' smaller entries are combined; the list below has all of them.' : '')));
    }
    function ranked(agg, part) {
      const list = agg.ends.filter(e => rank(e.key) < 0).sort(N.order(measure)), top = list.slice(0, 10);
      return el('section', 'fw-card', el('h2', '', { network: 'Networks', vlan: 'VLAN tags', interface: 'Interfaces' }[by] + part),
        top.length ? el('ol', 'nw-rank', ...top.map(e => el('li', '', el('strong', '', label(e.key)), el('span', '', show(e.total, measure)),
          el('small', 'fw-muted', 'Sent ' + show(e.sent, measure) + ' · received ' + show(e.received, measure) + ' · within ' + show(e.within, measure))))) : el('p', '', by === 'network' ? 'No record matches a listed network.' : 'No record reports one.'),
        el('p', 'fw-muted', 'A record between two entries counts for both, so these add up to more than the total.' + (list.length > 10 ? ' Top 10 of ' + list.length + '.' : '')));
    }
    function pairs(agg, part) {
      const cell = (c, m) => { const n = el('td', 'fw-num', show(c.totals, m)); n.dataset.label = m; return n; };
      const row = c => { const go = el('button', 'nw-link', label(c.from) + ' → ' + label(c.to)); go.onclick = () => detail(c, go); return el('tr', '', heading(go, 'row'), cell(c, 'bytes'), cell(c, 'packets'), cell(c, 'records')); };
      return el('section', 'fw-card', el('h2', '', 'All directions' + part), el('div', 'fw-table-wrap', el('table', 'fw-table nw-pairs', el('caption', 'fw-sr', 'Every direction, one row each'),
        el('thead', '', el('tr', '', heading('Direction', 'col'), ...['Bytes', 'Packets', 'Records'].map(t => heading(t, 'col', 'fw-num')))), el('tbody', '', ...agg.cells.slice().sort(N.order(measure)).map(row)))));
    }
    function limits(agg) {
      const t = agg.totals, all = ' of ' + records(t.records), rest = t.records - t.ingress - t.egress;
      const why = Object.entries(agg.why).filter(([k]) => WHY[k]).map(([k, n]) => WHY[k] + ' (' + F.count(n) + (n === 1n ? ' side)' : ' sides)'));
      const lines = ['Traffic between devices in the same network usually stays on the switch and never reaches the gateway. An empty or small “within” value is a blind spot.',
        by === 'network' ? 'Networks come from the list on this page. They do not prove which VLAN or switch port a device used.' : 'Only values the gateway reported. Nothing is filled in from addresses. The numbers belong to one source.',
        by === 'network' && why.length ? 'Unknown or conflicting because of: ' + why.join(', ') + '.' : null,
        F.count(t.nat) + all + ' carry address translation fields. They are placed by the observed addresses. Others may be translated too.',
        F.count(t.sampled) + all + ' carry sampling information. Values are as observed and not scaled up.' + (t.sampled < t.records ? ' For the rest, sampling is unknown.' : ''),
        'Observation direction: ' + F.count(t.ingress) + ' ingress, ' + F.count(t.egress) + ' egress, ' + F.count(rest) + ' not known.' +
          (t.ingress && t.egress ? ' If the gateway meters the same packets on both sides, they are in here twice, and the records cannot show that.' : ''),
        'IP version: ' + F.count(t.v4) + ' IPv4, ' + F.count(t.v6) + ' IPv6, ' + F.count(t.records - t.v4 - t.v6) + ' not known.'];
      return el('section', 'fw-card nw-limits', el('h2', '', 'What this cannot show'), el('ul', '', ...lines.filter(Boolean).map(x => el('li', '', x))));
    }
    function detail(c, opener) {
      const t = c.totals, same = c.from === c.to, back = N.aggregate(data.rows, by, config).cells.find(x => x.from === c.to && x.to === c.from)?.totals;
      const p = by === 'network' ? N.pivot(c.from, c.to, config, can, request.filter) : { filter: null, why: 'by' }, title = el('h2', '', label(c.from) + ' → ' + label(c.to));
      const wider = p.filter ? [...p.wider, ...(data.complete ? [] : ['later'])] : [];
      const go = p.filter && button('Open in flow list', () => {
        dialog.close();
        if (investigate({ range: request.range, filter: p.filter, source: null, reason: reason(wider) }) === false) status.textContent = 'The flow list cannot open this range.';
      }, 'fw-button--primary');
      title.id = 'nw-title';
      dialog.replaceChildren(title, facts([['Bytes', exact(t, 'bytes')], ['Packets', exact(t, 'packets')], ['Records', F.count(t.records)],
        ...(same ? [] : [['Other direction', back ? show(back, 'bytes') + ' · ' + records(back.records) : 'None seen']]),
        ['With sampling information', F.count(t.sampled)], ['With translation fields', F.count(t.nat)], ['IPv4 / IPv6', F.count(t.v4) + ' / ' + F.count(t.v6)]]),
        el('p', 'fw-muted', p.filter ? reason(wider) || 'The list shows exactly these records.' : NOPE[p.why] ?? ''), el('div', 'fw-dialog__actions', button('Close', () => dialog.close()), go || null));
      FlowUI.openDialog(dialog, opener);
    }

    // The range alone stays, for the message or summary that may follow.
    function leave() { runs.stop(); checks.stop(); wipe(); can = null; shown = null; request = request && { range: request.range }; body.replaceChildren(); status.textContent = ''; }
    handoff.onClear(() => { leave(); typed = ''; config = read('').config; }); // the list goes with the session
    return { draw: follow, leave };
  }
  return { create };
})();
