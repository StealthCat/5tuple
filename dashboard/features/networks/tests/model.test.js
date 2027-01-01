'use strict';
const test = require('node:test'), assert = require('node:assert/strict'), net = require('node:net');
const N = require('../model.js'), M = require('./matrix.js');
const config = N.configure(M.config);
const at = (agg, from, to) => agg.cells.find(c => c.from === from && c.to === to)?.totals;
const flat = t => [t.records, t.bytes.value, t.bytes.reported, t.packets.value, t.packets.reported].map(String).join(' ');
const shuffle = (list, seed) => list.map((x, i) => [(i * 7919 + seed * 104729) % 1009, x]).sort((a, b) => a[0] - b[0]).map(x => x[1]);

test('every case lands where the matrix says', () => {
  for (const [i, [name, from, to]] of M.cases.entries()) {
    const [cell] = N.aggregate([M.rows[i]], 'network', config).cells;
    assert.deepEqual([cell.from, cell.to], [from, to], name);
    // Per record, because rounding errors of two large values can cancel in a sum.
    const sent = M.rows[i].flow.bytes_delta;
    assert.equal(cell.totals.bytes.value, sent === undefined ? null : BigInt(sent), name);
  }
});

test('hand-computed totals, beyond 2^64', () => {
  const agg = N.aggregate(M.rows, 'network', config);
  // records, bytes, reported, packets, reported
  assert.equal(flat(at(agg, 'n0', 'n2')), '7 18455751272964293634 6 15 6');
  assert.equal(flat(at(agg, 'n2', 'n0')), '1 5000 1 20 1');
  assert.equal(flat(at(agg, 'n1', 'n2')), '2 301 2 4 2');
  assert.equal(flat(at(agg, 'n1', 'outside')), '1 null 0 3 1');
  assert.equal(flat(at(agg, 'outside', 'n0')), '1 0 1 0 1');
  assert.equal(flat(at(agg, 'conflict', 'n2')), '2 170 2 2 2');
  assert.equal(flat(agg.totals), '22 18455751272964300846 20 65 20');
  assert.equal(at(agg, 'n0', 'outside').nat, 1n);
  assert.deepEqual(agg.why, { claimed_twice: 1n, vlan_differs: 1n, absent: 1n, unknown: 1n, unsupported: 1n, group: 2n, link_local: 1n });
});

test('totals reconcile once in every view, in any order, with repeats', () => {
  for (const by of ['network', 'vlan', 'interface']) {
    const want = N.aggregate(M.rows, by, config);
    const left = N.remainder(M.response.totals, want.totals);
    assert.equal(flat(left), '0 null 0 null 0', by);
    for (let seed = 1; seed < 20; seed++) {
      const got = N.aggregate(shuffle([...M.rows, ...M.rows.slice(3, 9)], seed), by, config);
      for (const c of want.cells) assert.deepEqual(at(got, c.from, c.to), c.totals);
      assert.equal(got.cells.length, want.cells.length);
    }
    // Sent over all endpoints equals received, and both plus within is everything.
    const sent = N.sum(want.ends.map(e => e.sent)), received = N.sum(want.ends.map(e => e.received)), within = N.sum(want.ends.map(e => e.within));
    assert.deepEqual(sent, received);
    assert.deepEqual(N.sum([sent, within]), want.totals);
    for (const e of want.ends) assert.deepEqual(e.total, N.sum(want.cells.filter(c => c.from === e.key || c.to === e.key).map(c => c.totals)));
  }
  const classes = N.crossings(N.aggregate(M.rows, 'network', config));
  assert.deepEqual(Object.values(classes).map(t => t.records), [11n, 3n, 1n, 1n, 6n]);
  assert.deepEqual(N.sum(Object.values(classes)), N.aggregate(M.rows, 'network', config).totals);
});

test('VLANs are reported evidence, per exporter, and never filled in from a prefix', () => {
  const agg = N.aggregate(M.rows, 'vlan', config), vlan = (s, v) => s + ':' + v;
  assert.equal(at(agg, vlan(M.A, 10), vlan(M.A, 20)).records, 1n);
  assert.equal(at(agg, vlan(M.B, 20), vlan(M.B, 10)).records, 1n);
  assert.equal(at(agg, vlan(M.A, 0), vlan(M.A, 20)).bytes.value, 11n);
  assert.equal(at(agg, 'unknown', 'unsupported').records, 1n);
  assert.equal(at(agg, 'absent', 'absent').records, 14n);
});

