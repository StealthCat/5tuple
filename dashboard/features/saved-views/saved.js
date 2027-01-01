// Page-local controls. The shell supplies the owner epoch, access-checked
// service, current explorer selection and reset/apply callbacks.
const SavedViews = (() => {
  'use strict';
  const M = SavedModel;
  const text = (tag, value = '', cls = '') => {
    const node = document.createElement(tag);
    node.className = cls;
    node.textContent = value;
    return node;
  };
  function button(label, action, cls = '') {
    const b = text('button', label, 'fw-button ' + cls);
    b.type = 'button';
    b.onclick = action;
    return b;
  }
  function create(host, { session, service, api, handoff, capture, apply, reset }) {
    const jobs = FlowApi.latest();
    const editor = text('form', '', 'fw-stack fw-card');
    const name = text('input', '', 'fw-input'), mode = text('select', '', 'fw-input');
    const pins = text('fieldset', '', 'sv-pins'), list = text('section', '', 'fw-stack');
    const status = text('p', '', 'fw-muted'), report = text('section', '', 'fw-card fw-stack');
    const save = text('button', 'Save view', 'fw-button fw-button--primary');
    const fields = text('div', '', 'sv-fields');
    let owner = null, editing = null, loaded = null, expiry;
    name.required = true; name.maxLength = 80; name.autocomplete = 'off'; name.spellcheck = false;
    mode.add(new Option('Relative to service time', 'relative'));
    mode.add(new Option('Fixed UTC interval', 'fixed'));
    pins.append(text('legend', 'Pinned columns'));
    const labels = {
      observed_utc: 'Observed UTC', src_addr: 'Source address', dst_addr: 'Destination address',
      protocol: 'Protocol', src_port: 'Source port', dst_port: 'Destination port',
      bytes_delta: 'Bytes', packets_delta: 'Packets', direction: 'Direction', family: 'IP family',
      ingress_vlan: 'Ingress VLAN', egress_vlan: 'Egress VLAN',
      ingress_interface: 'Ingress interface', egress_interface: 'Egress interface'
    };
    const boxes = M.columns.map(key => {
      const box = text('input'), label = text('label');
      box.type = 'checkbox'; box.value = key; box.autocomplete = 'off';
      label.append(box, labels[key]); pins.append(label);
      return box;
    });
    function field(title, control) {
      const label = text('label', title, 'fw-field');
      label.append(control);
      return label;
    }
    fields.append(field('View name', name), field('Time', mode));
    const actions = text('div', '', 'fw-row');
    actions.append(save, button('Reset', () => {
      jobs.stop(); reset(); loaded = null; populate(); report.replaceChildren(); report.hidden = true;
      status.textContent = 'Investigation reset. Saved views are unchanged.';
      forgetLink();
    }));
    editor.append(text('h2', 'Save this investigation'), fields, pins, actions);
    status.setAttribute('role', 'status');
    list.setAttribute('aria-label', 'Private views');
    host.replaceChildren(editor, status, report, list);

    function populate(view = capture()) {
      editing = null; name.value = view.name || ''; mode.disabled = pins.disabled = false;
      save.textContent = 'Save view';
      mode.value = view.end_utc == null ? 'relative' : 'fixed';
      for (const box of boxes) box.checked = view.columns.includes(box.value);
    }
    function forgetLink() {
      if (location.hash.startsWith('#saved=')) history.replaceState(history.state, '', location.pathname);
    }
    function wipe(keepSelection = false) {
      jobs.stop(); clearTimeout(expiry);
      owner = loaded = editing = null;
      editor.hidden = report.hidden = true;
      list.replaceChildren(); report.replaceChildren(); name.value = '';
      for (const box of boxes) box.checked = false;
      status.textContent = '';
      if (keepSelection !== true) reset();
    }
    const unsubscribe = handoff.onClear(wipe);
    function denied() {
      handoff.clear();
      forgetLink();
      status.textContent = 'Private views are unavailable. Check your access.';
    }
    function run(work) {
      const epoch = owner;
      if (!epoch || epoch !== session()) return denied();
      status.textContent = 'Checking access…';
      jobs.run(async (signal, still) => {
        function check() {
          if (!still()) throw Error('stale');
          if (epoch !== session()) throw Error('denied');
        }
        async function read(promise) {
          const result = await promise;
          check();
          if (!result.ok) throw Error(result.kind);
          return result.data;
        }
        const send = body => {
          check();
          return read(service(body, signal));
        };
        try {
          const meta = await read(api.status(signal));
          if (meta.capabilities?.flows !== 'available') return denied();
          await work({ send, meta, signal, check });
        } catch (error) {
          if (!still()) return;
          if (epoch !== session() || ['denied', 'signed_out'].includes(error.message)) return denied();
          if (['missing', 'incompatible'].includes(error.message)) {
            wipe(); forgetLink();
            status.textContent = error.message === 'missing' ? 'View unavailable or expired.' : 'This view uses an incompatible version.';
            status.append(' ', button('My views', start));
          } else status.textContent = 'Could not complete the request. Check the view and try again.';
        }
      });
    }

    function showList(items, now) {
      clearTimeout(expiry);
      list.replaceChildren(text('h2', 'My views'));
      if (!items.length) list.append(text('p', 'No saved investigations yet.', 'fw-muted'));
      for (const item of items) {
        const row = text('article', '', 'fw-card fw-row fw-row--between');
        const link = text('a', 'Private link');
        link.href = M.link(item.id);
        link.referrerPolicy = 'no-referrer';
        const bar = text('div', '', 'fw-row');
        bar.append(button('Open', () => open(item.id)), button('Compare', () => open(item.id, true)),
          button('Rename', () => {
            editing = item.id; name.value = item.name; name.focus();
            save.textContent = 'Save name'; mode.disabled = pins.disabled = true;
          }), link, button('Delete', () => {
            if (confirm('Delete this saved investigation?')) mutate({ action: 'delete', id: item.id });
          }, 'fw-button--danger'));
        row.append(text('h3', item.name), bar);
        list.append(row);
      }
      const remaining = Math.min(...items.map(item => Date.parse(item.expires) - Date.parse(now)));
      if (items.length) expiry = setTimeout(() => {
        wipe(); forgetLink(); status.textContent = 'A saved view expired. ';
        status.append(button('Reload views', start));
      }, Math.max(0, remaining));
    }

    function mutate(command) {
      run(async ({ send, meta, check }) => {
        await send(command);
        const items = await send({ action: 'list' });
        check();
        if (command.action === 'delete') {
          if (loaded === command.id) { reset(); loaded = null; }
          if (M.handle(location.hash) === command.id) forgetLink();
        }
        report.replaceChildren(); report.hidden = true;
        populate(); showList(items, meta.now_utc);
        status.textContent = { delete: 'View deleted.', rename: 'Name updated.', save: 'Private view saved.' }[command.action];
      });
    }
    editor.onsubmit = event => {
      event.preventDefault();
      const title = name.value.trim();
      if (!title) { name.focus(); return; }
      if (editing) return mutate({ action: 'rename', id: editing, name: title });
      const current = capture();
      const view = { version: 1, name: title, minutes: current.minutes,
        end_utc: mode.value === 'fixed' ? current.end_utc ?? current.shown_end_utc : null,
        columns: boxes.filter(b => b.checked).map(b => b.value) };
      if (Object.keys(current.filter || {}).length) view.filter = current.filter;
      if (!M.compatible(view) || FlowFilters.unsupported(view.filter ?? {}).length) {
        status.textContent = 'Check the range and filters, and select at least one column.';
        return;
      }
      mutate({ action: 'save', view });
    };

    function open(id, compare = false) {
      report.hidden = true; report.replaceChildren();
      run(async ({ send, meta, signal, check }) => {
        const view = await send({ action: 'get', id });
        check();
        if (!M.compatible(view) || FlowFilters.unsupported(view.filter ?? {}).length) throw Error('incompatible');
        const spans = M.periods(view, meta.now_utc);
        if (!compare) {
          apply(view, spans[0]);
          loaded = id; populate(view); status.textContent = 'View restored.';
          return;
        }
        const answers = await Promise.allSettled(spans.map(async range => {
          const result = await api.flows({ range, ...(view.filter && { filter: view.filter }), limit: 1 }, signal);
          check();
          if (['signed_out', 'denied'].includes(result.kind)) denied();
          if (!result.ok) throw Error('failed');
          return result.data;
        }));
        check();
        if (answers.some(a => a.status === 'rejected')) throw Error('failed');
        const [current, prior] = answers.map(a => a.value);
        await send({ action: 'get', id }); // ownership, expiry and deletion after the slow queries
        check();
        const changes = M.compare(current, prior);
        report.append(text('h2', view.name), text('p', 'Observed records across all sources · Equal elapsed time', 'fw-muted'));
        const stats = text('div', '', 'sv-stats');
        if (changes.current !== undefined) {
          for (const [label, n] of [['Current', changes.current], ['Previous', changes.prior],
            ['Change', changes.delta], ['Relative', changes.relative]]) {
            if (n === undefined) continue;
            const part = text('div', '', 'fw-stack');
            const value = typeof n === 'bigint' ? (label === 'Change' && n > 0n ? '+' : '') + n.toLocaleString('en-US') : n;
            part.append(text('span', label, 'fw-muted'), text('strong', value ?? 'Zero baseline'));
            stats.append(part);
          }
          report.append(stats);
        }
        const stamp = value => value.slice(0, 16).replace('T', ' ');
        const times = text('div', '', 'fw-muted');
        spans.forEach((span, i) => times.append(text('p', (i ? 'Previous · ' : 'Current · ') +
          stamp(span.from_utc) + ' to ' + stamp(span.to_utc) + ' UTC')));
        report.append(times);
        report.append(text('p', changes.warning || changes.note));
        report.hidden = false; status.textContent = 'Comparison complete.';
      });
    }

    function start() {
      wipe(owner === null || owner === session()); owner = session();
      run(async ({ send, meta, check }) => {
        const items = await send({ action: 'list' });
        check();
        populate(); showList(items, meta.now_utc);
        editor.hidden = false; status.textContent = 'Only you can open these views.';
        const id = M.handle(location.hash);
        if (id) open(id);
      });
    }
    const navigate = () => {
      if (location.hash.startsWith('#saved=') || loaded) { wipe(); start(); }
    };
    window.addEventListener('hashchange', navigate);
    window.addEventListener('pagehide', wipe);
    editor.hidden = report.hidden = true;
    return { start, clear: wipe, destroy() {
      wipe(); unsubscribe(); window.removeEventListener('hashchange', navigate);
      window.removeEventListener('pagehide', wipe); host.replaceChildren();
    } };
  }
  return { create };
})();
