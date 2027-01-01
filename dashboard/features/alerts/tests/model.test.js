'use strict';
const test = require('node:test'), assert = require('node:assert/strict');
const M = require('../model.js'), V = require('../../../shell/view.js'), Mock = require('./mock.js'), all = require('./fixtures.js'), seed = { ...all.list, previews: all.previews };
const now = Date.parse(seed.now_utc), day = { from: now - 864e5, to: Infinity };
const byRule = s => seed.incidents.find(x => x.rule_id.endsWith(s)), decode = byRule('a1'), stall = byRule('b1'), spike = byRule('c1');
const ids = (f, range = day, list = seed.incidents, t = now) => M.select(list, { ...M.defaults, ...f }, range, t).rows.map(x => x.rule_id.slice(-2));

test('filters by state, severity, source and time', () => {
  assert.deepEqual(ids({}), ['a1', 'b1']);
  assert.deepEqual(ids({ show: 'resolved' }), ['c1', 'b2']);
  assert.deepEqual(ids({ show: 'all', source: stall.source_id }), ['b1', 'b2']);
  assert.deepEqual(ids({ severity: 'critical' }), ['b1']);
  assert.deepEqual(ids({ severity: 'warning' }), ['a1']);
  const critical = [{ ...stall, severity: 'critical', phase: 'active', opened_utc: '2026-12-01T10:00:00Z' }, decode];
  assert.deepEqual(ids({}, day, critical), ['b1', 'a1']); // severity before age
});
test('an incident counts when any part overlaps, and open ones outside are counted', () => {
  const at = t => Date.parse('2026-12-01T' + t + ':00Z'), pick = (a, b) => M.select(seed.incidents, { ...M.defaults, show: 'all' }, { from: at(a), to: at(b) }, now);
  assert.deepEqual(pick('12:45', '12:46').rows.map(x => x.id), [spike.id]);
  assert.deepEqual(pick('12:51', '13:20').rows, []); // ranges exclude their end, and so do incidents
  assert.equal(pick('12:00', '13:00').outside, 2);
});
test('duplicates keep the newest revision, separate incidents stay', () => {
  const old = { ...stall, revision: 1, phase: 'active' }, again = { ...stall, id: 'f'.repeat(32) };
  for (const list of [[old, stall, again], [stall, old, again]]) assert.deepEqual(M.dedupe(list).map(x => [x.id, x.phase]), [[stall.id, 'acknowledged'], [again.id, 'acknowledged']]);
});
test('a snooze ends exactly at its time and never hides recovery', () => {
  const x = { ...decode, snoozed_until_utc: '2026-12-01T14:30:00Z' }, until = Date.parse(x.snoozed_until_utc);
  assert.equal(M.status(x, until - 1), 'snoozed');
  assert.equal(M.status(x, until), 'active');
  assert.equal(M.status({ ...x, phase: 'acknowledged' }, until), 'acknowledged');
  assert.equal(M.status({ ...x, phase: 'resolved' }, until - 1), 'resolved');
});
test('a rule that cannot judge is never shown as healthy', () => {
  assert.deepEqual(seed.rules.map(r => M.rule(r, now).state), ['open', 'blocked', 'open', 'blocked', 'watching', 'maintenance', 'maintenance']);
  assert.match(M.rule(seed.rules[3], now).text, /No recent data/); // the evaluator still says "below threshold"
  assert.notEqual(M.rule(seed.rules[5], Date.parse('2026-12-01T15:00:00Z')).state, 'maintenance');
});
test('stale at more than three minutes', () => {
  const end = Date.parse(seed.evaluated_through_utc);
  assert.equal(M.stale(seed, end + 180000), false);
  assert.equal(M.stale(seed, end + 180001), true);
  assert.equal(M.stale({ evaluated_through_utc: null }, now), true);
});
test('the pivot covers the incident and survives the shell address', () => {
  const p = M.pivot(spike, now);
  assert.deepEqual([p.page, new Date((p.end - p.minutes) * 6e4).toISOString(), new Date(p.end * 6e4).toISOString()], ['overview', '2026-12-01T12:35:00.000Z', '2026-12-01T12:56:00.000Z']);
  for (const x of seed.incidents) {
    const view = { zone: 'Europe/Berlin', ...M.pivot(x, now) };
    assert.deepEqual(V.parse(V.link(view)), view);
    assert.ok(view.end <= Math.floor(now / 6e4));
    assert.ok(!V.link(view).includes(x.source_id) && !V.link(view).includes(x.id));
  }
  assert.equal(M.pivot(decode, now).page, 'collector');
  assert.equal(M.pivot(spike, now, 30), null); // expired
  assert.equal(M.pivot(decode, now, 20).minutes, 19); // clipped to what is stored
  const old = { ...decode, started_utc: '2026-10-01T00:00:00Z' };
  assert.ok(V.parse(V.link({ zone: 'UTC', ...M.pivot(old, now) })).end);
});
test('opening evidence survives an acknowledgment', () => {
  assert.equal(M.opening(stall).value, 480);
  assert.equal(M.opening(decode).window.missing_template, '40');
  assert.equal(M.opening({ timeline: [] }), null);
});
const key = (r, t, h) => seed.previews[JSON.stringify([r, t, h])];
test('previews agree with the recorded incidents and explain what they cannot judge', () => {
  const p = key(decode.rule_id, .2, 600);
  assert.deepEqual(p.spans, [{ from_utc: decode.opened_utc, to_utc: null }]);
  assert.equal(p.missing_seconds, 1800);
  assert.deepEqual(key(stall.rule_id, 180, 300).spans, [{ from_utc: stall.opened_utc, to_utc: null }]);
  assert.equal(key(decode.rule_id, .05, 0).spans.length, 2);
  assert.equal(key(decode.rule_id, .5, 0).spans.length, 0);
  assert.deepEqual([key(seed.rules[1].id, 3, 300).status, key(seed.rules[1].id, 3, 300).reason], ['unavailable', 'unknown sampling']);
  assert.equal(key(seed.rules[6].id, 3, 300).status, 'insufficient');
});
test('mock: a viewer can read but not change, and learns nothing from a denial', async () => {
  const m = Mock.create(all, { role: 'viewer' }), before = JSON.stringify(m.data);
  const list = await m.alerts();
  assert.deepEqual(list.data.can, { triage: false, rules: false });
  const real = { id: decode.id, revision: decode.revision, action: 'acknowledge' };
  const answers = [await m.act(real), await m.act({ ...real, id: 'f'.repeat(32) }), await m.maintain({ source_id: decode.source_id, until_utc: null }), await m.preview({}), await m.change({})];
  for (const a of answers) assert.deepEqual(a, { ok: false, kind: 'denied', retryAfter: null });
  assert.equal(JSON.stringify(m.data), before);
  assert.deepEqual([...new Set(m.audit.map(a => a.target))], ['']);
  m.state.role = null;
  assert.equal((await m.alerts()).kind, 'signed_out');
});
test('mock: only one of two concurrent acknowledgments applies', async () => {
  const m = Mock.create(all), body = { id: decode.id, revision: decode.revision, action: 'acknowledge' };
  const [a, b] = await Promise.all([m.act(body), m.act(body)]);
  assert.deepEqual([a.ok, b.kind], [true, 'changed']);
  assert.equal(m.data.incidents.find(x => x.id === decode.id).timeline.filter(t => t.to === 'acknowledged').length, 1);
  assert.equal((await m.act({ ...body, action: 'snooze', until_utc: '2026-12-01T15:00:00Z' })).kind, 'changed');
  assert.equal((await m.act({ ...body, revision: decode.revision + 1, action: 'snooze', until_utc: '2026-12-03T15:00:00Z' })).kind, 'invalid');
});
test('mock: audit events hold only fixed fields and opaque ids', async () => {
  const m = Mock.create(all);
  await m.act({ id: decode.id, revision: decode.revision, action: 'snooze', until_utc: '2026-12-01T15:00:00Z' });
  await m.act({ id: decode.id, revision: 99, action: 'marker-16.invalid' });
  await m.maintain({ source_id: '192.0.2.1', until_utc: 'marker-16.invalid' });
  await m.change({ rule_id: decode.rule_id, revision: 99, threshold: .5, hold_seconds: 0 });
  assert.equal(m.audit.length, 4);
  for (const a of m.audit) assert.deepEqual(Object.keys(a), ['at_utc', 'actor', 'action', 'result', 'reason', 'target']);
  assert.doesNotMatch(JSON.stringify(m.audit), /192\.0\.2|marker|threshold|15:00/);
});

