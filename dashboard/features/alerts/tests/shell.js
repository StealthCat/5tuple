'use strict';
// The inbox in the real live shell, with a made-up service. Started by browser.js.
const assert = require('node:assert/strict'), fs = require('node:fs'), path = require('node:path');
const service = require('./service.js'), reads = require('../../../account/live/tests/reads.js');
const root = path.join(__dirname, '../../..'), ORIGIN = 'https://flowwatch.test', SHELL = ORIGIN + '/shell/live.html', T0 = Date.parse('2026-12-01T14:00:20Z');
const TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' }, PRIVATE = /Source 0\d{3}|Decoding problems|Unusual volume|0{28}/;
const pause = ms => new Promise(r => setTimeout(r, ms));
const until = async (check, what) => { for (let i = 0; i < 240; i++) { if (await check()) return; await pause(25); } throw new Error('Timed out: ' + what); };
const DECODE = '.al-row:has-text("Decoding problems")';
// Every request the page can make, and how a person makes it.
const REQUESTS = {
  '/api/alerts': p => p.click('[data-key=refresh]'),
  '/api/alerts/actions': async p => { await p.click(DECODE); await p.click('[data-key=acknowledge]'); },
  '/api/alerts/maintenance': async p => { await p.click('[data-key=maintenance]'); await p.click('#al-dialog .fw-button--primary'); },
  '/api/alerts/preview': p => p.click('[data-key$="a1"]'),
  '/api/alerts/rules': async p => { await p.click('[data-key$="a1"]'); await p.selectOption('#al-limit', '0.05'); await p.selectOption('#al-hold', '0'); await p.waitForFunction(() => /2 alerts/.test(document.querySelector('#al-dialog').innerText)); await p.click('#al-dialog .fw-button--primary'); }
};

