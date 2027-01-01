'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { chromium } = require('playwright');
const fixture = require('./fixtures.json');
const root = path.resolve(__dirname, '../../..');
const origin = 'https://flowwatch.test';
const update = process.argv.includes('--update');
const widths = [1440, 768, 390, 320];
const mixed = structuredClone(fixture.flows);
mixed.flows[1].flow.src_addr = '2001:db8::14';
mixed.flows[1].flow.dst_addr = '2001:db8::72';
mixed.flows[1].flow.family = 6;
mixed.flows[1].flow.src_port = 0;
delete mixed.flows[1].flow.ingress_vlan;

(async () => {
  const browser = await chromium.launch({ executablePath: process.env.FW_BROWSER });
  const problems = [];
    const disk = await browser.newPage({ offline: true });
    disk.on('request', r => { if (!r.url().startsWith('file:') || r.url().includes('/api/v1/')) problems.push('disk API request'); });
    await disk.goto(require('node:url').pathToFileURL(path.join(root, 'shell/live.html')).href + '#page=investigate');
    await disk.locator('.ov-lead').filter({ hasText: 'Can’t reach' }).waitFor();
    assert.ok(await disk.locator('#flows').isHidden());
    await disk.close();
  try {
    const p = await browser.newPage({ offline: true, reducedMotion: 'reduce', timezoneId: 'UTC', locale: 'en-US' });
    p.setDefaultTimeout(4500);
    await p.clock.setFixedTime(new Date('2026-12-01T14:00:20Z'));
    const requests = [];
    let capability = 'available', code = 200, response = mixed, hold;
    p.on('pageerror', e => problems.push(e.message));
    p.on('console', m => { if (/192\.0\.2|2001:db8/.test(m.text())) problems.push('private console text'); });
    await p.route('**/*', async route => {
      const request = route.request(), url = new URL(request.url());
      if (url.origin !== origin || url.search) { problems.push('unexpected destination'); return route.abort(); }
      if (url.pathname === '/api/v1/status') {
        const data = structuredClone(fixture.status);
        data.capabilities.flows = capability;
        return route.fulfill({ json: data });
      }
      // The live shell reports a person's own clicks and keys, and looks at the session. Exactly these requests.
      if (['POST /api/session/activity', 'GET /api/session'].includes(request.method() + ' ' + url.pathname + url.search) && !request.postData()) return route.fulfill({ json: { name: 'synthetic-viewer', role: 'viewer', permissions: ['read_summary'], idle_ends_utc: '2026-12-01T14:30:00Z', ends_utc: '2026-12-02T02:00:00Z' } });
      if (url.pathname === '/api/v1/flows/query') {
        assert.equal(request.method(), 'POST');
        const body = request.postDataJSON();
        requests.push(body);
        if (hold) { const save = hold; hold = null; save(route); return; }
        const data = body.cursor ? { ...mixed, flows: [fixture.large], next_cursor: null } : response;
        return route.fulfill({ status: code, json: code === 200 ? { ...data, range: body.range } : { error: 'unavailable' } });
      }
      const file = path.resolve(root, '.' + url.pathname);
      if (!file.startsWith(root + path.sep) || !fs.existsSync(file)) {
        problems.push('unexpected file ' + url.pathname); return route.abort();
      }
      return route.fulfill({ path: file });
    });
    const range = mixed.range;
    const start = origin + '/shell/live.html#page=investigate&minutes=2&zone=UTC&end=' + Date.parse(range.to_utc) / 60000;
    const status = p.locator('.flow-message');
    const wait = text => status.filter({ hasText: text }).waitFor();
    const rows = () => wait('observed records');
    const click = name => p.getByRole('button', { name, exact: true }).click();
    const last = () => requests.at(-1);
    const pivot = options => p.evaluate(args => FlowLive.investigate(args), { range, ...options });
    const privateState = async () => {
      const state = await p.evaluate(() => JSON.stringify([location.href, document.title, history.state, { ...localStorage }, { ...sessionStorage }]));
      assert.doesNotMatch(state, /192\.0|2001:db8|secret-source|nested|address|cursor/);
    };
    const fill = async (key, value) => {
      await p.locator('.flow-form select').selectOption(key);
      await p.locator('.flow-form input').fill(value);
      await p.locator('.flow-form input').press('Enter');
    };
    await p.goto(start);
    await rows();
    assert.deepEqual(last(), { range, order_by: 'observed', limit: 50 });
    assert.match(await status.innerText(), /42 observed.*Sampled/);
    assert.match(await p.innerText('#flows'), /2001:db8/);
    await fill('address', '192.0.2.1/24');
    assert.match(await p.innerText('#flow-error'), /host bits/);
    assert.equal(requests.length, 1);
    await fill('protocol', '6, 17');
    await rows();
    assert.deepEqual(last().filter, { protocol: [6, 17] });
    await fill('vlan', '0'); await rows();
    assert.deepEqual(last().filter.vlan, [0]);
    await privateState();
    await p.goBack(); await rows();
    assert.deepEqual(last().filter, { protocol: [6, 17] });
    await p.goForward(); await rows();
    assert.deepEqual(last().filter.vlan, [0]);
    await click('Reset filters'); await rows();
    assert.equal(last().filter, undefined);
    await click('Next'); await wait('Page 2');
    assert.equal(last().cursor, mixed.next_cursor);
    assert.match(await p.innerText('#flows'), /9,007,199,254,740,993/);
    await click('Restart at first page'); await rows();
    assert.equal(last().cursor, undefined);
    await p.locator('.flow-columns summary').click();
    await p.getByLabel('VLAN in', { exact: true }).check();
    await p.locator('.flow-columns summary').click();
    assert.equal(await p.locator('.fw-table tbody tr').first().locator('td').last().innerText(), '0');
    assert.equal(await p.locator('.fw-table tbody tr').nth(2).locator('td').last().innerText(), 'Not reported');
    await p.getByRole('button', { name: 'Details for flow 2' }).press('Enter');
    await click('Investigate destination'); await rows();
    assert.deepEqual(last().filter, { address: ['2001:db8::72'] });
    await click('Details for flow 1'); await click('Investigate source'); await rows();
    assert.deepEqual(last().filter, { address: ['192.0.2.14'] });
    await privateState();
    await p.reload(); await rows();
    assert.equal(last().filter, undefined);
    assert.match(await p.innerText('#flows'), /filter was cleared/);
    const before = requests.length;
    assert.equal(await pivot({ range: { ...range, to_utc: range.from_utc } }), false);
    await pivot({ filter: { source_id: ['secret-source'] } });
    await wait('Unsupported');
    assert.equal(requests.length, before);
    await pivot({ source: 'secret-source', reason: 'Includes nested networks', filter: { family: [4, 6] } });
    await rows();
    assert.deepEqual(last().filter, { family: [4, 6] });
    assert.equal(last().source_id, undefined);
    assert.match(await p.innerText('#flows'), /All sources.*cannot restrict.*nested networks/);
    await privateState();

    const delayed = new Promise(resolve => { hold = resolve; });
    await fill('port', '53');
    const late = await delayed;
    response = { ...mixed, flows: [], totals: { ...mixed.totals, records: '0' }, next_cursor: null };
    await fill('port', '443'); await rows();
    await late.fulfill({ json: mixed }).catch(() => {});
    assert.match(await p.innerText('#flows'), /No matching flows/);
    assert.equal(await p.locator('#flows table').count(), 0);
    response = mixed;
    await click('Reset filters'); await rows();
    code = 410;
    await click('Next'); await wait('expired');
    assert.equal(await p.locator('#flows table').count(), 0);
    code = 200; await click('Restart'); await rows();
    assert.equal(last().cursor, undefined);
    for (const width of widths) {
      await p.setViewportSize({ width, height: width > 800 ? 960 : 844 });
      await p.emulateMedia({ colorScheme: width < 800 ? 'dark' : 'light' });
      if (width === 390) await click('Details for flow 1');
      assert.ok(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'page reflow ' + width);
      if (update && [1440, 390].includes(width)) {
        await p.mouse.move(1, 1);
        await p.evaluate(() => document.activeElement.blur());
        await p.screenshot({ fullPage: true, path: path.join(__dirname, '../screenshots', width + '.png') });
      }
    }
    await p.goto(origin + '/shell/live.html#page=investigate&minutes=60&zone=UTC');
    await rows();
    const liveRange = last().range;
    await click('Next'); await wait('Page 2');
    assert.match(await p.innerText('#period'), /Paused/);
    assert.deepEqual(last().range, liveRange);
    assert.equal(last().cursor, mixed.next_cursor);
    for (code of [401, 403]) {
      await pivot({ filter: { address: ['192.0.2.14'] } });
      await wait(code === 401 ? 'Signed out' : 'not available to this account');
      assert.doesNotMatch(await p.innerHTML('#main'), /192\.0\.2|2001:db8/);
      assert.deepEqual(await p.evaluate(() => FlowLive.handoff.get().filter), {});
      code = 200;
      await p.goBack(); await rows();
      assert.equal(last().filter, undefined);
    }
    const pending = new Promise(resolve => { hold = resolve; });
    await pivot({ filter: { address: ['192.0.2.14'] } });
    const abandoned = await pending;
    await p.evaluate(() => FlowLive.handoff.clear());
    await abandoned.fulfill({ json: mixed }).catch(() => {});
    await p.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    assert.doesNotMatch(await p.innerHTML('#main'), /192\.0\.2|2001:db8/);
    assert.deepEqual(await p.evaluate(() => FlowLive.handoff.get().filter), {});
    for (capability of ['not_permitted', 'disabled']) {
      const n = requests.length;
      await p.reload();
      await wait(capability === 'disabled' ? 'summaries only' : 'not available to this account');
      assert.equal(requests.length, n);
      assert.equal(await p.locator('#flows table').count(), 0);
    }
    assert.deepEqual(problems, []);
    console.log('Flow explorer passed offline at four widths with paging, privacy, keyboard and access checks.');
  } finally { await browser.close(); }
})().catch(e => { console.error(e); process.exitCode = 1; });
