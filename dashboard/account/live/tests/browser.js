'use strict';
// Drives the live account page in Chromium with a made-up service. No network. --update also refreshes ../screenshots.
const assert = require('node:assert/strict'), fs = require('node:fs'), path = require('node:path'), { pathToFileURL } = require('node:url'), { chromium } = require('playwright');
const root = path.join(__dirname, '../../..'), shots = path.join(__dirname, '../screenshots'), update = process.argv.includes('--update');
const ORIGIN = 'https://flowwatch.test', PAGE = ORIGIN + '/account/live/index.html', TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' };
const NAME = 'synthetic-admin', SECRET = 'synthetic password one', T0 = Date.parse('2026-12-01T14:00:00Z');
const reads = require('./reads.js'), alertService = require('../../../features/alerts/tests/service.js'), SHELL = ORIGIN + '/shell/live.html', ACT = '/api/session/activity', pause = ms => new Promise(r => setTimeout(r, ms));
const PRIVATE = /192\.0\.2|198\.51\.100|2001:db8|\d,\d{3}|Source 0\d{3}|synthetic-admin/; // addresses, totals, alert sources and the name
const until = async (check, what) => { for (let i = 0; i < 200; i++) { if (await check()) return; await new Promise(r => setTimeout(r, 25)); } throw new Error('Timed out: ' + what); };

