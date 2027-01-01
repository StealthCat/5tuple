'use strict';
const demo = (() => {
  const { labels, cells, matches, ...meta } = GeoSample;
  const expanded = cells.map(([side, family, type, code, id, records, bytes, reported], i) => ({
    ref: 'example-' + i,
    side,
    family,
    type,
    country: labels.country[code],
    asn: labels.asn[id],
    records,
    bytes,
    reported
  }));
  const page = GeoExplorer.create(document.querySelector('main'), {
    pivot(refs) {
      const result = document.querySelector('#pivot');
      const rows = expanded.filter((c) => refs.includes(c.ref));
      result.textContent = 'Synthetic flow selection · ' + GeoRanking.total(rows).records + ' records';
      const list = document.createElement('ol');
      for (const row of rows) {
        for (const id of matches[expanded.indexOf(row)].split(' ')) {
          const li = document.createElement('li');
          li.textContent = id + ' · IPv' + row.family;
          list.append(li);
        }
      }
      result.append(list);
      result.focus();
    }
  });
  const mode = document.querySelector('#provider');
  function refresh() {
    const data = structuredClone({ ...meta, cells: expanded });
    document.querySelector('#pivot').textContent = '';
    if (['absent', 'stale'].includes(mode.value)) {
      for (const kind of ['country', 'asn']) {
        data.metadata[kind].state = mode.value;
        for (const cell of data.cells) {
          cell[kind] = null;
          if (cell.type === 'mapped') cell.type = 'unmapped';
        }
      }
    }
    page.draw(data, { map: mode.value !== 'list' });
  }
  document
    .querySelector('main')
    .addEventListener('change', () => document.querySelector('#pivot').replaceChildren());
  mode.onchange = refresh;
  refresh();
  return page;
})();
