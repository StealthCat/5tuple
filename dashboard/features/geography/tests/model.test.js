'use strict';
const test = require('node:test'),
  assert = require('node:assert/strict');
const { project } = require('../model');
const c = {
  side: 'dst',
  family: 4,
  country: { id: 'DE' },
  asn: { id: 'AS64512' },
  type: 'mapped',
  records: 1,
  reported: 1,
  bytes: '18446744073709551615'
};
const cells = [
  c,
  { ...c, family: 6, bytes: '2' },
  { ...c, side: 'src' },
  { ...c, type: 'unmapped', country: null, reported: 0, bytes: null }
];
test('one side per record, partial metadata and exact byte sums', () => {
  const v = project({ cells }, { metric: 'bytes' });
  assert.equal(v.countries[0].bytes, 18446744073709551617n);
  assert.equal(v.countries[0].records, 2);
  assert.equal(v.networks[0].records, 3);
  assert.equal(v.excluded.unmapped, 1);
  assert.equal(v.all.reported, 2);
});
test('filters intersect across both rankings and pivots', () => {
  const v = project({ cells }, { family: 6, country: 'DE', asn: 'AS64512' });
  assert.deepEqual(v.countries[0].cells, [cells[1]]);
  assert.deepEqual(v.networks[0].cells, [cells[1]]);
  assert.equal(project({ cells }, { side: 'src' }).all.records, 1);
  assert.equal(project({ cells }, { country: 'CA' }).all.bytes, null);
});
