'use strict';
// Entry point: preview.html from disk, with synthetic answers. --update refreshes the screenshots.
const { chromium } = require('playwright'), assert = require('node:assert/strict'), path = require('node:path'), fs = require('node:fs');
const url = require('node:url').pathToFileURL(path.resolve(__dirname, '../preview.html')).href, shots = process.argv.includes('--update') && path.resolve(__dirname, '../screenshots');
if (shots) fs.mkdirSync(shots, { recursive: true });
const checks = [], check = (name, run) => checks.push([name, run]);
let browser;
async function open({ init, width = 1280, scheme = 'light', ...more } = {}) {
  const ctx = await browser.newContext({ viewport: { width, height: 900 }, colorScheme: scheme, reducedMotion: 'reduce', ...more }), p = await ctx.newPage();
  p.setDefaultTimeout(8000); p.problems = [];
  p.on('pageerror', e => p.problems.push(e.message)); p.on('console', m => p.problems.push(m.text()));
  p.on('request', r => { if (!r.url().startsWith('file:')) p.problems.push('request to ' + r.url()); });
  if (init) await p.addInitScript(init);
  await p.goto(url); await p.waitForSelector('#networks h2'); return p;
}
const done = async p => { assert.deepEqual(p.problems, []); await p.context().close(); };
const shot = async (p, name) => { if (shots) await p.screenshot({ path: path.join(shots, name + '.png'), fullPage: true }); };
const fits = async p => assert.ok(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'page scrolls sideways');
const text = p => p.innerText('#networks'), all = p => p.evaluate(() => document.getElementById('networks').textContent);
const click = (p, name) => p.getByRole('button', { name, exact: true }).click();
const settled = p => p.waitForFunction(() => document.querySelector('#networks h2') && !document.querySelector('#networks .fw-loading'));
const counted = `window.calls = []; window.previewApi = a => ({ ...a, flows: b => { calls.push(b); return window.reply ? window.reply(b, a) : a.flows(b); } });`;