(async () => {
  const browser = await chromium.launch(), failures = [];
  async function visit({ live = false, signedIn = false, edit, url = PAGE, role = 'admin', manualClock = false, ...options } = {}) {
    const context = await browser.newContext({ viewport: { width: 1280, height: 900 }, locale: 'en-US', colorScheme: 'light', ...options }), service = { signedIn, edit, role, calls: [], problems: [], idle: T0 + 1800000, now: T0 + 20000 }, alerts = alertService(role);
    await context.route('**/*', async route => {
      const q = route.request(), u = new URL(q.url());
      if (u.protocol === 'file:') return route.continue();
      if (u.origin !== ORIGIN && u.origin !== 'http://flowwatch.test') { service.problems.push('request to ' + u.origin); return route.abort(); }
      if (!u.pathname.startsWith('/api/')) {
        if (u.pathname === '/shell/live.html' && !live) return route.fulfill({ contentType: 'text/html', body: '<title>Overview</title><h1>Overview stand-in</h1>' });
        if (u.pathname === '/frame.html') return route.fulfill({ contentType: 'text/html', body: '<iframe src="/account/live/index.html"></iframe>' });
        const f = path.join(root, u.pathname); return fs.existsSync(f) ? route.fulfill({ contentType: TYPES[path.extname(f)], body: fs.readFileSync(f) }) : route.fulfill({ status: 404 });
      }
      const method = q.method(), body = q.postDataJSON(); service.calls.push({ method, path: u.pathname + u.search, body });
      const view = () => ({ name: NAME, role: service.role, permissions: service.role === 'admin' ? ['manage_accounts', 'read_detail', 'read_summary'] : ['read_summary'], idle_ends_utc: new Date(service.idle).toISOString(), ends_utc: '2026-12-02T02:00:00Z' });
      if (live && service.now >= service.idle) service.signedIn = false; // as the service does, by its own clock
      let a = await service.edit?.(method, u.pathname, body);
      if (a === 'down') return route.abort('connectionrefused');
      if (!a && u.pathname.startsWith('/api/v1/')) a = service.signedIn ? [200, reads(u.pathname, body, service.now)] : [401, { error: 'sign_in_required' }];
      if (!a && u.pathname.startsWith('/api/alerts')) a = await alerts.answer(u.pathname, body, service);
      if (!a) {
        if (u.pathname.endsWith('/activity') && service.signedIn) service.idle = live ? service.now + 1800000 : service.idle + 600000;
        if (method === 'DELETE') { service.signedIn = false; a = [204]; }
        else if (method === 'POST' && u.pathname === '/api/session') { service.signedIn = body.password === SECRET; a = service.signedIn ? [200, view()] : [401, { error: 'sign_in_failed' }]; }
        else a = service.signedIn ? [200, view()] : [401, { error: 'sign_in_required' }];
      }
      await route.fulfill({ status: a[0], contentType: 'application/json', headers: a[2] ? { 'Retry-After': String(a[2]) } : {}, body: a[1] ? JSON.stringify(a[1]) : '' }).catch(() => {});
    });
    context.setDefaultTimeout(8000);
    const open = async to => {
      const page = await context.newPage();
      if (manualClock) {
        await page.clock.install({ time: service.now - 60000 });
        await page.clock.pauseAt(service.now);
      } else if (live) await page.clock.install({ time: service.now });
      page.on('pageerror', e => service.problems.push(e.message)); page.on('console', m => m.type() === 'error' && !/Failed to load resource/.test(m.text()) && service.problems.push(m.text()));
      const firstSession = manualClock && page.waitForEvent('requestfinished', q => q.url() === ORIGIN + '/api/session');
      await Promise.all([page.goto(to), firstSession]);
      return page;
    };
    const page = await open(url);
    // For the live shell: time for the browser and the service alike, in steps shorter than the client's timeout.
    const pass = async (seconds, most = 5) => { for (let left = seconds; left > 0; left -= most) { const step = Math.min(left, most) * 1000; service.now += step; await page.clock.runFor(step); await pause(15); } };
    const count = (method, path) => service.calls.filter(c => c.method === method && c.path === path).length, shown = async (p, re) => until(async () => re.test(await p.innerText('main').catch(() => '')), String(re));
    const t = { pass, count, acts: () => count('POST', ACT), shown, page, service, context, open, text: () => page.innerText('#card'), title: s => until(async () => await page.innerText('#title') === s, 'title ' + s),
      says: re => until(async () => re.test(await page.innerText('#message') + await page.innerText('#news')), String(re)),
      async signIn(password = SECRET, name = NAME) { await page.fill('#username', name); await page.fill('#password', password); await page.press('#password', 'Enter'); }, focus: () => page.evaluate(() => document.activeElement.id) };
    return t;
  }
  // Cleared without a reload, which could show the data again. Nothing but a person or another tab leads out.
  async function closed(t) { await t.shown(t.page, /did not confirm that you are still signed in/); assert.ok(await t.page.evaluate(() => window.before), 'no reload'); assert.doesNotMatch(await t.page.content(), PRIVATE); assert.deepEqual(await t.page.evaluate(() => [FlowLive.handoff.get().filter, document.querySelectorAll('dialog[open]').length]), [{}, 0]); }
  const tests = {
    'sign-in leads to one fixed place and leaves nothing behind': async open => {
      const t = await open({ url: PAGE + '?next=https://evil.test/&username=x&return=//evil.test#page=collector' }); await t.title('Sign in');
      assert.equal(await t.page.title(), 'Account · 5Tuple');
      assert.equal(await t.page.innerText('.fw-brand'), '5Tuple');
      assert.equal(t.page.url(), PAGE); assert.equal(await t.focus(), 'username'); assert.match(await t.text(), /5Tuple service at flowwatch\.test/); assert.match(await t.page.innerText('header'), /Live service/); assert.doesNotMatch(await t.page.innerText('body'), /demo|synthetic/i);
      const before = await t.page.evaluate(() => history.length); await t.signIn(); await t.page.waitForURL(ORIGIN + '/shell/live.html'); assert.equal(await t.page.evaluate(() => history.length), before); // replaced, so Back skips the form
      assert.deepEqual(t.service.calls.map(c => c.method + ' ' + c.path), ['GET /api/session', 'POST /api/session']); assert.deepEqual(t.service.calls[1].body, { name: NAME, password: SECRET });
      assert.deepEqual(await t.page.evaluate(() => [localStorage.length, sessionStorage.length, document.cookie, history.state]), [0, 0, '', null]);
    },
    'wrong details: accessible error, cleared password, focus': async open => {
      const t = await open(); await t.title('Sign in'); await t.page.press('#username', 'Enter'); await t.says(/Enter your username and password/); assert.equal(t.service.calls.length, 1);
      await t.page.click('#reveal'); await t.signIn('not the password'); await t.says(/not right/); assert.equal(await t.page.inputValue('#password'), ''); assert.equal(await t.page.getAttribute('#password', 'type'), 'password'); assert.equal(await t.page.inputValue('#username'), NAME); assert.equal(await t.focus(), 'password');
      assert.equal(await t.page.getAttribute('#message', 'role'), 'alert'); assert.doesNotMatch(await t.page.content(), /not the password/);
      await t.signIn(); await t.page.waitForURL(/shell\/live/);
    },
    'throttled: waits as long as told': async open => {
      const t = await open(); await t.title('Sign in'); await t.page.clock.install(); t.service.edit = m => m === 'POST' ? [429, { error: 'too_many_attempts' }, 60] : undefined; await t.signIn(); await t.says(/Too many attempts\. Try again in 1 min\./);
      const sent = t.service.calls.length; await t.signIn(); assert.equal(t.service.calls.length, sent); assert.ok(await t.page.isDisabled('#submit')); await t.page.clock.runFor(61000); await t.says(/try again now/); t.service.edit = null; await t.signIn(); await t.page.waitForURL(/shell\/live/);
    },
    'unavailable, refused, broken and offline never look signed in or out': async open => {
      for (const [a, re] of [[[503, { error: 'unavailable' }], /not available/], [[504], /in time/], [[200, { hello: 1 }], /unexpected/], [[404], /unexpected/], ['down', /cannot be reached/], [[403, { error: 'forbidden' }], /usual address/]]) {
        const t = await open({ edit: () => a }); await t.title('Account'); await t.says(re); assert.ok(await t.page.isHidden('#login') && await t.page.isHidden('#account')); t.service.edit = null; await t.page.click('#again'); await t.title('Sign in');
        t.service.edit = m => m === 'POST' ? a : undefined; await t.signIn(); await t.says(re); assert.equal(await t.page.inputValue('#password'), ''); assert.equal(t.page.url(), PAGE);
      }
    },
    'signed in: role, detail, extending only on request': async open => {
      const t = await open({ signedIn: true }); await t.title('Signed in'); assert.match(await t.text(), /synthetic-admin[\s\S]*Administrator[\s\S]*Available[\s\S]*2026-12-01 14:30:00 UTC[\s\S]*2026-12-02 02:00:00 UTC/); assert.equal(await t.focus(), 'title');
      await t.page.clock.install(); await t.page.evaluate(() => document.dispatchEvent(new Event('visibilitychange', { bubbles: true }))); await until(() => t.service.calls.length === 2, 'check'); await new Promise(r => setTimeout(r, 50)); await t.page.clock.runFor(31000); await until(() => t.service.calls.length === 3, 'repeat'); assert.ok(t.service.calls.every(c => c.method === 'GET')); // looking never extends
      await t.page.click('#stay'); await t.says(/extended/); assert.match(await t.text(), /14:40:00 UTC/); assert.equal(t.service.calls.at(-1).path, '/api/session/activity');
      const v = await open({ signedIn: true, role: 'viewer' }); await v.title('Signed in'); assert.match(await v.text(), /Viewer[\s\S]*Not available/); await v.page.click('#open'); await v.page.waitForURL(ORIGIN + '/shell/live.html');
    },
    'an ended session clears the page': async open => {
      for (const act of ['poll', 'stay']) { const t = await open({ signedIn: true }); await t.title('Signed in'); t.service.signedIn = false;
        if (act === 'stay') await t.page.click('#stay'); else await t.page.evaluate(() => document.dispatchEvent(new Event('visibilitychange', { bubbles: true })));
        await t.title('Sign in'); await t.says(/session has ended/); assert.doesNotMatch(await t.page.content(), /synthetic-admin|14:30/); }
    },
    'sign-out clears first, also when the service does not answer': async open => {
      const t = await open({ signedIn: true }); await t.title('Signed in'); let answer; t.service.edit = m => m === 'DELETE' ? new Promise(r => { answer = r; }) : undefined;
      await t.page.click('#leave'); await until(() => answer, 'request'); assert.doesNotMatch(await t.page.content(), /synthetic-admin/); answer('down'); await t.says(/not confirmed.*still be signed in/); assert.equal(await t.focus(), 'again');
      t.service.edit = null; await t.page.click('#again'); await t.title('Signed in'); await t.page.click('#leave'); await t.says(/You are signed out/); await t.title('Sign in'); assert.equal(t.service.signedIn, false);
    },
    'other tabs follow, and typing is never cleared': async open => {
      const t = await open({ signedIn: true }); await t.title('Signed in'); const other = await t.open(PAGE); await until(async () => await other.innerText('#title') === 'Signed in', 'second tab'); await other.click('#leave'); await t.title('Sign in'); assert.doesNotMatch(await t.page.content(), /synthetic-admin/);
      await t.page.fill('#username', 'half'); const n = t.service.calls.length; await other.evaluate(() => new BroadcastChannel('flowwatch-session').postMessage(0)); await until(() => t.service.calls.length > n, 'look again'); await new Promise(r => setTimeout(r, 100)); assert.equal(await t.page.inputValue('#username'), 'half');
      await other.fill('#username', NAME); await other.fill('#password', SECRET); await other.press('#password', 'Enter'); await t.title('Signed in');
    },
    'Back never shows an old account or a typed password': async open => {
      const t = await open({ signedIn: true }); await t.title('Signed in'); await t.page.click('#open'); await t.page.waitForURL(/shell/); t.service.signedIn = false; await t.page.goBack(); await t.title('Sign in'); assert.doesNotMatch(await t.page.content(), /synthetic-admin/);
      await t.page.fill('#password', SECRET); await t.page.goto(ORIGIN + '/shell/live.html'); await t.page.goBack(); await t.title('Sign in'); assert.equal(await t.page.inputValue('#password'), '');
    },
    'no password without HTTPS, in a frame or from disk': async open => {
      for (const url of ['http://flowwatch.test/account/live/index.html', ORIGIN + '/frame.html', pathToFileURL(path.join(root, 'account/live/index.html')).href]) {
        const t = await open({ url }), frame = url.includes('frame') ? t.page.frames()[1] : t.page; await until(async () => /https:\/\/ address|inside another page/.test(await frame.innerText('#message')), 'refusal at ' + url); assert.ok(await frame.isHidden('#login')); assert.equal(t.service.calls.length, 0);
      }
    },
    'a refused page stays inert when another tab signs in or out': async open => {
      for (const url of [ORIGIN + '/frame.html', 'http://flowwatch.test/account/live/index.html?password=typed']) {
        const t = await open({ url, signedIn: true }), frame = url.includes('frame') ? t.page.frames()[1] : t.page, other = await t.open(new URL('/shell/live.html', url).href);
        await until(async () => /https:\/\/ address|inside another page/.test(await frame.innerText('#message')), 'refusal'); assert.doesNotMatch(frame.url(), /typed/);
        await other.evaluate(() => new BroadcastChannel('flowwatch-session').postMessage(0)); await frame.evaluate(() => { dispatchEvent(new Event('visibilitychange')); for (const id of ['again', 'stay', 'leave']) document.getElementById(id).click(); });
        await new Promise(r => setTimeout(r, 200)); assert.equal(t.service.calls.length, 0); assert.ok(await frame.isHidden('#account') && await frame.isHidden('#login')); assert.match(await frame.innerText('#message'), /https:\/\/ address|inside another page/); assert.doesNotMatch(await frame.content(), /synthetic-admin/);
      }
    },
    'nothing brings the account back during or after sign-out': async open => {
      for (const [answer, early] of [[undefined], [undefined, true], ['down'], [[503, { error: 'unavailable' }], true]]) { // early: the older look ends first
        const t = await open({ signedIn: true }); await t.title('Signed in'); const other = await t.open(ORIGIN + '/shell/live.html'), tell = () => other.evaluate(() => new BroadcastChannel('flowwatch-session').postMessage(0));
        // One look at the session is still on its way with the old account when the person signs out.
        const old = { name: NAME, role: 'admin', permissions: [], idle_ends_utc: '2026-12-01T14:30:00Z', ends_utc: '2026-12-02T02:00:00Z' }; let read, left;
        t.service.edit = m => m === 'GET' ? new Promise(r => { read = r; }) : m === 'DELETE' ? new Promise(r => { left = r; }) : undefined;
        await tell(); await until(() => read, 'older look'); await t.page.click('#leave'); await until(() => left, 'sign-out request'); const sent = t.service.calls.length;
        const clear = async () => { assert.ok(await t.page.isHidden('#account')); assert.doesNotMatch(await t.page.content(), /synthetic-admin/); };
        await tell(); await t.page.evaluate(() => { document.dispatchEvent(new Event('visibilitychange', { bubbles: true })); document.getElementById('stay').click(); document.getElementById('leave').click(); }); if (early) read([200, old]); await new Promise(r => setTimeout(r, 200));
        assert.equal(t.service.calls.length, sent); assert.equal(await t.page.innerText('#title'), 'Signing out'); await clear();
        t.service.edit = undefined; left(answer); await t.says(answer ? /not confirmed/ : /You are signed out/); read([200, old]); await new Promise(r => setTimeout(r, 200)); await clear(); await t.says(answer ? /not confirmed/ : /You are signed out/);
      }
    },
    'live shell: every sign-in and account link leads to this page': async open => {
      for (const view of ['overview', 'investigate', 'devices', 'networks', 'conversations', 'collector', 'alerts']) {
        const t = await open({ live: true, url: SHELL + '#page=' + view }); await t.shown(t.page, /Sign in/);
        const hrefs = await t.page.getByRole('link', { name: /Sign in|Account/, includeHidden: true }).evaluateAll(all => all.map(a => a.href)); assert.ok(hrefs.length >= 2); assert.ok(hrefs.every(h => h === PAGE));
        await t.page.locator(view === 'investigate' ? '.fw-header' : 'main').getByRole('link', { name: view === 'investigate' ? 'Account' : 'Sign in' }).click(); await t.page.waitForURL(PAGE); await t.title('Sign in');
        await t.signIn(); await t.page.waitForURL(SHELL); await t.shown(t.page, PRIVATE);
      }
      const ended = await open({ live: true, url: SHELL + '#page=collector', signedIn: true }); await ended.shown(ended.page, /datagrams/); ended.service.edit = (m, path) => path === '/api/session' ? 'down' : undefined; ended.service.signedIn = false; await ended.pass(65); await ended.shown(ended.page, /Sign in/); // the collector page's own link
      assert.equal(await ended.page.locator('#health').getByRole('link', { name: 'Sign in' }).evaluate(a => a.href), PAGE);
      const phone = await open({ live: true, url: SHELL, signedIn: true, viewport: { width: 320, height: 800 } }); await phone.shown(phone.page, PRIVATE); assert.ok(await phone.page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      assert.equal(await phone.page.title(), 'Network overview · 5Tuple');
      assert.equal(await phone.page.getByRole('link', { name: '5Tuple', exact: true }).count(), 1);
      const [a, b] = [await phone.page.locator('.account').boundingBox(), await phone.page.locator('#source').boundingBox()]; assert.ok(a.height >= 40 && (b.x - a.x - a.width >= 8 || b.y >= a.y + a.height), 'targets apart'); if (update) for (const [name, size] of [['live-shell-phone', { width: 390, height: 844 }], ['live-shell-desktop', { width: 1280, height: 900 }]]) { await phone.page.setViewportSize(size); await pause(300); await phone.page.screenshot({ path: path.join(shots, name + '.png') }); }
    },
    'live shell: sign-out in another tab clears everything at once, whatever is still on its way': async open => {
      for (const view of ['overview', 'investigate', 'devices', 'networks', 'conversations', 'collector', 'alerts']) {
        const t = await open({ live: true, url: SHELL, signedIn: true }), p = t.page; await t.shown(p, PRIVATE); await p.click('#settings'); const themes = await p.locator('#theme option').evaluateAll(all => all.map(o => o.value)); assert.equal(themes.length, 4); await p.selectOption('#theme', 'oxblood'); await p.keyboard.press('Escape'); const look = () => p.evaluate(() => [document.documentElement.dataset.theme, document.getElementById('theme').value]), chosen = await look(); assert.equal(chosen[1], 'oxblood');
        const range = { from_utc: '2026-12-01T13:00:00Z', to_utc: '2026-12-01T14:00:00Z' }; assert.ok(await p.evaluate(range => FlowLive.investigate({ range, filter: { address: ['192.0.2.14'] } }), range)); await t.shown(p, /observed records/);
        const conversationRead = (m, path, body) => {
          if (view !== 'conversations' || path !== '/api/v1/flows/query') return;
          const data = require('../../../features/conversations/tests/fixtures.js').mixed();
          return [200, { range: body.range, flows: data.rows, coverage: data.coverage, next_cursor: null }];
        };
        t.service.edit = conversationRead;
        if (view !== 'investigate') { await p.click('.fw-nav [data-page="' + view + '"]'); await t.shown(p, { overview: PRIVATE, devices: /192\.0\.2/, networks: /No networks listed yet/, conversations: /Rankings cover loaded rows/, collector: /datagrams/, alerts: /Source 0001/ }[view]); }
        const account = await t.open(PAGE); await until(async () => await account.innerText('#title') === 'Signed in', 'account');
        // A read with private data is held, and so is the page that comes after, so what is left of this one can be seen.
        let held = []; t.service.edit = (m, path, body) => path === '/api/alerts' ? new Promise(go => held.push(() => go([200, alertService('admin').list()]))) : (view === 'conversations' ? path === '/api/v1/flows/query' : path.startsWith('/api/v1/')) ? new Promise(go => held.push(() => go(conversationRead(m, path, body) || [200, reads(path, body, t.service.now)]))) : undefined;
        await p.click('#toggle'); await p.click('#range'); await p.click('#picker [type=submit]'); if (view === 'alerts') await p.click('[data-key=refresh]'); await until(() => held.length, 'read on its way'); await p.click('#range');
        let next, first = true; await p.route(SHELL + '**', route => { if (!first) return route.fallback(); first = false; return new Promise(go => { next = () => { go(); return route.fallback(); }; }); }); const was = await p.evaluate(() => {
          window.before = true; const c = new BroadcastChannel('test'); // how the old page says what it still holds
          c.onmessage = e => { if (e.data !== 'look') return; const dialogs = document.querySelectorAll('dialog[open]').length; dispatchEvent(new PopStateEvent('popstate')); const drill = FlowLive.investigate({ range: { from_utc: '2026-12-01T13:00:00Z', to_utc: '2026-12-01T14:00:00Z' }, filter: {} }); c.postMessage([document.documentElement.outerHTML, FlowLive.handoff.get().filter, dialogs, [...document.querySelectorAll('#overview, #flows, #devices, #networks, #conversations, #health, #alerts')].every(n => n.hidden), window.before, drill]); };
          return FlowLive.handoff.get().filter.address?.[0];
        }); assert.equal(was, '192.0.2.14');
        await account.bringToFront(); await account.click('#leave'); await until(async () => /You are signed out/.test(await account.innerText('body')), 'signed out'); await until(() => next, 'reload');
        t.service.edit = undefined; held.forEach(go => go()); await pause(100);
        // The old page is still there, because the new one is held. Late answers brought nothing back.
        const [html, filter, dialogs, hidden, old, drill] = await account.evaluate(() => new Promise(done => { const c = new BroadcastChannel('test'); c.onmessage = e => e.data !== 'look' && done(e.data); c.postMessage('look'); }));
        assert.doesNotMatch(html, PRIVATE); assert.deepEqual([filter, dialogs, hidden, old, drill], [{}, 0, true, true, false]); await next(); await until(() => p.evaluate(() => !window.before).catch(() => false), 'new page'); await t.shown(p, /Sign in/);
        const gone = async what => { assert.doesNotMatch(await p.content(), PRIVATE, what); assert.deepEqual(await p.evaluate(() => [FlowLive.handoff.get().filter, document.querySelectorAll('dialog[open]').length]), [{}, 0], what); };
        await gone('after the reload'); assert.deepEqual(await look(), chosen);
        for (const way of ['goBack', 'goBack', 'goForward']) { await p[way](); await t.shown(p, /Sign in/); await gone(way); }
        assert.equal(t.acts(), 1); // the clicks before the sign-out
      }
    },
    'live shell: paused Conversations rechecks access without reloading flows or extending the session': async open => {
      const fixture = require('../../../features/conversations/tests/fixtures.js');
      const url = SHELL + '#page=conversations&minutes=60&zone=UTC&end=' + T0 / 60000;
      for (const capability of ['disabled', 'not_permitted']) {
        const t = await open({ live: true, signedIn: true, url }), p = t.page;
        const status = '/api/v1/status', flows = '/api/v1/flows/query';
        let permission = 'available', release;
        t.service.edit = (method, path, body) => {
          if (path === status) {
            const data = reads(path, body, t.service.now);
            return [200, { ...data, capabilities: { ...data.capabilities, flows: permission } }];
          }
          if (path !== flows) return;
          const { rows, coverage } = fixture.mixed();
          const reply = [200, { range: body.range, flows: rows, coverage, next_cursor: 'second' }];
          return body.cursor ? new Promise(done => { release = () => done(reply); }) : reply;
        };
        const input = p.locator('#conversations input');
        await input.fill(fixture.focus);
        await input.press('Enter');
        await p.locator('#conversations article summary').first().click();
        await p.getByText(/fixture-a/).first().waitFor();
        const checks = t.count('GET', status), acts = t.acts(), paused = p.url();
        await t.pass(35);
        await until(() => t.count('GET', status) > checks, 'periodic capability read');
        assert.equal(await p.locator('.cv-map button').count(), 6);
        assert.equal(t.count('POST', flows), 1);
        assert.equal(t.acts(), acts);
        if (capability === 'disabled') {
          permission = capability;
          await t.pass(35);
          await t.shown(p, /Individual flows are disabled/);
        } else {
          await p.getByText('Load next page').click();
          await until(() => release, 'held second page');
          permission = capability;
          await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
          await t.shown(p, /access to individual flows was withdrawn/i);
          release();
          await pause(100);
        }
        assert.equal(p.url(), paused);
        assert.ok(t.service.signedIn);
        assert.equal(t.count('POST', flows), release ? 2 : 1);
        assert.equal(await input.inputValue(), '');
        assert.ok(await input.isHidden());
        assert.equal(await p.locator('#conversations article, .cv-map button').count(), 0);
        assert.doesNotMatch(await p.locator('#conversations').innerHTML(), PRIVATE);
      }
    },
    'live shell: only a person keeps the session going, at most once a minute': async open => {
      const t = await open({ live: true, url: SHELL, signedIn: true }), p = t.page; await t.shown(p, PRIVATE);
      await t.pass(185); assert.ok(t.count('GET', '/api/v1/status') > 2); assert.equal(t.acts(), 0, 'idle polling');
      await p.evaluate(() => { for (const type of ['pointerdown', 'keydown', 'click']) document.body.dispatchEvent(new Event(type, { bubbles: true })); document.getElementById('toggle').click(); dispatchEvent(new PopStateEvent('popstate')); document.dispatchEvent(new Event('visibilitychange')); }); await pause(100); assert.equal(t.acts(), 0, 'synthetic events');
      for (let i = 0; i < 15; i++) { await p.keyboard.press('Shift'); await p.mouse.click(5, 400); } await until(() => t.acts() === 1, 'first report'); await t.pass(40); await p.keyboard.press('Shift'); await pause(50); assert.equal(t.acts(), 1, 'rapid input');
      await t.pass(25); assert.equal(t.acts(), 1, 'nothing is sent late'); await p.evaluate(() => document.body.addEventListener('keydown', e => e.stopPropagation())); await p.keyboard.press('Shift'); await until(() => t.acts() === 2, 'second report');
      const sent = t.service.calls.filter(c => c.path.startsWith('/api/session')); assert.ok(sent.every(c => (c.method === 'POST' && c.path === ACT || c.method === 'GET' && c.path === '/api/session') && c.body === null)); await t.shown(p, PRIVATE);
    },
    'live shell: an ended session clears the page, other failures change nothing': async open => {
      const t = await open({ live: true, url: SHELL, signedIn: true }), p = t.page; await t.shown(p, PRIVATE);
      await p.click('#toggle'); await until(() => t.acts() === 1, 'report'); await p.evaluate(() => { window.before = true; }); // paused, so nothing else will ask
      for (const bad of ['down', [503, { error: 'unavailable' }], [403, { error: 'forbidden' }], [429, { error: 'busy' }, 30]]) { await t.pass(61); const n = t.acts(); t.service.edit = (m, path) => path === ACT ? bad : undefined; await p.keyboard.press('Shift'); await until(() => t.acts() === n + 1, 'failed report'); await pause(100); await t.shown(p, PRIVATE); assert.ok(await p.evaluate(() => window.before)); }
      t.service.edit = undefined; await t.pass(61); t.service.signedIn = false; const n = t.acts(); await p.keyboard.press('Shift'); await t.shown(p, /Sign in/); assert.doesNotMatch(await p.content(), PRIVATE); assert.equal(t.acts(), n + 1);
      await t.pass(61); await p.keyboard.press('Shift'); await p.mouse.click(5, 400); await pause(80); assert.equal(t.acts(), n + 1, 'signed out');
      await p.goBack().catch(() => {}); await pause(80); assert.doesNotMatch(await p.content(), PRIVATE);
    },
    'live shell: a typed network list and its records are gone when the session ends': async open => {
      const typed = async t => { const p = t.page; await t.shown(p, /No networks listed yet/); await p.click('#networks button:has-text("List networks")'); await p.fill('#nw-list', 'Test cameras = 192.0.2.0/24'); await p.click('button:has-text("Use this list")'); await t.shown(p, /Test cameras/); await p.evaluate(() => { window.before = true; }); };
      const gone = async p => assert.doesNotMatch(await p.content() + await p.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, history.state, location.href, document.getElementById('nw-list')?.value])), /Test cameras|192\.0\.2/);
      for (const reading of [false, true]) { // at its end, also with an answer on its way
        const t = await open({ live: true, url: SHELL + '#page=networks', signedIn: true }), p = t.page, held = []; await typed(t); await p.evaluate(() => document.getElementById('toggle').click()); await t.pass(29 * 60 + 25, 10); await t.shown(p, /Test cameras/); const acts = t.acts();
        t.service.edit = (m, path, body) => path.startsWith('/api/session') ? 'down' : path === '/api/v1/flows/query' ? new Promise(go => held.push(() => go([200, reads(path, body, t.service.now)]))) : undefined;
        // A script's click, so that it does not count as a person being there.
        if (reading) { await p.evaluate(() => [...document.querySelectorAll('#networks button')].find(b => b.textContent === 'Refresh').click()); await until(() => held.length, 'read on its way'); } t.service.edit = () => 'down'; await t.pass(reading ? 2300 : 1900, 10); await closed(t); await gone(p);
        held.forEach(go => go()); await pause(100); await p.evaluate(() => dispatchEvent(new PopStateEvent('popstate'))); await pause(50); await closed(t); await gone(p); assert.ok(await p.evaluate(() => document.getElementById('networks').hidden)); assert.equal(t.acts(), acts);
      }
      // Only the records say that the session is over. The shell hears it too, and stops reading the session until somebody is signed in again.
      const t = await open({ live: true, url: SHELL + '#page=networks', signedIn: true }), p = t.page, looks = () => t.count('GET', '/api/session'), again = () => p.evaluate(() => [...document.querySelectorAll('#networks button')].find(b => b.textContent === 'Refresh').click());
      await typed(t); await p.evaluate(() => document.getElementById('toggle').click()); const before = looks(); await t.pass(35); assert.ok(looks() > before, 'it reads the session while signed in');
      t.service.edit = (m, path) => path === '/api/v1/flows/query' ? [401, { error: 'sign_in_required' }] : undefined; await again(); await t.shown(p, /You are signed out/); await gone(p); await pause(100);
      const asked = looks(); await t.pass(95); assert.equal(looks(), asked, 'it still reads the session'); await gone(p);
      t.service.edit = undefined; await p.click('.fw-nav [data-page="collector"]'); await t.shown(p, /datagrams/); await until(() => looks() > asked, 'reads the session again'); await p.click('.fw-nav [data-page="networks"]'); await t.shown(p, /No networks listed yet/);
    },
    'live shell: a paused page nobody is at clears itself when the session ends': async open => {
      const range = { from_utc: '2026-12-01T13:00:00Z', to_utc: '2026-12-01T14:00:00Z' };
      for (const view of ['overview', 'investigate', 'devices', 'networks', 'conversations', 'collector']) {
        const t = await open({ live: true, url: SHELL + '#page=' + view, signedIn: true }), p = t.page; await t.shown(p, view === 'collector' ? /datagrams/ : view === 'conversations' ? /Choose one IPv4/ : view === 'networks' ? /No networks listed yet/ : view === 'investigate' ? /observed records/ : PRIVATE);
        await p.evaluate(() => document.getElementById('toggle').click()); if (view === 'investigate') { await p.evaluate(range => FlowLive.investigate({ range, filter: { address: ['192.0.2.14'] } }), range); await t.shown(p, /192\.0\.2/); }
        await p.evaluate(() => { window.before = true; }); await t.pass(120); t.service.edit = (m, path) => m === 'GET' && path === '/api/session' ? 'down' : undefined; await t.pass(65); t.service.edit = undefined; // not reaching the service proves nothing
        assert.ok(await p.evaluate(() => window.before)); const reads = t.service.calls.filter(c => c.path.startsWith('/api/v1/')).length; t.service.signedIn = false; await t.pass(35);
        await t.shown(p, /Sign in/); assert.doesNotMatch(await p.content(), PRIVATE, view); assert.ok(reads > 0); assert.equal(t.acts(), 0, 'nothing here extends a session');
        const asked = t.count('GET', '/api/session'); await t.pass(65); assert.equal(t.count('GET', '/api/session'), asked, 'signed out, so it stops asking');
      }
      const t = await open({ live: true, url: SHELL, signedIn: true }), p = t.page; await t.shown(p, PRIVATE); await p.evaluate(() => document.getElementById('toggle').click()); await t.pass(5); await t.shown(p, PRIVATE); const reads = t.service.calls.length; await pause(200); assert.equal(t.service.calls.length, reads); t.service.signedIn = false; // back from sleep or another window
      await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange'))); await t.shown(p, /Sign in/); assert.equal(t.acts(), 0);
    },
    'live shell: an idle session ends by the service clock, with no input and no way back': async open => {
      const t = await open({ live: true, url: SHELL, signedIn: true }), p = t.page; await t.shown(p, PRIVATE); await p.evaluate(range => FlowLive.investigate({ range, filter: { address: ['192.0.2.14'] } }), { from_utc: '2026-12-01T13:00:00Z', to_utc: '2026-12-01T14:00:00Z' }); await t.shown(p, /192\.0\.2/);
      await p.evaluate(() => { window.before = true; FlowUI.openDialog(document.getElementById('picker'), document.getElementById('range')); }); await t.pass(28 * 60, 10); assert.ok(await p.evaluate(() => window.before)); await t.shown(p, /192\.0\.2/); await t.pass(165, 10); await t.shown(p, /Sign in/);
      const gone = async () => { assert.doesNotMatch(await p.content(), PRIVATE); assert.deepEqual(await p.evaluate(() => [FlowLive.handoff.get().filter, document.querySelectorAll('dialog[open]').length, window.before]), [{}, 0, undefined]); };
      await gone(); await p.goBack(); await t.shown(p, /Sign in/); await gone(); assert.equal(t.acts(), 0);
    },
    'live shell: an unreachable service keeps the data only until the last known end': async open => {
      const t = await open({ live: true, url: SHELL, signedIn: true }), p = t.page; await t.shown(p, PRIVATE); await p.evaluate(() => { document.getElementById('toggle').click(); window.before = true; }); await t.pass(35); t.service.edit = () => 'down';
      await t.pass(27 * 60, 10); assert.ok(await p.evaluate(() => window.before)); await t.shown(p, PRIVATE); await t.pass(4 * 60, 10); await closed(t); assert.equal(t.acts(), 0); await t.pass(95); await closed(t);
      await p.getByRole('button', { name: 'Check again' }).click(); await t.shown(p, /reach/); assert.doesNotMatch(await p.content(), PRIVATE);
      // A person's report moves that end too.
      const u = await open({ live: true, url: SHELL, signedIn: true }), q = u.page; await u.shown(q, PRIVATE); await q.evaluate(() => { document.getElementById('toggle').click(); window.before = true; }); await u.pass(25 * 60, 10); u.service.edit = (m, path) => path === ACT ? undefined : 'down'; await q.keyboard.press('Shift'); await until(() => u.acts() === 1, 'report');
      await u.pass(20 * 60, 10); assert.ok(await q.evaluate(() => window.before)); await u.shown(q, PRIVATE);
    },
    'live shell: held looks and an outage cannot carry data past the known end': async open => {
      const END = '2026-12-01T14:02:25Z';
      for (const which of ['idle', 'absolute']) {
        const t = await open({ live: true, manualClock: true, url: SHELL, signedIn: true, edit: (m, path) => path === '/api/session' ? [200, { name: NAME, role: 'admin', permissions: [], idle_ends_utc: which === 'idle' ? END : '2026-12-01T14:20:00Z', ends_utc: which === 'idle' ? '2026-12-02T02:00:00Z' : END }] : undefined }), p = t.page;
        await t.shown(p, PRIVATE);
        await p.evaluate(() => { document.getElementById('toggle').click(); window.before = true; });
        // Pausing redraws Overview. Wait for the new rankings before advancing
        // through the read timeout, then finish the periodic look before the outage.
        assert.equal(await p.innerText('#toggle'), 'Resume');
        await t.shown(p, /192\.0\.2/);
        await Promise.all([p.waitForEvent('requestfinished', q => q.url() === ORIGIN + '/api/session'), t.pass(35)]);
        const looks = () => t.count('GET', '/api/session'), n = looks(), held = []; t.service.edit = (m, path) => path === '/api/session' ? new Promise(go => held.push(go)) : 'down';
        await p.evaluate(() => { for (let i = 0; i < 5; i++) document.dispatchEvent(new Event('visibilitychange')); }); await until(() => held.length, 'held look'); await pause(200); assert.equal(looks(), n + 1, 'one request'); held[0]('down'); t.service.edit = () => 'down';
        await t.pass(60);
        const at = async seconds => {
          assert.equal(t.service.now, T0 + seconds * 1000);
          assert.equal(await p.evaluate(() => Date.now()), t.service.now);
        };
        await at(115);
        assert.ok(await p.evaluate(() => window.before), 'before the end'); await t.shown(p, PRIVATE);
        const quiet = t.count('GET', '/api/v1/status'); t.service.edit = (m, path) => path === '/api/session' ? new Promise(go => held.push(go)) : 'down'; await p.evaluate(() => document.dispatchEvent(new Event('visibilitychange'))); await until(() => held.length > 1, 'another held look');
        await t.pass(40); await at(155); // now a look hangs across the end
        await closed(t); await until(() => t.count('GET', '/api/v1/status') > quiet, 'asks at once whether the session ended'); held.forEach(go => go([200, { name: NAME, role: 'admin', permissions: [], idle_ends_utc: '2026-12-01T20:00:00Z', ends_utc: '2026-12-02T02:00:00Z' }])); t.service.idle = T0 + 7200000; t.service.edit = undefined; await t.pass(65); await closed(t); assert.equal(t.acts(), 0); // also when everything answers again
        const asked = () => t.count('GET', '/api/v1/status'), before = asked();
        let answer;
        t.service.edit = (m, path) => path === '/api/v1/status' ? new Promise(go => { answer = go; }) : undefined;
        await p.evaluate(() => {
          // Observe just this question. The next browser task runs after the
          // rejection handlers have finished and the shell can ask again.
          const fetch = window.fetch;
          window.fetch = (url, options) => {
            const result = fetch(url, options);
            if (url === '/api/v1/status') {
              window.fetch = fetch;
              result.catch(() => {
                if (!options.signal.aborted) scheduler.postTask(() => { window.statusFailed = true; });
              });
            }
            return result;
          };
          for (let i = 0; i < 5; i++) document.dispatchEvent(new Event('resume'));
        });
        await until(() => answer, 'question'); await pause(200); assert.equal(asked(), before + 1, 'one question at a time');
        answer('down');
        await until(() => p.evaluate(() => window.statusFailed), 'held status failure processed');
        await at(220);
        await closed(t);
        t.service.edit = undefined; t.service.signedIn = false; await t.pass(35); await t.shown(p, /Sign in/); // once the service says so
        for (const way of ['goBack', 'goForward']) { await p[way]({ waitUntil: 'commit' }).catch(() => {}); await pause(80); assert.doesNotMatch(await p.content(), PRIVATE); }
      }
      // After sleep the timers are late. The first thing that runs must see it, without waiting for an answer.
      const s = await open({ live: true, url: SHELL, signedIn: true }), q = s.page; await s.shown(q, PRIVATE); await q.evaluate(() => { document.getElementById('toggle').click(); window.before = true; }); await s.pass(3); s.service.edit = () => new Promise(() => {});
      await q.evaluate(() => { const real = Date.now; Date.now = () => real() + 40 * 60000; document.dispatchEvent(new Event('resume')); }); await closed(s);
      // A session whose end is already over by the service's own clock is a contradiction. It must not reload again and again.
      const odd = await open({ live: true, url: SHELL, signedIn: true, edit: (m, path) => path === '/api/session' ? [200, { name: NAME, role: 'admin', permissions: [], idle_ends_utc: '2026-12-01T13:00:00Z', ends_utc: '2026-12-02T02:00:00Z' }] : undefined }); await odd.shown(odd.page, PRIVATE); await odd.page.evaluate(() => { window.before = true; }); await odd.pass(65); assert.ok(await odd.page.evaluate(() => window.before));
    },
    'live shell: without any confirmed session the page closes after 30 minutes at most': async open => {
      for (const reads of ['work', 'fail']) { // the session route never answers well
        const t = await open({ live: true, url: SHELL, signedIn: true, edit: (m, path) => path.startsWith('/api/session') ? 'down' : undefined }), p = t.page; t.service.idle = T0 + 7200000; await t.shown(p, PRIVATE); await p.evaluate(() => { window.before = true; }); if (reads === 'fail') t.service.edit = () => 'down';
        await t.pass(15 * 60, 10); await p.keyboard.press('Shift'); await p.evaluate(go => { if (go) location.hash = location.hash.replace('minutes=60', 'minutes=15'); document.dispatchEvent(new Event('resume')); }, reads === 'work'); await t.pass(14 * 60, 10); await t.shown(p, PRIVATE); const acts = t.acts(); assert.equal(acts, 1); // sent, but never confirmed, so it moves nothing
        await t.pass(75, 5); await closed(t); await t.pass(95); await closed(t); assert.equal(t.acts(), acts);
      }
    },
    'live shell: addresses on the page or on their way are gone when the session ends': async open => {
      for (const mode of ['paused', 'cancelled', 'delivered']) {
        const t = await open({ live: true, manualClock: true, url: SHELL + '#page=devices', signedIn: true }), p = t.page;
        const toggle = () => p.evaluate(() => document.getElementById('toggle').click());
        const finished = path => p.waitForEvent('requestfinished', q => q.url() === ORIGIN + path);
        const advance = async seconds => {
          t.service.now += seconds * 1000;
          await p.clock.runFor(seconds * 1000);
        };
        await t.shown(p, /192\.0\.2/);
        await p.evaluate(() => { window.before = true; });
        await Promise.all([finished('/api/v1/rankings/query'), toggle()]);
        await t.shown(p, /192\.0\.2/);
        assert.equal(await p.innerText('#toggle'), 'Resume');

        // Finish each 30-second session and Devices access check before advancing
        // through its client timeout. Wall time must not consume the last 15 seconds.
        for (let elapsed = 0; elapsed < 29 * 60; elapsed += 30) {
          await Promise.all([finished('/api/session'), finished('/api/v1/status'), advance(30)]);
        }
        await advance(25);
        assert.equal(await p.evaluate(() => Date.now()), t.service.idle - 15000);
        await t.shown(p, /192\.0\.2/);

        const held = [];
        if (mode !== 'paused') {
          t.service.edit = (m, path) => path.startsWith('/api/session') ? 'down' : undefined;
          await p.route(ORIGIN + '/api/v1/rankings/query', route => { held.push(route); }, { times: 1 });
          // Only this control delivers the held ranking despite cancellation. Observe
          // the page's own JSON read, not a second read by the test or route.fulfill.
          if (mode === 'delivered') await p.evaluate(() => {
            const fetch = window.fetch;
            window.lateRanking = { parsed: 0, frame: false };
            window.fetch = async (url, options) => {
              if (url !== '/api/v1/rankings/query') return fetch(url, options);
              window.fetch = fetch;
              const response = await fetch(url, { ...options, signal: undefined });
              const read = response.json.bind(response);
              response.json = async () => {
                const data = await read();
                window.lateRanking.parsed++;
                requestAnimationFrame(() => { window.lateRanking.frame = true; });
                return data;
              };
              return response;
            };
          });
          await toggle();
          await until(() => held.length, 'read on its way');
        }
        t.service.edit = () => 'down';
        for (let elapsed = 0; elapsed < 25; elapsed += 5) await advance(5);
        assert.equal(await p.evaluate(() => Date.now()), t.service.idle + 10000);
        const cleared = async () => {
          await closed(t);
          assert.ok(await p.evaluate(() => document.getElementById('devices').hidden));
        };
        await cleared();
        for (const route of held) {
          if (mode === 'cancelled') await until(() => route.request().failure(), 'held ranking cancelled');
          const json = reads('/api/v1/rankings/query', route.request().postDataJSON(), t.service.now);
          await route.fulfill({ json });
          if (mode === 'delivered') {
            await until(async () => {
              await advance(0.016);
              return p.evaluate(() => window.lateRanking.frame);
            }, 'held ranking decoded and rendered');
            assert.equal(await p.evaluate(() => window.lateRanking.parsed), 1);
          }
        }
        await advance(0.016);
        await cleared();
        await p.evaluate(() => dispatchEvent(new PopStateEvent('popstate')));
        await advance(0.016);
        await cleared();
        assert.equal(t.acts(), 0);
      }
    },
    'live shell: an older answer never replaces a newer end': async open => {
      for (const last of ['look', 'activity']) { // whichever answer comes last
        const t = await open({ live: true, url: SHELL, signedIn: true }), p = t.page; await t.shown(p, PRIVATE); await p.evaluate(() => { document.getElementById('toggle').click(); window.before = true; }); await t.pass(29 * 60 + 10, 10); // ends at 14:30
        const view = idle => [200, { name: NAME, role: 'admin', permissions: [], idle_ends_utc: idle, ends_utc: '2026-12-02T02:00:00Z' }], held = {}; t.service.edit = (m, path) => path.startsWith('/api/session') ? new Promise(go => { held[m] = go; }) : undefined;
        await p.evaluate(() => document.dispatchEvent(new Event('resume'))); await until(() => held.GET, 'look'); await p.keyboard.press('Shift'); await until(() => held.POST, 'activity');
        const answers = { look: () => held.GET(view('2026-12-01T14:30:00Z')), activity: () => held.POST(view('2026-12-01T14:59:30Z')) }; answers[last === 'look' ? 'activity' : 'look'](); await pause(80); answers[last](); await pause(80); t.service.edit = () => 'down';
        await t.pass(28 * 60, 10); assert.ok(await p.evaluate(() => window.before)); await t.shown(p, PRIVATE); await t.pass(130, 10); await closed(t);
      }
    },
    'live shell: one look at a time, a late one counts for nothing, and no reload loops': async open => {
      const t = await open({ live: true, url: SHELL, signedIn: true }), p = t.page, looks = () => t.count('GET', '/api/session'); await t.shown(p, PRIVATE); await until(() => looks() === 1, 'first look'); await p.evaluate(() => { document.getElementById('toggle').click(); window.before = true; }); await pause(400); // the answer has to arrive too
      const held = []; t.service.edit = (m, path) => path === '/api/session' ? new Promise(go => held.push(go)) : undefined;
      await p.evaluate(() => { for (let i = 0; i < 5; i++) for (const type of ['visibilitychange', 'resume']) document.dispatchEvent(new Event(type)); }); await until(() => looks() > 1, 'second look'); await pause(200); assert.equal(looks(), 2, 'no overlap');
      // Signed out meanwhile, seen by another request. The old look then says all is well.
      t.service.signedIn = false; await p.evaluate(() => document.querySelector('.fw-nav [data-page=collector]').click()); await t.shown(p, /Sign in/); held[0]([200, { name: NAME, role: 'viewer', permissions: [], idle_ends_utc: '2026-12-01T20:00:00Z', ends_utc: '2026-12-02T02:00:00Z' }]); await pause(150); await t.shown(p, /Sign in/); assert.doesNotMatch(await p.content(), PRIVATE);
      await t.pass(95); assert.equal(looks(), 2); assert.ok(await p.evaluate(() => window.before)); assert.equal(t.acts(), 0);
      // A session that could never be looked at before it ended still clears.
      const unseen = await open({ live: true, url: SHELL, signedIn: true, edit: (m, path) => path === '/api/session' ? 'down' : undefined }); await unseen.shown(unseen.page, PRIVATE); await unseen.page.evaluate(() => { document.getElementById('toggle').click(); window.before = true; }); await unseen.pass(35); assert.ok(await unseen.page.evaluate(() => window.before));
      unseen.service.edit = undefined; unseen.service.signedIn = false; await unseen.pass(35); await unseen.shown(unseen.page, /Sign in/); assert.doesNotMatch(await unseen.page.content(), PRIVATE); assert.equal(unseen.acts(), 0);
      const anonymous = await open({ live: true, url: SHELL }); await anonymous.shown(anonymous.page, /Sign in/); await anonymous.page.evaluate(() => { window.before = true; }); await anonymous.pass(125); assert.ok(await anonymous.page.evaluate(() => window.before)); assert.equal(anonymous.count('GET', '/api/session'), 0);
      // The read API answers, yet there is never a session. Nothing may reload again and again.
      const odd = await open({ live: true, url: SHELL, signedIn: true, edit: (m, path) => path === '/api/session' ? [401, { error: 'sign_in_required' }] : undefined }); await odd.shown(odd.page, PRIVATE); await odd.page.evaluate(() => { window.before = true; }); await odd.pass(65); assert.ok(await odd.page.evaluate(() => window.before));
    },
    'live shell: a held key is not a person, an activation without pointer or key is': async open => {
      const t = await open({ live: true, url: SHELL, signedIn: true }), p = t.page; await t.shown(p, PRIVATE);
      await p.keyboard.down('Shift'); await until(() => t.acts() === 1, 'first press'); for (let i = 0; i < 3; i++) { await t.pass(61); await p.keyboard.down('Shift'); } await pause(80); assert.equal(t.acts(), 1, 'auto-repeat'); await p.keyboard.up('Shift'); await p.click('#toggle'); await pause(80); assert.equal(t.acts(), 2, 'one report for pointer and click');
      // Assistive technology can send only a trusted click.
      const c = await t.context.newPage(); await c.addInitScript(() => addEventListener('pointerdown', e => e.stopImmediatePropagation(), true)); await c.clock.install({ time: t.service.now }); await c.goto(SHELL); await t.shown(c, PRIVATE);
      await c.click('#toggle'); await until(() => t.acts() === 3, 'click only');
    },
    'live shell: Enter held on a button is one report until it is released': async open => {
      const t = await open({ live: true, url: SHELL, signedIn: true }), p = t.page; await t.shown(p, PRIVATE); await p.focus('#reset'); await p.evaluate(() => { window.clicks = 0; document.getElementById('reset').addEventListener('click', e => { window.clicks += e.isTrusted; }); });
      const hold = async () => { for (let i = 0; i < 3; i++) { await t.pass(61); await p.keyboard.down('Enter'); } await pause(80); };
      await p.keyboard.down('Enter'); await until(() => t.acts() === 1, 'press'); await hold(); assert.ok(await p.evaluate(() => window.clicks) >= 4, 'the browser does click'); assert.equal(t.acts(), 1);
      await p.evaluate(() => dispatchEvent(new Event('blur'))); await hold(); assert.equal(t.acts(), 1, 'still held after the window lost focus'); await p.keyboard.up('Enter'); await p.keyboard.press('Enter'); await until(() => t.acts() === 2, 'fresh press');
      // After that a click alone, as from assistive technology, counts again. Also if the key was released while another window had the focus, so that no keyup came.
      for (const end of ['keyup', 'blur']) {
        const c = await t.context.newPage(); await c.addInitScript(end => { for (const type of ['pointerdown', end === 'blur' ? 'keyup' : 'blur']) addEventListener(type, e => e.stopImmediatePropagation(), true); }, end); await c.clock.install({ time: t.service.now }); await c.goto(SHELL); await t.shown(c, PRIVATE); await c.focus('#reset');
        const n = t.acts(), later = async () => { t.service.now += 61000; await c.clock.runFor(61000); await pause(50); }; await c.keyboard.down('Enter'); await until(() => t.acts() === n + 1, 'press there'); await later(); await c.keyboard.down('Enter'); await pause(80); assert.equal(t.acts(), n + 1);
        if (end === 'blur') await c.evaluate(() => dispatchEvent(new Event('blur'))); else await c.keyboard.up('Enter');
        await c.click('#toggle'); await until(() => t.acts() === n + 2, 'click alone after ' + end);
      }
    },
    'live shell: a late activity answer counts for nothing after a sign-out': async open => {
      const t = await open({ live: true, url: SHELL, signedIn: true }), p = t.page; await t.shown(p, PRIVATE); let late;
      t.service.edit = (m, path) => path === ACT ? new Promise(go => { late = go; }) : undefined; await p.keyboard.press('Shift'); await until(() => late, 'report'); await p.evaluate(() => { window.before = true; });
      t.service.signedIn = false; await p.click('.fw-nav [data-page=collector]'); await t.shown(p, /Sign in/); late([401, { error: 'sign_in_required' }]); await pause(150);
      assert.ok(await p.evaluate(() => window.before), 'no second restart'); assert.doesNotMatch(await p.content(), PRIVATE); await t.pass(61); await p.keyboard.press('Shift'); await pause(80); assert.equal(t.acts(), 1); assert.ok(await p.evaluate(() => window.before), 'nothing left to restart');
    },
    'the demo shell hears and sends nothing': async open => {
      const t = await open({ live: true, url: ORIGIN + '/shell/index.html', signedIn: true }), p = t.page; await p.evaluate(() => { window.before = true; }); await p.click('#toggle'); await p.keyboard.press('Shift');
      const other = await t.open(ORIGIN + '/frame.html'), n = t.service.calls.length; await other.evaluate(() => new BroadcastChannel('flowwatch-session').postMessage(0)); await t.pass(65); await pause(100);
      assert.ok(await p.evaluate(() => window.before)); assert.equal(await p.getByRole('link', { name: 'Account' }).count(), 0); assert.ok(t.service.calls.slice(0, n).every(c => c.path === '/api/session')); assert.equal(t.acts(), 0); assert.ok(t.service.calls.every(c => !c.path.startsWith('/api/v1/')));
    },
    'keyboard, 320 px and every theme': async open => {
      for (const [width, colorScheme, shot] of [[1280, 'light', '1280'], [1280, 'dark', 'dark-1280'], [390, 'light', '390'], [320, 'dark']]) {
        const t = await open({ viewport: { width, height: 800 }, colorScheme, deviceScaleFactor: shot && update ? 2 : 1 }), fits = async () => assert.ok(await t.page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), width + ' overflows'), snap = async n => { await fits(); if (update && shot) { fs.mkdirSync(shots, { recursive: true }); await t.page.screenshot({ path: path.join(shots, n + '-' + shot + '.png') }); } };
        await t.title('Sign in');
        await t.page.evaluate(() => FlowUI.setTheme('system'));
        const color = colorScheme === 'light' ? 'rgb(243, 246, 246)' : 'rgb(8, 19, 39)';
        assert.equal(await t.page.evaluate(() => getComputedStyle(document.body).backgroundColor), color);
        await snap('sign-in'); for (const id of ['password', 'reveal', 'submit']) { await t.page.keyboard.press('Tab'); assert.equal(await t.focus(), id); }
        await t.signIn('wrong'); await t.says(/not right/); await snap('error'); t.service.signedIn = true; await t.page.reload(); await t.title('Signed in');
        assert.equal(await t.page.evaluate(() => getComputedStyle(document.body).backgroundColor), color);
        await snap('account');
      }
      const f = await open({ forcedColors: 'active', signedIn: true }); await f.title('Signed in');
    }
  };
  let passed = 0;
  await Promise.all(Object.entries(tests).filter(([k]) => !process.env.ONLY || k.includes(process.env.ONLY)).map(async ([name, run]) => {
    const all = [];
    try { await run(async o => { const t = await visit(o); all.push(t); return t; }); for (const t of all) assert.deepEqual(t.service.problems, []); passed++; } catch (e) { failures.push(name + ': ' + all.flatMap(t => t.service.problems).join(' | ') + ' ' + e.stack.split('\n').slice(0, 9).join('\n')); }
    for (const t of all) await t.context.close();
  }));
  await browser.close(); console.log(passed + ' live account checks passed, ' + failures.length + ' failed'); failures.forEach(f => console.log(f)); process.exitCode = failures.length ? 1 : 0;
})();
