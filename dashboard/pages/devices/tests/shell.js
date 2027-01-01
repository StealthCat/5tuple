'use strict';
/* Drives the real live shell with the devices page in it. Same-origin answers come from fixtures.js and the flow explorer's fixtures.
   browser.js runs this once shell/view.js knows the devices page. */
const assert = require('node:assert/strict'), fs = require('node:fs'), path = require('node:path');
const X = require('./fixtures.js'), flows = require('../../flows/tests/fixtures.json').flows;
const root = path.join(__dirname, '../../..'), O = 'http://flowwatch.test', PRIVATE = /192\.0\.2|198\.51|203\.0|2001:db8|\.invalid/i;
const TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' };

module.exports = async browser => {
  for (const width of [1280, 390]) {
    const page = await (await browser.newContext({ viewport: { width, height: 860 }, locale: 'en-US' })).newPage(), calls = [], problems = [];
    let gone = false, held = null;
    page.setDefaultTimeout(5000); page.on('pageerror', e => problems.push(e.message)); page.on('console', m => { if (PRIVATE.test(m.text())) problems.push('private text in console'); });
    await page.route('**/*', async route => {
      const url = new URL(route.request().url()), body = route.request().postDataJSON();
      if (url.origin !== O || url.search) { problems.push('unexpected destination'); return route.abort(); }
      if (!url.pathname.startsWith('/api/')) { const f = path.join(root, url.pathname); return fs.existsSync(f) ? route.fulfill({ contentType: TYPES[path.extname(f)], body: fs.readFileSync(f) }) : route.fulfill({ status: 404 }); }
      const op = url.pathname.slice('/api/v1/'.length); calls.push({ op, body });
      if (gone) return route.fulfill({ status: 401, json: { error: 'sign_in_required' } });
      if (op === 'windows/query') return route.fulfill({ status: 503, json: { error: 'unavailable' } }); // the overview has its own suite
      const a = op === 'flows/query' ? { status: 200, data: { ...flows, range: body.range } } : X.service('named')(op, body);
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
    assert.doesNotMatch(await page.innerHTML('#devices'), /studio-mac|data-address/, 'a hidden page keeps nothing');
    await page.goBack(); await ready(); assert.equal(await page.innerText('.dv-title'), 'studio-mac.invalid'); assert.equal((await picked()).device, '192.0.2.14');
    await page.goBack(); await ready(); assert.ok(await page.isVisible('.dv-list')); await page.goForward(); await ready(); assert.equal(await page.innerText('.dv-title'), 'studio-mac.invalid');

    // flows -> devices, through the navigation. The filter comes along by reference.
    await go('investigate'); await page.locator('.flow-message').filter({ hasText: 'observed records' }).waitFor(); await page.evaluate(() => { FlowLive.handoff.set({ filter: { protocol: [17] } }); dispatchEvent(new PopStateEvent('popstate')); });
    await page.locator('.flow-message').filter({ hasText: 'observed records' }).waitFor(); await go('devices'); await page.locator('#devices .dv-name').first().waitFor(); await ready();
    assert.deepEqual(last('rankings/query').filter, { protocol: [17] }); assert.match(await page.innerText('.dv-list'), /Also filtered by protocol 17/); await clean();

    // Leaving cancels a name on its way. Pausing and time controls are the shell's.
    const cancelled = []; page.on('requestfailed', r => cancelled.push(new URL(r.url()).pathname));
    held = []; await page.getByRole('button', { name: 'Name of 192.0.2.14', exact: true }).click(); await page.waitForTimeout(100); assert.equal(held.length, 1);
    await go('overview'); await page.waitForTimeout(100); assert.ok(cancelled.includes('/api/v1/entities/query'), 'leaving cancels'); held.forEach(r => r()); held = null; await page.waitForTimeout(100); assert.doesNotMatch(await page.innerHTML('#devices'), /studio-mac|data-address/);
    await page.goBack(); await ready(); await page.click('#toggle'); await ready(); assert.match(page.url(), /page=devices.*end=\d+/); await clean();
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'sideways scrolling');

    // A session that ends here clears the other pages and every history entry too.
    await page.click('[data-address="192.0.2.14"]'); await ready(); gone = true; await page.getByRole('button', { name: 'All addresses' }).click(); await page.locator('.dv-lead').filter({ hasText: 'Sign in to see devices' }).waitFor();
    assert.doesNotMatch(await page.innerHTML('#main'), /198\.51|\.invalid|data-address/); assert.deepEqual((await picked()).filter, {}); gone = false;
    await page.goBack(); await ready(); assert.ok(await page.isVisible('.dv-list')); assert.match(await page.innerText('.dv-lead'), /were cleared/);
    // And one that ends on the flow explorer clears this page.
    await page.click('[data-address="192.0.2.14"]'); await ready(); gone = true; await page.getByRole('button', { name: 'View matching flows' }).click(); await page.locator('.flow-message').filter({ hasText: 'Signed out' }).waitFor(); gone = false;
    await page.goBack(); await ready(); assert.equal(await page.locator('.dv-title').count(), 0); assert.match(await page.innerText('.dv-lead'), /were cleared/);
    assert.deepEqual(problems, []); await page.context().close(); console.log('live shell at ' + width + ' px passed');
  }
};