test('folding keeps every sum', () => {
  const agg = N.aggregate(M.rows, 'network', config), small = N.fold(agg, 2, 'bytes');
  assert.equal(small.folded, 2);
  assert.deepEqual(N.sum(small.cells.map(c => c.totals)), agg.totals);
  assert.deepEqual(small.ends.find(e => e.key === 'n0').sent, N.sum(agg.cells.filter(c => c.from === 'n0' && c.to !== 'n0').map(c => c.totals)));
  assert.equal(N.fold(agg, 8, 'bytes').folded, 0);
});

test('configuration is refused whole, except claims that become conflicts', () => {
  const code = list => { const c = N.configure(list); return c.ok ? 'ok' : c.errors[0].code; };
  const one = (prefix, more) => [{ label: 'x', prefixes: [prefix], ...more }];
  for (const p of ['192.0.2.1/24', '192.0.2.0', '192.0.2.0/33', '192.0.02.0/24', '::ffff:192.0.2.0/120', 'fe80::%1/64', '2001:db8::/129', '1::2::/64', '', null]) assert.equal(code(one(p)), 'bad_prefix', String(p));
  for (const p of ['fe80::/64', '224.0.0.0/8', '127.0.0.0/8', '::1/128']) assert.equal(code(one(p)), 'not_a_network', p);
  for (const v of [0, 4095, '10', 1.5]) assert.equal(code(one('192.0.2.0/24', { vlan: v })), 'bad_vlan');
  assert.equal(code([...one('192.0.2.0/24'), ...one('198.51.100.0/24')]), 'label_used_twice');
  assert.equal(code([{ label: 'a\u202eb', prefixes: ['192.0.2.0/24'] }]), 'bad_label');
  assert.deepEqual(config.notices, [{ entry: 4, code: 'claimed_twice', other: 3 }]);
  assert.equal(N.configure([{ label: 'x', prefixes: ['2001:db8::/32', '2001:DB8:0::/32'] }]).notices[0].code, 'repeated');
  for (const [prefix, address] of [['0.0.0.0/0', '203.0.113.9'], ['192.0.2.7/32', '192.0.2.7'], ['2001:db8::7/128', '2001:db8:0:0::7'], ['::/0', '2001:db8::1']])
    assert.ok(N.configure(one(prefix)).match(N.parseAddress(address)), prefix);
});

test('a typed list gives the same networks, and errors name their line', () => {
  const list = text => N.parseList(text), ok = N.configure(list(M.text + '\r\n\n').list);
  assert.deepEqual(ok.networks, N.configure(M.config).networks);
  assert.deepEqual(list('\nA = 192.0.2.0/24\n\nB = 198.51.100.0/24, vlan 7').lines, [2, 4]);
  assert.equal(N.configure(list('').list).networks.length, 0);
  for (const [line, code] of [['192.0.2.0/24', 'bad_label'], ['A =', 'bad_prefix'], ['A = VLAN 3', 'no_prefix'], ['A = 192.0.2.1/24', 'bad_prefix'], ['A = 192.0.2.0/24,', 'bad_prefix'],
    ['A = 192.0.2.0/24, VLAN x', 'bad_vlan'], ['A = 192.0.2.0/24, VLAN 4095', 'bad_vlan'], ['A = 192.0.2.0/24, VLAN 1, VLAN 2', 'bad_vlan'], ['A = B = 192.0.2.0/24', 'bad_prefix']])
    assert.equal(N.configure(list(line).list).errors?.[0].code, code, line);
});
test('addresses agree with Node for valid and broken text', () => {
  const list = ['0.0.0.0', '255.255.255.255', '1.2.3', '1.2.3.256', '01.2.3.4', '::', '::1', '1::', '2001:db8::1:2', '1:2:3:4:5:6:7:8', '1:2:3:4:5:6:7::', '1:2:3:4:5:6:7:8::', '1:2:3:4:5:6:7',
    ':::', '1:::2', '12345::', 'g::', '::1.2.3.4', '1:2:3:4:5:6:1.2.3.4', '1.2.3.4::', ' ::1', '::1 ', ''];
  for (const a of list) assert.equal(N.parseAddress(a)?.family ?? 0, net.isIP(a), JSON.stringify(a));
  assert.equal(N.parseAddress('::ffff:192.0.2.1'), null);
});

