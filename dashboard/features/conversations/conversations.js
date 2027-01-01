'use strict';
const FlowConversations = (() => {
  const M = Conversations;
  const fmt = (n) => (n == null ? 'Unreported' : n.toLocaleString('en-US'));
  function node(tag, text = '', cls = '') {
    const n = document.createElement(tag);
    n.className = cls;
    n.textContent = text;
    return n;
  }
  function button(label, action, cls = '') {
    const b = node('button', label, cls);
    b.type = 'button';
    b.onclick = action;
    return b;
  }
  function pick(parent, title, choices) {
    const label = node('label', title),
      sel = node('select');
    for (const [key, name] of Object.entries(choices)) sel.add(new Option(name, key));
    label.append(sel);
    parent.append(label);
    return sel;
  }
  // Navigation state belongs only to this subtree, never to history or the next snapshot.
  function paged(items, size, name, renderItem) {
    const host = node('div'),
      body = node('div');
    const last = Math.ceil(items.length / size) - 1;
    let page = 0;
    const pager = node('div', '', 'cv-bar');
    pager.setAttribute('role', 'group');
    pager.setAttribute('aria-label', name);
    const label = node('strong');
    label.tabIndex = -1;
    label.setAttribute('aria-live', 'polite');
    const first = button('First', () => show(0));
    const back = button('Previous', () => show(page - 1));
    const next = button('Next', () => show(page + 1));
    const end = button('Last', () => show(last));
    function show(index, focus = true) {
      page = index;
      const start = page * size,
        slice = items.slice(start, start + size);
      label.textContent =
        name + ' ' + fmt(start + 1) + '–' + fmt(start + slice.length) + ' of ' + fmt(items.length);
      first.disabled = back.disabled = page === 0;
      next.disabled = end.disabled = page === last;
      body.replaceChildren(...slice.map(renderItem));
      if (focus) label.focus();
    }
    if (last > 0) {
      pager.append(label, first, back, next, end);
      host.append(pager);
    }
    host.append(body);
    show(0, false);
    return host;
  }
  function evidence(group) {
    const box = node('details'),
      rows = group.rows;
    box.append(node('summary', 'Exact contributors · ' + fmt(rows.length)));
    // Keep large sets collapsed and create record fields only as needed.
    box.ontoggle = () => {
      if (!box.open) {
        while (box.childElementCount > 1) box.lastChild.remove();
        return;
      }
      if (box.childElementCount > 1) return;
      box.append(
        paged(rows, 20, 'Contributors', (row) => {
          const d = node('details'),
            f = row.flow;
          d.append(
            node('summary', row.id + ' · ' + row.observed_utc + ' · ' + f.src_addr + ' → ' + f.dst_addr)
          );
          d.ontoggle = () => {
            if (d.open && d.childElementCount === 1) d.append(node('pre', JSON.stringify(row, null, 2)));
          };
          return d;
        })
      );
    };
    return box;
  }
  function direction(p, focus) {
    const out = p.rows.filter((r) => M.address(r.flow.src_addr) === focus).length;
    return out + ' out · ' + (p.rows.length - out) + ' in';
  }
  function share(other, total) {
    if (other == null || !total) return 'share unknown';
    const n = (BigInt(other) * 10000n) / BigInt(total);
    if (other > 0 && !n) return '<0.01%';
    return (Number(n) / 100).toFixed(2) + '%';
  }
  function render(root, model, broader) {
    const controls = node('div', '', 'cv-bar'),
      metric = pick(controls, 'Rank by', { records: 'Records', bytes: 'Bytes', packets: 'Packets' }),
      cap = pick(controls, 'Show', { 3: 'Top 3', 6: 'Top 6', 12: 'Top 12' });
    cap.value = '6';
    const grid = node('div', '', 'cv-grid'),
      left = node('section'),
      right = node('section'),
      map = node('div', '', 'cv-map'),
      list = node('div', '', 'cv-list'),
      foot = node('p', '', 'cv-foot'),
      detail = node('section', '', 'cv-detail');
    const heading = node('div', '', 'cv-bar');
    heading.append(node('h3', 'Peers'));
    const sort = pick(heading, 'Sort', {
      rank: 'Rank',
      peer: 'Address A–Z',
      records: 'Most records',
      bytes: 'Most bytes',
      packets: 'Most packets'
    });
    left.append(node('h3', 'Peer map'), map);
    right.append(heading, list);
    grid.append(left, right);
    if (model.unresolved.length) {
      const unresolved = node('section', 'No distinct peer · Excluded from peer totals');
      unresolved.append(evidence({ rows: model.unresolved }));
      root.append(unresolved);
    }
    if (!model.peers.length) {
      root.append(node('p', 'No distinct peers observed. Activity outside these records is unknown.'));
      return;
    }
    controls.prepend(
      node(
        'h2',
        fmt(model.peers.length) +
          (model.peers.length === 1 ? ' peer' : ' peers') +
          ' · ' +
          fmt(model.totals.records) +
          (model.totals.records === 1 ? ' grouped record' : ' grouped records')
      )
    );
    root.append(controls, grid, foot, detail);
    let view, selected;
    function select(p, move = true) {
      selected = p;
      for (const b of grid.querySelectorAll('[data-rank]'))
        b.setAttribute('aria-pressed', String(view.visible[b.dataset.rank] === p));
      const title = node('h2', p.key + ' · ' + direction(p, model.focus));
      title.tabIndex = -1;
      const t = p.totals;
      detail.replaceChildren(
        title,
        node(
          'p',
          fmt(t.bytes) +
            ' bytes (' +
            t.bytesReported +
            ' reports) · ' +
            fmt(t.packets) +
            ' packets (' +
            t.packetsReported +
            ' reports) · ' +
            t.sampled +
            ' with sampling evidence'
        )
      );
      detail.append(
        node(
          'p',
          'Groups match observed ports, protocol and source in this window. Either direction can be missing. A group may span multiple sessions.'
        )
      );
      if (broader) detail.append(button('Explore broader flows for ' + model.focus, broader));
      detail.append(
        paged(p.groups, 10, 'Groups', (g) => {
          const [source, , , local, , remote, proto] = g.tuple;
          const item = node('article');
          item.append(
            node(
              'strong',
              'Focus port ' +
                (local ?? 'absent') +
                ' · Peer port ' +
                (remote ?? 'absent') +
                ' · Protocol ' +
                (proto ?? 'absent')
            ),
            node(
              'div',
              (g.caution || (g.twoWay ? 'Both directions observed' : 'One direction observed')) +
                ' · ' +
                g.fromFocus.length +
                ' out · ' +
                g.toFocus.length +
                ' in'
            ),
            node('small', 'Source ' + source),
            evidence(g)
          );
          return item;
        })
      );
      if (move) title.focus();
    }
    function drawList() {
      list.replaceChildren();
      for (const p of sort.value === 'rank' ? view.visible : view.list(sort.value)) {
        const rank = view.visible.indexOf(p);
        const b = button('', () => select(p));
        b.dataset.rank = rank;
        b.setAttribute('aria-pressed', String(p === selected));
        const label = node('strong', p.key);
        label.append(node('small', direction(p, model.focus)));
        b.append(
          node('span', String(rank + 1), 'cv-number'),
          label,
          node('span', fmt(p.totals[view.metric]) + ' ' + view.metric)
        );
        list.append(b);
      }
    }
    function draw() {
      const k = metric.value;
      view = M.project(model, Number(cap.value), k);
      const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
      svg.setAttribute('viewBox', '0 0 100 100');
      svg.setAttribute('aria-hidden', 'true');
      const center = node('strong', 'Focus');
      center.append(node('small', model.focus));
      map.replaceChildren(svg, center);
      view.graph.forEach(({ peer, x, y }, i) => {
        const line = document.createElementNS(svg.namespaceURI, 'line');
        for (const [key, val] of Object.entries({ x1: 50, y1: 50, x2: x, y2: y }))
          line.setAttribute(key, val);
        if (!peer.groups.some((g) => g.twoWay)) line.setAttribute('stroke-dasharray', '1.5 1');
        svg.append(line);
        const b = button(String(i + 1), () => select(peer));
        b.style.left = x + '%';
        b.style.top = y + '%';
        b.dataset.rank = i;
        b.title = peer.key + ' · ' + fmt(peer.totals[k]) + ' ' + k + ' · ' + direction(peer, model.focus);
        b.setAttribute('aria-label', 'Peer ' + (i + 1) + ' · ' + b.title);
        map.append(b);
      });
      const remaining = view.other.length ? view.remaining[k] : 0;
      foot.textContent =
        fmt(view.shown[k]) +
        ' ' +
        k +
        ' shown · ' +
        fmt(view.other.length) +
        ' other peers · ' +
        fmt(remaining) +
        ' ' +
        k +
        ' (' +
        share(remaining, model.totals[k]) +
        ' of reported ' +
        k +
        '). Dashed lines have no matched reverse tuple.';
      drawList();
      select(view.visible.includes(selected) ? selected : view.visible[0], false);
    }
    cap.onchange = metric.onchange = draw;
    sort.onchange = drawList;
    draw();
  }

  function create(host, { api, handoff, investigate, signin }) {
    const jobs = FlowApi.latest(),
      checks = FlowApi.latest(),
      wrap = node('div', '', 'cv'),
      form = node('form', '', 'cv-bar'),
      label = node('label', 'Focus endpoint'),
      input = node('input'),
      status = node('p'),
      output = node('div');
    input.autocomplete = 'off';
    input.placeholder = 'IPv4 or IPv6';
    input.maxLength = 45;
    label.append(input);
    form.append(label, node('button', 'View peers'));
    status.setAttribute('role', 'status');
    wrap.append(form, status, output);
    host.replaceChildren(wrap);
    let selection, view, end, submitted;
    function empty() {
      output.replaceChildren();
      status.textContent = '';
    }
    function stopCheck() {
      checks.stop();
      form.removeAttribute('aria-busy');
    }
    function leave() {
      stopCheck();
      jobs.stop();
      empty();
      selection = null;
      submitted = null;
      input.value = '';
      form.hidden = true;
    }
    handoff.onClear(leave);
    window.addEventListener('pagehide', leave);
    function fail(kind, access = false) {
      stopCheck();
      jobs.stop();
      empty();
      const messages = {
        signed_out: 'Signed out.',
        timeout: 'The request timed out. Please retry.',
        throttled: 'Too many requests. Wait before retrying.',
        unavailable: 'Flow data unavailable. Please try again later.',
        denied: 'Access to individual flows was withdrawn.',
        disabled: 'Individual flows are disabled.',
        expired: 'Snapshot expired. Start a new search.'
      };
      if (['signed_out', 'denied', 'disabled'].includes(kind)) handoff.clear();
      status.textContent = messages[kind] || 'Flow data unavailable. Retry this search.';
      if (access && selection) {
        form.hidden = true;
        status.textContent = kind === 'timeout' ? 'Access check timed out.' : 'Unable to check flow access.';
        status.append(' ', button('Retry access check', () => load()));
      }
      if (kind === 'signed_out' && signin) {
        const link = node('a', 'Sign in');
        link.href = signin;
        status.append(' ', link);
      }
    }
    function allowed(access) {
      if (!access.ok) {
        fail(access.kind, true);
        return false;
      }
      const capability = access.data.capabilities?.flows;
      if (capability === 'available') return true;
      fail(capability === 'not_permitted' ? 'denied' : 'disabled');
      return false;
    }
    // The shell calls this on its session cadence, even for a paused range.
    // An allowed check leaves the current snapshot and any in-flight page alone.
    function revalidate() {
      if (!selection || form.hidden || checks.busy) return;
      form.setAttribute('aria-busy', 'true');
      checks.run(async (signal, still) => {
        const access = await api.status(signal);
        if (!still()) return;
        form.removeAttribute('aria-busy');
        allowed(access);
      });
    }
    function load(previous) {
      stopCheck();
      jobs.stop();
      empty();
      const focus = previous?.focus ?? submitted;
      status.textContent = 'Checking access…';
      jobs.run(async (signal, still) => {
        try {
          const access = await api.status(signal);
          if (!still()) return;
          if (!allowed(access)) return;
          form.hidden = false;
          if (!focus) {
            status.textContent = 'Choose one IPv4 or IPv6 address.';
            return;
          }
          const filter = { ...selection.filter };
          if (filter.address && (filter.address.length !== 1 || M.address(filter.address[0]) !== focus)) {
            status.textContent = 'Change the address selection in Flows first. Existing filters are preserved.';
            return;
          }
          filter.address = [focus];
          const query = FlowFilters.query(view, end, filter, 'observed');
          if (!query) {
            status.textContent = 'Use supported flow filters and a range of 1 minute to 24 hours.';
            return;
          }
          query.limit = 200;
          if (previous) query.cursor = previous.next_cursor;
          const answer = await api.flows(query, signal);
          if (!still()) return;
          if (!answer.ok) return fail(answer.kind);
          const { flows, coverage, next_cursor, freshness } = answer.data;
          const cursors = previous?.cursors ?? new Set();
          if (next_cursor && cursors.has(next_cursor)) return fail('expired');
          if (next_cursor) cursors.add(next_cursor);
          const snapshot = {
            cursors,
            focus,
            range: query.range,
            rows: [...(previous?.rows || []), ...flows],
            coverage: previous && previous.coverage?.state !== 'complete' ? previous.coverage : coverage,
            next_cursor,
            stale: previous?.stale || freshness?.state === 'stale',
            pages: (previous?.pages || 0) + 1
          };
          const model = M.build(snapshot);
          const filters = Object.entries(filter)
            .filter(([key]) => key !== 'address')
            .map(([key, values]) => FlowFilters.fields[key] + ' ' + values.join(', '));
          const minute = (utc) => utc.slice(0, 16).replace('T', ' ');
          status.textContent = [
            model.partial ? 'Partial visibility' : 'Loaded window',
            focus,
            minute(query.range.from_utc) + ' inclusive to ' + minute(query.range.to_utc) + ' exclusive (UTC)',
            ...filters,
            selection.source ? 'All sources (source filter unavailable)' : 'All sources',
            snapshot.stale ? 'Stale data' : '',
            next_cursor ? 'More records available' : '',
            'Rankings cover loaded rows only. Reported deltas are never scaled for sampling.'
          ]
            .filter(Boolean)
            .join(' · ');
          if (next_cursor)
            output.append(
              snapshot.pages < 25
                ? button('Load next page', () => load(snapshot))
                : node('p', '25-page display limit reached. More records exist. The requested range is unchanged.')
            );
          render(
            output,
            model,
            investigate &&
              (() => {
                if (
                  !investigate({
                    range: query.range,
                    filter,
                    reason: 'Broader endpoint search across groups. Contributor IDs stay in Conversations.'
                  })
                )
                  status.textContent = 'This range cannot be opened in Flows.';
              })
          );
        } catch {
          if (still()) fail('broken');
        }
      });
    }
    form.onsubmit = (e) => {
      e.preventDefault();
      if (!selection || form.hidden) return;
      submitted = M.address(input.value.trim());
      load();
    };
    function draw(next, shownEnd) {
      const restored = handoff.restore();
      const sameSelection = selection && !restored.lost && view.page === next.page &&
        JSON.stringify(selection) === JSON.stringify(restored);
      // The drawer can finish navigating after the user has already typed or submitted.
      // Recheck access without turning a draft into a query or restarting a pending read.
      if (sameSelection) {
        const unchanged = end === shownEnd && view.minutes === next.minutes && view.end === next.end;
        view = next;
        end = shownEnd;
        if (unchanged) revalidate();
        // A range or mode change refreshes only the active search. Leave the draft and focus alone.
        else load();
        return;
      }
      leave();
      view = next;
      end = shownEnd;
      selection = restored;
      if (selection.lost) {
        status.textContent = 'Selection expired. Start a new search in Flows.';
        return;
      }
      submitted = M.address(selection.device) || M.address(selection.filter.address?.[0]);
      input.value = submitted || '';
      load();
    }
    leave();
    return { draw, leave, revalidate };
  }
  return { create };
})();
