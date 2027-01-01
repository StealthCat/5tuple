'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const M = require('../model');
const H = require('../../../read-api/handoff');

test('network boundaries, host bits, unsupported literal forms', () => {
  for (const good of ['0.0.0.0/0', '192.0.2.1', '192.0.2.128/25', '::/0', '2001:db8::/32',
    '2001:0db8:0000:0000:0000:0000:0000:0001/128', '2001:db8::192.0.2.1'])
    assert.ok(M.address(good), good);
  for (const bad of ['192.0.2.1/24', '192.0.2.0/33', '192.0.2.1/', '010.0.0.1', '::/129',
    '2001:db8::1/64', '::ffff:192.0.2.1', '::ffff:c000:201', 'fe80::1%eth0', '::/0/0', 'host.invalid'])
    assert.throws(() => M.parse('address', bad), bad);
});

test('typed v1 alternatives preserve zero and reject invalid or unsupported constraints', () => {
  const filter = { address: ['192.0.2.1', '2001:db8::1'], src_addr: ['::/0'], dst_addr: ['192.0.2.0/24'],
    direction: ['ingress', 'egress'], family: [4, 6], port: [0, 65535], src_port: [1], dst_port: [443],
    interface: [4294967295], vlan: [0, 4094], protocol: [0, 255] };
  assert.deepEqual(M.unsupported(filter), []);
  assert.deepEqual(M.parse('port', '0, 0, 1'), [0, 1]);
  for (const [k, x] of Object.entries({ port: '65536', vlan: '4095', interface: '4294967296', direction: 'out',
    protocol: '256', family: '5', src_port: '-1', dst_port: '', address: '::,'.repeat(21) }))
    assert.throws(() => M.parse(k, x));
  assert.deepEqual(M.unsupported({ vlan: ['0'], direction: [], source_id: ['private'] }), ['vlan', 'direction', 'source_id']);
  const end = Date.parse('2026-12-01T14:00Z') / 60000;
  assert.deepEqual(M.query({ minutes: 1440 }, end, {}, 'observed'), {
    range: { from_utc: '2026-11-30T14:00:00Z', to_utc: '2026-12-01T14:00:00Z' }, limit: 50, order_by: 'observed'
  });
  assert.equal(M.query({ minutes: 1441 }, end, filter, 'bytes'), null);
  assert.equal(M.query({ minutes: 1 }, end, { source: ['x'] }, 'observed'), null);
});

test('private history snapshots are independent and cleared across pages', () => {
  let n = 0, stopped = 0;
  const stack = { state: { other: 1 }, pushState(s) { this.state = s; }, replaceState(s) { this.state = s; } };
  const h = H.create(stack, () => 'id-' + ++n);
  h.restore();
  const from = { filter: { vlan: [0] }, device: '192.0.2.1', source: 'source', reason: 'nested networks' };
  h.set(from);
  const entry = stack.state;
  assert.deepEqual(entry, { other: 1, flowFilter: 'id-2' });
  h.get().filter.vlan.push(1);
  h.set({ filter: { family: [6] } });
  stack.state = entry;
  assert.deepEqual(h.restore(), { ...from, lost: false });
  h.onClear(() => stopped++);
  h.clear();
  assert.equal(stopped, 1);
  assert.deepEqual(h.restore(), { filter: {}, source: null, device: null, reason: '', lost: true });
});
