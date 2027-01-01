'use strict';
// Synthetic, globally shaped numbers exercise the normal exclusions. No site IPs or lookup calls.
const { create } = require('../../integrations/geo/local');
const { snapshot } = require('./snapshot');
const countries = [
  ['US', 'United States', 38, -98],
  ['BR', 'Brazil', -12, -51],
  ['DE', 'Germany', 51, 10],
  ['ZA', 'South Africa', -30, 25],
  ['IN', 'India', 21, 79],
  ['JP', 'Japan', 36, 138],
  ['AU', 'Australia', -25, 134],
  ['CA', 'Canada', 57, -110]
];
const db = (kind) => ({
  kind,
  version: 'sample-7',
  license: 'Synthetic test only',
  issued: '2026-11-01',
  expires: '2027-01-01',
  entries: []
});
function example(mode = 'current') {
  const country = db('country'),
    asn = db('asn'),
    flows = [];
  const add = (src_addr, dst_addr, family, bytes_delta) =>
    flows.push({ id: 'sample-' + (flows.length + 1), flow: { src_addr, dst_addr, family, bytes_delta } });
  countries.forEach(([code, name, lat, lon], i) => {
    const n = [32, 20, 25, 9, 15, 18, 12, 6][i];
    for (const family of [4, 6]) {
      const prefix =
        family === 4 ? [40 + i, 97, 201].join('.') + '.' : '2a' + (16 + i).toString(16) + ':abcd:1::';
      const cidr = prefix + (family === 4 ? '0/24' : '/64');
      country.entries.push({ cidr, code, name, lat, lon });
      const j = (i + family) % 4;
      asn.entries.push({ cidr, asn: 64512 + j, name: ['Aster', 'Cedar', 'Dune', 'Fir'][j] + ' Lab' });
      for (let k = 0; k < (family === 4 ? n : Math.ceil(n / 3)); k++) {
        const a = prefix + (k + 1),
          b = family === 4 ? '10.0.0.1' : 'fd00::1';
        add(k % 4 ? b : a, k % 4 ? a : b, family, k % 7 ? String(1024 * (n + k)) : undefined);
      }
    }
  });
  add('10.0.0.2', '192.0.2.1', 4, '0');
  add('10.0.0.2', undefined, 4);
  add('10.0.0.2', [51, 77, 123, 111].join('.'), 4, '777');
  const provider = create(
    { country: mode === 'absent' ? null : country, asn: mode === 'absent' ? null : asn },
    mode === 'stale' ? '2027-01-02' : '2026-12-01'
  );
  return snapshot(provider, {
    flows,
    partial: true,
    range: { from_utc: '2026-12-01T13:00:00Z', to_utc: '2026-12-01T14:00:00Z' }
  });
}
module.exports = { example };
