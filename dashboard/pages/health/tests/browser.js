'use strict';
/* Drives preview.html in Chromium without a network. Answers come from fixtures.js, by a service clock that the test moves.
   node pages/health/tests/browser.js            check
   node pages/health/tests/browser.js --update   also refresh ../screenshots */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require('playwright');
const fixtures = require('./fixtures.js');
const flows = require('../../flows/tests/fixtures.json').flows, recorded = require('../../overview/tests/answers.json');

const root = path.join(__dirname, '../../..'), shots = path.join(__dirname, '../screenshots'), update = process.argv.includes('--update');
const ORIGIN = 'http://flowwatch.test', PAGE = ORIGIN + '/pages/health/preview.html', LIVE = ORIGIN + '/shell/live.html', MIN = 60000, T0 = fixtures.NOW;
const TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' };
const until = async (check, what) => { for (let i = 0; i < 200; i++) { if (await check()) return; await new Promise(r => setTimeout(r, 25)); } throw new Error('Timed out: ' + what); };
// The other pages get their own recorded answers, for whatever range they ask.
const ranking = d => { const k = Object.keys(recorded.answers).find(x => x.startsWith('healthy rankings/query') && JSON.parse(x.slice(23)).dimension === d); return JSON.parse(recorded.bodies[recorded.answers[k][1]]); };
const whole = s => ({ ...s, capabilities: { ...s.capabilities, flows: 'available', rankings: 'available' }, retention: { ...s.retention, detail_seconds: 86400 } });
const pause = ms => new Promise(r => setTimeout(r, ms));

