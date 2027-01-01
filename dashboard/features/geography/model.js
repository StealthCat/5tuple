'use strict';
const GeoRanking = (() => {
  function total(cells) {
    let records = 0,
      reported = 0,
      bytes = 0n;
    for (const c of cells) {
      records += c.records;
      reported += c.reported;
      bytes += BigInt(c.bytes ?? 0);
    }
    return { records, reported, bytes: reported ? bytes : null };
  }
  function rank(cells, field, metric) {
    const groups = new Map();
    for (const cell of cells) {
      const value = cell[field];
      if (!value) continue;
      if (!groups.has(value.id)) groups.set(value.id, { ...value, cells: [] });
      groups.get(value.id).cells.push(cell);
    }
    return [...groups.values()]
      .map((g) => ({ ...g, ...total(g.cells) }))
      .sort((a, b) => {
        const x = a[metric] ?? -1,
          y = b[metric] ?? -1;
        return x === y ? (a.id < b.id ? -1 : 1) : x > y ? -1 : 1;
      });
  }
  function project(data, { side = 'dst', family = '', country = '', asn = '', metric = 'records' } = {}) {
    const base = data.cells.filter((c) => c.side === side && (!family || c.family === Number(family)));
    const cells = base.filter((c) => (!country || c.country?.id === country) && (!asn || c.asn?.id === asn));
    const excluded = { private: 0, reserved: 0, unknown: 0, unmapped: 0 };
    for (const c of cells) if (c.type !== 'mapped') excluded[c.type] += c.records;
    return {
      cells,
      excluded,
      all: total(cells),
      mapped: total(cells.filter((c) => c.country)),
      countries: rank(cells, 'country', metric),
      networks: rank(cells, 'asn', metric)
    };
  }
  return { project, rank, total };
})();
if (typeof module !== 'undefined') module.exports = GeoRanking;
