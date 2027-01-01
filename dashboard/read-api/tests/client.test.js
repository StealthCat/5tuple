'use strict';
const { test } = require('node:test'), assert = require('node:assert/strict');
const FlowApi = require('../client.js');
const json = (body, status = 200, headers = {}) => async () => new Response(typeof body === 'string' ? body : JSON.stringify(body), { status, headers });
const hang = (url, o) => new Promise((_, no) => { const t = setTimeout(() => {}, 2000); o.signal.addEventListener('abort', () => { clearTimeout(t); no(o.signal.reason); }); });

test('client: each failure has one plain kind and no detail', async () => {
  for (const [status, kind] of [[401, 'signed_out'], [403, 'denied'], [410, 'expired'], [429, 'throttled'], [503, 'unavailable'], [504, 'timeout'], [400, 'broken'], [500, 'broken']])
    assert.deepEqual(await FlowApi.create({ fetch: json({ error: '192.0.2.1' }, status) }).status(), { ok: false, kind, retryAfter: null });
  assert.equal((await FlowApi.create({ fetch: json({}, 429, { 'Retry-After': '5' }) }).status()).retryAfter, 5);
  for (const bad of ['<html>', '', 'null', '7']) assert.equal((await FlowApi.create({ fetch: json(bad) }).status()).kind, 'broken');
  assert.equal((await FlowApi.create({ fetch: async () => { throw new TypeError('no route to 192.0.2.1'); } }).status()).kind, 'offline');
});

test('client: a cancelled request is not a slow one', async () => {
  const c = FlowApi.create({ fetch: hang, timeout: 20 }), stop = new AbortController(), cancelled = c.status(stop.signal);
  stop.abort();
  assert.equal((await cancelled).kind, 'superseded');
  assert.equal((await c.status(new AbortController().signal)).kind, 'timeout');
});

test('client: fixed same-origin paths, searches only in the body', async () => {
  const seen = [], c = FlowApi.create({ fetch: async (url, o) => { seen.push([url, o]); return new Response('{}'); } });
  await c.status(); await c.rankings({ filter: { address: ['192.0.2.1'] } });
  assert.deepEqual(seen.map(([u, o]) => o.method + ' ' + u), ['GET /api/v1/status', 'POST /api/v1/rankings/query']);
  assert.match(seen[1][1].body, /192\.0\.2\.1/);
  for (const [, o] of seen) assert.deepEqual([o.mode, o.credentials, o.cache, o.redirect, o.referrerPolicy], ['same-origin', 'same-origin', 'no-store', 'error', 'no-referrer']);
});

test('latest: a late answer never counts, even if its source ignores the cancel', async () => {
  const jobs = FlowApi.latest(), applied = [], open = [];
  const start = name => jobs.run(async (signal, still) => { await new Promise(done => open.push({ signal, done })); if (still()) applied.push(name); });
  const a = start('A'), b = start('B');
  assert.ok(open[0].signal.aborted && !open[1].signal.aborted);
  open[1].done(); await b; assert.equal(jobs.busy, false);
  open[0].done(); await a;
  assert.deepEqual(applied, ['B']);
  const c = start('C'); jobs.stop(); open[2].done(); await c;
  assert.deepEqual(applied, ['B']);
});

test('clock: follows the server and elapsed time only', () => {
  let ticks = 5000;
  const c = FlowApi.clock(() => ticks);
  assert.equal(c.now(), null);
  c.set('2026-12-01T14:00:20Z'); ticks += 60000;
  assert.equal(new Date(c.now()).toISOString(), '2026-12-01T14:01:20.000Z');
  c.set('nonsense'); ticks += 1000;
  assert.equal(new Date(c.now()).toISOString(), '2026-12-01T14:01:21.000Z');
});