const Client = require('../client.js'), answer = (status, body, headers = {}) => new Response(typeof body === 'string' ? body : JSON.stringify(body), { status, headers });
test('client: fixed results, and never an exception or input in an error', async () => {
  const seen = [], ask = async (reply, run = c => c.act({ id: 'marker-16' })) => run(Client.create({ fetch: async (...a) => { seen.push(a); return typeof reply === 'function' ? reply(a[1]) : reply; } }));
  for (const [status, body, kind] of [[400, {}, 'invalid'], [401, {}, 'signed_out'], [403, {}, 'denied'], [409, { error: 'changed' }, 'changed'], [409, { error: 'maintenance' }, 'maintenance'], [503, {}, 'unavailable'], [504, {}, 'timeout'], [500, {}, 'broken'], [200, '<html>', 'broken'], [200, 'null', 'broken']])
    assert.deepEqual(await ask(answer(status, body)), { ok: false, kind, retryAfter: null });
  assert.equal((await ask(answer(429, {}, { 'Retry-After': '7' }))).retryAfter, 7);
  assert.equal((await ask(() => { throw new TypeError('marker'); })).kind, 'offline');
  assert.equal((await ask(s => new Promise((_, no) => s.signal.addEventListener('abort', () => no(s.signal.reason))), c => { const a = new AbortController(); setTimeout(() => a.abort(), 5); return c.alerts(a.signal); })).kind, 'superseded');
  assert.deepEqual(await ask(answer(200, { a: 1 }), c => c.alerts()), { ok: true, data: { a: 1 } });
  for (const [path, o] of seen) { assert.match(path, /^\/api\/alerts(\/actions)?$/); assert.deepEqual([o.mode, o.credentials, o.cache, o.redirect], ['same-origin', 'same-origin', 'no-store', 'error']); }
});