// The read API filter rules, written a second time as an independent check.
function serverFilter(filter, { flow }) {
  const inside = (list, a) => !list || N.parseAddress(a) !== null && list.some(p => { const b = new net.BlockList(), [n, l] = p.split('/'); b.addSubnet(n, +l, net.isIP(n) === 6 ? 'ipv6' : 'ipv4'); return b.check(a, net.isIP(a) === 6 ? 'ipv6' : 'ipv4'); });
  return inside(filter.src_addr, flow.src_addr) && inside(filter.dst_addr, flow.dst_addr);
}
test('a drill-down never misses a record of its cell, and says when it shows more', () => {
  const agg = N.aggregate(M.rows, 'network', config);
  let wide = 0;
  for (const c of agg.cells) {
    const p = N.pivot(c.from, c.to, config, 'available');
    if (!p.filter) { assert.ok(['unknown', 'conflict', 'outside'].includes(p.why)); continue; }
    const shown = M.rows.filter(r => serverFilter(p.filter, r)), mine = M.cases.flatMap(([, f, t], i) => f === c.from && t === c.to ? [M.rows[i]] : []);
    for (const r of mine) assert.ok(shown.includes(r));
    if (shown.length > mine.length) { wide++; assert.ok(p.wider.length, c.from + c.to); }
  }
  assert.ok(wide > 0);
  assert.deepEqual(N.pivot('n1', 'n1', config, 'available').wider, []);
  assert.deepEqual(N.pivot('n0', 'n2', config, 'available').wider, ['nested', 'vlan']);
  assert.equal(N.pivot('n1', 'n2', config, 'available', { src_addr: ['192.0.2.1'] }).why, 'already_filtered');
  for (const state of ['disabled', 'not_permitted', 'unavailable']) assert.deepEqual(N.pivot('n1', 'n1', config, state), { filter: null, why: 'access' });
});

test('broken answers stop, without repeating their content', () => {
  const bad = flow => () => N.aggregate([{ id: 'x', source_id: M.A, flow }], 'network', config);
  for (const v of [5, '-1', '01', '1e3', '']) assert.throws(bad({ bytes_delta: v }), { message: 'broken counter' });
  assert.throws(bad({ src_addr: '192.0.2.999' }), e => !e.message.includes('192'));
  const got = N.aggregate(M.rows, 'network', config).totals;
  assert.equal(N.remainder({ ...M.response.totals, records: '21' }, got), null);
  assert.equal(N.remainder({ ...M.response.totals, bytes: { value: '5', reported_records: '20' } }, got), null);
  assert.equal(N.remainder({ ...M.response.totals, records: '30', bytes: { ...M.response.totals.bytes, reported_records: '19' } }, got), null);
});

