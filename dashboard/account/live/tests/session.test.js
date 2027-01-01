'use strict';
const { test } = require('node:test'), assert = require('node:assert/strict');
const FlowSession = require('../session.js');
const VIEW = { name: 'synthetic-viewer', role: 'viewer', permissions: ['read_summary'], idle_ends_utc: '2026-12-01T14:30:00Z', ends_utc: '2026-12-02T02:00:00Z' };
const answer = (status, body, headers) => new Response(status === 204 ? null : typeof body === 'string' ? body : JSON.stringify(body), { status, headers });
function client(reply, options) { const calls = []; return { calls, api: FlowSession.create({ fetch: async (path, o) => { calls.push({ path, ...o }); return reply(path, o); }, ...options }) }; }

test('fixed same-origin requests, and the password only in the sign-in body', async () => {
  const { api, calls } = client((p, o) => o.method === 'DELETE' ? answer(204) : answer(200, VIEW));
  assert.equal((await api.signIn('synthetic-viewer', 'synthetic password 1')).data.name, 'synthetic-viewer'); await api.read(); await api.activity(); assert.deepEqual(await api.signOut(), { ok: true, data: null });
  assert.deepEqual(calls.map(c => [c.method, c.path, c.body]), [['POST', '/api/session', '{"name":"synthetic-viewer","password":"synthetic password 1"}'], ['GET', '/api/session', undefined], ['POST', '/api/session/activity', undefined], ['DELETE', '/api/session', undefined]]);
  for (const c of calls) assert.deepEqual([c.mode, c.credentials, c.cache, c.redirect, c.referrerPolicy], ['same-origin', 'same-origin', 'no-store', 'error', 'no-referrer']);
});
test('every failure has a kind and never repeats input', async () => {
  for (const [status, kind, login] of [[400, 'invalid'], [401, 'signed_out', 'refused'], [403, 'blocked'], [413, 'invalid'], [429, 'throttled'], [502, 'unavailable'], [503, 'unavailable'], [504, 'timeout'], [404, 'broken'], [500, 'broken'], [302, 'broken']]) {
    const { api } = client(() => answer(status, { error: 'x' }, { 'Retry-After': '60' }));
    assert.deepEqual(await api.read(), { ok: false, kind, retryAfter: 60 });
    const r = await api.signIn('someone', 'a secret'); assert.equal(r.kind, login ?? kind); assert.doesNotMatch(JSON.stringify(r), /someone|secret/);
  }
  for (const wait of ['-1', 'soon', 'Infinity']) assert.equal((await client(() => answer(429, {}, { 'Retry-After': wait })).api.read()).retryAfter, null);
  assert.equal((await client(() => { throw new TypeError('network'); }).api.read()).kind, 'offline');
  const alive = setTimeout(() => {}, 5000); // the client's own timer does not keep Node running
  assert.equal((await client((p, o) => new Promise((_, no) => o.signal.addEventListener('abort', () => no(o.signal.reason))), { timeout: 20 }).api.signIn('a', 'b')).kind, 'timeout'); clearTimeout(alive);
  const stop = new AbortController(); stop.abort(); assert.equal((await client((p, o) => { o.signal.throwIfAborted(); }).api.read(stop.signal)).kind, 'superseded');
});
test('an answer that is not a session is never taken for one', async () => {
  for (const bad of ['<html>', null, {}, [], { ...VIEW, role: 'owner' }, { ...VIEW, name: 1 }, { ...VIEW, permissions: 'all' }, { ...VIEW, ends_utc: 'later' }, { ...VIEW, idle_ends_utc: null }]) assert.equal((await client(() => answer(200, bad)).api.read()).kind, 'broken');
  assert.equal((await client(() => answer(200, {})).api.signOut()).kind, 'broken'); // only 204 confirms a sign-out
});
