'use strict';
/* Drives preview.html in Chromium without a network. Answers come from fixtures.js.
   node pages/devices/tests/browser.js              fixtures
   node pages/devices/tests/browser.js --update     also write ../screenshots
   MOCK=http://127.0.0.1:8088 node …                only the short run against the shared read API mock */
const assert = require('node:assert/strict'), fs = require('node:fs'), path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require('playwright');
const X = require('./fixtures.js'), shell = require('./shell.js');
const root = path.join(__dirname, '../../..'), shots = path.join(__dirname, '../screenshots'), update = process.argv.includes('--update'), mock = process.env.MOCK;
const ORIGIN = 'http://flowwatch.test', PAGE = ORIGIN + '/pages/devices/preview.html', MIN = 60000;
const TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' };
const PRIVATE = /192\.0\.2|198\.51|203\.0|2001:db8|\.invalid/i;
const until = async (check, what) => { for (let i = 0; i < 200; i++) { if (await check()) return; await new Promise(r => setTimeout(r, 25)); } throw new Error('Timed out: ' + what); };

(async () => {
  const browser = await chromium.launch(), results = [], only = process.env.ONLY;
  async function visit({ scenario = 'named', hash = '', edit, ready = true, ...options } = {}) {
    const context = await browser.newContext({ viewport: { width: 1280, height: 900 }, locale: 'en-US', colorScheme: 'light', ...options });
    context.setDefaultTimeout(5000);
    const page = await context.newPage(), api = { scenario, minutes: 0, edit, calls: [], problems: [], down: false };
    const pending = new Set(), onPurpose = new Set(); // requests without an answer, and those a check is holding back
    page.on('request', r => { if (r.url().startsWith(ORIGIN + '/api/')) pending.add(r); });
    for (const end of ['requestfinished', 'requestfailed']) page.on(end, r => pending.delete(r));
    page.on('pageerror', e => api.problems.push(e.message));
    page.on('dialog', d => { api.problems.push('dialog'); d.dismiss(); });
    page.on('console', m => { if (PRIVATE.test(m.text())) api.problems.push('private text in console'); if (m.type() === 'error' && !/Failed to load resource/.test(m.text())) api.problems.push(m.text()); });
    await page.route('**/*', async route => {
      const request = route.request(), url = new URL(request.url());
      if (url.origin !== ORIGIN) { api.problems.push('request to ' + url.origin); return route.abort(); }
      if (!url.pathname.startsWith('/api/')) { const f = path.join(root, url.pathname); return fs.existsSync(f) ? route.fulfill({ contentType: TYPES[path.extname(f)], body: fs.readFileSync(f) }) : route.fulfill({ status: 404 }); }
      const op = url.pathname.slice('/api/v1/'.length), body = request.postDataJSON();
      if (url.search) api.problems.push('query in URL');
      api.calls.push({ op, body });
      if (api.down) return route.abort('connectionrefused');
      try {
        const ask = async (s = api.scenario) => {
          if (!mock) return X.service(s, X.NOW + api.minutes * MIN)(op, body);
          const r = await fetch(mock + url.pathname, { method: request.method(), headers: { 'Content-Type': 'application/json' }, body: body ? JSON.stringify(body) : undefined });
          return { status: r.status, data: await r.json() };
        };
        const hold = held => new Promise(go => { onPurpose.add(request); held.push(() => { onPurpose.delete(request); go(); }); });
        const a = await (api.edit ? api.edit(op, body, ask, hold) : ask());
        await route.fulfill({ status: a.status, contentType: 'application/json', headers: a.retry ? { 'Retry-After': a.retry } : {}, body: JSON.stringify(a.data) }).catch(() => {});
      } catch (e) { api.problems.push(e.stack); }
    });
    await page.clock.install({ time: X.NOW });
    await page.goto(PAGE + hash);
    const idle = async () => { // real time, so that the page's clock never overtakes an answer
      for (const end = Date.now() + 2000; ; await new Promise(r => setTimeout(r, 10))) {
        const late = [...pending].filter(r => !onPurpose.has(r)).map(r => new URL(r.url()).pathname);
        if (!late.length) return; if (Date.now() > end) throw Error('No answer to ' + late.join(', '));
      }
    };
    const t = { page, api, idle, text: (s = '#page') => page.innerText(s), count: op => api.calls.filter(c => c.op.startsWith(op)).length,
      row: a => page.innerText(`tr:has([data-address="${a}"])`),
      settled: () => until(async () => await page.getAttribute('#page > .fw-stack', 'aria-busy') === 'false' && !await page.locator('.fw-loading').count() && !/Looking up the name/.test(await t.text()) && !await page.isDisabled('#toggle'), 'page to load'),
      look: async a => { await page.getByRole('button', { name: new RegExp('name of ' + a + '$') }).click(); await t.settled(); return t.row(a); },
      open: async a => { await page.click(`[data-address="${a}"]`); await t.settled(); },
      pass: async m => { api.minutes += m; for (let left = m * MIN + 1000; left > 0; left -= 5000) { await idle(); await page.clock.runFor(Math.min(left, 5000)); } }, // in steps shorter than the client's timeout
      clean: async () => assert.doesNotMatch(await page.evaluate(() => JSON.stringify([location.href, history.state, document.title, { ...localStorage }, { ...sessionStorage }])), PRIVATE) };
    if (ready) await t.settled();
    return t;
  }
  async function check(name, run) {
    if (only && !name.includes(only)) return;
    const pages = [], open = async o => { const t = await visit(o); pages.push(t); return t; };
    try { await run(open); for (const t of pages) { assert.deepEqual(t.api.problems, []); await t.clean(); } } catch (e) { for (const t of pages) if (t.api.problems.length) console.error(t.api.problems); e.message = name + ': ' + e.message; throw e; } finally { for (const t of pages) await t.page.context().close(); }
    results.push(name);
  }
  const gate = match => { const held = []; return { held, edit: async (op, body, ask, hold) => { const a = await ask(); if (match(op, body)) await hold(held); return a; } }; };
  const out = { status: 401, data: { error: 'sign_in_required' } }, no = { status: 403, data: { error: 'forbidden' } }, bad = { status: 503, data: { error: 'unavailable' } };

  const checks = mock ? [['the shared mock works end to end', async open => {
    const t = await open(); assert.match(await t.look('192.0.2.14'), /studio-mac\.invalid/); assert.match(await t.look('192.0.2.32'), /Names disagree/); assert.equal(t.count('entities'), 2);
    await t.page.getByRole('button', { name: 'Next' }).click(); await t.settled(); assert.match(await t.text('.dv-list'), /11–1\d of 1\d/); await t.page.getByRole('button', { name: 'Previous' }).click(); await t.settled();
    await t.open('192.0.2.14'); assert.match(await t.text('.dv-one'), /Who had this address\?.*Top peers.*198\.51\.100\.42.*TCP \(6\)/s); assert.ok(await t.page.locator('.fc-plot svg').count());
  }]] : [
    ['from disk it asks nothing', async () => {
      const page = await browser.newPage(), asked = [], here = pathToFileURL(root).href;
      page.on('request', r => { if (!r.url().startsWith(here)) asked.push(r.url()); });
      await page.goto(pathToFileURL(path.join(__dirname, '../preview.html')).href);
      await until(async () => /clock is not known/.test(await page.innerText('#period')), 'offline message');
      assert.deepEqual(asked, []); await page.close();
    }],
    ['the list shows addresses at once and asks for no name', async open => {
      const t = await open(); await t.pass(1); await until(() => t.count('rankings') === 2, 'refresh'); await t.settled();
      assert.equal(await t.page.locator('.dv-name').count(), 10); assert.equal(t.count('entities'), 0); assert.doesNotMatch(await t.text(), /\.invalid/); assert.match(await t.row('2001:db8::14'), /^2001:db8::14\s+IPv6/);
      await t.page.getByRole('button', { name: 'Next' }).click(); assert.match(await t.text('.dv-list'), /11–1\d of 1\d/); assert.equal(t.count('entities'), 0); assert.equal(t.count('rankings'), 2);
    }],
    ['an expanded row shows where its name comes from, and its address stays the heading', async open => {
      const t = await open(); let n = 0;
      for (const [a, re] of [['192.0.2.14', /DHCP lease covers this range.*studio-mac\.invalid.*High confidence/s], ['2001:db8::14', /Called “studio-mac\.invalid” now.*name of today/s], ['192.0.2.32', /Names disagree/], ['192.0.2.61', /Changed hands.*tablet-a\.invalid.*tablet-b\.invalid/s], ['192.0.2.98', /Part of the time “living-room-tv\.invalid”/]]) {
        const row = await t.look(a); assert.match(row, re, a); assert.ok(row.startsWith(a)); assert.equal(t.count('entities'), ++n); assert.equal(await t.page.locator('.dv-proof:not(:empty)').count(), 1);
      }
      await t.page.getByRole('button', { name: /name of 192\.0\.2\.98$/ }).click(); assert.equal(await t.page.locator('.dv-proof:not(:empty)').count(), 0); assert.equal(t.count('entities'), n);
    }],
    ['undated, stale, failed, hostile and missing names', async open => {
      const t = await open(), net = async x => { await t.page.fill('#dv-net', x); await t.page.keyboard.press('Enter'); await t.settled(); }; await net('192.0.2.128/26');
      for (const [a, re] of [['192.0.2.130', /Not “old-laptop\.invalid” at this time/], ['192.0.2.140', /Name unknown/], ['192.0.2.160', /Likely “kiosk\.invalid”/], ['192.0.2.150', /<img src=x onerror=alert\(1\)>/], ['192.0.2.170', /Undated name “thermostat\.invalid”.*did not report an end.*end not reported/s]]) assert.match(await t.look(a), re);
      assert.equal(await t.page.locator('#page img').count(), 0); await t.open('192.0.2.170'); assert.equal(await t.page.innerText('.dv-title'), '192.0.2.170'); await t.page.getByRole('button', { name: 'All addresses' }).click(); await t.settled();
      await net('2001:db8::a1b2:0:0:0/80, 192.0.2.120/32'); assert.match(await t.look(X.TEMP), /No name/); assert.match(await t.look('192.0.2.120'), /Called “nas\.example\.invalid” now.*Not reported/s);
    }],
    ['with names switched off there is nothing to expand', async open => {
      const t = await open({ scenario: 'names-off' }); assert.equal(await t.page.locator('.dv-more').count(), 0); assert.match(await t.text(), /Names are switched off/); await t.open('192.0.2.14'); assert.equal(await t.page.innerText('.dv-title'), '192.0.2.14'); assert.match(await t.text('.dv-one'), /Not looked up/);
    }],
    ['aggregate-only sites and viewers get an explanation and send no detail request', async open => {
      for (const [scenario, re] of [['aggregate', /switched off.*offers totals only/s], ['viewer', /don’t have access/]]) {
        const t = await open({ scenario }); assert.match(await t.text(), re); assert.equal(t.count('rankings') + t.count('entities'), 0); assert.doesNotMatch(await t.text(), PRIVATE); assert.ok(await t.page.isHidden('.dv-list'));
      }
      const t = await open({ scenario: 'error' }); assert.match(await t.text(), /not available right now/); assert.equal(t.count('rankings'), 0);
    }],
    ['expanding and opening an address share one question', async open => {
      const g = gate(op => op.startsWith('entities')), t = await open({ edit: g.edit }), more = a => t.page.getByRole('button', { name: new RegExp('name of ' + a + '$') });
      await more('192.0.2.14').click(); await until(() => g.held.length === 1, 'question'); assert.match(await t.row('192.0.2.14'), /Looking up the name/);
      await t.page.click('[data-address="192.0.2.14"]'); await until(() => t.count('rankings') === 3, 'detail'); g.held[0](); await t.settled();
      assert.equal(t.count('entities'), 1); assert.equal(await t.page.innerText('.dv-title'), 'studio-mac.invalid');
      await t.page.getByRole('button', { name: 'All addresses' }).click(); await t.settled(); assert.equal(t.count('entities'), 1);
    }],
    ['another row, another range or closing the row cancels the question', async open => {
      const g = gate(op => op.startsWith('entities')), t = await open({ edit: g.edit }), gone = [], more = a => t.page.getByRole('button', { name: new RegExp('name of ' + a + '$') });
      t.page.on('requestfailed', r => { if (/entities/.test(r.url())) gone.push(r.postDataJSON().entity.value); });
      await more('192.0.2.14').click(); await until(() => g.held.length === 1, 'first'); await more('192.0.2.32').click(); await until(() => g.held.length === 2 && gone.length === 1, 'second');
      await more('192.0.2.32').click(); await until(() => gone.length === 2, 'closing'); await new Promise(r => setTimeout(r, 50)); assert.equal(await t.page.textContent('#page p.fw-sr'), '', 'a cancelled question is not a failed one'); await more('192.0.2.61').click(); await until(() => g.held.length === 3, 'third');
      await t.page.selectOption('#preset', '15'); await until(() => gone.length === 3, 'range'); assert.deepEqual(gone, ['192.0.2.14', '192.0.2.32', '192.0.2.61']);
      g.held.forEach(r => r()); await until(() => g.held.length === 4, 'the open row asks for the new range'); g.held[3](); await t.settled(); assert.match(await t.row('192.0.2.61'), /tablet-b/); assert.doesNotMatch(await t.text(), /studio|printer/);
      t.api.minutes++; await t.idle(); await t.page.clock.runFor(41000); await until(() => g.held.length === 5, 'next minute'); assert.match(await t.row('192.0.2.61'), /tablet-b/); g.held[4](); await t.settled();
    }],
    ['ranking order, family and network go to the service', async open => {
      const t = await open(), last = () => t.api.calls.filter(c => c.op.startsWith('rankings')).at(-1).body;
      for (const k of ['bytes', 'packets', 'peers', 'last_seen']) { await t.page.selectOption('#dv-order', k); await t.settled(); assert.equal(last().order_by, k); assert.equal(await t.page.locator('th[aria-sort=descending]').count(), 1); }
      await t.page.selectOption('#dv-family', '6'); await t.settled(); assert.deepEqual(last().filter, { family: [6] }); assert.doesNotMatch(await t.text('.dv-table'), /IPv4/);
      const n = t.api.calls.length; await t.page.fill('#dv-net', '192.0.2.1/24'); await t.page.keyboard.press('Enter'); assert.match(await t.text('.dv-choices'), /without host bits/); assert.equal(t.api.calls.length, n); assert.equal(await t.page.getAttribute('#dv-net', 'aria-invalid'), 'true');
    }],
    ['one address: traffic, identity, peers, protocols and flows', async open => {
      const t = await open(); await t.open('192.0.2.14'); const text = await t.text('.dv-one');
      assert.match(text, /studio-mac\.invalid/); assert.match(text, /Address\s+192\.0\.2\.14/); assert.match(text, /DHCP lease covers this range/); assert.match(text, /DHCP lease · High confidence/); assert.match(text, /From 1 Dec, 00:00 UTC to 1 Dec, 23:00 UTC/);
      assert.match(text, /342 records/); assert.match(text, /Share of 341 records/); assert.match(text, /to itself count twice/); assert.match(text, /bytes, reported by \d+ of 342 records/); assert.match(text, /sampled, and nothing is scaled up/); assert.match(text, /198\.51\.100\.42/); assert.match(text, /TCP \(6\)/); assert.match(text, /1 min average/);
      assert.doesNotMatch(await t.text('.dv-plot'), /window/i); assert.equal(await t.page.evaluate(() => document.activeElement.className), 'dv-title');
      await t.page.selectOption('#dv-side', 'source'); const sent = +/([\d,]+) records/.exec(await t.text('.fw-total'))[1]; await t.page.selectOption('#dv-side', 'destination'); assert.equal(sent + +/([\d,]+) records/.exec(await t.text('.fw-total'))[1], 342);
      await t.page.getByRole('button', { name: 'View matching flows' }).click(); assert.deepEqual(await t.page.evaluate(() => previewHandoff.get()), { filter: { address: ['192.0.2.14'] }, source: null, device: null, reason: '', lost: false }); assert.match(t.page.url(), /page=investigate&minutes=60&zone=UTC&end=\d{8}$/);
      await t.page.goBack(); await t.settled(); assert.match(await t.text('.dv-one'), /192\.0\.2\.14/);
    }],
    ['filters of other pages apply, can be cleared, and unknown ones ask nothing', async open => {
      const t = await open(), last = () => t.api.calls.filter(c => c.op.startsWith('rankings')).at(-1).body.filter, hand = async s => { await t.page.evaluate(x => { previewHandoff.set(x); dispatchEvent(new PopStateEvent('popstate')); }, s); await t.settled(); };
      await hand({ filter: { protocol: [6], address: ['192.0.2.0/25', '192.0.2.160'] } }); assert.match(await t.text('.dv-list'), /Also filtered by protocol 6/); assert.equal(await t.page.inputValue('#dv-net'), '192.0.2.0/25, 192.0.2.160'); assert.deepEqual(last(), { protocol: [6], address: ['192.0.2.0/25', '192.0.2.160'] });
      await t.open('192.0.2.14'); assert.match(await t.text('.dv-one'), /Filters can’t narrow it.*follow the filters/s); assert.deepEqual(last(), { protocol: [6], address: ['192.0.2.14'] }); await t.page.goBack(); await t.settled();
      await t.page.getByRole('button', { name: 'Clear these filters' }).click(); await t.settled(); assert.deepEqual(last(), { address: ['192.0.2.0/25', '192.0.2.160'] });
      await hand({ filter: { address: ['198.51.100.0/24'] }, device: '192.0.2.61' }); assert.match(await t.text('.dv-one'), /outside the chosen network/); await t.page.getByRole('button', { name: 'View matching flows' }).click(); assert.match(await t.page.evaluate(() => previewHandoff.get().reason), /replaces the network filter/); await t.page.goBack(); await t.settled();
      const n = t.count('rankings'); await hand({ filter: { application: ['x'] } }); assert.match(await t.text(), /can’t be used here/); assert.equal(t.count('rankings'), n); await t.page.getByRole('button', { name: 'Clear filters' }).click(); await t.settled(); assert.equal(await t.page.locator('.dv-name').count(), 10);
    }],
    ['clearing the shared selection elsewhere empties this page', async open => {
      const t = await open(); await t.open('192.0.2.14'); await t.page.evaluate(() => previewHandoff.clear()); assert.doesNotMatch(await t.page.innerHTML('#page'), /198\.51|2001:db8|\.invalid|192\.0\.2/);
    }],
    ['detail says why a name is not proof', async open => {
      const t = await open();
      for (const [a, re] of [['192.0.2.61', /Changed hands.*one after the other.*tablet-a\.invalid.*to 1 Dec, 13:25 UTC.*tablet-b\.invalid.*From 1 Dec, 13:30 UTC/s], ['2001:db8::14', /DNS gives the name of today.*Current DNS label.*several IPv6 addresses/s], ['192.0.2.98', /Known from 1 Dec, 13:20 UTC.*may belong to another device/s], ['192.0.2.120', /bytes not reported/]]) {
        if (a === '192.0.2.120') { await t.page.fill('#dv-net', a); await t.page.keyboard.press('Enter'); await t.settled(); }
        await t.open(a); assert.match(await t.text('.dv-one'), re, a); assert.equal(await t.page.innerText('.dv-title'), a); await t.page.getByRole('button', { name: 'All addresses' }).click(); await t.settled();
        await until(() => t.page.evaluate(x => document.activeElement.dataset.address === x, a), 'focus back on ' + a);
      }
    }],
    ['missing time is hatched and never idle', async open => {
      const t = await open({ scenario: 'gaps' }); assert.match(await t.text('.dv-list'), /detailed records were lost.*Part of the range is missing/s); await t.open('192.0.2.14');
      await t.page.click('.fc-data summary'); await until(async () => /No usable data for 4 min/.test(await t.text('.fc-data')), 'missing row'); assert.doesNotMatch(await t.text('.fc-data'), /Idle/);
      const day = await open({ scenario: 'gaps', hash: '#page=overview&minutes=1440&zone=UTC' }); await day.open('192.0.2.14'); await day.page.click('.fc-plot'); await day.page.keyboard.press('End');
      const said = []; for (let i = 0; i < 40; i++) { said.push(await day.page.getAttribute('.fc-plot', 'aria-valuetext')); await day.page.keyboard.press('ArrowLeft'); } assert.match(said.join(), /missing/);
      assert.match(await day.text('.dv-plot'), /Missing, value unknown/);
    }],
    ['large counters stay exact', async open => {
      const t = await open({ scenario: 'large' }), want = X.service('large')('rankings/query', { range: { from_utc: X.iso(X.at(0)), to_utc: X.iso(X.at(60)) }, dimension: 'address', limit: 100 }).data.items.find(i => i.key === '192.0.2.14').totals.packets.value;
      assert.ok(BigInt(want) > 2n ** 64n); assert.ok((await t.row('192.0.2.14')).includes(BigInt(want).toLocaleString('en-US')));
    }],
    ['reload forgets the address and says so; Back and Forward find it', async open => {
      const t = await open(); await t.open('192.0.2.14'); await t.page.goBack(); await t.settled(); assert.ok(await t.page.isHidden('.dv-one')); await t.page.goForward(); await t.settled(); assert.equal(await t.page.innerText('.dv-title'), 'studio-mac.invalid');
      await t.page.reload(); await t.settled(); assert.match(await t.text(), /were cleared, because addresses are never stored/); assert.ok(await t.page.isVisible('.dv-list'));
    }],
    ['losing access clears everything, and a late answer restores nothing', async open => {
      for (const [reply, re] of [[out, /Sign in to see devices/], [no, /don’t have access/]]) for (const from of ['list', 'detail']) {
        const t = await open(); if (from === 'detail') await t.open('192.0.2.14'); else await t.look('192.0.2.14');
        const held = []; t.api.edit = async (op, body, ask, hold) => { const a = await ask(); if (op.startsWith('entities') && from === 'list' || body?.dimension === 'protocol') return reply; if (op !== 'status') await hold(held); return a; };
        t.api.minutes++; await t.idle(); await t.page.clock.runFor(41000); // just past the minute, so nothing held has timed out
        if (from === 'list') { await until(() => held.length, 'ranking'); held.shift()(); }
        await until(async () => re.test(await t.text()), 'cleared from ' + from); held.forEach(r => r()); await new Promise(r => setTimeout(r, 80));
        assert.doesNotMatch(await t.page.innerHTML('#page'), /198\.51|203\.0|2001:db8|\.invalid|192\.0\.2/); assert.match(await t.text(), re);
        assert.equal(await t.page.inputValue('#dv-net'), '');
        t.api.edit = undefined; await t.page.clock.runFor(6000); const n = t.count('entities'); await t.page.selectOption('#preset', '60'); await t.page.selectOption('#preset', '15'); // someone else signs in
        await t.settled(); assert.equal(await t.page.locator('.dv-name').count(), 10); assert.equal(t.count('entities'), n); assert.doesNotMatch(await t.text(), /\.invalid/, 'an old name came back');
      }
    }],
    ['an older range that answers late changes nothing', async open => {
      const g = gate((op, body) => op.startsWith('rankings') && Date.parse(body.range.from_utc) === X.at(0)), t = await open({ edit: g.edit, ready: false });
      await until(() => g.held.length === 1, 'first'); await t.page.selectOption('#preset', '15'); await t.settled(); const now = await t.text('.dv-list'); g.held[0](); await new Promise(r => setTimeout(r, 80)); assert.equal(await t.text('.dv-list'), now);
    }],
    ['a failing lookup, peer list or service leaves the rest', async open => {
      const t = await open({ edit: async (op, body, ask) => op.startsWith('entities') && body.entity.value === '192.0.2.32' || body?.dimension === 'protocol' ? bad : ask() });
      assert.equal(await t.page.locator('.dv-name').count(), 10); assert.match(await t.look('192.0.2.32'), /Name unknown.*There may be one.*Try again/s); assert.doesNotMatch(await t.text('.dv-list'), /No name/); await t.open('192.0.2.14'); assert.match(await t.text('.dv-one'), /Protocols\s+Devices are not available right now.*Try again/s); assert.match(await t.text('.dv-one'), /198\.51\.100\.42/);
      t.api.down = true; await t.pass(1); await until(async () => /could not be confirmed/.test(await t.text()), 'offline'); assert.doesNotMatch(await t.page.innerHTML('#page'), /342|192\.0\.2\.14|studio-mac/); // without the status, nothing says that access still holds
    }],
    ['a wait asked for by the service is kept', async open => {
      const t = await open(); t.api.edit = async () => ({ status: 429, data: { error: 'too_many_requests' }, retry: '90' }); await t.pass(1); await until(async () => /could not be confirmed/.test(await t.text()), 'wait');
      const n = t.api.calls.length; t.api.edit = undefined; await t.page.selectOption('#preset', '15'); await t.idle(); await t.page.clock.runFor(25000); assert.equal(t.api.calls.length, n); assert.match(await t.text(), /Too many requests/); await t.idle(); await t.page.clock.runFor(70000); await t.settled(); assert.doesNotMatch(await t.text(), /Too many requests/);
    }],
    ['a busy service is asked again, and is not taken for a failed lookup', async open => {
      const busy = { status: 429, data: { error: 'too_many_requests' }, retry: '1' }, seen = new Set();
      const t = await open(); t.api.edit = async (op, body, ask) => { const k = op + JSON.stringify(body?.entity ?? ''); if (op === 'status' || seen.has(k)) return ask(); seen.add(k); return busy; };
      await t.page.getByRole('button', { name: /name of 192\.0\.2\.14$/ }).click();
      for (let i = 0; i < 20; i++) { await t.idle(); await t.page.clock.runFor(1100); } await t.settled();
      assert.match(await t.row('192.0.2.14'), /studio-mac\.invalid/); assert.doesNotMatch(await t.text(), /Name unknown|Too many/); assert.ok(seen.size > 1);
    }],
    ['rows hold still while one has focus', async open => {
      const t = await open(); await t.page.focus('[data-address="192.0.2.61"]'); const n = t.count('rankings'); await t.pass(1); await until(() => t.count('rankings') === n + 1, 'refresh'); await new Promise(r => setTimeout(r, 80));
      assert.equal(await t.page.evaluate(() => document.activeElement.dataset.address), '192.0.2.61');
    }],
    ['more than 24 hours offers a shorter range', async open => {
      const t = await open({ hash: '#page=overview&minutes=10080&zone=UTC' }); assert.match(await t.text(), /at most 24 hours/); assert.equal(t.count('rankings'), 0); await t.page.click('.dv-lead a'); await t.settled(); assert.ok(await t.page.isVisible('.dv-list'));
      await t.open('192.0.2.14'); assert.match(await t.text('.dv-plot'), /5 min average/);
    }],
    ['no sideways scrolling, and targets are large enough', async open => {
      for (const width of [320, 390, 768, 960, 1280]) for (const a of [null, '192.0.2.61']) {
        const t = await open({ viewport: { width, height: 800 } }); if (a) await t.open(a); else await t.look('192.0.2.61');
        assert.ok(await t.page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), width + ' ' + a);
        const tiny = await t.page.$$eval('#page button, #page select, #page input', all => all.filter(x => x.checkVisibility() && x.getBoundingClientRect().height < 24).map(x => x.textContent)); assert.deepEqual(tiny, []);
      }
    }],
    ['everything works by keyboard alone', async open => {
      const t = await open(); await t.page.focus('#dv-order'); const seen = []; for (let i = 0; i < 4; i++) { await t.page.keyboard.press('Tab'); seen.push(await t.page.evaluate(() => document.activeElement.id || document.activeElement.textContent)); }
      assert.deepEqual(seen, ['dv-family', 'dv-net', 'Apply', '192.0.2.14']); await t.page.keyboard.press('Enter'); await t.settled(); await t.page.keyboard.press('Shift+Tab'); assert.equal(await t.page.evaluate(() => document.activeElement.textContent), 'All addresses'); await t.page.keyboard.press('Enter'); await t.settled();
      await until(() => t.page.evaluate(() => document.activeElement.dataset.address === '192.0.2.14'), 'focus on the row');
    }]
  ];
  let failed = 0;
  const queue = [...checks]; // each check has its own browser contexts, so a few can run side by side
  await Promise.all([1, 2, 3, 4].map(async () => { for (let c; (c = queue.shift());) try { await check(...c); } catch (e) { failed++; console.error('FAIL ' + e.message.slice(0, 1500)); } }));
  if (update && !mock) {
    fs.mkdirSync(shots, { recursive: true });
    for (const [file, a, o] of [['list-desktop', null, {}], ['list-desktop-dark', null, { colorScheme: 'dark' }], ['list-phone', null, { viewport: { width: 390, height: 844 } }], ['detail-desktop', '192.0.2.14', {}], ['detail-reassigned', '192.0.2.61', {}],
      ['detail-phone-dark', '192.0.2.61', { viewport: { width: 390, height: 844 }, colorScheme: 'dark' }], ['aggregate', null, { scenario: 'aggregate' }], ['forced-colors', '192.0.2.14', { forcedColors: 'active' }]]) {
      const t = await visit(o); if (a) await t.open(a); else if (!o.scenario) await t.look('192.0.2.61'); await t.page.evaluate(() => document.activeElement.blur()); await t.page.screenshot({ path: path.join(shots, file + '.png'), fullPage: true }); await t.page.context().close();
    }
  }
  if (!mock && !only) await shell(browser, update && shots); await require('./access.js')(browser);
  await browser.close();
  console.log(results.length + ' of ' + checks.length + ' browser checks passed'); if (failed) process.exitCode = 1;
})().catch(e => { console.error(e); process.exit(1); });
