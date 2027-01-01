// Alert inbox. Filters, selection and source stay in memory, never in the address or browser storage.
const AlertInbox = (() => {
  'use strict';
  const M = AlertModel, format = FlowUI.format, CLEAR = ['signed_out', 'denied'];
  const STATUS = { active: ['bad', 'error', 'Active'], acknowledged: ['warn', 'check', 'Acknowledged'], snoozed: ['', 'clock', 'Snoozed'], resolved: ['good', 'check', 'Resolved'] };
  const SEVERITY = { critical: ['bad', 'error', 'Critical'], warning: ['warn', 'alert', 'Warning'] };
  const RULE = { watching: ['good', 'check', 'Watching'], open: ['warn', 'alert', 'Alert open'], blocked: ['warn', 'alert', 'Cannot judge'], maintenance: ['', 'clock', 'Maintenance'], off: ['', 'close', 'Off'] };
  const FAIL = {
    signed_out: 'You are signed out. Sign in to see alerts.', denied: 'This account cannot do that.', changed: 'This alert changed before your action arrived, so nothing was applied. Check it again below.',
    maintenance: 'This source is in maintenance. Alerts cannot be acknowledged until it ends.', invalid: 'The service refused these settings. Nothing was changed.',
    throttled: 'Too many requests. Wait a moment, then try again.', off: 'Alerts are off in the service now. Nothing was changed.'
  };
  const fail = kind => FAIL[kind] ?? 'The alert service did not answer. Nothing is known to have changed.';
  const NONE = {
    signed_out: ['Signed out', FAIL.signed_out], denied: ['No access', 'This account cannot see alerts.'],
    off: ['Alerts are off', 'The service does not check any alert rules, so this is not a sign of health. Whoever runs the service can turn alerts on.'],
    failed: ['Cannot load alerts', 'Alerts are unavailable. This says nothing about your network.']
  };
  const STEP = { pending: 'Limit reached', active: 'Alert opened', acknowledged: 'Acknowledged', resolved: 'Recovered' };
  const CLOSED = { 'limits changed': 'Closed because the limits changed, not because it recovered', 'rule turned off': 'Closed because the rule was turned off, not because it recovered' };
  const step = t => CLOSED[t.reason] ?? STEP[t.to];
  const DURATIONS = [[30, '30 minutes'], [60, '1 hour'], [240, '4 hours'], [1440, '24 hours']];
  const GRID = { decode: [.05, .1, .2, .5], stall: [180, 300, 600, 1800], volume: [2, 3, 5, 10] }, HOLD = [0, 300, 600, 1800];

  // The configured limit may not be one of the usual choices.
  const offer = (usual, now) => [...new Set([...usual, now])].sort((a, b) => a - b);

  function el(tag, props = {}, ...kids) {
    const n = document.createElement(tag);
    for (const [k, v] of Object.entries(props)) if (v === true) n.setAttribute(k, ''); else if (k in n && k !== 'list') n[k] = v; else if (v !== null && v !== false) n.setAttribute(k, v);
    n.append(...kids.flat().filter(x => x !== null && x !== false));
    return n;
  }
  const badge = ([tone, icon, text]) => el('span', { className: 'fw-badge' + (tone && ' fw-' + tone) }, FlowUI.icon(icon), text);
  const button = (text, className, onclick, more) => el('button', { type: 'button', className: 'fw-button ' + className, onclick, ...more }, text);
  const metrics = rows => el('dl', { className: 'fw-metrics' }, rows.filter(Boolean).map(([a, b]) => el('div', {}, el('dt', {}, a), el('dd', {}, b))));
  const iso = t => new Date(t).toISOString();

  /* api: alerts, act, maintain, preview, change. Each resolves to {ok, data} or {ok: false, kind}.
     clock: server time in ms. pivot(view, context) opens another page and may read context.source_id from memory.
     handoff: the shell's shared private state. Losing access here clears it, and clearing it empties this page. links: {signin} */
  function create(root, { api, clock, pivot, handoff, links = {} }) {
    let data = null, error = null, view = null, end = 0, selected = null, filters = { ...M.defaults }, turn = 0, job = null, drawn = '', face = '', checking = Promise.resolve();
    let here = false, visit = 0, access = new AbortController(); // a visit ends when the page is left, access when the session does
    const say = el('div', { className: 'fw-sr', role: 'status' });
    const notice = el('div'), body = el('div', { className: 'fw-stack' }), modal = el('dialog', { className: 'fw-dialog', id: 'al-dialog', 'aria-labelledby': 'al-dialog-title' });
    root.replaceChildren(say, notice, body, modal);
    const names = () => [...new Set(data.rules.map(r => r.source_id))].sort();
    const source = id => 'Source ' + id.slice(-4); // opaque alias, never an address
    const time = utc => utc === null ? '–' : FlowView.formatter(view.zone, { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' }).format(M.ms(utc));
    const judge = (r, now) => M.rule(r, now, M.suspended(data) !== null);
    const range = () => ({ from: (end - view.minutes) * M.MINUTE, to: view.end === null ? Infinity : end * M.MINUTE });

    function tell(text, tone = 'bad') {
      notice.replaceChildren(text ? el('div', { className: 'fw-notice fw-' + tone }, FlowUI.icon(tone === 'bad' ? 'error' : 'check'), el('div', { className: 'fw-notice__body' }, text)) : '');
      say.textContent = text;
    }
    function empty() { visit++; turn++; job?.abort(); data = null; error = null; face = ''; tell(''); if (modal.open) modal.close(); modal.replaceChildren(); body.replaceChildren(); }
    function forget(kind) { access.abort(); access = new AbortController(); empty(); selected = null; filters = { ...M.defaults }; error = here ? kind : null; draw(); }
    handoff?.onClear(() => forget('signed_out'));
    function lose(kind) { handoff?.clear(); forget(kind); }

    // For everything but the list. Null when the answer no longer counts: the page was left, or access ended first. A sign-out counts until then, whoever notices it.
    async function ask(call) {
      const asked = visit, mine = access, r = await call(mine.signal);
      if (mine !== access) return null;
      if (r.kind === 'signed_out') { lose(r.kind); return null; }
      return asked === visit ? r : null;
    }
    // Shows the newest state first, then what became of the action.
    async function report(text, tone) {
      const asked = visit;
      await load();
      if (asked !== visit) return false;
      tell(text, tone); return true;
    }

    async function load() {
      const mine = ++turn;
      job?.abort(); job = new AbortController();
      const r = await api.alerts(job.signal);
      if (mine !== turn) return;
      if (CLEAR.includes(r.kind)) return lose(r.kind);
      if (r.kind === 'off') return data ? forget(r.kind) : (error = r.kind, draw());
      if (r.ok) { data = { ...r.data, incidents: M.dedupe(r.data.incidents) }; error = null; } else error = r.kind;
      draw();
    }

    function focusKey() { const a = document.activeElement; return root.contains(a) && !modal.contains(a) ? a.dataset.key : null; }
    function draw() {
      if (!here) return;
      const now = data ? '' : 'no data, ' + error;
      if (now && now === face) return; // the same words again would only interrupt a screen reader
      face = now;
      const key = focusKey();
      body.replaceChildren(...page());
      if (key) {
        const again = [...body.querySelectorAll('[data-key]')].find(n => n.dataset.key === key) ?? body.querySelector('[data-key=heading], [data-key=list]');
        if (again && again !== document.activeElement) again.focus({ preventScroll: true });
      }
      drawn = phases();
    }

    function page() {
      if (!data) {
        if (!error) return [el('div', { className: 'fw-card fw-loading', role: 'status' }, 'Loading alerts')];
        const [title, text] = NONE[error] ?? NONE.failed;
        return [el('div', { className: 'fw-card fw-empty', role: 'alert' }, el('h2', {}, title), el('p', {}, text),
          error === 'signed_out' ? links.signin && el('a', { className: 'fw-button fw-button--primary', href: links.signin }, 'Sign in')
            : error === 'denied' ? null : button('Try again', 'fw-button--primary', e => { FlowUI.setBusy(e.currentTarget, true); face = ''; load(); }, { 'data-key': 'retry' }))];
      }
      const now = clock(), { rows, outside } = M.select(data.incidents, filters, range(), now), x = data.incidents.find(i => i.id === selected);
      const out = [];
      const warn = text => out.push(el('div', { className: 'fw-notice fw-warn' }, FlowUI.icon('alert'), el('div', { className: 'fw-notice__body' }, text)));
      if (error) warn('Could not refresh. This list is from ' + time(data.now_utc) + ' and may be out of date.');
      const halted = M.suspended(data);
      if (halted) warn('Rules are not being checked' + (data.evaluated_through_utc ? ' since ' + time(data.evaluated_through_utc) : '') + ', so new problems are not shown. ' + halted);
      else if (M.stale(data, now)) warn(data.evaluated_through_utc ? 'Rules were last checked at ' + time(data.evaluated_through_utc) + '. Newer problems are not shown.' : 'Rules have not run yet. Problems are not shown.');
      const left = el('div', { className: 'fw-stack al-left' }, el('section', { className: 'fw-card', 'aria-labelledby': 'al-title' },
        el('div', { className: 'fw-row fw-row--between' }, el('h2', { id: 'al-title', tabIndex: -1, 'data-key': 'list' }, rows.length === 1 ? '1 alert' : rows.length + ' alerts'),
          button('Refresh', 'fw-button--quiet', () => load(), { 'data-key': 'refresh' })), filterBar(), outside ? el('p', { className: 'fw-muted' }, outside + (outside === 1 ? ' open alert is' : ' open alerts are') + ' outside this time range.') : null,
        rows.length ? list(rows, now) : none(now)), rules(now));
      const cols = el('div', { className: 'al-cols' }, left);
      if (x) { cols.dataset.open = ''; cols.append(detail(x, now)); }
      out.push(cols);
      return out;
    }

    function choice(key, label, options) {
      const s = el('select', { className: 'fw-input', id: 'al-' + key, 'data-key': key, onchange: () => { filters[key] = s.value; draw(); say.textContent = body.querySelector('#al-title').textContent; } }, options.map(([v, t]) => new Option(t, v)));
      s.value = filters[key];
      return el('div', { className: 'fw-field' }, el('label', { htmlFor: s.id }, label), s);
    }
    const filterBar = () => el('div', { className: 'al-filters' },
      choice('show', 'State', [['open', 'Open'], ['active', 'Active'], ['acknowledged', 'Acknowledged'], ['snoozed', 'Snoozed'], ['resolved', 'Resolved'], ['all', 'All']]),
      choice('severity', 'Severity', [['all', 'All'], ['critical', 'Critical'], ['warning', 'Warning']]),
      choice('source', 'Source', [['all', 'All'], ...names().map(id => [id, source(id)])]));

    function list(rows, now) {
      const items = rows.map(x => el('li', {}, el('button', { type: 'button', className: 'al-row', 'data-key': x.id, 'aria-current': x.id === selected ? 'true' : null, onclick: () => open(x.id) },
        el('span', { className: 'fw-row' }, badge(SEVERITY[x.severity]), badge(STATUS[M.status(x, now)])), el('strong', {}, M.KIND[x.kind]),
        el('span', { className: 'fw-muted' }, source(x.source_id) + ' · since ' + time(x.started_utc) + (x.resolved_utc ? ' · ended ' + time(x.resolved_utc) : '')))));
      return el('ul', { className: 'al-list', 'aria-describedby': 'al-keys', onkeydown: e => {
        const step = { ArrowDown: 1, ArrowUp: -1 }[e.key], all = [...e.currentTarget.querySelectorAll('button')], next = all[all.indexOf(document.activeElement) + step];
        if (step) { e.preventDefault(); next?.focus(); }
      } }, items);
    }

    // No alerts is only good news when something was able to look.
    function none(now) {
      const states = data.rules.map(r => judge(r, now).state), watching = states.filter(s => s === 'watching' || s === 'open').length;
      const filtered = data.incidents.length && (filters.show !== 'open' || filters.severity !== 'all' || filters.source !== 'all');
      const [title, text] = filtered ? ['No alerts match', 'Change the filters or the time range.']
        : !states.some(s => s !== 'off') ? ['No rules are on', 'Nothing is being checked, so this is not a sign of health.']
          : M.suspended(data) ? ['Rules are not being checked', 'This is not a sign of health.']
          : watching === 0 ? ['Nothing can be judged', 'Every rule is waiting for usable data. See the reasons below.']
            : M.stale(data, now) ? ['No alerts as of the last check', 'Newer problems would not appear here.']
              : ['No open alerts', watching + ' of ' + states.length + ' rules can judge right now.'];
      return el('div', { className: 'fw-empty' }, el('h3', {}, title), el('p', {}, text), filtered ? button('Clear filters', '', () => { filters = { ...M.defaults }; draw(); body.querySelector('#al-title').focus(); }, { 'data-key': 'clear' }) : null);
    }

    function rules(now) {
      return el('section', { className: 'fw-card', 'aria-labelledby': 'al-rules' }, el('div', { className: 'fw-row fw-row--between' }, el('h2', { id: 'al-rules' }, 'Rules'),
        data.can.rules ? button('Maintenance', 'fw-button--quiet', e => maintenance(e.currentTarget), { 'data-key': 'maintenance' }) : null),
      el('ul', { className: 'al-rules' }, data.rules.map(r => {
        const s = judge(r, now);
        return el('li', {}, el('div', {}, el('h3', {}, M.KIND[r.kind] + ' · ' + source(r.source_id)), el('p', { className: 'fw-muted' }, s.text + (s.state === 'maintenance' ? ' until ' + time(r.quiet_until_utc) : '') + '. ' + M.limit(r.kind, r.limits, format) + '.')),
          badge(RULE[s.state]), data.can.rules ? button('Try limits', 'fw-button--quiet', e => preview(r, e.currentTarget), { 'data-key': 'rule-' + r.id, 'aria-label': 'Try limits for ' + M.KIND[r.kind] + ', ' + source(r.source_id) }) : null);
      })));
    }

    function open(id) { selected = id; tell(''); draw(); const h = body.querySelector('[data-key=heading]'); h.focus(); }
    function close() { const id = selected; selected = null; draw(); ([...body.querySelectorAll('.al-row')].find(n => n.dataset.key === id) ?? body.querySelector('#al-title')).focus(); }

    function detail(x, now) {
      const state = M.status(x, now), e = M.opening(x), w = e?.window, target = M.pivot(x, now), quiet = data.rules.some(r => r.source_id === x.source_id && M.ms(r.quiet_until_utc) > now);
      const link = target && el('a', { className: 'fw-button', 'data-key': 'pivot', href: FlowView.link({ zone: view.zone, ...target }), onclick: ev => {
        if (ev.ctrlKey || ev.metaKey || ev.shiftKey || ev.altKey || ev.button) return;
        ev.preventDefault(); pivot({ zone: view.zone, ...target }, { source_id: x.source_id });
      } }, x.kind === 'volume' ? 'Open traffic for this period' : 'Open collection for this period', FlowUI.icon('arrow'));
      const act = (action, text, tone = '') => button(text, tone, ev => send(ev.currentTarget, x, action), { 'data-key': action });
      const pick = el('select', { className: 'fw-input', id: 'al-snooze', 'data-key': 'snooze-time' }, DURATIONS.map(([m, t]) => new Option(t, m)));
      const controls = M.locked(data) ? el('p', { className: 'fw-muted' }, 'Alerts cannot be changed until rules are checked again.') : !data.can.triage ? el('p', { className: 'fw-muted' }, 'Only an administrator can acknowledge or snooze alerts.')
        : x.phase === 'resolved' ? null : el('div', { className: 'fw-stack' },
          x.phase !== 'active' ? null : quiet ? el('p', { className: 'fw-muted' }, FAIL.maintenance) : act('acknowledge', 'Acknowledge', 'fw-button--primary'),
          state === 'snoozed' ? act('unsnooze', 'End snooze') : el('div', { className: 'fw-field' }, el('label', { htmlFor: 'al-snooze' }, 'Snooze for'), el('div', { className: 'fw-row' }, el('div', {}, pick), act('snooze', 'Snooze'))),
          el('p', { className: 'fw-muted' }, 'Acknowledging or snoozing does not fix or close an alert. It closes when new data shows recovery.'));
      return el('section', { className: 'fw-card al-detail', 'aria-labelledby': 'al-heading', onkeydown: ev => { if (ev.key === 'Escape' && !ev.target.closest('select')) { ev.preventDefault(); close(); } } },
        button('Back to alerts', 'fw-button--quiet al-back', close, { 'data-key': 'back' }),
        el('div', { className: 'fw-row fw-row--between' }, el('h2', { id: 'al-heading', tabIndex: -1, 'data-key': 'heading' }, M.KIND[x.kind]), el('span', { className: 'fw-row' }, badge(SEVERITY[x.severity]), badge(STATUS[state]))),
        metrics([['Source', source(x.source_id)], ['Began', time(x.started_utc)], ['Alert opened', time(x.opened_utc)], x.resolved_utc && ['Closed', time(x.resolved_utc)], state === 'snoozed' && ['Snoozed until', time(x.snoozed_until_utc)]]),
        el('h3', {}, 'Evidence when it opened'), metrics([e && ['Measured', M.value(x.kind, e.value, format)], ['Limit', M.limit(x.kind, x.limits, format)], ['Recovers at', M.value(x.kind, x.limits.clear, format) + (x.kind === 'stall' ? ' (a new window arrives)' : ' or less')],
          e?.baseline && ['Usual rate', format.rate(e.baseline) + ' (median of ' + e.samples + ')'],
          w && ['Window', time(w.start_utc) + ' – ' + time(w.end_utc)], w && ['Accepted datagrams', format.count(BigInt(w.datagrams) - BigInt(w.rejected))], w && ['Invalid', format.count(BigInt(w.invalid))], w && ['Missing template', format.count(BigInt(w.missing_template))]]),
        !e ? el('p', { className: 'fw-muted' }, 'The measurements have expired.') : w ? null : el('p', { className: 'fw-muted' }, 'No window arrived, so there are no counts. This does not show whether the gateway or the path failed.'),
        link ?? el('p', { className: 'fw-muted' }, 'The data for this period has expired.'), controls,
        el('h3', {}, 'Timeline'), el('ol', { className: 'al-time' }, x.timeline.map(t => el('li', {}, el('strong', {}, step(t)), el('div', { className: 'fw-muted' }, time(t.at_utc))))));
    }

    // Every change names the revision on screen, so an action never lands on something newer.
    async function send(b, x, action) {
      FlowUI.setBusy(b, true);
      const request = { id: x.id, revision: x.revision, action };
      if (action === 'snooze') request.until_utc = iso(clock() + body.querySelector('#al-snooze').value * M.MINUTE);
      const r = await ask(signal => api.act(request, signal));
      if (!r) return;
      const told = await report(r.ok ? { acknowledge: 'Acknowledged. The alert stays open until it recovers.', snooze: 'Snoozed.', unsnooze: 'Snooze ended.' }[action] : fail(r.kind), r.ok ? 'good' : 'bad');
      if (told && r.ok && data) body.querySelector('[data-key=heading]')?.focus();
    }

    function dialog(title, opener, ...kids) {
      kids = kids.filter(Boolean);
      modal.replaceChildren(el('div', { className: 'fw-row fw-row--between' }, el('h2', { id: 'al-dialog-title' }, title), button(FlowUI.icon('close'), 'fw-button--icon', () => modal.close(), { 'aria-label': 'Close' })), ...kids);
      const key = opener.dataset.key;
      FlowUI.openDialog(modal, opener);
      // A refresh replaces the opener while the dialog is open.
      modal.addEventListener('close', () => { if (!opener.isConnected) [...body.querySelectorAll('[data-key]')].find(n => n.dataset.key === key)?.focus(); }, { once: true });
    }
    const up = control => modal.open && control.isConnected; // the dialog that asked is still the one on screen
    const field = (label, control) => el('div', { className: 'fw-field' }, el('label', { htmlFor: control.id }, label), control);

    function maintenance(opener) {
      const revision = () => data.rules.find(r => r.source_id === which.value && r.phase !== 'disabled')?.maintenance_revision ?? 0;
      const which = el('select', { className: 'fw-input', id: 'al-which' }, names().map(id => new Option(source(id), id))), long = el('select', { className: 'fw-input', id: 'al-long' }), message = el('p', { role: 'status' });
      let seen = 0;
      const fill = () => {
        seen = revision();
        const on = data.rules.some(r => r.source_id === which.value && M.ms(r.quiet_until_utc) > clock());
        long.replaceChildren(...(on ? [new Option('End maintenance now', '0')] : []), ...DURATIONS.map(([m, t]) => new Option(t, m)));
      };
      which.onchange = fill; fill();
      const go = button('Apply', 'fw-button--primary', async () => {
        FlowUI.setBusy(go, true);
        const request = { source_id: which.value, revision: seen, until_utc: +long.value ? iso(clock() + long.value * M.MINUTE) : null };
        const r = await ask(signal => api.maintain(request, signal));
        if (!r) return;
        FlowUI.setBusy(go, false);
        if (!r.ok && !CLEAR.includes(r.kind) && r.kind !== 'changed' && up(go)) { message.textContent = fail(r.kind); return; }
        if (up(go)) modal.close();
        await report(r.ok ? 'Maintenance updated.' : r.kind === 'changed' ? 'Maintenance changed before your action arrived, so nothing was applied.' : fail(r.kind), r.ok ? 'good' : 'bad');
      });
      dialog('Maintenance', opener, field('Source', which), field('For', long), el('p', { className: 'fw-muted' }, 'Rules for this source pause and volume history restarts. Alerts that are already open stay open and cannot be acknowledged until maintenance ends.'), message, el('div', { className: 'fw-dialog__actions' }, go));
    }

    function preview(r, opener) {
      const limit = el('select', { className: 'fw-input', id: 'al-limit' }, offer(GRID[r.kind], r.limits.threshold).map(v => new Option(M.value(r.kind, v, format), v))), hold = el('select', { className: 'fw-input', id: 'al-hold' }, offer(HOLD, r.limits.hold_seconds).map(v => new Option(v ? format.duration(v) : 'At once', v)));
      const open = data.incidents.some(x => x.rule_id === r.id && x.phase !== 'resolved');
      const result = el('div', { className: 'fw-stack', role: 'status' }), message = el('p', { role: 'status' });
      let asked = 0, ready = null;
      limit.value = r.limits.threshold; hold.value = r.limits.hold_seconds;
      const body_ = () => ({ rule_id: r.id, threshold: +limit.value, hold_seconds: +hold.value });
      const same = () => r.reason !== 'limits need confirmation' && +limit.value === r.limits.threshold && +hold.value === r.limits.hold_seconds;
      const apply = button('Use these limits', 'fw-button--primary', async () => {
        if (!ready) return;
        FlowUI.setBusy(apply, true);
        const request = { ...body_(), revision: r.revision }, a = await ask(signal => api.change(request, signal));
        if (!a) return;
        FlowUI.setBusy(apply, false);
        if (up(apply)) modal.close();
        await report(a.ok ? 'Limits changed. The rule starts again with no history.' : a.kind === 'changed' ? 'This rule changed before your action arrived, so nothing was applied.' : fail(a.kind), a.ok ? 'good' : 'bad');
      });
      async function run() {
        const mine = ++asked;
        ready = null; apply.disabled = true;
        result.replaceChildren(el('p', { className: 'fw-loading' }, 'Checking past data'));
        const request = body_();
        // The service checks one preview at a time and refuses a second. The newest choice waits for its turn, the ones between are skipped.
        const a = await (checking = checking.then(() => mine === asked && up(apply) ? ask(signal => api.preview(request, signal)) : null));
        if (!a || mine !== asked || !up(apply)) return;
        if (!a.ok) {
          result.replaceChildren(el('p', {}, 'Preview failed. ' + fail(a.kind)));
          if (CLEAR.includes(a.kind)) { modal.close(); await report(fail(a.kind)); }
          return;
        }
        const p = a.data, n = p.opened;
        ready = p; apply.disabled = same();
        result.replaceChildren(...(p.status === 'ok' ? [
          el('p', {}, el('strong', {}, n ? 'Would have opened ' + (n === 1 ? '1 alert' : n + ' alerts') : 'Would not have opened an alert'), ' between ' + time(p.range.from_utc) + ' and ' + time(p.range.to_utc) + '.'),
          n > 5 ? el('p', { className: 'fw-muted' }, 'The latest 5:') : null, n ? el('ul', {}, p.spans.slice(-5).map(s => el('li', {}, time(s.from_utc) + ' – ' + (s.to_utc ? time(s.to_utc) : 'still open')))) : null,
          p.missing_seconds ? el('p', { className: 'fw-muted' }, format.duration(p.missing_seconds) + ' of this period has no data' + (r.kind === 'stall' ? '.' : ' and was not judged.')) : null].filter(Boolean)
          : [el('p', {}, el('strong', {}, p.status === 'insufficient' ? 'Not enough past data to preview' : 'Cannot preview')), el('p', { className: 'fw-muted' }, M.REASONS[p.reason] + '. This does not mean that the limit is safe.')]));
      }
      limit.onchange = hold.onchange = run;
      dialog('Try limits', opener, el('p', { className: 'fw-muted' }, M.KIND[r.kind] + ' · ' + source(r.source_id)), field('Limit', limit), field('Must last', hold), result, el('p', { className: 'fw-muted' }, 'Past data is no promise about the future. Trying limits changes nothing.'), open ? el('p', { className: 'fw-muted' }, 'Using new limits closes the open alert of this rule and starts its history again.') : null, message, el('div', { className: 'fw-dialog__actions' }, apply));
      run();
    }

    const phases = () => data ? data.evaluation.reason + data.incidents.map(x => M.status(x, clock())).join() + M.stale(data, clock()) + data.rules.map(r => judge(r, clock()).state).join() : '';
    return {
      refresh: load,
      draw(next, shownEnd) { here = true; view = next; end = shownEnd; draw(); },
      tick() { if (data && phases() !== drawn) { draw(); say.textContent = 'Alerts updated.'; } }, // an expired snooze returns by itself
      // Filters and the selected alert stay for Back. What the service said does not: coming back asks again.
      leave() { if (here) { here = false; empty(); } }
    };
  }
  return { create };
})();
