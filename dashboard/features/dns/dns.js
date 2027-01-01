// DNS lookups near one flow or address, from made-up data only. A lookup is never shown as a connection.
const FlowDNS = (() => {
  'use strict';
  const LINK = {
    consistent: ['One name fits', 'A lookup of this name returned the address shortly before the flow started. Other names can use the same address, so this is not proof.'],
    ambiguous: ['Several names fit', 'Lookups of more than one name returned this address. The flow could belong to any of them, or to none.'],
    incomplete: ['Not enough history', 'Some lookups or answers are missing, so no name can be given.'],
    no_answers: ['No answers recorded', 'The DNS history holds decisions, not the addresses that were returned. These lookups cannot be tied to this flow.'],
    unmatched: ['No name fits', 'None of the recorded answers held this address when the flow started.'],
    blocked_only: ['Only blocked lookups', 'Every lookup here was blocked, so none of them explains the flow.'],
    client_unknown: ['May be several devices', 'This address is not confirmed as one device. Lookups from other devices cannot be told apart.'],
    reassigned: ['Address changed device', 'Another device held this address during this time, so these lookups may not be from the same one.'],
    none: ['No lookups seen', 'The device may have used a stored answer, another resolver, encrypted DNS or another address. Some record types are not logged.'],
    time_unknown: ['Start time not reported', 'Without the flow’s own start time, lookups cannot be compared with it.']
  };
  const STATE = {
    disabled: ['DNS history is switched off', 'No DNS lookups were requested.'], forbidden: ['DNS history is not available to you', 'Only administrators can open it.'],
    no_source: ['DNS history is unavailable', 'No supported read-only source is connected.'],
    signed_out: ['Sign in to see DNS history', ''], unavailable: ['DNS history could not be loaded', 'This says nothing about whether there were lookups.']
  };
  const SETTLED = ['disabled', 'forbidden', 'signed_out', 'no_source']; // trying again would change nothing
  const DECISION = { allowed: 'Allowed', blocked: 'Blocked', whitelisted: 'Allowed by whitelist' };
  const REASON = { not_listed: 'On no list', blocklist_match: 'On a block list', whitelist_match: 'On a whitelist', endpoint_whitelisted: 'Device is whitelisted', scope_whitelisted: 'Network is whitelisted',
    global_paused: 'Blocking was paused', no_active_lists: 'No list was active', no_scope_default_deny: 'No policy covers this device', no_question: 'No name in the request' };
  const ANSWER = { not_recorded: 'Not recorded', none: 'No address', other: 'Other address', holds_address: 'This address', expired: 'This address, expired' };
  const el = (tag, cls, text) => { const n = document.createElement(tag); if (cls) n.className = cls; if (text != null) n.textContent = text; return n; };
  const words = (map, key) => Object.hasOwn(map, key) ? map[key] : 'Other';

  // read(request, signal) resolves to the service's answer, or {state: 'forbidden' | 'signed_out' | 'unavailable'}.
  function create(host, { read }) {
    let job = null, last = null, serial = 0;
    function leave() { serial++; job?.abort(); job = null; last = null; host.replaceChildren(); host.removeAttribute('aria-busy'); }
    function notice([title, text], retry) {
      const box = el('div', 'fw-notice'), body = el('div', 'fw-notice__body');
      body.append(el('strong', '', title)); if (text) body.append(el('div', '', text)); box.append(body);
      if (retry) { const b = el('button', 'fw-button', 'Try again'); b.type = 'button'; b.onclick = () => show(last, true); box.append(b); }
      return box;
    }
    async function show(request, again) {
      leave(); last = request; job = new AbortController(); const mine = serial;
      const heading = el('h2', '', 'DNS lookups'); heading.tabIndex = -1;
      const news = el('div', 'fw-stack'); news.setAttribute('role', 'status'); news.append(el('p', 'fw-muted', 'Loading DNS lookups'));
      host.append(heading, news); host.setAttribute('aria-busy', 'true'); if (again) heading.focus();
      let data; try { data = await read(request, job.signal); } catch { data = { state: 'unavailable' }; }
      if (mine !== serial) return; // left, signed out or asked for something else
      host.removeAttribute('aria-busy');
      if (data?.state !== 'ready') return news.replaceChildren(notice(STATE[data?.state] ?? STATE.unavailable, !SETTLED.includes(data?.state)));
      const parts = [], at = t => t.slice(0, 19).replace('T', ' ');
      if (data.from_utc && data.to_utc) parts.push(el('p', 'fw-muted', `${at(data.from_utc)} to ${at(data.to_utc)} UTC`));
      if (data.link) {
        const box = notice(LINK[data.link] ?? LINK.incomplete);
        if (data.names?.length) { const list = el('ul', 'dns-name'); for (const n of data.names) list.append(el('li', '', n)); box.firstChild.append(list); }
        parts.push(box);
      } else {
        if (data.client === 'changed') parts.push(notice(LINK.reassigned));
        if (!data.events.length) parts.push(notice(data.gap ? LINK.incomplete : LINK.none));
        else if (data.events.every(e => e.answer === 'not_recorded')) parts.push(notice(['No answers recorded', 'The DNS history holds decisions, not the addresses that were returned.']));
      }
      if (data.client === 'unknown' && data.link !== 'client_unknown') parts.push(el('p', 'fw-muted', 'This address is not confirmed as one device, so lookups from several may be mixed.'));
      if (data.truncated) parts.push(el('p', 'dns-cut', `Cut off: only the newest ${data.events.length} lookups are listed.`));
      if (data.gap) parts.push(el('p', 'dns-cut', 'Gap: the history does not reach back to the start of this time. Older lookups are gone.'));
      news.replaceChildren(...parts);
      if (data.events.length) host.append(...table(data.events));
    }
    function table(events) {
      const bar = el('div', 'fw-row dns-filters'), count = el('p', 'fw-muted'), wrap = el('div', 'fw-table-wrap'), t = el('table', 'fw-table dns-table'), body = el('tbody');
      count.setAttribute('role', 'status');
      const field = (label, control) => { const f = el('label', 'fw-field'); control.classList.add('fw-input'); f.append(el('span', '', label), control); bar.append(f); return control; };
      const choose = (label, options) => { const s = el('select'); for (const [v, text] of [['', 'All'], ...options]) { const o = el('option', '', text); o.value = v; s.append(o); } return field(label, s); };
      const name = el('input'); name.type = 'search'; name.autocomplete = 'off'; name.spellcheck = false; name.maxLength = 253; field('Name contains', name);
      const decision = choose('Decision', Object.entries(DECISION)), type = choose('Type', [...new Set(events.map(e => e.type))].sort().map(x => ['=' + x, x || 'Not reported']));
      const caption = el('caption', 'fw-sr', 'DNS lookups, oldest first'), head = el('tr'), zone = 'Time (UTC)';
      for (const h of [zone, 'Name', 'Type', 'Policy decision', 'Answer', 'DNS server']) { const th = el('th', '', h); th.scope = 'col'; th.setAttribute('role', 'columnheader'); head.append(th); }
      const thead = el('thead'); thead.append(head); t.append(caption, thead, body); t.setAttribute('role', 'table'); head.setAttribute('role', 'row'); for (const g of [thead, body]) g.setAttribute('role', 'rowgroup'); // kept when a phone shows rows as blocks
      wrap.append(t);
      function draw() {
        const shown = events.filter(e => e.name.includes(name.value.trim().toLowerCase()) && (!decision.value || e.decision === decision.value) && (!type.value || '=' + e.type === type.value));
        body.replaceChildren(...shown.map(e => {
          const row = el('tr'), th = el('th', 'dns-name', e.name || 'Not reported'); th.scope = 'row'; row.setAttribute('role', 'row'); th.setAttribute('role', 'rowheader');
          const cell = (label, text) => { const c = el('td', '', text); c.dataset.label = label; c.setAttribute('role', 'cell'); return c; };
          const time = new Date(e.time_utc).toISOString(), verdict = cell('Policy decision', words(DECISION, e.decision) + ' · ' + words(REASON, e.reason));
          row.append(cell(zone, time.slice(11, 19)), th, cell('Type', e.type || 'Not reported'), verdict, cell('Answer', words(ANSWER, e.answer)), cell('DNS server', e.server || 'Not reported'));
          row.firstChild.title = time; return row;
        }));
        const text = `${shown.length} of ${events.length} lookups`; if (count.textContent !== text) count.textContent = text;
      }
      for (const c of [name, decision, type]) c.addEventListener('input', draw);
      draw();
      return [bar, count, wrap, el('p', 'fw-muted', 'A policy decision shows what was asked, not that the device connected. Some record types are never logged.')];
    }
    addEventListener('pagehide', leave);
    return { show, leave };
  }
  return { create };
})();
