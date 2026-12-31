// Small aggregate previews for the shell. No network, sample files or private identifiers.
const FlowDemo = (() => {
  'use strict';
  const { count, rate, percent } = FlowUI.format;
  const get = id => document.getElementById(id);
  const svg = (name, attrs) => {
    const node = document.createElementNS('http://www.w3.org/2000/svg', name);
    for (const [key, value] of Object.entries(attrs)) node.setAttribute(key, value);
    return node;
  };

  // The same UTC minute has the same values on every route, including after Back.
  function sample(t) {
    const peak = 835 * Math.exp(-(((t % 60 - 42) / 2.9) ** 2));
    const value = Math.round(380 + 54 * Math.sin(t / 2.7) + 31 * Math.cos(t * 2.1) +
      73 * Math.sin(t / 11) + 25 * Math.cos(t / 31) + peak);
    return { t, value, records: value * 60, datagrams: Math.ceil(value * 60 / 36) };
  }

  function preview(rows, clock) {
    // Average into at most 120 bins for this non-interactive overview.
    const width = Math.ceil(rows.length / 120);
    const points = [];
    for (let i = 0; i < rows.length; i += width) {
      const bin = rows.slice(i, i + width);
      points.push(bin.reduce((sum, r) => sum + r.value, 0) / bin.length);
    }
    const top = Math.ceil(Math.max(...points) / 200) * 200;
    const graph = svg('svg', { viewBox: '0 0 600 170', preserveAspectRatio: 'none', 'aria-hidden': true });
    const gradient = svg('linearGradient', { id: 'fill', x1: 0, x2: 0, y1: 0, y2: 1 });
    for (const [offset, opacity] of [[0, .28], [1, .025]]) {
      gradient.append(svg('stop', { offset, class: 'area', 'stop-opacity': opacity }));
    }
    graph.append(gradient);
    for (let y = 1; y <= 169; y += 42) {
      graph.append(svg('path', { class: 'guide', d: 'M0 ' + y + 'h600' }));
    }
    const y = v => 169 - v / top * 168;
    const line = points.map((v, i) => {
      const x = 600 * (i * width + Math.min(rows.length, (i + 1) * width)) / (2 * rows.length);
      return x + ',' + y(v);
    });
    const d = 'M0,' + y(points[0]) + ' L' + line.join(' ') + ' 600,' + y(points.at(-1));
    graph.append(svg('path', { d: d + ' V169 H0 Z', fill: 'url(#fill)' }), svg('path', { d, class: 'fw-trace' }));
    const axis = document.createElement('div');
    axis.className = 'ticks';
    const intervals = rows.length <= 5 ? rows.length : rows.length >= 1440 ? 2 : 4;
    for (let i = 0; i <= intervals; i++) {
      const tick = document.createElement('span');
      tick.textContent = clock(rows[0].t + Math.round(rows.length * i / intervals));
      axis.append(tick);
    }
    get('metric-unit').textContent = '0–' + count(top) + ' records/s · ' + width + ' min avg';
    get('plot').replaceChildren(graph, axis);
  }

  function stat(label, fraction, value) {
    const row = document.createElement('div');
    row.className = 'stat';
    const name = document.createElement('span'), text = document.createElement('span');
    name.append(label);
    text.textContent = value;
    const bar = svg('svg', { viewBox: '0 0 100 8', preserveAspectRatio: 'none', 'aria-hidden': true });
    bar.append(svg('rect', { width: fraction * 100, height: 8, rx: 1 }));
    row.append(name, bar, text);
    return row;
  }

  function draw(view, end) {
    const { page, zone, minutes } = view;
    const rows = Array.from({ length: minutes }, (_, i) => sample(end - minutes + i));
    const total = rows.reduce((sum, r) => sum + r.records, 0);
    const datagrams = rows.reduce((sum, r) => sum + r.datagrams, 0);
    const clock = FlowView.formatter(zone, { hour: '2-digit', minute: '2-digit' });
    const day = FlowView.formatter(zone, { month: 'short', day: 'numeric' });
    const time = t => clock.format(t * FlowView.minute);
    const stamp = t => (minutes >= 1440 ? day.format(t * FlowView.minute) + ' · ' : '') + time(t);
    get('traffic').hidden = page === 'collector';
    get('details').hidden = page === 'collector';
    get('receipt').textContent = stamp(end);
    get('datagrams').textContent = count(datagrams);
    get('strip').replaceChildren(...Array.from({ length: Math.min(60, minutes) }, () => document.createElement('i')));
    get('coverage').textContent = count(minutes) + ' of ' + count(minutes) + ' minute windows received';
    const list = get('rows');
    if (page !== 'collector') {
      get('total').textContent = count(total);
      preview(rows, minutes >= 4320 ? t => day.format(t * FlowView.minute) : stamp);
      rows.sort((a, b) => b.value - a.value);
      const peak = rows[0];
      get('peak').textContent = 'Peak ' + rate(peak.value) + ' at ' + stamp(peak.t);
      get('drill').hidden = page === 'investigate';
      const span = Math.min(5, minutes);
      const stop = Math.min(end, Math.max(end - minutes + span, peak.t + 3));
      get('drill').href = FlowView.link({ ...view, page: 'investigate', minutes: span, end: stop });
      if (page === 'investigate') {
        get('breakdown-title').textContent = 'Busiest minutes';
        get('basis').textContent = 'Ranked by decoded records';
        list.replaceChildren(...rows.slice(0, 10).map(row =>
          stat(stamp(row.t), row.value / peak.value, count(row.records) + ' records')));
        return;
      }
    }
    get('breakdown-title').textContent = 'Field coverage';
    get('basis').textContent = 'Share of ' + count(total) + ' decoded records';
    list.replaceChildren(...[['IPv4 address', .79], ['IPv6 address', .18], ['Interface ID', .93], ['VLAN ID', .62]]
      .map(([name, ratio]) => {
        const n = Math.floor(total * ratio);
        return stat(name, n / total, percent(n, total) + ' · ' + count(n));
      }));
  }
  return { draw };
})();