module.exports = async ({ browser, contrast, only, update, shots }) => {
  async function visit({ role = 'admin', on = true, page: start = 'alerts', signedIn = true, edit, hash = '&minutes=1440&zone=UTC', ...options } = {}) {
    const context = await browser.newContext({ viewport: { width: 1280, height: 900 }, locale: 'en-US', colorScheme: 'light', ...options });
    const s = Object.assign(service(role), { on, edit, signedIn, now: T0, calls: [], problems: [], open: 0 }); // open: answers still on their way
    const settled = async () => { for (let quiet = 0, i = 0; quiet < 2; i++) { if (i > 800) throw new Error('Requests never ended'); quiet = s.open ? 0 : quiet + 1; await pause(10); } };
    await context.route('**/*', async route => {
      const q = route.request(), u = new URL(q.url());
      if (u.origin !== ORIGIN) { s.problems.push('request to ' + u.origin); return route.abort(); }
      if (!u.pathname.startsWith('/api/')) { const f = path.join(root, u.pathname); return fs.existsSync(f) ? route.fulfill({ contentType: TYPES[path.extname(f)], body: fs.readFileSync(f) }) : route.fulfill({ status: 404 }); }
      const body = q.postDataJSON(); s.calls.push(q.method() + ' ' + u.pathname); s.open++;
      const a = await s.edit?.(u.pathname, body) ?? (u.pathname.startsWith('/api/alerts') ? await s.answer(u.pathname, body, s)
        : !s.signedIn ? [401, { error: 'sign_in_required' }] : u.pathname.startsWith('/api/v1/') ? [200, reads(u.pathname, body, s.now)]
          : [200, { name: 'synthetic', role, permissions: ['read_summary'], idle_ends_utc: new Date(s.now + 1800000).toISOString(), ends_utc: '2026-12-02T02:00:00Z' }]);
      await route.fulfill({ status: a[0], contentType: 'application/json', body: a[1] ? JSON.stringify(a[1]) : '' }).catch(() => {}); s.open--;
    });
    context.setDefaultTimeout(8000);
    const p = await context.newPage(); await p.clock.install({ time: s.now });
    p.on('pageerror', e => s.problems.push(e.message)); p.on('console', m => m.type() === 'error' && !/Failed to load resource/.test(m.text()) && s.problems.push(m.text()));
    await p.goto(SHELL + '#page=' + start + hash);
    const t = { p, s, context, text: () => p.innerText('#alerts'), count: call => s.calls.filter(c => c === call).length, focus: () => p.evaluate(() => document.activeElement.dataset.key ?? document.activeElement.id),
      says: re => until(async () => re.test(await p.innerText('#alerts')), String(re)), go: name => p.click('.fw-nav [data-page=' + name + ']'),
      async pass(seconds) { for (let left = seconds; left > 0; left -= 5) { const step = Math.min(left, 5) * 1000; s.now += step; await p.clock.runFor(step); await settled(); } }, // the clock waits for answers on their way,
      hold(path) { let free; const arrived = new Promise(seen => { s.edit = (at, body) => { if (at !== path) return; s.edit = null; seen(); return new Promise(go => { free = a => go(a); }); }; }); return { arrived, free: a => free(a) }; }, // null: the usual answer, made when it is let go
      fits: async what => assert.ok(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth && [...document.querySelectorAll('dialog[open]')].every(d => d.scrollWidth <= d.clientWidth + 1)), what + ' overflows') };
    if (start === 'alerts' && on && signedIn && !edit) await p.waitForSelector('.al-row');
    return t;
  }

  const tests = {
    'navigation, title, address and range controls': async open => {
      const t = await open({ page: 'overview' }), p = t.p; await p.waitForSelector('#overview .ov-page'); await p.waitForSelector('.controls:not([hidden])'); assert.equal(t.count('GET /api/alerts'), 0); // asked only when shown
      assert.deepEqual(await p.locator('.fw-nav a').allInnerTexts(), ['Overview', 'Investigate', 'Devices', 'Networks', 'Conversations', 'Protocols', 'Alerts', 'Collector']); await t.go('alerts'); await p.waitForSelector('.al-row');
      assert.deepEqual([await p.title(), await p.innerText('h1'), await t.focus(), await p.locator('.fw-nav [aria-current=page]').innerText()], ['Alerts · 5Tuple', 'Alerts', 'title', 'Alerts']);
      assert.equal(new URL(p.url()).hash, '#page=alerts&minutes=1440&zone=UTC'); assert.equal(await p.getByRole('link', { name: '5Tuple', exact: true }).count(), 1); assert.equal(await p.getByRole('link', { name: 'Account' }).count(), 1);
      await p.keyboard.press('Alt+Shift+T'); await p.selectOption('#preset', '15'); await p.click('#picker [type=submit]'); await t.says(/1 alert\b[\s\S]*1 open alert is outside this time range|0 alerts|alerts/); assert.match(p.url(), /minutes=15/);
    },
    'the offline demo has no alerts page': async open => {
      const t = await open(); await t.p.goto(ORIGIN + '/shell/index.html#page=alerts'); await t.p.waitForSelector('.fw-nav'); assert.equal(await t.p.locator('[data-page=alerts]').count(), 0); assert.equal(await t.p.innerText('h1'), 'Network overview'); assert.match(t.p.url(), /page=overview/);
    },
    'alerts that are off are neither an outage nor health': async open => {
      const t = await open({ on: false }), p = t.p; await t.says(/Alerts are off[\s\S]*not a sign of health/); assert.doesNotMatch(await t.text(), /Watching|No open alerts|unavailable/);
      await p.evaluate(() => { window.changes = 0; new MutationObserver(() => window.changes++).observe(document.querySelector('#alerts'), { childList: true, subtree: true }); });
      const before = t.count('GET /api/alerts'); await t.pass(125); assert.ok(t.count('GET /api/alerts') >= before + 2); assert.equal(await p.evaluate(() => window.changes), 0, 'not announced again');
      await p.focus('[data-key=retry]'); await p.keyboard.press('Enter'); await until(() => p.evaluate(() => window.changes > 0), 'answer to a person'); assert.equal(await t.focus(), 'retry');
      t.s.on = true; await p.click('[data-key=retry]'); await p.waitForSelector('.al-row'); t.s.on = false; await p.click(DECODE); await p.click('[data-key=acknowledge]'); await t.says(/Alerts are off/); assert.doesNotMatch(await p.content(), PRIVATE);
      const u = await open({ on: false }); await u.says(/Alerts are off/); u.s.signedIn = false; await u.p.evaluate(() => document.querySelector('[data-key=retry]').click()); await u.says(/Signed out/); // the missing route alone does not say so. A real click would also report activity and notice by that.
    },
    'a viewer sees evidence only, and an account without access sees nothing': async open => {
      const t = await open({ role: 'viewer' }); await t.p.click(DECODE); await t.says(/Measured\s+25%[\s\S]*Only an administrator/); assert.deepEqual(await t.p.locator('#alerts button').evaluateAll(n => n.map(x => x.dataset.key).filter(k => !/^0{20}/.test(k))), ['refresh', 'back']);
      const d = await open(); await d.p.evaluate(() => FlowLive.handoff.set({ filter: { address: ['192.0.2.14'] } })); await d.p.click('[data-key$="a1"]'); d.s.edit = at => at === '/api/alerts' ? [403, { error: 'forbidden' }] : undefined; await d.pass(65); await d.says(/No access[\s\S]*cannot see alerts/);
      assert.deepEqual(await d.p.evaluate(() => [FlowLive.handoff.get().filter, document.querySelectorAll('dialog[open]').length]), [{}, 0]); assert.doesNotMatch(await d.p.content(), PRIVATE); assert.equal(await d.p.locator('#alerts :is(a, button)').count(), 0);
    },
    'from an alert to its charts and back, with the filter, zone and source': async open => {
      for (const [kind, show, page] of [['Unusual volume', 'resolved', 'overview'], ['Decoding problems', 'open', 'collector']]) {
        const t = await open({ hash: '&minutes=1440&zone=Europe%2FBerlin' }), p = t.p; await p.evaluate(() => FlowLive.handoff.set({ filter: { address: ['192.0.2.14'] }, reason: 'older' }, { replace: true }));
        await p.selectOption('#al-show', show); await p.click('.al-row:has-text("' + kind + '")'); const before = p.url(); await p.click('[data-key=pivot]'); await p.waitForSelector('#' + (page === 'overview' ? page : 'health') + ':not([hidden])');
        assert.match(new URL(p.url()).hash, new RegExp('^#page=' + page + '&minutes=\\d+&zone=Europe%2FBerlin&end=\\d{8}$')); assert.equal(await t.focus(), 'title'); assert.equal(await p.textContent('#alerts'), '');
        const now = await p.evaluate(() => FlowLive.handoff.get()); assert.deepEqual([now.filter, now.reason], [{ address: ['192.0.2.14'] }, '']); await until(() => /windows/.test(t.s.calls.join()), 'charts');
        assert.doesNotMatch(await p.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, history.state, document.cookie, location.href])), /0{10}|192\.0\.2/);
        await p.goBack(); await p.waitForSelector('.al-detail'); assert.equal(p.url(), before); assert.equal(await p.inputValue('#al-show'), show); assert.match(await p.innerText('.al-detail'), new RegExp(kind)); await p.goForward(); await p.waitForSelector('#alerts', { state: 'hidden' });
      }
    },
    'the charts get the source of the alert': async open => {
      const t = await open(), bodies = []; t.s.edit = (at, body) => { if (at.endsWith('windows/query')) bodies.push(body); if (at === '/api/v1/status') { const a = reads(at, null, t.s.now); a.sources.push({ ...a.sources[0], source_id: '0'.repeat(31) + '3' }); return [200, a]; } };
      await t.p.selectOption('#al-show', 'resolved'); await t.p.click('.al-row:has-text("Unusual volume")'); await t.p.click('[data-key=pivot]'); await until(() => bodies.length, 'charts'); assert.ok(bodies.every(b => b.source_id === '0'.repeat(31) + '3'), JSON.stringify(bodies));
    },
    'asks once a minute while live and shown, never extends the session': async open => {
      const t = await open(), list = () => t.count('GET /api/alerts'); let n = list(); await t.pass(180); assert.ok(list() - n >= 2 && list() - n <= 4, 'live ' + (list() - n)); assert.equal(t.count('POST /api/session/activity'), 0);
      await t.p.evaluate(() => { Object.defineProperty(document, 'hidden', { configurable: true, get: () => true }); }); n = list(); await t.pass(125); assert.equal(list(), n, 'hidden tab');
      await t.p.evaluate(() => { delete document.hidden; document.dispatchEvent(new Event('visibilitychange')); }); await until(() => list() === n + 1, 'on coming back');
      await t.p.click('#toggle'); await pause(60); n = list(); await t.pass(125); assert.equal(list(), n, 'paused'); await t.p.click('#toggle'); await until(() => list() > n, 'resumed');
      await t.go('collector'); await pause(60); n = list(); await t.pass(125); assert.equal(list(), n, 'another page'); await t.go('alerts'); await until(() => list() === n + 1, 'back again');
    },
    'an outage keeps the list, marked, and the first load claims nothing': async open => {
      const t = await open(); t.s.edit = at => at === '/api/alerts' ? [503, { error: 'unavailable' }] : undefined; await t.pass(65); await t.says(/Could not refresh[\s\S]*may be out of date[\s\S]*Decoding problems/); t.s.edit = null; await t.pass(65); await until(async () => !/Could not refresh/.test(await t.text()), 'recovery');
      const f = await open({ edit: at => at === '/api/alerts' ? [503, { error: 'unavailable' }] : undefined }); await f.says(/Cannot load alerts[\s\S]*says nothing about your network/); f.s.edit = null; await f.p.click('[data-key=retry]'); await f.p.waitForSelector('.al-row');
    },
    'a session that ended clears everything, whichever request notices': async open => {
      await Promise.all(Object.entries(REQUESTS).map(async ([at, act]) => {
        const t = await open(), p = t.p; await p.evaluate(() => FlowLive.handoff.set({ filter: { address: ['192.0.2.14'] } })); const held = t.hold(at); if (at === '/api/alerts/rules') { await p.click('[data-key$="a1"]'); await p.keyboard.press('Escape'); }
        await act(p); await held.arrived; t.s.signedIn = false; held.free([401, { error: 'sign_in_required' }]); await t.says(/Signed out/); assert.doesNotMatch(await p.content(), PRIVATE, at);
        assert.deepEqual(await p.evaluate(() => [FlowLive.handoff.get().filter, document.querySelectorAll('dialog[open]').length, document.querySelector('#alerts > div:nth-child(2)').textContent]), [{}, 0, ''], at);
        assert.equal(await p.locator('#alerts').getByRole('link', { name: 'Sign in' }).evaluate(a => a.href), ORIGIN + '/account/live/index.html');
      }));
    },
    'sign-out in another tab during any request: gone at once, and a late answer brings nothing back': async open => {
      await Promise.all(Object.entries(REQUESTS).map(async ([at, act]) => {
        const t = await open(), p = t.p, other = await t.context.newPage(); await other.goto(ORIGIN + '/ui/gallery.html'); const held = t.hold(at); await act(p); await held.arrived;
        // The reload is held too, so what is left of the old page can be asked.
        let next; await p.route(SHELL + '**', route => new Promise(go => { next = () => { go(); return route.fallback(); }; }));
        await p.evaluate(() => { const c = new BroadcastChannel('test'); c.onmessage = e => { if (e.data !== 'look') return; dispatchEvent(new PopStateEvent('popstate')); c.postMessage([document.documentElement.outerHTML, document.querySelectorAll('dialog[open]').length, document.querySelector('#alerts').hidden]); }; });
        const look = () => other.evaluate(() => new Promise(done => { const c = new BroadcastChannel('test'); c.onmessage = e => e.data !== 'look' && done(e.data); c.postMessage('look'); }));
        await other.evaluate(() => new BroadcastChannel('flowwatch-session').postMessage(0)); await until(() => next, 'reload ' + at); const sent = t.s.calls.length, gone = async when => { const [html, dialogs, hidden] = await look(); assert.doesNotMatch(html, PRIVATE, at + when); assert.deepEqual([dialogs, hidden], [0, true], at + when); };
        await gone(' at once'); held.free(at === '/api/alerts' ? [200, t.s.list()] : null); await pause(150); await gone(' late'); assert.equal(t.s.calls.length, sent, at + ' asked again');
        t.s.signedIn = false; await next(); await until(async () => /Sign in/.test(await p.innerText('main').catch(() => '')), 'signed out'); await p.goBack().catch(() => {}); assert.doesNotMatch(await p.content(), PRIVATE);
      }));
    },
    'leaving during an action: it is applied, and its answer touches nothing': async open => {
      const t = await open(), p = t.p, held = t.hold('/api/alerts/actions'); await REQUESTS['/api/alerts/actions'](p); await held.arrived; await t.go('collector'); const lists = t.count('GET /api/alerts'); held.free(null); await pause(150); assert.equal(await p.textContent('#alerts'), ''); assert.equal(t.count('GET /api/alerts'), lists);
      await t.go('alerts'); await p.waitForSelector('.al-detail'); await until(async () => /Acknowledged/.test(await p.innerText('.al-detail')), 'applied'); assert.equal(await p.textContent('#alerts > div:nth-child(2)'), '');
      const u = await open(), late = u.hold('/api/alerts/actions'); await u.p.evaluate(() => FlowLive.handoff.set({ filter: { address: ['192.0.2.14'] } })); await REQUESTS['/api/alerts/actions'](u.p); await late.arrived; await u.go('collector'); await u.p.waitForSelector('#health:not([hidden])'); late.free([401, { error: 'sign_in_required' }]);
      await until(async () => /Sign in/.test(await u.p.innerText('#health')), 'the other page clears too'); assert.deepEqual(await u.p.evaluate(() => FlowLive.handoff.get().filter), {});
    },
    'an answer that arrives although its request was stopped changes nothing': async open => {
      const t = await open(); assert.deepEqual(await t.p.evaluate(async seed => {
        const held = [], clears = [], root = document.body.appendChild(document.createElement('div')), ask = name => () => new Promise(go => held.push([name, go])), settle = () => new Promise(r => setTimeout(r, 20)), out = {};
        const answer = async r => { held.shift()[1](r); await settle(); }, list = () => ({ ok: true, data: structuredClone(seed) }), text = () => root.innerText, names = () => held.map(h => h[0]).join();
        const inbox = AlertInbox.create(root, { api: Object.fromEntries(['alerts', 'act', 'maintain', 'preview', 'change'].map(n => [n, ask(n)])), clock: () => Date.parse(seed.now_utc), pivot() {}, handoff: { onClear: f => clears.push(f), clear: () => clears.forEach(f => f()) } });
        const clear = () => clears.forEach(f => f()), load = async () => { inbox.refresh(); await answer(list()); }, act = async () => { [...root.querySelectorAll('.al-row')].find(r => /Decoding/.test(r.innerText)).click(); root.querySelector('[data-key=acknowledge]').click(); await settle(); };
        inbox.draw({ page: 'alerts', minutes: 1440, zone: 'UTC', end: null }, Date.parse(seed.now_utc) / 6e4 | 0);
        inbox.refresh(); clear(); await answer(list()); out.list = /Signed out/.test(text()) && !/Source 0/.test(text());
        await load(); await act(); clear(); await answer({ ok: true, data: {} }); out.action = /Signed out/.test(text()) && !/Acknowledged/.test(text()) && names() === '';
        await load(); await act(); clear(); const old = held.shift()[1]; await load(); old({ ok: false, kind: 'signed_out' }); await settle(); /* the old session's refusal must not end the new one */ out.again = /Source 0/.test(text());
        root.remove(); return out;
      }, t.s.list()), { list: true, action: true, again: true });
    },
    'limits changed quickly: one preview at a time, and the last choice is shown': async open => {
      const t = await open(), p = t.p, asked = [], waiting = []; let most = 0;
      t.s.edit = async (at, body) => { if (at !== '/api/alerts/preview') return; asked.push([body.threshold, body.hold_seconds]); most = Math.max(most, waiting.length + 1); if (waiting.length) return [429, { error: 'too_many_requests' }]; await new Promise(go => waiting.push(go)); waiting.shift(); };
      const next = async n => { await until(() => asked.length === n && waiting.length, 'preview ' + n); waiting[0](); };
      await p.click('[data-key$="a1"]'); await until(() => waiting.length, 'first'); await p.selectOption('#al-limit', '0.05'); await p.selectOption('#al-hold', '0'); await pause(100); assert.equal(asked.length, 1);
      await next(1); await next(2); await p.waitForFunction(() => /2 alerts/.test(document.querySelector('#al-dialog').innerText)); assert.deepEqual([asked[1], asked.length, most], [[0.05, 0], 2, 1]);
      // The same over two dialogs: closing one does not free the service.
      await p.selectOption('#al-hold', '600'); await until(() => asked.length === 3 && waiting.length, 'third'); await p.selectOption('#al-hold', '0'); await p.keyboard.press('Escape'); await p.click('[data-key$="a1"]'); await pause(100); assert.equal(asked.length, 3); await next(3); await next(4); await p.waitForFunction(() => /1 alert/.test(document.querySelector('#al-dialog').innerText)); assert.deepEqual([asked.length, most], [4, 1]);
    },
    'keyboard alone, from the menu to an acknowledged alert, on a phone': async open => {
      const t = await open({ page: 'overview', viewport: { width: 320, height: 800 } }), p = t.p; await p.waitForSelector('.controls:not([hidden])'); await p.focus('#menu'); await p.keyboard.press('Enter'); await p.waitForSelector('#drawer[open]');
      for (let i = 0; i < 8 && await p.evaluate(() => document.activeElement.dataset.page) !== 'alerts'; i++) await p.keyboard.press('Tab'); await p.keyboard.press('Enter'); await p.waitForSelector('.al-row'); await until(async () => await t.focus() === 'title', 'focus on the heading'); assert.equal(await p.locator('dialog[open]').count(), 0); await t.fits('list');
      const tab = async key => { for (let i = 0; i < 25 && await t.focus() !== key; i++) await p.keyboard.press('Tab'); assert.equal(await t.focus(), key); };
      const first = await p.locator(DECODE).getAttribute('data-key'); await tab(first); await p.keyboard.press('Enter'); assert.equal(await t.focus(), 'heading'); await t.fits('evidence'); await tab('acknowledge'); await p.keyboard.press('Enter'); await t.says(/stays open until it recovers/); await p.keyboard.press('Escape'); assert.equal(await t.focus(), first);
      await tab('maintenance'); await p.keyboard.press('Enter'); await p.waitForSelector('#al-dialog[open]'); await t.fits('dialog'); await p.keyboard.press('Alt+Shift+R'); assert.equal(await p.locator('#al-dialog[open]').count(), 1); assert.match(p.url(), /page=alerts/); await p.keyboard.press('Escape'); assert.equal(await t.focus(), 'maintenance');
      await p.evaluate(() => { document.documentElement.style.fontSize = '200%'; }); await t.fits('200% text');
    },
    'the header and page fit from 320 px, with the targets apart': async open => {
      const t = await open(); for (const width of [320, 355, 360, 390, 660, 768, 801, 960, 961, 1024, 1100, 1280, 1440]) {
        await t.p.setViewportSize({ width, height: 800 }); await t.fits(String(width)); const boxes = await t.p.locator('.fw-header :is(a, button):visible').evaluateAll(n => n.map(x => { const r = x.getBoundingClientRect(); return [x.textContent.trim() || x.ariaLabel, r.left, r.top, r.right, r.bottom, r.height]; }));
        for (const [i, a] of boxes.entries()) { assert.ok(a[5] >= 24, a[0]); for (const b of boxes.slice(i + 1)) assert.ok(a[3] <= b[1] + .5 || b[3] <= a[1] + .5 || a[4] <= b[2] + .5 || b[4] <= a[2] + .5, width + ': ' + a[0] + ' over ' + b[0]); }
        if (width > 960) assert.equal(new Set(boxes.filter(b => /^(Overview|Investigate|Devices|Networks|Conversations|Protocols|Alerts|Collector)$/.test(b[0])).map(b => Math.round(b[2]))).size, 1, 'one line at ' + width);
      }
    },
    'all four themes: text contrast of the page, its dialogs and the off state': async open => {
      const t = await open(), p = t.p, seen = new Set(); await p.click('#settings'); const themes = await p.locator('#theme option').evaluateAll(n => n.map(o => o.value)); assert.deepEqual([...themes].sort(), ['dark', 'light', 'oxblood', 'system']); await p.keyboard.press('Escape'); await p.click(DECODE);
      for (const name of themes) { await p.evaluate(v => FlowUI.setTheme(v), name); const clear = async (within, least) => { await p.waitForFunction(() => !document.getAnimations().length); const c = await contrast(p, within); assert.ok(c.seen >= least, name + ' ' + within + ' looked at ' + c.seen); assert.deepEqual(c.low, [], name + ' ' + within); return c.back; };
        seen.add(await clear('#alerts', 50)); await clear('.fw-header', 5); await p.click('[data-key=maintenance]'); await clear('#al-dialog[open]', 6); await p.keyboard.press('Escape'); t.s.on = false; await p.click('[data-key=refresh]'); await t.says(/Alerts are off/); await clear('#alerts', 3); t.s.on = true; await p.click('[data-key=retry]'); await p.waitForSelector('.al-row'); await p.click(DECODE); }
      assert.equal(seen.size, 3); // System is Light here
    }
  };
  let ran = 0, failed = 0; const todo = Object.entries(tests).filter(([name]) => !only || name.includes(only));
  const work = async () => {
    for (let next; (next = todo.shift());) {
      const [name, run] = next, all = []; ran++;
      try { await run(async o => { const t = await visit(o); all.push(t); return t; }); for (const t of all) assert.deepEqual(t.s.problems, []); console.log('ok - shell: ' + name); } catch (e) { failed++; console.log('not ok - shell: ' + name + '\n' + all.flatMap(t => t.s.problems).join(' | ') + ' ' + e.stack.split('\n').slice(0, 12).join('\n')); }
      for (const t of all) await t.context.close();
    }
  };
  await Promise.all([work(), work(), work()]);
  if (update) for (const [name, options] of Object.entries({ 'shell-desktop': {}, 'shell-phone': { viewport: { width: 390, height: 844 } }, 'shell-off': { on: false, viewport: { width: 390, height: 844 } } })) {
    const t = await visit({ deviceScaleFactor: 2, ...options }); await t.says(options.on === false ? /Alerts are off/ : /Source 0001/); if (name === 'shell-desktop') await t.p.click(DECODE); await t.p.mouse.move(1, 1); await t.p.screenshot({ path: path.join(shots, name + '.png') }); await t.context.close();
  }
  return { ran, failed };
};