for (const [width, scheme, file] of [[1280, 'light', 'desktop-light'], [1280, 'dark', 'desktop-dark'], [768, 'light'], [390, 'light'], [390, 'dark', 'phone-dark'], [320, 'light']]) check(`case matrix at ${width} ${scheme}`, async () => {
  const p = await open({ width, scheme });
  await p.evaluate(() => FlowUI.setTheme('system'));
  assert.equal(await p.evaluate(() => getComputedStyle(document.body).backgroundColor),
    scheme === 'light' ? 'rgb(243, 246, 246)' : 'rgb(8, 19, 39)');
  await fits(p);
  assert.equal(await p.locator('.nw-grid').isVisible(), width > 620);
  assert.equal(await p.locator('.nw-pairs tbody tr').count(), 12);
  const t = await text(p);
  for (const s of ['Coverage is partial', 'quiet time or missing data', 'listed for two networks', '22 records', 'never reaches the gateway', 'not scaled up', 'does not update by itself']) assert.ok(t.includes(s), s);
  assert.ok(!t.includes('Not loaded') && !t.includes('· partial'));
  if (file) await shot(p, file); await done(p);
});
check('exact numbers, unreported is not zero', async () => {
  const p = await open(); await click(p, 'Clients → Servers');
  const t = await p.innerText('.nw-detail');
  assert.ok(t.includes('18,455,751,272,964,293,634 from 6 of 7 records')); assert.ok(t.includes('nested inside')); await p.keyboard.press('Escape');
  const row = name => p.locator('.nw-pairs tr', { hasText: name }).innerText();
  assert.match(await row('Cameras → Outside'), /Not reported/); assert.match(await row('Outside listed networks → Clients'), /0 B/);
  assert.match(await p.locator('.nw-matrix tr', { hasText: 'Servers' }).last().innerText(), /Not visible/);
  await p.selectOption('#nw-measure', 'records'); assert.match(await text(p), /add up to 22 records\./);
  await p.locator('.nw-gaps summary').click(); assert.match(await text(p), /2026-12-01 13:10 – 2026-12-01 13:14 · no record/); await done(p);
});
check('keyboard, focus and a private hand-over', async () => {
  const p = await open(), b = p.getByRole('button', { name: 'Clients → Servers', exact: true });
  // The dialog closes before its queued close handler restores focus. Let that
  // handler run before checking focus or replacing the opener with the VLAN view.
  async function dismiss(action) {
    const signal = await p.evaluateHandle(() => {
      const dialog = document.querySelector('dialog[open]');
      const controller = new AbortController();
      const state = { controller, closed: false };
      dialog.addEventListener('close', () => { state.closed = true; }, { once: true, signal: controller.signal });
      return state;
    });
    try {
      await action();
      await p.waitForFunction(state => state.closed, signal, { timeout: 3000 });
    } finally {
      await signal.evaluate(state => state.controller.abort());
      await signal.dispose();
    }
  }
  await b.focus(); await p.keyboard.press('Enter');
  await dismiss(() => p.keyboard.press('Escape'));
  assert.ok(await b.evaluate(n => n === document.activeElement));
  await p.keyboard.press('Enter');
  await dismiss(() => click(p, 'Open in flow list'));
  const o = await p.evaluate(() => ({ opened, kept: JSON.stringify([location.href, document.title, history.state, { ...localStorage }, { ...sessionStorage }]) }));
  assert.deepEqual(o.opened.filter, { src_addr: ['192.0.2.0/24', '2001:db8:10::/48'], dst_addr: ['198.51.100.0/24', '2001:db8:20::/64'] });
  assert.equal(o.opened.source, null); assert.match(o.opened.reason, /^Shows more than the chosen networks\./);
  assert.doesNotMatch(o.opened.reason + o.kept, /192\.0|2001:|Clients/);
  await p.selectOption('#nw-by', 'vlan'); assert.equal(await p.evaluate(() => document.activeElement.id), 'nw-by'); await done(p);
});
check('VLAN tags: per source, nothing filled in, no directional link', async () => {
  const p = await open(); await p.selectOption('#nw-by', 'vlan'); const t = await text(p);
  for (const s of ['VLAN 10 · source 0001', 'VLAN 10 · source 0002', 'VLAN 0 (no VLAN named)', 'Nothing is filled in']) assert.ok(t.includes(s), s);
  await fits(p); await click(p, 'VLAN 10 · source 0001 → VLAN 20 · source 0001');
  assert.match(await p.innerText('.nw-detail'), /cannot filter VLAN tags/); assert.equal(await p.getByRole('button', { name: 'Open in flow list' }).count(), 0); await done(p);
});
check('no filter offered for unknown or conflicting', async () => {
  const p = await open();
  for (const n of ['Conflicting → Servers', 'Unknown → Unknown']) { await click(p, n); assert.equal(await p.getByRole('button', { name: 'Open in flow list' }).count(), 0); await p.keyboard.press('Escape'); }
  await done(p);
});
check('listing networks: nothing assumed, refused whole, text only, no new request', async () => {
  const p = await open({ init: counted + `window.previewList = '';` });
  assert.ok((await text(p)).includes('No networks listed yet')); assert.ok(!(await text(p)).includes('What crossed')); await shot(p, 'no-list');
  await p.getByRole('button', { name: 'List networks' }).click();
  assert.equal(await p.evaluate(() => document.activeElement.id), 'nw-list');
  await p.fill('#nw-list', 'Good = 192.0.2.0/24\nBad = 198.51.100.7/24'); await click(p, 'Use this list');
  const e = await p.innerText('#nw-list-error'); assert.match(e, /Line 2 .*host bits/); assert.ok(!e.includes('198.51'));
  assert.ok((await text(p)).includes('No networks listed yet'));
  await p.fill('#nw-list', '<img src onerror> = 192.0.2.0/24\nServers = 198.51.100.0/24'); await click(p, 'Use this list');
  assert.ok((await text(p)).includes('<img src onerror>')); assert.equal(await p.locator('#networks img').count(), 0);
  assert.equal(await p.evaluate(() => calls.length), 1); await click(p, 'Edit networks'); assert.match(await p.inputValue('#nw-list'), /Servers/);
  await p.keyboard.press('Escape'); await p.evaluate(() => handoff.clear()); assert.equal(await all(p), '');
  await p.evaluate(() => show()); await settled(p); assert.ok((await text(p)).includes('No networks listed yet')); await done(p);
});
for (const state of ['disabled', 'not_permitted', 'unavailable']) check('detail ' + state + ' never asks for flows', async () => {
  const p = await open({ init: `window.previewApi = a => ({ status: async () => ({ ok: true, data: { capabilities: { flows: '${state}' } } }), flows: () => { window.leaked = true; },
    windows: async () => ({ ok: true, data: { coverage: { state: 'partial' }, totals: { windows: 60, counts: { records: '18446744073709551617', vlan: '5', interfaces: '9' } } } }) })` });
  assert.ok(!await p.evaluate(() => window.leaked)); const t = await text(p);
  assert.ok(t.includes('18,446,744,073,709,551,617') && t.includes('partial')); assert.ok(!/Clients|Servers|192\.0/.test(await all(p))); if (state === 'disabled') await shot(p, 'summary-only'); await done(p);
});
check('a live range is not read again each minute; Refresh reads the newest', async () => {
  const p = await open({ init: counted }); const end = await p.evaluate(() => Date.parse(calls[0].range.to_utc) / 60000);
  await p.evaluate(e => { page.draw({ minutes: 60, end: null }, e + 1); page.draw({ minutes: 60, end: null }, e + 2); }, end);
  assert.equal(await p.evaluate(() => calls.length), 1); await click(p, 'Refresh'); await settled(p);
  assert.equal(await p.evaluate(() => Date.parse(calls[1].range.to_utc) / 60000), end + 2);
  await p.evaluate(() => show(30)); await settled(p); assert.equal(await p.evaluate(() => calls.length), 3); await done(p);
});
check('filters from the flow list: shown, removable, unusable ones never sent', async () => {
  const p = await open({ init: counted });
  await p.evaluate(() => { handoff.set({ filter: { protocol: [6] }, source: 'x' }); show(); }); await settled(p);
  assert.deepEqual(await p.evaluate(() => calls.at(-1).filter), { protocol: [6] }); let t = await text(p); assert.ok(t.includes('match the filter') && t.includes('Protocol') && t.includes('All sources'));
  await click(p, 'Remove the filter'); await settled(p); assert.equal(await p.evaluate(() => calls.at(-1).filter), undefined);
  const n = await p.evaluate(() => { handoff.set({ filter: { secret: ['x'] } }); show(); return calls.length; }); await settled(p);
  assert.ok((await text(p)).includes('cannot be used here')); assert.equal(await p.evaluate(() => calls.length), n); await done(p);
});
check('a partial answer: early stop, marks and the part not loaded', async () => {
  const p = await open({ init: counted });
  await p.evaluate(() => { window.reply = async (b, a) => { const d = structuredClone((await a.flows(b)).data), at = b.cursor ? 11 : 0;
    if (b.cursor) await new Promise(r => { window.release = r; });
    d.flows = d.flows.slice(at, at + 11); d.totals.records = '33'; d.totals.bytes.value = String(BigInt(d.totals.bytes.value) + 100n); d.totals.bytes.reported_records = '30'; d.next_cursor = 'after ' + (at + 11); return { ok: true, data: d }; }; });
  await click(p, 'Refresh'); await p.getByText('11 of 33 records').waitFor(); await click(p, 'Stop and show these'); await p.evaluate(() => release()); await settled(p);
  const t = await text(p); for (const s of ['Newest 22 of 33 records', 'Not loaded: 11 records with 100 B', 'From and to · partial', 'Networks · partial', 'All directions · partial', 'Loaded lines add up']) assert.ok(t.includes(s), s);
  assert.match(await p.innerText('.nw-classes'), /Not loaded\s+100 B · 11 records/);
  await click(p, 'Cameras → Servers'); assert.match(await p.innerText('.nw-detail'), /did not load/); await p.keyboard.press('Escape'); await shot(p, 'partial'); await done(p);
});
check('refused, too long and contradictory answers', async () => {
  const p = await open({ init: counted });
  await p.evaluate(() => { window.reply = async () => ({ ok: false, kind: 'unavailable' }); }); await click(p, 'Refresh'); await settled(p);
  assert.match(await text(p), /not answering, or this range holds too many records/);
  await p.evaluate(() => { window.reply = null; }); await p.getByRole('link', { name: 'Show the newest 30 min' }).click(); await p.getByText('What crossed a boundary').waitFor();
  assert.deepEqual(await p.evaluate(() => calls.at(-1).range), { from_utc: '2026-12-01T13:30:00Z', to_utc: '2026-12-01T14:00:00Z' });
  const n = await p.evaluate(() => calls.length); await p.evaluate(() => show(10080)); await settled(p); assert.match(await text(p), /at most 24 hours/); assert.equal(await p.evaluate(() => calls.length), n);
  await p.evaluate(() => { window.reply = async (b, a) => { const d = structuredClone((await a.flows(b)).data); d.totals.records = '3'; return { ok: true, data: d }; }; show(20); }); await settled(p);
  assert.match(await text(p), /could not be read, so nothing is shown/); assert.ok(!/Clients/.test(await all(p))); await done(p);
});
check('no coverage and no match are different', async () => {
  const p = await open({ init: counted });
  await p.evaluate(() => { const zero = { value: null, reported_records: '0' }; window.cover = 'none'; window.reply = async (b, a) => { const d = structuredClone((await a.flows(b)).data);
    d.flows = []; d.totals = { records: '0', bytes: zero, packets: zero }; d.coverage.state = window.cover; return { ok: true, data: d }; }; });
  await click(p, 'Refresh'); await settled(p); assert.match(await text(p), /Traffic is unknown/);
  await p.evaluate(() => { window.cover = 'complete'; }); await click(p, 'Refresh'); await settled(p); assert.match(await text(p), /No records observed/); await done(p);
});
for (const kind of ['signed_out', 'denied']) check(kind + ' clears everything, once', async () => {
  const p = await open({ init: counted }); await click(p, 'Clients → Servers'); await p.keyboard.press('Escape');
  await p.evaluate(k => { handoff.set({ filter: { protocol: [6] } }); window.reply = async () => ({ ok: false, kind: k }); show(); }, kind); await settled(p);
  assert.ok(!/Clients|192\.0/.test(await all(p))); assert.deepEqual(await p.evaluate(() => handoff.get().filter), {});
  const n = await p.evaluate(() => calls.length); assert.equal(await p.getByRole('link', { name: 'Sign in' }).count(), kind === 'signed_out' ? 1 : 0); assert.equal(n, 2);
  await p.evaluate(() => { const e = Date.parse('2026-12-01T14:01:00Z') / 60000; page.draw({ minutes: 60, end: null }, e); }); assert.equal(await p.evaluate(() => calls.length), n); await done(p);
});
// The service answers each status with window.access. Flow and summary requests are kept with their answers in the test's hands.
const access = `window.access = 'available'; window.calls = []; window.summaries = 0; window.previewApi = a => ({ status: async () => window.access === '401' ? { ok: false, kind: 'signed_out' } : { ok: true, data: { capabilities: { flows: window.access } } },
  flows: b => { calls.push(b); return a.flows(b); }, windows: async () => { window.summaries++; if (window.hold) await new Promise(r => { window.release = r; });
    return { ok: true, data: { coverage: { state: 'complete' }, totals: { windows: 1, counts: { records: '7', vlan: '5', interfaces: '9' } } } }; } });`;
