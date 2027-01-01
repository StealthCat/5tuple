'use strict';
const { randomUUID } = require('node:crypto');
const { parse } = require('../../integrations/geo/local');

// Called only on a bounded, already authorized v1 page set. Keep the index on the trusted side.
function snapshot(provider, { flows, range, partial = true }) {
  if (!Array.isArray(flows) || flows.length > 5000) throw Error('Invalid snapshot size');
  const cells = new Map(),
    members = new Map(),
    seen = new Set();
  for (const { id, flow } of flows) {
    if (!id || seen.has(id) || ![4, 6].includes(flow.family)) throw Error('Invalid snapshot row');
    seen.add(id);
    for (const side of ['src', 'dst']) {
      const s = flow[side + '_addr'];
      const hit =
        parse(s)?.width === (flow.family === 4 ? 32 : 128) ? provider.lookup(s) : { type: 'unknown' };
      const { country = null, asn = null, type } = hit;
      const key = JSON.stringify([side, flow.family, country?.id, asn?.id, type]);
      if (!cells.has(key)) {
        const ref = randomUUID();
        cells.set(key, {
          ref,
          side,
          family: flow.family,
          country,
          asn,
          type,
          records: 0,
          bytes: null,
          reported: 0
        });
        members.set(ref, []);
      }
      const cell = cells.get(key);
      cell.records++;
      members.get(cell.ref).push(id);
      if (typeof flow.bytes_delta === 'string' && /^(0|[1-9]\d*)$/.test(flow.bytes_delta)) {
        cell.bytes = String(BigInt(cell.bytes || 0) + BigInt(flow.bytes_delta));
        cell.reported++;
      }
    }
  }
  const metadata = {};
  for (const kind of ['country', 'asn']) {
    const { state, version, issued, expires } = provider.status(kind);
    metadata[kind] = { state, version, issued, expires };
  }
  return {
    summary: {
      metadata,
      range: { from_utc: range.from_utc, to_utc: range.to_utc },
      partial,
      cells: [...cells.values()]
    },
    resolve(refs) {
      if (!refs.length || refs.length > cells.size || refs.some((ref) => !members.has(ref)))
        throw Error('Invalid or expired selection');
      return [...new Set(refs.flatMap((ref) => members.get(ref)))];
    },
    clear() {
      members.clear();
    }
  };
}
module.exports = { snapshot };
