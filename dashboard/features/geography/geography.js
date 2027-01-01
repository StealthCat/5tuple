'use strict';
const GeoExplorer = (() => {
  function el(tag, text = '', cls = '') {
    const n = document.createElement(tag);
    n.textContent = text;
    n.className = cls;
    return n;
  }
  const fmt = (n) => (n == null ? 'Unreported' : n.toLocaleString('en-US'));
  function action(name, run) {
    const b = el('button', name);
    b.type = 'button';
    b.onclick = run;
    return b;
  }
  function create(host, { pivot }) {
    let observer;
    function leave() {
      observer?.disconnect();
      observer = null;
      host.replaceChildren();
    }
    function draw(data, { map = true } = {}) {
      leave();
      const wrap = el('div', '', 'geo'),
        controls = el('div', '', 'geo-controls'),
        body = el('div'),
        info = el('div', '', 'geo-info');
      host.append(wrap);
      wrap.append(
        el('h1', 'Network geography'),
        el(
          'p',
          'Registration describes a network allocation. It cannot identify a person’s physical location.'
        ),
        info,
        controls,
        body
      );
      for (const kind of ['country', 'asn']) {
        const m = data.metadata[kind];
        info.append(
          el(
            'span',
            (kind === 'country' ? 'Country' : 'ASN') +
              ' · ' +
              (m.state === 'absent'
                ? 'Unavailable'
                : m.version + ' · ' + m.state + ' · ' + m.issued + ' to ' + m.expires),
            m.state === 'current' ? '' : 'geo-warn'
          )
        );
      }
      const summary = el('p');
      summary.setAttribute('aria-live', 'polite');
      controls.after(summary);
      function filter(label, items) {
        const l = el('label', label),
          s = el('select');
        for (const [value, name] of items) s.add(new Option(name, value));
        s.onchange = render;
        l.append(s);
        controls.append(l);
        return s;
      }
      const side = filter('Endpoint', [
          ['dst', 'Destination'],
          ['src', 'Source']
        ]),
        family = filter('Family', [
          ['', 'Both families'],
          [4, 'IPv4'],
          [6, 'IPv6']
        ]),
        country = filter('Country', [
          ['', 'All countries'],
          ...GeoRanking.rank(data.cells, 'country', 'records').map((g) => [g.id, g.name])
        ]),
        asn = filter('Network', [
          ['', 'All ASNs'],
          ...GeoRanking.rank(data.cells, 'asn', 'records').map((g) => [g.id, g.id + ' · ' + g.name])
        ]),
        metric = filter('Rank by', [
          ['records', 'Records'],
          ['bytes', 'Reported bytes']
        ]);
      const selection = el('section', '', 'geo-selection');
      function render() {
        observer?.disconnect();
        body.replaceChildren();
        selection.replaceChildren();
        selection.hidden = true;
        const m = metric.value;
        const v = GeoRanking.project(data, {
          side: side.value,
          family: family.value,
          country: country.value,
          asn: asn.value,
          metric: m
        });
        const period = [data.range.from_utc, data.range.to_utc]
          .map((s) => s.slice(0, 16).replace('T', ' '))
          .join(' – ');
        summary.textContent =
          period +
          ' UTC · ' +
          (data.partial ? 'Partial snapshot · ' : '') +
          fmt(v.all.records) +
          ' records · ' +
          fmt(v.mapped.records) +
          ' with country · ' +
          fmt(v.all.reported) +
          ' with byte deltas';
        const open = (cells) => {
          const result = pivot(cells.map((c) => c.ref));
          if (result === false)
            summary.textContent = 'Flow selection expired or inaccessible. Refresh the snapshot.';
        };
        function select(g) {
          selection.hidden = false;
          const title = el('h2', g.name + ' · ' + g.id);
          title.tabIndex = -1;
          selection.replaceChildren(
            title,
            el(
              'p',
              fmt(g.records) + ' records · ' + fmt(g.bytes) + ' bytes · ' + g.reported + ' byte reports'
            ),
            action('View matching flows', () => open(g.cells))
          );
          title.focus();
        }
        const grid = el('div', '', 'geo-grid');
        body.append(grid, selection);
        const located = v.countries.filter((g) => Number.isFinite(g.lat) && Number.isFinite(g.lon));
        if (map && located.length) {
          const panel = el('section'),
            board = el('div', '', 'geo-map'),
            caption = el('p');
          board.setAttribute('role', 'group');
          board.setAttribute('aria-label', 'Country map');
          panel.append(el('h2', 'Registration map'), board, caption);
          grid.append(panel);
          const pins = located.map((g) => {
            const b = action(g.id, () => select(g));
            b.setAttribute('aria-label', g.name + ' · ' + fmt(g[m]) + ' ' + m);
            board.append(b);
            return b;
          });
          // Keep the highest ranked marker in each overlap. All remain in the table.
          function position() {
            const placed = [];
            const w = board.clientWidth,
              h = board.clientHeight;
            located.forEach((g, i) => {
              const b = pins[i],
                x = Math.max(22, Math.min(w - 22, ((g.lon + 180) / 360) * w)),
                y = Math.max(22, Math.min(h - 22, ((90 - g.lat) / 180) * h));
              b.hidden = placed.some(([a, c]) => Math.hypot(x - a, y - c) < 46);
              if (b.hidden) return;
              b.style.left = x + 'px';
              b.style.top = y + 'px';
              placed.push([x, y]);
            });
            caption.textContent =
              placed.length +
              ' of ' +
              v.countries.length +
              ' country markers · Schematic only. The table includes overlapping or missing markers.';
          }
          observer = new ResizeObserver(position);
          observer.observe(board);
          position();
        } else {
          grid.classList.add('geo-list-only');
          grid.append(el('p', 'Map unavailable or hidden. Use the ranked tables and coverage breakdown.'));
        }
        function table(title, rows) {
          const panel = el('section'),
            t = el('table'),
            head = t.createTHead().insertRow();
          t.createCaption().textContent = title;
          for (const name of ['Registration', 'Records', 'Bytes']) {
            const th = el('th', name);
            th.scope = 'col';
            head.append(th);
          }
          const list = t.createTBody();
          let start = 0;
          const pager = el('div', '', 'geo-pager'),
            current = el('span');
          current.setAttribute('aria-live', 'polite');
          const previous = action('Previous', () => show(start - 10)),
            next = action('Next', () => show(start + 10));
          pager.append(previous, current, next);
          function show(index) {
            start = index;
            list.replaceChildren();
            for (const g of rows.slice(start, start + 10)) {
              const tr = list.insertRow();
              const b = action(g.id + ' · ' + g.name, () => select(g));
              tr.insertCell().append(b);
              tr.insertCell().textContent = fmt(g.records);
              tr.insertCell().textContent = fmt(g.bytes);
            }
            previous.disabled = start === 0;
            next.disabled = start + 10 >= rows.length;
            current.textContent = start + 1 + '–' + Math.min(start + 10, rows.length) + ' of ' + rows.length;
          }
          show(0);
          panel.append(t);
          if (!rows.length) panel.append(el('p', 'No mapped records for these filters.'));
          if (rows.length > 10) panel.append(pager);
          return panel;
        }
        grid.append(table('Countries', v.countries));
        const bottom = el('div', '', 'geo-grid');
        const coverage = el('section');
        coverage.append(el('h2', 'Outside country totals'));
        for (const [key, label] of Object.entries({
          private: 'Private',
          reserved: 'Reserved',
          unknown: 'Unknown address',
          unmapped: 'No country match'
        })) {
          const cells = v.cells.filter((c) => c.type === key);
          const b = action(label + ' · ' + fmt(v.excluded[key]), () => open(cells));
          b.disabled = !cells.length;
          coverage.append(b);
        }
        coverage.append(
          el(
            'p',
            'Each record counts once on the selected side. Country and ASN totals can overlap. Bytes use reported deltas without scaling.'
          )
        );
        bottom.append(table('Autonomous systems', v.networks), coverage);
        body.append(bottom);
      }
      render();
    }
    return { draw, leave };
  }
  return { create };
})();