async function withEdits(p) { // a list changed by hand and a private filter
  await click(p, 'Edit networks'); await p.fill('#nw-list', 'Secret lab = 192.0.2.0/24\nServers = 198.51.100.0/24'); await click(p, 'Use this list');
  await p.evaluate(() => { handoff.set({ filter: { protocol: [6] }, source: 'x', device: '192.0.2.10', reason: 'why' }); show(50); }); await settled(p);
  assert.match(await text(p), /Secret lab/); assert.deepEqual(await p.evaluate(() => calls.at(-1).filter), { protocol: [6] });
}
const seeAccess = (p, state, minutes) => p.evaluate(([s, m]) => { window.access = s; show(m); }, [state, minutes]);
for (const state of ['not_permitted', 'disabled']) check('withdrawn (' + state + ') and granted again: nothing private comes back', async () => {
  const p = await open({ init: access }); await withEdits(p); const n = await p.evaluate(() => calls.length);
  await seeAccess(p, state, 40); await p.getByText('With a VLAN field').waitFor();
  assert.doesNotMatch(await all(p), /Secret|Servers|Clients|192\.0/); assert.equal(await p.evaluate(() => calls.length), n); // summary only
  const empty = { filter: {}, source: null, device: null, reason: '' }, kept = () => p.evaluate(() => { const { lost, ...rest } = handoff.get(); return rest; });
  assert.deepEqual(await kept(), empty);
  await seeAccess(p, 'available', 30); await p.getByText('No networks listed yet').waitFor();
  assert.deepEqual(await kept(), empty); assert.equal(await p.evaluate(() => calls.at(-1).filter), undefined); assert.doesNotMatch(await all(p), /Secret|Clients/);
  await click(p, 'List networks'); assert.equal(await p.inputValue('#nw-list'), ''); await p.keyboard.press('Escape');
  await p.goBack(); await p.evaluate(() => show(20)); await settled(p); assert.deepEqual(await kept(), empty); await done(p); // nor through history
});
// Every filter the page gets from the hand-over is watched. After a clear and a garbage collection none may be left.
for (const how of ['another page', 'not_permitted', 'disabled', '401']) check('no copy of a filter stays in memory: ' + how, async () => {
  const p = await open({ init: access }), cdp = await p.context().newCDPSession(p);
  await p.evaluate(() => { window.calls = { push() {} }; window.seen = []; const get = handoff.get; handoff.get = () => { const h = get(); if (Object.keys(h.filter).length) seen.push(new WeakRef(h.filter)); return h; };
    handoff.set({ filter: { protocol: [6] } }); show(50); });
  await settled(p); await click(p, 'Clients → Servers'); await p.keyboard.press('Escape');
  const left = async () => { await cdp.send('HeapProfiler.collectGarbage'); return p.evaluate(() => seen.filter(r => r.deref()).length); };
  assert.ok(await left() > 0); // in use, so the check can see it
  if (how === 'another page') await p.evaluate(() => handoff.clear()); else await seeAccess(p, how, 40);
  if (how === 'another page') assert.equal(await all(p), ''); else await p.getByText(how === '401' ? 'You are signed out' : 'With a VLAN field').waitFor();
  await p.waitForTimeout(50); assert.equal(await left(), 0);
  if (how === 'another page') { await seeAccess(p, 'not_permitted', 40); await p.getByText('With a VLAN field').waitFor(); }
  await done(p);
});
check('a late summary does not replace a newer answer', async () => {
  const p = await open({ init: access }); await withEdits(p); await p.evaluate(() => { window.hold = true; });
  await seeAccess(p, 'not_permitted', 40); await p.waitForFunction(() => window.release);
  await seeAccess(p, 'available', 30); await p.getByText('No networks listed yet').waitFor();
  await p.evaluate(async () => { release(); await new Promise(r => setTimeout(r, 50)); });
  assert.match(await text(p), /No networks listed yet/); assert.doesNotMatch(await all(p), /With a VLAN field|Summary access/); await done(p);
});
check('an outage keeps the list and the filter', async () => {
  const p = await open({ init: access }); await withEdits(p);
  await seeAccess(p, 'unavailable', 40); await p.getByText('With a VLAN field').waitFor(); assert.doesNotMatch(await all(p), /Secret|192\.0/);
  await seeAccess(p, 'available', 30); await p.getByText('What crossed a boundary').waitFor(); assert.match(await text(p), /Secret lab/);
  assert.deepEqual(await p.evaluate(() => calls.at(-1).filter), { protocol: [6] }); await done(p);
});
for (const state of ['not_permitted', '401']) check('a live page drops its detail within a minute of losing access: ' + state, async () => {
  const p = await open({ init: access }); await withEdits(p); await click(p, 'Secret lab → Servers'); const n = await p.evaluate(() => calls.length);
  const tick = s => p.evaluate(s => { window.access = s; window.tock = (window.tock ?? Date.parse('2026-12-01T14:00:00Z') / 60000) + 1; page.draw({ minutes: 50, end: null }, window.tock); }, s);
  await tick('available'); await tick('unavailable'); await p.waitForTimeout(50); assert.match(await all(p), /Secret lab/);
  await tick(state); await p.getByText(state === '401' ? 'You are signed out' : 'With a VLAN field').waitFor();
  assert.doesNotMatch(await all(p), /Secret|192\.0/); assert.equal(await p.locator('dialog[open]').count(), 0); assert.deepEqual(await p.evaluate(() => handoff.get().filter), {});
  const s = await p.evaluate(() => window.summaries); await tick(state); await p.waitForTimeout(50); assert.equal(await p.evaluate(() => window.summaries), s); assert.equal(await p.evaluate(() => calls.length), n); await done(p);
});
check('a late answer after leaving changes nothing', async () => {
  const p = await open({ init: counted });
  await p.evaluate(async () => { window.reply = async (b, a) => { await new Promise(r => { window.release = r; }); return a.flows(b); }; show(30); while (!window.release) await new Promise(r => setTimeout(r, 5)); page.leave(); release(); await new Promise(r => setTimeout(r, 50)); });
  assert.equal(await all(p), ''); await done(p);
});
check('a busy service is asked again after its wait', async () => {
  const p = await open({ init: `window.n = 0; window.previewApi = a => { const busy = f => async (...x) => window.n++ % 2 ? f(...x) : { ok: false, kind: 'throttled', retryAfter: 0.01 }; return { ...a, status: busy(a.status), flows: busy(a.flows) }; }` });
  await p.waitForSelector('.nw-pairs'); assert.equal(await p.evaluate(() => window.n), 4); await done(p);
});
check('forced colors', async () => { const p = await open({ forcedColors: 'active' }); await fits(p); await done(p); });