(async () => {
  const browser = await chromium.launch(), results = [], only = process.env.ONLY;

  /* A page with a fake service. t.api.name and t.api.minutes can change at any time. api.edit(op, body, ask, hold) may replace an answer or wait. */
  async function visit({ name = 'healthy', hash = '#page=collector&minutes=60&zone=UTC', skew = 0, edit, ready = true, url = PAGE, ...options } = {}) {
    const context = await browser.newContext({ viewport: { width: 1280, height: 900 }, locale: 'en-US', colorScheme: 'light', ...options });
    const page = await context.newPage(), api = { name, minutes: 0, edit, down: false, calls: [], problems: [] };
    const pending = new Set(), onPurpose = new Set(); // requests without an answer, and those a check is holding back
    page.on('request', r => { if (r.url().startsWith(ORIGIN + '/api/')) pending.add(r); });
    for (const end of ['requestfinished', 'requestfailed']) page.on(end, r => pending.delete(r));
    page.on('pageerror', e => api.problems.push(e.message));
    page.on('console', m => { if (m.type() === 'error' && !/Failed to load resource/.test(m.text())) api.problems.push(m.text()); });
    await page.route('**/*', async route => {
      const request = route.request(), url = new URL(request.url());
      if (url.origin !== ORIGIN) { api.problems.push('request to ' + url.origin); return route.abort(); }
      if (!url.pathname.startsWith('/api/')) {
        const f = path.join(root, url.pathname);
        return fs.existsSync(f) ? route.fulfill({ contentType: TYPES[path.extname(f)], body: fs.readFileSync(f) }) : route.fulfill({ status: 404 });
      }
      // The live shell reports a person's own clicks and keys, and looks at the session. Exactly these requests, and only there.
      if (['POST /api/session/activity', 'GET /api/session'].includes(request.method() + ' ' + url.pathname + url.search) && !request.postData() && page.url().startsWith(LIVE)) return route.fulfill({ json: { name: 'synthetic-viewer', role: 'viewer', permissions: ['read_summary'], idle_ends_utc: '2026-12-02T02:00:00Z', ends_utc: '2026-12-02T02:00:00Z' } });
      const op = url.pathname.slice('/api/v1/'.length), body = request.postDataJSON(), now = T0 + api.minutes * MIN;
      api.calls.push({ op, body });
      if (api.down) return route.abort('connectionrefused');
      const ask = async () => ({ status: 200, data: op === 'flows/query' ? { ...flows, range: body.range } : op === 'rankings/query' ? { ...ranking(body.dimension), range: body.range } : op === 'status' ? whole(fixtures.status(api.name, now))
        : fixtures.build(api.name, { from: Date.parse(body.range.from_utc), to: Date.parse(body.range.to_utc), bucket: body.bucket_seconds, now, source: body.source_id }) });
      try {
        const hold = held => new Promise(go => { onPurpose.add(request); held.push(() => { onPurpose.delete(request); go(); }); });
        const a = await (api.edit ? api.edit(op, body, ask, hold) : ask());
        await route.fulfill({ status: a.status, contentType: 'application/json', headers: a.retry ? { 'Retry-After': a.retry } : {}, body: JSON.stringify(a.data) }).catch(() => {});
      } catch (e) { api.problems.push(e.message); }
    });
    page.setDefaultTimeout(8000);
    await page.clock.install({ time: T0 + skew });
    await page.goto(url + hash);
    const idle = async () => { // real time, so that the page's clock never overtakes an answer
      for (const end = Date.now() + 2000; ; await new Promise(r => setTimeout(r, 10))) {
        const late = [...pending].filter(r => !onPurpose.has(r)).map(r => new URL(r.url()).pathname);
        if (!late.length) return; if (Date.now() > end) throw Error('No answer to ' + late.join(', '));
      }
    };
    const t = {
      page, api, idle, text: (sel = '#page') => page.innerText(sel), lead: () => page.innerText('.he-lead h2'),
      count: op => api.calls.filter(c => c.op.startsWith(op)).length,
      settled: () => until(async () => await page.getAttribute(':is(#page, #health) > .fw-stack', 'aria-busy') === 'false' && !/^Loading/.test(await t.lead()), 'page to load'),
      async pass(minutes) { api.minutes += minutes; for (let left = minutes * MIN + 1000; left > 0; left -= 5000) { await idle(); await page.clock.runFor(Math.min(left, 5000)); } },
      async leadIs(re) { await until(async () => re.test(await t.lead()), re + ', got ' + await t.lead()); },
      figure: async (name, card = '.he-counts') => (await page.locator(card + ' .fw-metrics > div', { has: page.locator('dt', { hasText: new RegExp('^' + name) }) }).first().locator('dd').innerText())
    };
    if (ready) await t.settled();
    return t;
  }
  async function check(name, run) {
    if (only && !name.includes(only)) return;
    const pages = [], open = async o => { const t = await visit(o); pages.push(t); return t; };
    try { await run(open); for (const t of pages) assert.deepEqual(t.api.problems, []); } catch (e) { e.message = name + ': ' + e.message; throw e; } finally { for (const t of pages) await t.page.context().close(); }
    results.push(name);
  }
  const live = (open, o) => open({ name: 'recovered', url: LIVE, ...o }), go = (p, page) => p.click('nav [data-page="' + page + '"]:visible');
  const range = (p, minutes) => p.evaluate(m => { location.hash = location.hash.replace(/minutes=\d+/, 'minutes=' + m); }, minutes);
  const refuse = (status, error, retry) => async () => ({ status, data: { error }, retry });
  async function shoot(page, name) { fs.mkdirSync(shots, { recursive: true }); await page.evaluate(() => { document.activeElement.blur(); scrollTo(0, 0); }); await page.mouse.move(0, 0); await page.screenshot({ path: path.join(shots, name + '.png'), fullPage: true }); }

  // case: [headline, something else the page must say, last receipt, not decoded in the table's sense: figure of missing templates]
  const SAYS = {
    healthy: [/No decode problems seen/, /Losses before the collector are not visible/, /14:00/, '0 (0%)'],
    idle: [/No datagrams arrived/, /a measurement, not missing data/, /None stored/, '0'],
    silent: [/Nothing received since 13:35/, /still runs and counts zero/, /13:35/, '0 (0%)'],
    stale: [/Data stopped arriving/, /unknown, not zero/, /13:30/, '0 (0%)'],
    warmup: [/Part of this range is missing/, /may be warm-up after a restart. Nothing here proves a restart/, /14:00/, '60 (5.5%)'],
    blip: [/One brief decode problem/, /At 13:30. Not enough/, /14:00/, '8 (0.7%)'],
    failing: [/Datagrams are not being decoded/, /13:30 to 14:00. It continues/, /14:00/, '240 (20%)'],
    recovered: [/Recovered after a decode problem/, /13:20 to 13:35. Recovery was confirmed at 13:45/, /14:00/, '120 (10%)'],
    unproven: [/not confirmed as over/, /Better since, for 5 min/, /14:00/, '160 (13.3%)'],
    nosampling: [/No decode problems/, /Not seen in this range/, /14:00/, '0 (0%)'],
    norecords: [/Templates arrive, but no records/, /Too little data to judge/, /14:00/, '0 of 60'],
    wrongsender: [/Only other senders/, /not the configured gateway/, /None stored/, '0'],
    little: [/Too little data to judge/, /10 brief decode problems/, /13:55/, '20 of 50'],
    contradictory: [/contradict each other/, /At 13:30/, /14:00/, '0'],
    idleafter: [/not confirmed as over/, /unknown whether it continues/, /13:40/, '160 (20%)'],
    rejectedafter: [/not confirmed as over/, /Only refused datagrams since 13:40/, /13:40/, '160 (20%)'],
    empty: [/No data has arrived yet/, /Nothing is known about traffic/, /None stored/, 'Unknown']
  };
  const checks = [
    ['from disk it asks nothing and says that it waits', async () => {
      const page = await browser.newPage(), asked = [], here = pathToFileURL(root).href;
      page.on('request', r => { if (!r.url().startsWith(here)) asked.push(r.url()); });
      await page.goto(pathToFileURL(path.join(__dirname, '../preview.html')).href);
      await until(async () => /Waiting for the service clock/.test(await page.innerText('#period')), 'waiting');
      assert.deepEqual(asked.filter(u => !u.startsWith('file:')), []); assert.ok(await page.isDisabled('#toggle')); await page.close();
    }],
    ['every state says what it is, in words and figures', async open => {
      for (const [name, [title, detail, receipt, missing]] of Object.entries(SAYS)) {
        const t = await open({ name }); const text = await t.text();
        assert.match(await t.lead(), title, name); assert.match(text, detail, name);
        assert.match(await t.figure('Last accepted'), receipt, name); assert.equal(await t.figure('Missing templates'), missing, name);
        assert.match(await t.text('.he-loss'), /Not available.*That is not zero/s); assert.doesNotMatch(await t.text('.he-loss'), /\b0\b/);
        assert.doesNotMatch(text, /NaN|undefined|null|\[object/, name);
      }
    }],
    ['measured zero and unknown never look alike', async open => {
      const idle = await open({ name: 'idle' }), empty = await open({ name: 'empty' }), stale = await open({ name: 'stale' });
      assert.equal(await idle.figure('Datagrams received'), '0'); assert.equal(await empty.figure('Datagrams received'), 'Unknown');
      assert.match(await idle.text('.he-fields'), /Not measurable/); assert.match(await empty.text('.he-fields'), /Unknown/);
      const cells = await stale.page.$$eval('.he-table tbody tr', rows => rows.map(r => [r.cells[0].innerText, r.cells[1].innerText, r.cells[2].innerText]));
      assert.deepEqual(cells[0], ['13:55', '0%', 'Unknown']); assert.deepEqual(cells.at(-1), ['13:00', '100%', '100']);
      assert.equal(await stale.page.locator('.he-strip .he-gap').count(), 6); assert.equal(await idle.page.locator('.he-strip .he-gap').count(), 0);
      const odd = await open({ name: 'contradictory' }); assert.equal(await odd.figure('Fully decoded'), 'Counts contradict'); assert.ok([...(await odd.text()).matchAll(/([\d.]+)%/g)].every(m => +m[1] <= 100));
    }],
    ['figures name what they are a share of', async open => {
      const t = await open({ name: 'recovered' }), text = await t.text('.he-counts');
      assert.match(text, /Share of datagrams received/); assert.match(text, /Share of accepted datagrams/); assert.equal(await t.figure('Fully decoded'), '1,080 (90%)');
      assert.equal(await t.figure('Sampling', '.he-fields'), 'Seen in 1.5%'); assert.match(await t.text('.he-fields'), /Share of records and options/);
      const big = await open({ name: 'large' }); assert.equal(await big.figure('Records decoded'), '9,007,199,254,752,793');
    }],
    ['opening a problem keeps the range, and Back returns from its own range', async open => {
      const t = await open({ name: 'recovered' }), p = t.page, url = p.url();
      await p.click('.he-event'); assert.equal(p.url(), url); assert.match(await t.text('.he-details'), /120 \(40%\)/); assert.match(await t.text('.he-details'), /Recovery was confirmed at 13:45/);
      assert.equal(await p.evaluate(() => document.activeElement.getAttribute('aria-expanded')), 'true');
      await t.pass(1); await until(async () => /13:01–14:01/.test(await t.text('#period')), 'refresh');
      await until(() => t.count('windows') === 2, 'request'); await t.settled();
      assert.match(await t.text('.he-details'), /120 \(40%\)/, 'stays open'); assert.equal(await p.evaluate(() => document.activeElement.className), 'he-event', 'keeps focus');
      await p.click('.he-details a[href^="#"]'); await t.settled();
      assert.match(p.url(), /page=collector&minutes=31&zone=UTC&end=\d+/); assert.match(await t.text('#period'), /Paused.*13:12–13:43/); assert.match(await t.text('.he-details'), /120 \(40%\)/);
      await p.goBack(); await t.settled(); assert.match(await t.text('#period'), /Live.*13:01–14:01/); assert.match(await t.text('.he-details'), /120/);
      await p.click('.he-event'); assert.equal(await p.locator('.he-details').count(), 0);
    }],
    ['an entry stays open when the range moves past its start', async open => {
      const t = await open({ name: 'recovered', hash: '#page=collector&minutes=42&zone=UTC' });
      await t.page.click('.he-event'); await t.pass(6); await until(async () => /13:24–14:06/.test(await t.text('#period')) && /13:24/.test(await t.text('.he-event')), 'moved range');
      assert.equal(await t.page.locator('.he-details').count(), 1);
    }],
    ['a problem recovers, and a new one starts, while watching', async open => {
      const t = await open({ name: 'unproven' }); assert.match(await t.lead(), /not confirmed/);
      await t.pass(5); await t.leadIs(/Recovered after/); assert.match(await t.text('.he-lead'), /confirmed at 14:05/);
      t.api.name = 'failing'; await t.pass(1); await t.leadIs(/not being decoded/);
    }],
    ['next checks link to the pilot guide and change nothing', async open => {
      const anchors = new Set(fixtures.GUIDE); // the runner's copy has no docs folder, so the unit test reads the guide
      for (const name of ['idle', 'stale', 'failing', 'wrongsender', 'norecords', 'contradictory']) {
        const t = await open({ name }); assert.match(await t.text('.he-lead'), /Next checks/, name);
        for (const a of await t.page.$$eval('#page a[target]', n => n.map(a => [a.href, a.rel]))) { const [base, part] = a[0].split('#'); assert.equal(base, 'https://github.com/StealthCat/5tuple/blob/main/docs/pilot.md'); assert.ok(anchors.has(part), part); assert.match(a[1], /noreferrer/); }
        assert.doesNotMatch(await t.text(), /\b(restart|stop|change|remove|repoint) (the|your) (gateway|export|existing)/i);
      }
    }],
    ['a failed refresh keeps the old data, marked, and recovers', async open => {
      const t = await open({ name: 'recovered' }); t.api.down = true; await t.pass(1); await t.leadIs(/Can’t reach/);
      assert.match(await t.text('.he-lead'), /Showing data loaded up to 1 Dec, 14:00 UTC/); assert.equal(await t.figure('Missing templates'), '120 (10%)'); assert.match(await t.text('.he-counts'), /Unknown/);
      const n = t.api.calls.length; await t.pass(3); assert.ok(t.api.calls.length - n <= 4, 'retries back off');
      t.api.down = false; await t.page.click('.he-lead button'); await t.leadIs(/Recovered/); await until(async () => /Up to date/.test(await t.text('.he-counts')), 'badge');
    }],
    ['losing the session or access removes everything', async open => {
      for (const [status, error, title] of [[401, 'sign_in_required', /Sign in/], [403, 'forbidden', /have access/]]) for (const op of ['status', 'windows']) {
        const t = await open({ name: 'recovered' }); await t.page.click('.he-event');
        t.api.edit = async (o, body, ask) => o.startsWith(op) ? refuse(status, error)() : ask();
        await t.pass(1); await t.leadIs(title); assert.doesNotMatch(await t.text(), /120|1,200|13:20/); assert.equal(await t.page.locator('.he-event, .he-strip, .he-table td').count(), 0);
        t.api.edit = undefined; await t.page.selectOption('#preset', '15'); await t.settled(); assert.match(await t.lead(), /No decode problems/);
      }
    }],
    ['a sign-out counts for every page, whichever one sees it', async open => {
      // A second page with the shell's shared state.
      const t = await open({ name: 'recovered' }), p = t.page;
      await p.evaluate(now => {
        const box = document.createElement('div'); window.cleared = 0; document.querySelector('main').append(box); box.id = 'second';
        window.handoff = FlowHandoff.create(); window.handoff.onClear(() => window.cleared++);
        window.health = FlowHealth.create(box, { api: FlowApi.create(), now: () => now, handoff: window.handoff }); window.view = { page: 'collector', minutes: 60, zone: 'UTC', end: null }; window.health.draw(window.view);
      }, fixtures.TO / MIN);
      await until(async () => /Recovered/.test(await t.text('#second')), 'second page');
      await p.evaluate(() => window.handoff.clear()); assert.match(await t.text('#second'), /Sign in/); assert.doesNotMatch(await t.text('#second'), /120|13:20/);
      await p.evaluate(() => window.health.draw(window.view)); await until(async () => /Recovered/.test(await t.text('#second')), 'signed in again');
      t.api.edit = refuse(401, 'sign_in_required'); await p.evaluate(() => window.health.draw({ ...window.view, minutes: 15 })); await until(async () => /Sign in/.test(await t.text('#second')), 'own sign-out');
      assert.equal(await p.evaluate(() => window.cleared), 2);
      await p.evaluate(() => { window.health.leave(); window.handoff.clear(); window.health.destroy(); window.handoff.clear(); }); assert.equal(await t.text('#second'), '');
    }],
    ['a wait asked for by the service is kept', async open => {
      const t = await open(); t.api.edit = refuse(429, 'too_many_requests', '90');
      await t.page.selectOption('#preset', '15'); await t.leadIs(/Too many requests/); const n = t.api.calls.length; t.api.edit = undefined;
      await t.page.selectOption('#preset', '60'); await t.idle(); await t.page.clock.runFor(80000); assert.equal(t.api.calls.length, n);
      t.api.minutes = 1; await t.idle(); await t.page.clock.runFor(12000); await t.leadIs(/No decode problems/);
    }],
    ['answers out of order: only the newest range counts', async open => {
      const held = [], t = await open({ name: 'recovered', ready: false, edit: async (op, body, ask, hold) => { if (op.startsWith('windows')) await hold(held); return ask(); } });
      await until(() => held.length === 1, 'first'); await t.page.selectOption('#preset', '15'); await until(() => held.length === 2, 'second');
      assert.match(await t.lead(), /Loading/); held[1](); await t.settled(); const shown = await t.text(); held[0](); await pause(100); assert.equal(await t.text(), shown); assert.match(shown, /No decode problems/);
    }],
    ['the service clock counts, whatever the browser believes', async open => {
      for (const skew of [-1, 1]) { const t = await open({ name: 'silent', skew: skew * 60 * MIN }); assert.match(await t.text('#period'), /13:00–14:00/); assert.match(await t.lead(), /since 13:35/); }
    }],
    ['only status and windows are asked for, once a minute, and only while seen', async open => {
      const t = await open(), show = v => t.page.evaluate(x => { Object.defineProperty(document, 'visibilityState', { value: x, configurable: true }); document.dispatchEvent(new Event('visibilitychange')); }, v);
      await t.pass(2); assert.ok(t.api.calls.every(c => ['status', 'windows/query'].includes(c.op))); assert.equal(t.count('windows'), 3);
      await t.page.click('#toggle'); await t.settled(); let n = t.api.calls.length; await t.pass(3); assert.equal(t.api.calls.length, n, 'paused');
      await t.page.click('#toggle'); await t.settled(); await show('hidden'); n = t.api.calls.length; await t.pass(2); assert.equal(t.api.calls.length, n, 'hidden');
      await show('visible'); await until(() => t.api.calls.length > n, 'seen again'); await t.settled();
      await t.page.evaluate(() => { location.hash = '#page=overview&minutes=60&zone=UTC'; }); await until(async () => t.page.isHidden('#page'), 'other page'); n = t.api.calls.length; await t.pass(2); assert.equal(t.api.calls.length, n, 'another page');
    }],
    ['averages say that they are, and the newest one may still be filling', async open => {
      const t = await open({ name: 'failing', hash: '#page=collector&minutes=10080&zone=UTC' });
      assert.match(await t.text('.he-table'), /averages of 5 min, so shorter problems are spread out/); assert.match(await t.lead(), /not being decoded/); assert.match(await t.text('.he-lead'), /1 Dec, 13:30 to 1 Dec, 14:00/);
      await t.pass(2); await t.settled(); assert.match(await t.lead(), /not being decoded/); assert.doesNotMatch(await t.text(), /Part of this range/);
    }],
    ['several sources: one at a time', async open => {
      const other = 'a'.repeat(32), t = await open({ edit: async (op, body, ask) => { const a = await ask(); if (op === 'status') a.data.sources.push({ source_id: other, freshness: { ...a.data.freshness, state: 'stale' } }); return a; } });
      await t.page.selectOption('#he-source', other); await t.leadIs(/Data stopped/); await t.settled(); assert.equal(t.api.calls.at(-1).body.source_id, other);
    }],
    ['many entries: the newest first, the rest on request', async open => {
      const t = await open({ name: 'little' }), p = t.page; assert.equal(await p.locator('.he-event').count(), 8);
      await p.click('text=Show 2 older'); assert.equal(await p.locator('.he-event').count(), 10); assert.equal(await p.evaluate(() => [...document.querySelectorAll('.he-event')].indexOf(document.activeElement)), 8);
    }],
    ['keyboard and pointer reach the same counts', async open => {
      const t = await open({ name: 'recovered' }), p = t.page, box = await p.locator('.he-strip > i').nth(4).boundingBox();
      await p.mouse.move(box.x + box.width / 2, box.y + 60); assert.match(await t.text('.he-readout'), /13:20 to 13:25: 100 datagrams received, 40 not decoded, 0 refused/);
      const row = await p.$$eval('.he-table tbody tr', r => r.map(x => x.innerText.replace(/\s+/g, ' ')).find(x => x.startsWith('13:20'))); assert.equal(row, '13:20 100% 100 0 0 40 60 600');
      await p.locator('.he-event').focus(); await p.keyboard.press('Enter'); assert.equal(await p.locator('.he-details').count(), 1); await p.keyboard.press('Space'); assert.equal(await p.locator('.he-details').count(), 0);
      assert.match(await p.getAttribute('.he-strip', 'aria-label'), /1 entry listed below/);
    }],
    ['times follow the chosen zone', async open => {
      const t = await open({ name: 'recovered', hash: '#page=collector&minutes=60&zone=Asia%2FTokyo' }); assert.match(await t.text('.he-lead'), /22:20 to 22:35/); assert.match(await t.text('.he-table tbody'), /22:20/);
      const wide = await open({ hash: '#page=collector&minutes=1440&zone=UTC' }); assert.match(await wide.text('.he-table tbody'), /30 Nov, 23:00/);
    }],
    ['live shell: the page opens there, and keeps the range on the way to the overview and back', async open => {
      const t = await live(open), p = t.page;
      assert.ok(await p.isHidden('#overview')); assert.ok(await p.isHidden('#flows')); assert.match(await p.title(), /Collector/);
      await p.click('.he-event'); assert.match(p.url(), /minutes=60/); assert.doesNotMatch(p.url(), /end=/); assert.equal(await p.locator('.he-details').count(), 1);
      const detail = p.locator('.he-details a.fw-button'); await detail.click(); await t.settled(); assert.match(p.url(), /end=\d+/); assert.match(await t.text('#period'), /Paused/); const fixed = p.url();
      await go(p, 'overview'); await p.waitForSelector('#overview .ov-item'); assert.ok(await p.isHidden('#health')); assert.equal(p.url(), fixed.replace('page=collector', 'page=overview'));
      const n = t.api.calls.length; await t.pass(2); assert.equal(t.api.calls.length, n, 'a fixed range asks nothing more');
      await p.goBack(); await t.settled(); assert.equal(p.url(), fixed); await p.goBack(); await t.settled(); assert.match(await t.lead(), /Recovered/); assert.doesNotMatch(p.url(), /end=/);
    }],
    ['live shell: each minute brings one new answer, only for the page shown', async open => {
      const t = await live(open, { name: 'healthy' }), p = t.page, ops = () => t.api.calls.splice(0).map(c => c.op).sort().join();
      ops(); await t.pass(1); await until(() => t.api.calls.length >= 2, 'refresh'); await t.settled(); assert.equal(ops(), 'status,windows/query'); assert.match(await t.text('#period'), /13:01–14:01/);
      await go(p, 'overview'); await p.waitForSelector('#overview .ov-item'); ops(); await t.pass(1); await until(() => t.count('rankings') >= 3, 'overview refresh'); assert.equal(t.count('windows') <= 2, true);
    }],
    ['live shell: private filters pass through unchanged and stay out of the address', async open => {
      const t = await live(open), p = t.page;
      await go(p, 'investigate'); await p.waitForSelector('#flows table'); await p.evaluate(range => FlowLive.investigate({ range, filter: { address: ['192.0.2.14'] } }), flows.range); await p.waitForSelector('#flows table');
      await go(p, 'collector'); await t.settled(); assert.doesNotMatch(p.url() + JSON.stringify(await p.evaluate(() => history.state)) + await p.innerHTML('#main'), /192\.0\.2/);
      assert.deepEqual(await p.evaluate(() => FlowLive.handoff.get().filter), { address: ['192.0.2.14'] });
      await go(p, 'investigate'); await p.waitForSelector('#flows table'); assert.deepEqual(t.api.calls.filter(c => c.op === 'flows/query').at(-1).body.filter, { address: ['192.0.2.14'] });
    }],
    ['live shell: losing access on any page clears all of them', async open => {
      const private_ = { filter: { address: ['192.0.2.14'] } }, ready = { overview: '#overview .ov-item', investigate: '#flows table', collector: '#health .he-event' };
      for (const [status, error, said] of [[401, 'sign_in_required', /Sign(ed out| in)/], [403, 'not_permitted', /not|access/i]]) for (const where of ['overview', 'investigate', 'collector']) {
        const t = await live(open), p = t.page, tell = where + ' ' + status;
        await p.evaluate(x => FlowLive.handoff.set(x), private_); if (where !== 'collector') { await go(p, where); await p.waitForSelector(ready[where]); }
        t.api.edit = refuse(status, error); await range(p, 120);
        await until(async () => JSON.stringify(await p.evaluate(() => FlowLive.handoff.get().filter)) === '{}', tell + ' clears the selection');
        await until(async () => said.test(await t.text('main')), tell + ' says so');
        for (const other of ['overview', 'investigate', 'collector']) { assert.doesNotMatch(await p.innerHTML('#main'), /192\.0\.2|2001:db8|13:20 to 13:35/, tell + ' seen from ' + other); await go(p, other); }
        await t.idle(); t.api.edit = null; await go(p, where === 'collector' ? 'overview' : 'collector'); await p.waitForSelector(ready[where === 'collector' ? 'overview' : 'collector']); // signed in again
        assert.deepEqual(await p.evaluate(() => FlowLive.handoff.get().filter), {}, tell);
      }
    }],
    ['live shell: an answer that arrives after a page change or sign-out changes nothing', async open => {
      for (const way of ['page change', 'sign-out elsewhere', 'sign-out here']) for (const late of ['status', 'windows/query']) {
        const held = [], t = await live(open), p = t.page, tell = way + ', ' + late; let holding = true;
        t.api.edit = async (op, body, ask, hold) => { if (holding && op === late) { const a = await ask(); await hold(held); return a; } return ask(); };
        await range(p, 1440); await until(() => held.length, tell + ' held'); holding = false;
        if (way === 'sign-out here') await p.evaluate(() => FlowLive.handoff.clear());
        else {
          await go(p, 'overview'); await p.waitForSelector('#overview .ov-item');
          if (way === 'sign-out elsewhere') { t.api.edit = refuse(401, 'sign_in_required'); await p.click('#overview .ov-item button, #overview button.ov-item'); await until(async () => /Sign in/.test(await p.innerText('.ov-lead')), tell); }
        }
        const main = await p.innerHTML('#main'); held.forEach(r => r()); await pause(120); assert.equal(await p.innerHTML('#main'), main, tell);
        assert.doesNotMatch(await p.innerHTML('#health'), /<td|13:20/, tell);
      }
      // The other way round: an overview answer that arrives once this page is shown.
      const held = [], t = await live(open), p = t.page; await go(p, 'overview'); await p.waitForSelector('#overview .ov-item');
      t.api.edit = async (op, body, ask, hold) => { if (op === 'rankings/query') { await hold(held); return { status: 401, data: { error: 'sign_in_required' } }; } return ask(); };
      await p.evaluate(x => FlowLive.handoff.set(x), { filter: { protocol: [6] } }); await range(p, 1440); await until(() => held.length, 'rankings held');
      await go(p, 'collector'); await t.settled(); held.forEach(r => r()); await pause(120); assert.match(await t.lead(), /Recovered|Brief|brief|problem/); assert.deepEqual(await p.evaluate(() => FlowLive.handoff.get().filter), { protocol: [6] });
    }],
    ['live shell: after a recovery the overview claims only the newest time, and links here', async open => {
      const t = await live(open), p = t.page; await go(p, 'overview'); await p.waitForSelector('#overview .ov-item');
      const lead = await t.text('.ov-lead'); assert.match(lead, /Nothing unusual at the end of this range/); assert.match(lead, /No limit was crossed between .*13:\d\d.* and .*14:00/); assert.match(lead, /Earlier, too many datagrams could not be decoded, the last by .*13:35/); assert.doesNotMatch(lead, /in this range/);
      await p.click('.ov-lead a'); await t.settled(); assert.match(await t.lead(), /Recovered after a decode problem/); assert.match(p.url(), /page=collector&minutes=60/);
      // Eight good minutes are less than the rule asks.
      const soon = await live(open, { name: 'recovered', hash: '#page=overview&minutes=43&zone=UTC&end=' + (fixtures.FROM / MIN + 43), ready: false }); await until(async () => /not confirmed as over/.test(await soon.text('.ov-lead')), 'unconfirmed'); assert.match(await soon.text('.ov-lead'), /the last by .*13:35.*not enough data since then/); assert.equal(await soon.page.locator('.ov-lead a').innerText(), 'Collection details');
      const calm = await live(open, { name: 'healthy' }); await go(calm.page, 'overview'); await calm.page.waitForSelector('#overview .ov-item'); assert.match(await calm.text('.ov-lead'), /No warning from the latest evidence/);
      // The overview does not judge these. It must not vouch for the whole range, and leads to the page that lists them.
      const quiet = async (op, body, ask) => { const a = await ask(); if (op === 'windows/query') a.data.rows.slice(5, 20).forEach(r => { for (const k in r.counts) r.counts[k] = '0'; }); return a; }; // 15 silent minutes, long over
      for (const [name, entry, edit] of [['wrongsender', /Refused|sender/i], ['healthy', /No datagrams/, quiet], ['contradictory', /contradict/i]]) {
        const e = await live(open, { name, edit, hash: '#page=overview&minutes=60&zone=UTC', ready: false }); await until(async () => /latest evidence/.test(await e.text('.ov-lead')), name);
        assert.match(await e.text('.ov-lead'), /newest data in this range did not trigger.*See Collection details for earlier events/); assert.doesNotMatch(await e.text('#overview'), /nothing unusual|no limit was crossed|collection is current/i, name);
        await e.page.click('.ov-lead a'); await e.settled(); assert.match(await e.text('.he-events'), entry, name); assert.match(e.page.url(), /page=collector&minutes=60/);
      }
    }],
    ['live shell: layout holds on a phone', async open => {
      for (const width of [320, 390]) { const t = await live(open, { viewport: { width, height: 800 } }); await t.page.click('.he-event'); assert.ok(await t.page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), width + ' px'); if (update && width === 390) await shoot(t.page, 'live-phone'); }
      const t = await live(open, { viewport: { width: 1440, height: 900 } }); await t.page.click('.he-event'); if (update) await shoot(t.page, 'live-desktop');
    }],
    ['layout holds from 320 px and at 200% text, in every theme', async open => {
      const views = [['desktop-light', 1280, 'light', 'recovered'], ['desktop-dark', 1280, 'dark', 'failing'], ['phone-light', 390, 'light', 'warmup'], ['phone-dark', 390, 'dark', 'stale'], [null, 320, 'light', 'contradictory'], [null, 768, 'light', 'split'], [null, 1440, 'dark', 'rejectedafter']];
      for (const [shot, width, colorScheme, name] of views) for (const zoom of [1, 2]) {
        const t = await open({ name, viewport: { width, height: 900 }, colorScheme }); await t.page.click('.he-event');
        if (zoom === 2) await t.page.evaluate(() => { document.documentElement.style.fontSize = '200%'; });
        assert.ok(await t.page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), width + ' px overflows at ' + zoom);
        const small = await t.page.$$eval('#page button, #page a.fw-button, #page select', n => n.filter(x => x.offsetParent && x.getBoundingClientRect().height < 24).length); assert.equal(small, 0);
        if (shot && update && zoom === 1) await shoot(t.page, shot);
      }
      const forced = await open({ name: 'gapafter' }); await forced.page.emulateMedia({ forcedColors: 'active' }); if (update) await shoot(forced.page, 'forced-colors');
    }]
  ];
  try {
    const queue = [...checks], failures = [];
    await Promise.all(Array.from({ length: 4 }, async () => { while (queue.length) await check(...queue.shift()).catch(e => failures.push(e)); }));
    if (failures.length) { for (const e of failures) console.error(e.stack.split('\n').slice(0, 14).join('\n') + '\n'); process.exitCode = 1; }
    console.log(results.length + ' of ' + (only ? results.length + failures.length : checks.length) + ' collector browser checks passed');
  } finally { await browser.close(); }
})().catch(e => { console.error(e); process.exit(1); });