test('paging: bounded, one snapshot, one restart, nothing partial', async () => {
  const pages = (n, { breakAt, totals = () => ({ records: '1' }) } = {}) => {
    const api = { calls: 0, async flows(body) {
      const i = body.cursor ? +body.cursor : 0; api.calls++;
      if (api.calls === breakAt) return { ok: false, kind: 'expired' };
      return { ok: true, data: { flows: Array.from({ length: 200 }, (_, k) => ({ id: 'r' + (i * 200 + k) })), totals: totals(api.calls), next_cursor: i + 1 < n ? String(i + 1) : null } };
    } };
    return api;
  };
  let api = pages(3), r = await N.collect(api, {});
  assert.deepEqual([r.rows.length, r.complete, api.calls], [600, true, 3]);
  api = pages(99); r = await N.collect(api, {});
  assert.deepEqual([r.rows.length, r.complete, api.calls], [5000, false, 25]);
  let asked = 0; const stuck = { flows: async () => { assert.ok(++asked < 5, 'asks for ever'); return { ok: true, data: { flows: [{ id: 'same' }], totals: { records: '42' }, next_cursor: 'same' } }; } };
  assert.deepEqual([await N.collect(stuck, {}), asked], [{ ok: false, kind: 'broken' }, 2]); // the same page again and again
  asked = 0; const idle = { flows: async b => { const r = await stuck.flows(b); r.data.next_cursor = 'token ' + asked; return r; } };
  assert.deepEqual([await N.collect(idle, {}), asked], [{ ok: false, kind: 'broken' }, 2]); // also under a new token each time
  // A token that comes back is a circle, also when every page has new records. Each step is the next token or a failure.
  const walk = async steps => {
    const sent = []; let n = 0, options = { ask: N.patient({ wait: async () => {} }) };
    const api = { async flows(body) { const step = steps[sent.push(body.cursor ?? null) - 1]; assert.notEqual(step, undefined, 'asked too often'); return step?.kind ? { ok: false, ...step } : { ok: true, data: { flows: [{ id: 'new' + n++ }], totals: { records: '9' }, next_cursor: step } }; } };
    const r = await N.collect(api, {}, options); return [r.ok ? r.rows.length : r, sent];
  };
  const broken = { ok: false, kind: 'broken' }, busy1 = { kind: 'throttled', retryAfter: 1 }, gone = { kind: 'expired' };
  assert.deepEqual(await walk(['A', 'A', null]), [broken, [null, 'A']]);
  assert.deepEqual(await walk(['A', 'B', 'A', null]), [broken, [null, 'A', 'B']]);
  assert.deepEqual(await walk(['A', 'B', 'C', null]), [4, [null, 'A', 'B', 'C']]);
  assert.deepEqual(await walk(['A', busy1, 'B', null]), [3, [null, 'A', 'A', 'B']]); // the same request again after a short refusal
  assert.deepEqual(await walk(['A', 'B', gone, 'A', 'B', null]), [3, [null, 'A', 'B', null, 'A', 'B']]); // the one restart begins anew
  assert.deepEqual(await walk(['A', gone, 'A', 'A', null]), [broken, [null, 'A', null, 'A']]);
  api = pages(3, { breakAt: 2 }); r = await N.collect(api, {});
  assert.deepEqual([r.rows.length, api.calls], [600, 5]);
  api = pages(3, { totals: n => ({ records: String(n) }) }); r = await N.collect(api, {});
  assert.deepEqual(r, { ok: false, kind: 'expired' });
  assert.equal(api.calls, 4); // one restart only
  const sized = (total, script = []) => { const api = { bodies: [], async flows(b) {
    api.bodies.push(b); const s = script.shift(); if (s) return s;
    const at = b.cursor ? +b.cursor : 0, n = Math.min(200, total - at);
    return { ok: true, data: { flows: Array.from({ length: n }, (_, k) => ({ id: 'r' + (at + k) })), totals: { records: String(total) }, next_cursor: at + n < total ? String(at + n) : null } };
  } }; return api; };
  for (const [total, rows, complete, calls] of [[4999, 4999, true, 25], [5000, 5000, true, 25], [5001, 5000, false, 25]]) {
    api = sized(total); r = await N.collect(api, {});
    assert.deepEqual([r.rows.length, r.complete, api.bodies.length], [rows, complete, calls], String(total));
  }
  const waits = [], wait = async s => { waits.push(s); }, busy = { ok: false, kind: 'throttled', retryAfter: 2 };
  api = sized(600, [null, busy]); r = await N.collect(api, {}, { ask: N.patient({ wait }) });
  assert.deepEqual([r.rows.length, waits, api.bodies[1].cursor, api.bodies[2].cursor], [600, [2], '200', '200']); // same page again
  api = sized(600, Array(7).fill(busy)); r = await N.collect(api, {}, { ask: N.patient({ wait }) });
  assert.deepEqual([r.kind, api.bodies.length], ['throttled', 6]);
  let pagesRead = 0; api = sized(5001); r = await N.collect(api, {}, { progress: () => { pagesRead++; }, halt: () => pagesRead === 2 });
  assert.deepEqual([r.rows.length, r.complete], [400, false]);
  for (const kind of ['unavailable', 'denied', 'signed_out']) { api = sized(600, [null, { ok: false, kind }]); assert.deepEqual(await N.collect(api, {}), { ok: false, kind }); }
  const stop = new AbortController(); api = pages(3); stop.abort();
  assert.equal((await N.collect(api, {}, { signal: stop.signal })).kind, 'superseded');
});