// The page in the real live shell. Every request is answered here; anything unexpected fails.
check('live shell: navigation, hand-over, Back, and sign-out on another page', async () => {
  const root = path.resolve(__dirname, '../../..'), origin = 'https://flowwatch.test', fixture = require('../../../pages/flows/tests/fixtures.json'), M = require('./matrix.js');
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 900 }, reducedMotion: 'reduce', timezoneId: 'UTC', locale: 'en-US' }), p = await ctx.newPage();
  const bodies = [], problems = []; let out = false, held = null;
  p.setDefaultTimeout(8000); p.on('pageerror', e => problems.push(e.message)); await p.clock.setFixedTime(new Date('2026-12-01T14:00:20Z'));
  await p.route('**/*', async route => {
    const r = route.request(), u = new URL(r.url()), name = u.pathname;
    if (u.origin !== origin || u.search) { problems.push('unexpected ' + r.url()); return route.abort(); }
    if (name.startsWith('/api/')) {
      if (out) return route.fulfill({ status: 401, json: { error: 'sign_in_required' } });
      if (name === '/api/v1/status') return route.fulfill({ json: { ...fixture.status, capabilities: { ...fixture.status.capabilities, flows: 'available' } } });
      if (name !== '/api/v1/flows/query') return route.fulfill({ status: 503, json: { error: 'unavailable' } });
      const b = r.postDataJSON(); bodies.push(b); const mine = held; if (mine) { mine.arrived.resolve(); await mine.reply.promise; }
      await route.fulfill({ json: { ...M.response, range: b.range } }).catch(() => {}); return mine?.answered.resolve(); // a page that stopped its request takes no answer
    }
    const file = path.join(root, name); if (!file.startsWith(root + path.sep) || !fs.existsSync(file)) { problems.push('missing ' + name); return route.abort(); }
    return route.fulfill({ path: file });
  });
  const nav = name => p.locator('.fw-nav').getByRole('link', { name, exact: true }).click(), end = Date.parse(M.response.range.to_utc) / 60000;
  const clean = async () => assert.doesNotMatch(await p.evaluate(() => JSON.stringify([location.href, document.title, history.state, { ...localStorage }, { ...sessionStorage }])), /192\.0|2001:|198\.51|Clients/);
  await p.goto(origin + '/shell/live.html#page=networks&minutes=60&zone=UTC&end=' + end); await p.getByText('No networks listed yet').waitFor();
  assert.deepEqual(await p.locator('.fw-nav a').allInnerTexts(), ['Overview', 'Investigate', 'Devices', 'Networks', 'Conversations', 'Protocols', 'Alerts', 'Collector']);
  assert.equal(await p.innerText('h1'), 'Networks'); assert.equal(await p.locator('.fw-nav [aria-current]').innerText(), 'Networks'); assert.deepEqual(bodies.at(-1).range, M.response.range);
  await click(p, 'List networks'); await p.fill('#nw-list', M.text); await click(p, 'Use this list'); await p.getByText('What crossed a boundary').waitFor();
  for (const width of [1280, 768, 390, 320]) { await p.setViewportSize({ width, height: 900 }); await fits(p); if (width === 1280) await shot(p, 'live'); }
  await p.setViewportSize({ width: 1280, height: 900 });
  await click(p, 'Cameras → Servers'); await click(p, 'Open in flow list'); await p.locator('.flow-message').filter({ hasText: 'observed records' }).waitFor();
  assert.deepEqual(bodies.at(-1).filter, { src_addr: ['192.0.2.128/26', '2001:db8:10:20::/64'], dst_addr: ['198.51.100.0/24', '2001:db8:20::/64'] });
  assert.match(await p.innerText('#flows'), /Shows more than the chosen networks/); assert.equal(await all(p), ''); assert.ok(await p.evaluate(() => document.getElementById('networks').hidden)); await clean();
  await nav('Networks'); await p.getByText('match the filter from the flow list').waitFor(); assert.ok(bodies.at(-1).filter.src_addr); // one selection for all pages
  await p.goBack(); await p.locator('.flow-message').filter({ hasText: 'observed records' }).waitFor();
  await p.goBack(); await p.getByText('What crossed a boundary').waitFor(); assert.equal(bodies.at(-1).filter, undefined); await clean(); // the list survived
  const within = (promise, what) => { let timer; return Promise.race([promise, new Promise((_, no) => { timer = setTimeout(() => no(Error('Timed out: ' + what)), 8000); })]).finally(() => clearTimeout(timer)); };
  held = { arrived: Promise.withResolvers(), reply: Promise.withResolvers(), answered: Promise.withResolvers() };
  try {
    const before = bodies.length; await click(p, 'Refresh'); await within(held.arrived.promise, 'the refresh asks for flows'); assert.equal(bodies.length, before + 1); await p.getByText('Loading networks').first().waitFor();
    out = true; await nav('Investigate'); await p.locator('.flow-message').filter({ hasText: 'Signed out' }).waitFor();
  } finally { held.reply.resolve(); }
  await within(held.answered.promise, 'the late answer'); held = null; await p.waitForTimeout(50); // time for it to do harm
  assert.equal(await all(p), ''); await nav('Networks'); await p.getByRole('link', { name: 'Sign in' }).waitFor(); assert.ok(!/Clients|192\.0/.test(await all(p)));
  out = false; await nav('Overview'); await nav('Networks'); await p.getByText('No networks listed yet').waitFor(); // the list went with the session
  await p.unrouteAll({ behavior: 'ignoreErrors' }); assert.deepEqual(problems, []); await ctx.close();
});

(async () => {
  browser = await chromium.launch({ executablePath: process.env.FW_BROWSER }); let failed = 0; const queue = checks.slice();
  await Promise.all(Array.from({ length: 4 }, async () => { for (let c; (c = queue.shift());) try { await c[1](); console.log('ok   ' + c[0]); } catch (e) { failed++; console.log('FAIL ' + c[0] + '\n     ' + e.message.split('\n').slice(0, 6).join('\n     ')); } }));
  await browser.close(); console.log(`${checks.length - failed} of ${checks.length} passed`); process.exitCode = failed ? 1 : 0;
})();
