// Live investigation. Keep detail, cursors and filters out of browser storage.
const FlowExplorer = (() => {
  'use strict';
  const M = FlowFilters;
  const names = { observed_utc: 'Observed UTC', src_addr: 'Source', dst_addr: 'Destination',
    protocol: 'Protocol', src_port: 'Source port', dst_port: 'Dest. port', bytes_delta: 'Bytes',
    packets_delta: 'Packets', direction: 'Direction', family: 'IP family',
    ingress_vlan: 'VLAN in', egress_vlan: 'VLAN out', ingress_interface: 'Interface in', egress_interface: 'Interface out' };
  const protocols = { 1: 'ICMP', 6: 'TCP', 17: 'UDP', 58: 'ICMPv6' };
  const count = n => BigInt(n).toLocaleString('en-US');
  function el(tag, cls, ...children) {
    const node = document.createElement(tag);
    node.className = cls;
    node.append(...children);
    return node;
  }
  function button(label, action, cls = '') {
    const b = el('button', 'fw-button ' + cls, label);
    b.type = 'button'; b.onclick = action;
    return b;
  }
  function select(options) {
    const menu = el('select', 'fw-input');
    for (const [key, label] of Object.entries(options)) menu.add(new Option(label, key));
    return menu;
  }
  function field(name, input) { return el('label', 'fw-field', name, input); }
  function value(key, x) {
    if (x === undefined || x === null) return 'Not reported';
    if (typeof x === 'object') return Object.entries(x).map(([k, v]) => k.replaceAll('_', ' ') + ' ' + v).join(' · ');
    if (key === 'protocol' && Object.hasOwn(protocols, x)) return protocols[x] + ' (' + x + ')';
    if (['bytes_delta', 'packets_delta'].includes(key) && /^\d+$/.test(x)) return count(x);
    return String(x);
  }

  function create(host, { api, handoff, pause }) {
    const jobs = FlowApi.latest();
    const key = select(M.fields), input = el('input', 'fw-input'), error = el('p', 'fw-bad');
    const order = select({ observed: 'Newest first', bytes: 'Most bytes', packets: 'Most packets' });
    const results = el('section', 'fw-card fw-stack'), chips = el('div', 'fw-row'), scope = el('p', 'fw-muted');
    const status = el('p', 'flow-message'), controls = el('section', 'fw-card fw-stack');
    const columns = el('details', 'flow-columns', el('summary', '', 'Columns'));
    const visible = new Set(['observed_utc', 'src_addr', 'dst_addr', 'protocol', 'dst_port', 'bytes_delta']);
    let view, end, selection, data, page = 0, cursors = [], active = false;
    let pinning = false;
    status.setAttribute('role', 'status');
    status.tabIndex = -1;
    input.autocomplete = 'off'; input.spellcheck = false; input.maxLength = 1050;
    error.id = 'flow-error'; error.setAttribute('role', 'alert');
    input.setAttribute('aria-describedby', error.id);
    const hint = el('p', 'fw-muted');
    function describe() {
      hint.textContent = ({
        direction: 'Use ingress or egress at the observation point.', family: 'Use 4 or 6.',
        protocol: 'Use protocol numbers, such as 6 for TCP or 17 for UDP.',
        vlan: 'VLAN matches either side.', interface: 'Interface matches either side.'
      })[key.value] || (key.value.includes('addr') ? 'Enter an IP address or a subnet.' : 'Enter port numbers.');
      hint.append(' Commas mean any of these values. Adding the same field replaces it.');
      input.value = Array.isArray(selection?.filter?.[key.value]) ? selection.filter[key.value].join(', ') : '';
      error.textContent = ''; input.removeAttribute('aria-invalid');
    }
    key.onchange = describe;
    const add = el('button', 'fw-button fw-button--primary', 'Apply filter');
    const reset = button('Reset filters', () => change({}, ''));
    const form = el('form', 'flow-form', field('Filter by', key), field('Value', input), add, reset);
    form.onsubmit = event => {
      event.preventDefault();
      try {
        const values = M.parse(key.value, input.value);
        change({ ...selection.filter, [key.value]: values });
      } catch (e) {
        error.textContent = e.message; input.setAttribute('aria-invalid', 'true'); input.focus();
      }
    };
    order.onchange = () => load(0);
    for (const [k, label] of Object.entries(names)) {
      const box = el('input', ''); box.type = 'checkbox'; box.checked = visible.has(k);
      box.onchange = () => {
        if (box.checked) visible.add(k); else visible.delete(k);
        if (data) render();
      };
      columns.append(el('label', '', box, label));
    }
    controls.append(el('div', 'fw-row fw-row--between', el('h2', '', 'Flow explorer'), columns),
      scope, form, hint, error, chips, field('Order', order));
    host.replaceChildren(el('div', 'fw-stack', controls, status, results));

    function change(filter, reason = selection.reason) {
      handoff.set({ ...selection, filter, reason });
      selection = handoff.get();
      filters(); load(0); input.focus();
    }
    function filters() {
      const { filter, reason, source, lost } = selection;
      scope.textContent = [source ? 'All sources. This API cannot restrict results to the selected source.' : 'All sources.',
        reason, lost ? 'The previous filter was cleared. Filters are kept only in memory.' : ''].filter(Boolean).join(' ');
      chips.replaceChildren();
      for (const [k, values] of Object.entries(filter ?? {})) {
        const label = (M.fields[k] ?? k) + ' · ' + (Array.isArray(values) ? values.join(', ') : 'unsupported');
        const chip = button(label + ' ×', () => change(FlowHandoff.widen(filter, k)));
        chip.setAttribute('aria-label', 'Remove ' + label);
        chips.append(chip);
      }
      describe();
    }
    function empty() {
      data = null;
      results.hidden = true; results.replaceChildren();
    }
    function leave() {
      active = false; jobs.stop(); empty();
      selection = null; cursors = []; page = 0;
      controls.hidden = true; status.textContent = ''; chips.replaceChildren(); scope.textContent = '';
      input.value = ''; error.textContent = ''; key.selectedIndex = 0; order.selectedIndex = 0;
    }
    handoff.onClear(leave);
    function draw(next, shownEnd) {
      // Pause through the shell before advancing a live cursor. The shell
      // redraws synchronously with the same range, so retain its snapshot.
      if (pinning && next.end === end && next.minutes === view.minutes) {
        view = next;
        return;
      }
      view = next; end = shownEnd;
      const same = active && JSON.stringify(selection) === JSON.stringify(handoff.get());
      active = true; selection = handoff.restore();
      if (!same) {
        controls.hidden = true;
        chips.replaceChildren(); scope.textContent = ''; input.value = '';
      }
      load(0);
    }
    function message(text, retry) {
      status.replaceChildren(text);
      if (retry) status.append(' ', button(retry, () => load(0)));
    }
    function failure(kind) {
      empty();
      if (kind === 'signed_out' || kind === 'denied') {
        handoff.clear();
        message(kind === 'signed_out' ? 'Signed out. Sign in to investigate flows.' : 'Flow details are not available to this account.');
        return;
      }
      if (kind === 'expired') return message('This snapshot expired. Start a new search.', 'Restart');
      if (kind === 'broken') return message('The query or cursor was rejected. Check the filters and restart.', 'Restart');
      if (kind === 'timeout') return message('The flow request timed out.', 'Try again');
      if (kind === 'offline') return message('Couldn’t connect to the flow service.', 'Try again');
      message('Flow data is temporarily unavailable.', 'Try again');
    }

    function load(index) {
      empty();
      if (!index) cursors = [];
      message('Checking access…');
      jobs.run(async (signal, still) => {
        try {
          const access = await api.status(signal);
          if (!still()) return;
          if (!access.ok) return failure(access.kind);
          const capability = access.data.capabilities?.flows;
          if (capability === 'disabled') {
            handoff.clear();
            return message('This site stores summaries only. Individual flows are disabled. Use Overview for aggregate traffic.');
          }
          if (capability !== 'available') return failure(capability === 'not_permitted' ? 'denied' : 'unavailable');
          if (controls.hidden) filters();
          controls.hidden = false;
          const unsupported = M.unsupported(selection.filter);
          if (unsupported.length) return message('Unsupported filters: ' + unsupported.join(', ') + '. Remove them before searching.');
          const request = M.query(view, end, selection.filter, order.value);
          if (!request) return message('Choose a time range of 24 hours or less to view flows.');
          if (index) request.cursor = cursors[index];
          message('Loading flows…');
          const answer = await api.flows(request, signal);
          if (!still()) return;
          if (!answer.ok) return failure(answer.kind);
          data = answer.data;
          page = index;
          cursors[index + 1] = data.next_cursor;
          render();
        } catch {
          if (still()) failure('broken');
        }
      });
    }

    function render() {
      const { flows, totals, coverage, sampling, freshness } = data;
      const notes = coverage.state === 'none'
        ? ['No flow coverage']
        : [count(totals.records) + ' observed records', 'Page ' + (page + 1)];
      if (sampling.state === 'mixed' || sampling.state === 'reported') notes.push('Sampled traffic · ' + count(sampling.records_with_evidence) + ' records with sampling evidence · No scaling');
      else if (sampling.state === 'unresolved') notes.push('Sampling unknown');
      if (coverage.state === 'partial') notes.push('Partial coverage');
      if (coverage.reasons.includes('detail_loss')) notes.push('Some flows were dropped');
      if (freshness.state === 'stale') notes.push('Stale data');
      message(notes.join(' · '));
      results.hidden = false;
      if (!flows.length) {
        let text = 'No matching flows. Try removing a filter.';
        if (coverage.state === 'none') text = 'No stored data for this range.';
        if (coverage.state === 'partial') text = 'No matching flows in the covered part of this range.';
        results.replaceChildren(el('p', 'fw-empty', text));
        return;
      }
      const keys = Object.keys(names).filter(k => visible.has(k));
      const head = el('tr', '', el('th', '', 'Details'), ...keys.map(k => el('th', '', names[k])));
      const body = el('tbody', '');
      const table = el('table', 'fw-table', el('thead', '', head), body);
      table.setAttribute('aria-label', 'Observed flows');
      flows.forEach((row, i) => {
        const open = button('View', () => {
          if (detail.hidden) detail.firstChild.replaceChildren(details(row));
          detail.hidden = !detail.hidden;
          open.setAttribute('aria-expanded', String(!detail.hidden));
          open.textContent = detail.hidden ? 'View' : 'Hide';
        });
        open.setAttribute('aria-label', 'Details for flow ' + (i + 1));
        open.setAttribute('aria-expanded', 'false');
        const detail = el('tr', 'flow-expanded', el('td', ''));
        detail.firstChild.colSpan = keys.length + 1; detail.hidden = true;
        const cells = keys.map(k => {
          const text = k === 'observed_utc' ? row.observed_utc.replace('T', ' ').replace('Z', '') : value(k, row.flow[k]);
          const cell = el('td', k.includes('addr') ? 'fw-long' : '', text);
          cell.dataset.label = names[k];
          return cell;
        });
        body.append(el('tr', 'flow-result', el('td', '', open), ...cells), detail);
      });
      const wrap = el('div', 'fw-table-wrap', table);
      wrap.tabIndex = 0; wrap.setAttribute('role', 'region'); wrap.setAttribute('aria-label', 'Scrollable results');
      const prev = button(page === 1 ? 'Restart at first page' : 'Previous', () => { load(page - 1); status.focus(); });
      const next = button('Next', () => {
        if (view.end === null) {
          pinning = true;
          try { pause(); } finally { pinning = false; }
        }
        load(page + 1); status.focus();
      });
      prev.disabled = page === 0; next.disabled = !data.next_cursor;
      results.replaceChildren(wrap, el('div', 'fw-row fw-row--between', prev, next));
    }

    function details(row) {
      const pivots = el('div', 'fw-row'), list = el('dl', 'flow-facts');
      for (const [k, label] of [['src_addr', 'source'], ['dst_addr', 'destination']]) {
        const ip = row.flow[k];
        if (typeof ip === 'string' && M.address(ip))
          pivots.append(button('Investigate ' + label, () => {
            const { src_addr, dst_addr, ...rest } = selection.filter;
            change({ ...rest, address: [ip] }, 'Endpoint pivot replaces previous address constraints.');
          }));
      }
      const { flow, ...metadata } = row;
      for (const [k, v] of Object.entries({ ...metadata, ...flow })) {
        list.append(el('dt', 'fw-muted', names[k] ?? k.replaceAll('_', ' ')), el('dd', '', value(k, v)));
      }
      return el('div', 'fw-stack flow-detail', pivots, list);
    }
    leave();
    return { draw, leave };
  }
  return { create };
})();
