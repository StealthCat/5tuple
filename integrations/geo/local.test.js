'use strict';
const test = require('node:test'),
  assert = require('node:assert/strict');
const { create } = require('./local');
test('licensed local JSON input and redacted parse failure', () => {
  const { fromJSON } = require('./local');
  const db = fromJSON({ country: JSON.stringify(country) }, date);
  assert.equal(db.status('country').version, 'test-1');
  assert.equal(db.status('asn').state, 'absent');
  assert.throws(() => fromJSON({ country: 'private marker' }), { message: 'Invalid local geography data' });
});
const country = {
  kind: 'country',
  version: 'test-1',
  license: 'Synthetic',
  issued: '2026-01-01',
  expires: '2027-01-01',
  entries: ['0.0.0.0/0', '::/0'].map((cidr) => ({ cidr, code: 'US', name: 'United States' }))
};
const asn = {
  ...country,
  kind: 'asn',
  entries: country.entries.map(({ cidr }) => ({ cidr, asn: 64512, name: 'Sample' }))
};
const date = '2026-06-01';
test('private, reserved and malformed addresses never reach a catch-all', () => {
  const db = create({ country, asn }, date);
  for (const [type, values] of Object.entries({
    private: ['10.1.2.3', '192.168.0.1', '172.31.255.255', 'fc00::1', 'fd12::'],
    reserved: [
      '100.64.1.1',
      '127.0.0.1',
      '192.0.2.9',
      '198.18.0.1',
      '224.0.0.1',
      '255.255.255.255',
      '::1',
      '::ffff:192.0.2.1',
      '2001:db8::1',
      '3fff::1',
      '2002::1',
      'fe80::1',
      'ff00::1'
    ],
    unknown: [undefined, '', 'bad', '010.1.2.3', '1.1.1.256', 'fd12::1%if', '1::2::3']
  }))
    for (const s of values) assert.deepEqual(db.lookup(s), { type });
});
test('longest match in both families and independent sources', () => {
  const entries = ['42.97.201.0/24', '2a14:abcd:1::/64'].map((cidr) => ({
    cidr,
    code: 'DE',
    name: 'Germany'
  }));
  const db = create({ country: { ...country, entries: [...entries, ...country.entries] }, asn }, date);
  for (const ip of ['42.97.201.0', '42.97.201.255', '2A14:ABCD:1:0::a']) {
    const hit = db.lookup(ip);
    assert.equal(hit.country.id, 'DE');
    assert.equal(hit.asn.id, 'AS64512');
  }
  assert.equal(db.lookup('42.97.202.0').country.id, 'US');
  assert.equal(db.lookup('2a14:abcd:1:1::').country.id, 'US');
});
test('missing, stale and future datasets fail independently', () => {
  const ip = '42.97.201.1';
  const db = create({ country, asn: { ...asn, expires: '2028-01-01' } }, country.expires);
  assert.equal(db.status('country').state, 'stale');
  assert.equal(db.lookup(ip).country, null);
  assert.equal(db.lookup(ip).asn.id, 'AS64512');
  assert.equal(create({ country }, '2025-01-01').status('country').state, 'future');
  assert.equal(create().lookup(ip).type, 'unmapped');
});
test('invalid metadata, duplicate networks, host bits and invalid coordinates fail closed', () => {
  const first = country.entries[0];
  for (const patch of [
    { license: '' },
    { version: '' },
    { expires: '2026-02-30' },
    { entries: [first, first] },
    { entries: [{ ...first, cidr: '42.97.201.1/24' }] },
    { entries: [{ ...first, lat: 250, lon: 0 }] },
    { entries: [{ ...first, code: 'ZZ' }] }
  ])
    assert.throws(() => create({ country: { ...country, ...patch } }));
});
