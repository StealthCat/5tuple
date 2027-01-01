'use strict';
/* Drives the real live shell with the devices page in it. Same-origin answers come from fixtures.js and the flow explorer's fixtures.
   browser.js runs this. */
const assert = require('node:assert/strict'), fs = require('node:fs'), path = require('node:path');
const X = require('./fixtures.js'), flows = require('../../flows/tests/fixtures.json').flows;
const root = path.join(__dirname, '../../..'), O = 'http://flowwatch.test', PRIVATE = /192\.0\.2|198\.51|203\.0|2001:db8|\.invalid/i;
const TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' };

const until = async (check, what) => { for (let i = 0; i < 200; i++) { if (await check()) return; await new Promise(r => setTimeout(r, 25)); } throw new Error('Timed out: ' + what); };

module.exports = async (browser, shots) => {
  for (const width of [1280, 390]) {
    const page = await (await browser.newContext({ viewport: { width, height: 860 }, locale: 'en-US' })).newPage(), calls = [], problems = [];
    let gone = false, held = null, scenario = 'named', stuck = null, edit = null, refused = null;
    page.setDefaultTimeout(5000); page.on('pageerror', e => problems.push(e.message)); page.on('console', m => { if (PRIVATE.test(m.text())) problems.push('private text in console'); });
    await page.route('**/*', async route => {
      const url = new URL(route.request().url()), body = route.request().postDataJSON();
      if (url.origin !== O || url.search) { problems.push('unexpected destination'); return route.abort(); }
      if (!url.pathname.startsWith('/api/')) { const f = path.join(root, url.pathname); return fs.existsSync(f) ? route.fulfill({ contentType: TYPES[path.extname(f)], body: fs.readFileSync(f) }) : route.fulfill({ status: 404 }); }
      const op = url.pathname.replace(/^\/api\/(v1\/)?/, ''); calls.push({ op, body });
      if (stuck) await new Promise(r => stuck.push(r));
      if (gone || op === refused) return route.fulfill({ status: 401, json: { error: 'sign_in_required' } });
      if (op.startsWith('session')) return route.fulfill({ json: { name: 'synthetic', role: 'admin', permissions: ['read_detail', 'read_summary'], idle_ends_utc: new Date(X.NOW + 30 * 60000).toISOString(), ends_utc: '2026-12-02T02:00:00Z' } });
      if (op === 'windows/query') return route.fulfill({ status: 503, json: { error: 'unavailable' } }); // the overview has its own suite
      const a = op === 'flows/query' ? { status: 200, data: { ...flows, range: body.range } } : X.service(scenario)(op, body);
      edit?.(op, a.data);
      if (held && op === 'entities/query') await new Promise(r => held.push(r));
      await route.fulfill({ status: a.status, json: a.data }).catch(() => {});
    });
    await page.clock.install({ time: X.NOW });
    const go = async name => { if (width < 960) { await page.click('#menu'); await page.click(`#drawer [data-page="${name}"]`); } else await page.click(`.fw-nav [data-page="${name}"]`); };
    const ready = () => page.waitForFunction(() => document.querySelector('#devices > .fw-stack').getAttribute('aria-busy') === 'false' && !document.querySelector('#devices .fw-loading') && document.querySelector('#devices .dv-name, #devices .dv-title'));
    const last = op => calls.filter(c => c.op === op).at(-1).body, picked = () => page.evaluate(() => FlowLive.handoff.get());
    const clean = async () => assert.doesNotMatch(await page.evaluate(() => JSON.stringify([location.href, document.title, history.state, { ...localStorage }, { ...sessionStorage }])), PRIVATE);
    await page.goto(O + '/shell/live.html');
    await page.locator('.ov-lead').waitFor(); await go('devices'); await page.locator('#devices .dv-name').first().waitFor(); await ready();
    assert.equal(await page.innerText('#title'), 'Devices'); assert.match(await page.title(), /^Devices · /); assert.equal(await page.locator('[aria-current=page]:visible, #drawer [aria-current=page]').first().textContent(), 'Devices');
    assert.equal(calls.filter(c => c.op === 'entities/query').length, 0);

    // devices -> flows -> Back -> Forward
    await page.click('[data-address="192.0.2.14"]'); await ready(); assert.equal(await page.innerText('.dv-title'), 'studio-mac.invalid'); await clean();
    const range = last('entities/query').range; await page.getByRole('button', { name: 'View matching flows' }).click(); await page.locator('.flow-message').filter({ hasText: 'observed records' }).waitFor();
    assert.deepEqual(last('flows/query').range, range); assert.deepEqual(last('flows/query').filter, { address: ['192.0.2.14'] }); assert.equal((await picked()).device, null); await clean();
    assert.doesNotMatch(await page.innerHTML('#devices'), /studio-mac|data-address/, 'a hidden page keeps nothing'); assert.ok(await page.evaluate(() => document.getElementById('devices').hidden), 'a hidden page');
    await page.goBack(); await ready(); assert.equal(await page.innerText('.dv-title'), 'studio-mac.invalid'); assert.equal((await picked()).device, '192.0.2.14');
    await page.goBack(); await ready(); assert.ok(await page.isVisible('.dv-list'), 'the list'); await page.goForward(); await ready(); assert.equal(await page.innerText('.dv-title'), 'studio-mac.invalid');

    // flows -> devices, through the navigation. The filter comes along by reference.
    await go('investigate'); await page.locator('.flow-message').filter({ hasText: 'observed records' }).waitFor(); await page.evaluate(() => { FlowLive.handoff.set({ filter: { protocol: [17] } }); dispatchEvent(new PopStateEvent('popstate')); });
    await page.locator('.flow-message').filter({ hasText: 'observed records' }).waitFor(); await go('devices'); await page.locator('#devices .dv-name').first().waitFor(); await ready();
    assert.deepEqual(last('rankings/query').filter, { protocol: [17] }); assert.match(await page.innerText('.dv-list'), /Also filtered by protocol 17/); await clean();

    // Leaving cancels a name on its way. Pausing and time controls are the shell's.
    const cancelled = []; page.on('requestfailed', r => cancelled.push(new URL(r.url()).pathname));
    held = []; await page.getByRole('button', { name: /name of 192\.0\.2\.14$/ }).click(); await until(() => held.length, 'a name on its way'); assert.equal(held.length, 1);
    await go('overview'); await until(() => cancelled.includes('/api/v1/entities/query'), 'leaving cancels'); held.forEach(r => r()); held = null; await page.waitForTimeout(100); assert.doesNotMatch(await page.innerHTML('#devices'), /studio-mac|data-address/);
    await page.goBack(); await ready(); await page.click('#toggle'); await ready(); assert.match(page.url(), /page=devices.*end=\d+/); await clean();
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'sideways scrolling');

    // Names that are switched off, unavailable or not known each say so, and none of them reads as an address nobody saw.
    const nobody = (op, d) => { if (op === 'rankings/query') d.items = []; };
    const named = async (kind, address) => { scenario = kind; await page.goto('about:blank'); await page.goto(O + '/shell/live.html#page=devices'); await page.locator('#devices .dv-name, #devices .fw-empty').first().waitFor(); if (edit !== nobody) await ready(); if (address) { await page.click(`[data-address="${address}"]`); await ready(); } return page.innerText('#devices'); };
    const said = { off: /Names are switched off/, down: /Names are not available right now/, failed: /could not be looked up\. There may be one/, unnamed: /sources answered but had no name/, empty: /No matching traffic was seen/ };
    const only = (text, key) => { for (const [k, re] of Object.entries(said)) assert.equal(re.test(text), k === key, key + ' / ' + k + ': ' + text.slice(0, 300)); };
    const list = await named('names-off'); only(list, 'off'); assert.match(list, /192\.0\.2\.14/);
    edit = (op, d) => { if (op === 'status') d.capabilities.identity = 'unavailable'; }; const down = await named('named'); only(down, 'down'); assert.match(down, /192\.0\.2\.14/);
    edit = (op, d) => { if (op === 'entities/query') d.identity = { state: 'unavailable', names: [] }; }; only(await named('named', '192.0.2.14'), 'failed'); edit = null;
    only(await named('unnamed', '192.0.2.14'), 'unnamed');
    await named('named'); if (shots) { await page.mouse.move(1, 1); await page.screenshot({ path: path.join(shots, 'shell-' + (width > 960 ? 'desktop' : 'phone') + '.png') }); }
    edit = nobody; only(await named('named'), 'empty'); edit = null; await named('named');

    // An exact range stays as it is from page to page, in the address and in every request.
    const exact = '&minutes=37&zone=Europe%2FBerlin&end=' + (X.NOW / 60000 - 9 | 0), at = end => new Date(end * 60000).toISOString().replace('.000', ''), want = { from_utc: at((X.NOW / 60000 | 0) - 46), to_utc: at((X.NOW / 60000 | 0) - 9) };
    await page.goto(O + '/shell/live.html#page=overview' + exact); await page.locator('.ov-lead, .ov-page').first().waitFor(); await go('devices'); await ready(); assert.equal(new URL(page.url()).hash, '#page=devices' + exact); assert.deepEqual(last('rankings/query').range, want);
    await page.click('[data-address="192.0.2.14"]'); await ready(); assert.deepEqual(last('entities/query').range, want); assert.equal(new URL(page.url()).hash, '#page=devices' + exact); await clean();

    // The keyboard alone reaches the page, an address and the way back.
    const tab = async (what, found) => { for (let i = 0; i < 60 && !await page.evaluate(found); i++) await page.keyboard.press('Tab'); assert.ok(await page.evaluate(found), what); await page.keyboard.press('Enter'); };
    await go('overview'); await page.waitForFunction(() => document.activeElement.id === 'title'); await page.locator('#skip').focus(); if (width < 960) { await tab('menu', () => document.activeElement.id === 'menu'); await page.locator('#drawer[open]').waitFor(); }
    await tab('Devices link', () => document.activeElement.dataset.page === 'devices'); await ready(); await page.waitForFunction(() => document.activeElement.id === 'title'); assert.equal(await page.locator('dialog[open]').count(), 0);
    if (await page.locator('.dv-title').count()) { await tab('all addresses', () => /All addresses/.test(document.activeElement.textContent)); await ready(); }
    await tab('an address', () => document.activeElement.dataset.address === '192.0.2.14'); await ready(); assert.equal(await page.innerText('.dv-title'), 'studio-mac.invalid');

    // Only this page's own read says that the session is over, while the status and the session still answer. The shell hears it too: it stops
    // looking at the session, also after minutes, until a page is answered again. The range is fixed here, so nothing else asks in between.
    const looks = () => calls.filter(c => c.op === 'session').length, wait = async seconds => { for (let i = 0; i < seconds; i += 5) { await page.clock.runFor(5000); await page.waitForTimeout(20); } };
    let seen = looks(); await wait(35); assert.ok(looks() > seen, 'looks while signed in'); assert.match(page.url(), /end=\d+/);
    refused = 'rankings/query'; await page.getByRole('button', { name: 'All addresses' }).click(); await page.locator('.dv-lead').filter({ hasText: 'Sign in to see devices' }).waitFor(); assert.doesNotMatch(await page.innerHTML('#main'), PRIVATE);
    seen = looks(); await wait(95); assert.equal(looks(), seen, 'no look after the refusal');
    refused = null; await go('overview'); await go('devices'); await page.locator('#devices .dv-name').first().waitFor(); await ready(); await until(() => looks() > seen, 'a look after a new answer'); seen = looks(); await wait(35); assert.ok(looks() > seen, 'looks again');
    await page.click('[data-address="192.0.2.14"]'); await ready();

    // Another tab signs out while an address is being read. Nothing is left at once, and the late answers bring nothing back.
    stuck = []; await page.click('#toggle'); await until(() => stuck.length, 'a read on its way');
    const reload = page.waitForEvent('load'); await page.evaluate(() => { const frame = document.createElement('iframe'); document.body.append(frame); new frame.contentWindow.BroadcastChannel('flowwatch-session').postMessage(0); }); await reload;
    gone = true; stuck.forEach(r => r()); stuck = null; await page.locator('#main a', { hasText: 'Sign in' }).waitFor(); assert.doesNotMatch(await page.innerHTML('#main'), PRIVATE); assert.equal(await page.locator('#main a', { hasText: 'Sign in' }).getAttribute('href'), '../account/live/index.html');
    gone = false; await page.reload(); await page.locator('#devices .dv-name').first().waitFor(); await ready();

    // A session that ends here clears the other pages and every history entry too.
    await page.click('[data-address="192.0.2.14"]'); await ready(); gone = true; await page.getByRole('button', { name: 'All addresses' }).click(); await page.locator('.dv-lead').filter({ hasText: 'Sign in to see devices' }).waitFor(); assert.equal(await page.getAttribute('.dv-lead a', 'href'), '../account/live/index.html');
    assert.doesNotMatch(await page.innerHTML('#main'), /198\.51|\.invalid|data-address/); assert.deepEqual((await picked()).filter, {}); gone = false;
    await page.goBack(); await ready(); assert.ok(await page.isVisible('.dv-list'), 'the list'); assert.match(await page.innerText('.dv-lead'), /were cleared/);
    // And one that ends on the flow explorer clears this page.
    await page.click('[data-address="192.0.2.14"]'); await ready(); gone = true; await page.getByRole('button', { name: 'View matching flows' }).click(); await page.locator('.flow-message').filter({ hasText: 'Signed out' }).waitFor(); gone = false;
    await page.goBack(); await ready(); assert.equal(await page.locator('.dv-title').count(), 0); assert.match(await page.innerText('.dv-lead'), /were cleared/);
    assert.deepEqual(problems, []); await page.context().close(); console.log('live shell at ' + width + ' px passed');
  }
};
