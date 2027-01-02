'use strict';
/* Drives preview.html and the shell's live.html in Chromium without a network. Answers come from answers.json, recorded from the synthetic mock.
   node pages/overview/tests/browser.js            replay
   node pages/overview/tests/browser.js --update   also refresh ../screenshots
   MOCK=http://127.0.0.1:8088 node …               ask the running mock instead and record its answers again */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require('playwright');

const root = path.join(__dirname, '../../..'), file = path.join(__dirname, 'answers.json'), shots = path.join(__dirname, '../screenshots');
const mock = process.env.MOCK, update = process.argv.includes('--update');
const book = mock ? { answers: {}, bodies: [] } : JSON.parse(fs.readFileSync(file, 'utf8'));
const ORIGIN = 'http://flowwatch.test', PAGE = ORIGIN + '/pages/overview/preview.html', LIVE = ORIGIN + '/shell/live.html';
const TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' };
const MIN = 60000, T0 = Date.parse('2026-12-01T14:00:20Z');

// The mock's clock stands still. To let time pass, ask for the earlier time and move the answer forward.
const move = (value, ms) => JSON.parse(JSON.stringify(value), (k, v) => typeof v === 'string' && /^\d{4}-\d\d-\d\dT[\d:.]+Z$/.test(v) ? new Date(Date.parse(v) + ms).toISOString().replace('.000Z', 'Z') : v);
async function answer(scenario, op, body) {
  const key = [scenario, op, JSON.stringify(body)].join(' ');
  if (mock) {
    const r = await fetch(mock + '/api/v1/' + op, { method: body ? 'POST' : 'GET', headers: { 'Content-Type': 'application/json', 'X-Mock-Scenario': scenario }, body: body ? JSON.stringify(body) : undefined });
    const text = JSON.stringify(await r.json());
    if (!book.bodies.includes(text)) book.bodies.push(text);
    book.answers[key] = [r.status, book.bodies.indexOf(text), r.headers.get('retry-after')];
  }
  assert.ok(book.answers[key], 'No recorded answer. Record again with MOCK=… : ' + key);
  const [status, n, retry] = book.answers[key];
  return { status, data: JSON.parse(book.bodies[n]), retry };
}
const until = async (check, what) => { for (let i = 0; i < 200; i++) { if (await check()) return; await new Promise(r => setTimeout(r, 25)); } throw new Error('Timed out: ' + what); };

(async () => {
  const browser = await chromium.launch(), results = [];

  /* A page with a fake API. api.scenario and api.minutes can change at any time.
     api.edit(op, body, answer) may change or replace an answer, or wait first. api.down makes the service unreachable. */
  async function visit({ scenario = 'healthy', hash = '', skew = 0, edit, ready = true, url = PAGE, down = false, ...options } = {}) {
    const context = await browser.newContext({ viewport: { width: 1280, height: 900 }, locale: 'en-US', colorScheme: 'light', ...options });
    const page = await context.newPage(), api = { scenario, minutes: 0, edit, down, calls: [], problems: [] };
    page.on('pageerror', e => api.problems.push(e.message));
    page.on('console', m => { if (m.type() === 'error' && !/Failed to load resource/.test(m.text())) api.problems.push(m.text()); if (/192\.0\.2|2001:db8/.test(m.text())) api.problems.push('address in console'); });
    const pending = new Set(), ended = q => pending.delete(q);
    page.on('request', q => { if (q.url().includes('/api/')) pending.add(q); }); page.on('requestfinished', ended); page.on('requestfailed', ended);
    await page.route('**/*', async route => {
      const request = route.request(), url = new URL(request.url());
      if (url.origin !== ORIGIN) { api.problems.push('request to ' + url.origin); return route.abort(); }
      if (!url.pathname.startsWith('/api/')) {
        const f = path.join(root, url.pathname);
        return fs.existsSync(f) ? route.fulfill({ contentType: TYPES[path.extname(f)], body: fs.readFileSync(f) }) : route.fulfill({ status: 404 });
      }
      // The live shell reports a person's own clicks and keys, and looks at the session. Exactly these requests, and only there.
      if (['POST /api/session/activity', 'GET /api/session'].includes(request.method() + ' ' + url.pathname + url.search) && !request.postData() && page.url().startsWith(LIVE)) return route.fulfill({ json: { name: 'synthetic-viewer', role: 'viewer', permissions: ['read_summary'], idle_ends_utc: '2026-12-02T02:00:00Z', ends_utc: '2026-12-02T02:00:00Z' } });
      const op = url.pathname.slice('/api/v1/'.length), body = request.postDataJSON(), shift = api.minutes * MIN;
      if (url.search || request.method() !== (body ? 'POST' : 'GET')) api.problems.push('unexpected request form');
      api.calls.push({ op, body });
      if (api.down) return route.abort('connectionrefused');
      try {
        const ask = async (b = body, s = api.scenario) => { const a = await answer(s, op, b && move(b, -shift)); return { ...a, data: move(a.data, shift) }; };
        const a = await (api.edit ? api.edit(op, body, ask) : ask());
        await route.fulfill({ status: a.status, contentType: 'application/json', headers: a.retry ? { 'Retry-After': a.retry } : {}, body: JSON.stringify(a.data) }).catch(() => {});
      } catch (e) { api.problems.push(e.message); }
    });
    await page.clock.install({ time: T0 + skew });
    await page.goto(url + hash);
    const t = {
      page, api,
      text: (sel = 'main') => page.innerText(sel), lead: () => page.innerText('.ov-lead h2'),
      count: op => api.calls.filter(c => c.op.startsWith(op)).length,
      settled: () => until(async () => await page.getAttribute(':is(#page, #overview) > .fw-stack', 'aria-busy') === 'false' && !/^Loading/.test(await t.lead()) && !await page.locator('.fw-loading').count(), 'page to load'),
      // Time passes for the browser and the service alike.
      // In steps shorter than the client's timeout, letting answers arrive in between, or a busy machine looks like a slow service.
      async pass(minutes) {
        api.minutes += minutes;
        let held = '';
        for (let left = minutes * MIN + 1000; left > 0; left -= 5000) {
          await page.clock.runFor(Math.min(left, 5000));
          const open = () => [...pending].map(q => q.url() + q.postData()).join();
          for (let i = 0; i < 40 && pending.size && open() !== held; i++) await new Promise(r => setTimeout(r, 25));
          held = open(); // a test may hold an answer back on purpose
        }
      },
      async leadIs(re) { await until(async () => re.test(await t.lead()), re + ', got ' + await t.lead()); },
      range: () => page.innerText('.ov-plot .fc > p')
    };
    if (ready) await t.settled();
    return t;
  }
  const only = process.env.ONLY;
  async function check(name, run) {
    if (only && !name.includes(only)) return;
    const pages = [], open = async o => { const t = await visit(o); pages.push(t); return t; };
    try { await run(open); for (const t of pages) assert.deepEqual(t.api.problems, []); } catch (e) { e.message = name + ': ' + e.message; throw e; } finally { for (const t of pages) await t.page.context().close(); }
    results.push(name);
  }
  // Holds matching requests until released.
  function gate(match) { const held = []; return { held, edit: async (op, body, ask) => { if (match(op, body)) await new Promise(r => held.push(r)); return ask(); } }; }
  const minutesOf = body => (Date.parse(body.range.to_utc) - Date.parse(body.range.from_utc)) / MIN;
  const alter = (when, change) => async (op, body, ask) => { const a = await ask(); if (when(op, body)) change(a.data, body); return a; };
  const newest = body => body?.range.to_utc.startsWith('2026-12-01T14:0');

  const checks = [
    ['from disk it asks nothing and says so', async () => {
      const page = await browser.newPage(), asked = [], here = pathToFileURL(root).href;
      page.on('request', r => { if (!r.url().startsWith(here) || r.url().includes('/api/v1')) asked.push(r.url()); });
      await page.goto(pathToFileURL(path.join(__dirname, '../preview.html')).href);
      await until(async () => /Can’t reach the service/.test(await page.innerText('.ov-lead')), 'offline message');
      assert.deepEqual(asked, []);
      assert.ok(await page.isDisabled('#toggle'));
      await page.close();
    }],
    ['detail profile shows health, rate, comparison and rankings', async open => {
      const t = await open();
      assert.match(await t.lead(), /No warning from the latest/);
      assert.match(await t.text('.traffic'), /0\.12 records\/s/); assert.match(await t.text('.traffic'), /423 decoded records.*1\.7% above the previous period/s);
      assert.match(await t.text('.traffic'), /Observed/i); assert.match(await t.text(), /Nothing is estimated/);
      assert.match(await t.text('.collector'), /Up to date/); assert.match(await t.text('.collector'), /20 s ago/);
      assert.match(await t.text('.ov-coverage'), /100%[\s\S]*1 h of 1 h/);
      assert.match(await t.text('.ov-arrivals'), /0\.15 datagrams\/s[\s\S]*9 datagrams in 1 min/);
      assert.match(await t.text('.top'), /Port 443\s*308 · 72\.8%/); assert.match(await t.text('.top'), /TCP \(6\)/); assert.match(await t.text('.top'), /192\.0\.2\.14/);
      assert.equal(t.count('windows'), 2); assert.equal(t.count('rankings'), 3);
      const order = await t.page.$$eval('#page section', s => s.map(x => x.className.split(' ').pop()));
      assert.deepEqual(order, ['fw-good', 'traffic', 'collector', 'top']);
    }],
    ['live coverage, missing intervals and reduced motion survive refresh', async open => {
      const t = await open({ url: LIVE, scenario: 'gaps', reducedMotion: 'reduce' });
      const p = t.page;
      assert.match(await t.text('.ov-coverage'), /93\.3%[\s\S]*56 min of 1 h/);
      assert.ok((await p.getAttribute('.ov-arrivals path', 'd')).split('M').length > 2);
      assert.equal(await p.evaluate(() => document.getAnimations().length), 0);
      await p.focus('#ov-compare');
      await t.pass(1);
      await until(async () => /13:01 to 14:01/.test(await t.range()), 'refresh');
      assert.equal(await p.evaluate(() => document.activeElement.id), 'ov-compare');
      assert.equal(await p.evaluate(() => document.getAnimations().length), 0);
    }],
    ['wall-clock coverage survives whole windows crossing the end and overlapping', async open => {
      const results = [];
      for (const [extra, overlap] of [[60, false], [240, false], [240, true]]) {
        const edit = alter((op, b) => op.startsWith('windows') && newest(b), data => {
          // Keep the 13:48–13:52 gap. Extend the last window beyond 14:00,
          // or extend an earlier window into the following four.
          const row = data.rows.at(overlap ? -6 : -1);
          row.end_utc = new Date(Date.parse(row.end_utc) + extra * 1000).toISOString();
          row.covered_seconds += extra;
          data.totals.covered_seconds += extra;
        });
        const t = await open({ url: LIVE, scenario: 'gaps', edit });
        results.push([await t.text('.ov-coverage'), await t.text('.ov-lead'), await t.text('.fw-total'),
          await t.page.getAttribute('.ov-coverage circle:nth-child(2)', 'stroke-dasharray')]);
      }
      assert.deepEqual(results.map(r => r[0].split('\n')[0]), ['93.3%', '93.3%', '93.3%']);
      for (const [label, lead, , arc] of results) {
        assert.match(label, /56 min of 1 h/);
        assert.match(lead, /4 min without data/);
        assert.ok(Math.abs(parseFloat(arc) - 100 * 56 / 60) < 1e-9);
      }
      assert.deepEqual(results.map(r => r[2]), ['0.12 records/s', '0.11 records/s', '0.11 records/s']);
    }],
    ['truncated gaps suppress the ring and comparison without hiding the measured rate', async open => {
      const edit = alter((op, b) => op.startsWith('windows') && newest(b), data => {
        data.coverage.gaps_truncated = true;
      });
      const t = await open({ url: LIVE, scenario: 'gaps', edit });
      assert.match(await t.lead(), /Time coverage is unknown/);
      assert.doesNotMatch(await t.text('.ov-lead'), /4 min without data/);
      assert.match(await t.text('.ov-coverage'), /Unknown/);
      assert.equal(await t.page.locator('.ov-coverage svg').count(), 0);
      assert.match(await t.text('.traffic'), /0\.12 records\/s[\s\S]*Comparison unavailable/);
    }],
    ['pending time counts against coverage separately from actual missing time', async open => {
      const edit = alter((op, b) => op.startsWith('windows') && newest(b), data => {
        const last = data.rows.pop();
        data.totals.windows--;
        data.totals.covered_seconds -= last.covered_seconds;
        for (const k of Object.keys(last.counts)) data.totals.counts[k] = String(BigInt(data.totals.counts[k]) - BigInt(last.counts[k]));
        const { source_id, start_utc, end_utc } = last;
        data.coverage.gaps.push({ source_id, start_utc, end_utc, reason: 'not_yet' });
        data.coverage.reasons.push('not_yet');
      });
      const t = await open({ url: LIVE, scenario: 'gaps', edit });
      assert.match(await t.text('.ov-coverage'), /91\.7%[\s\S]*55 min of 1 h[\s\S]*1 min not yet received/);
      assert.match(await t.text('.ov-lead'), /4 min without data/);
      assert.match(await t.range(), /13:00 to 13:59/);
    }],
    ['aggregate profile and viewers never ask for detail', async open => {
      for (const scenario of ['aggregate', 'viewer']) {
        const t = await open({ scenario });
        assert.ok(await t.page.isHidden('.top')); assert.equal(t.count('rankings'), 0);
        assert.match(await t.lead(), /No warning from the latest/); assert.match(await t.text('.collector'), /130/);
      }
    }],
    ['each state leads with its own message', async open => {
      for (const [scenario, title, detail] of [['empty', /No data has arrived/, /Unknown/], ['stale', /Data stopped arriving/, /Show the last data/], ['gaps', /Part of this range is missing/, /4 min without data/],
        ['signed-out', /Sign in/, /has ended/], ['error', /not available/, /Try again/], ['timeout', /took too long/, /Try again/], ['throttled', /Too many requests/, /Trying again in/]]) {
        const t = await open({ scenario, ready: false });
        await t.leadIs(title); assert.match(await t.text(), detail, scenario);
        if (['empty', 'signed-out', 'error', 'timeout'].includes(scenario)) {
          assert.equal(await t.page.locator('.ov-arrivals path, .ov-coverage circle').count(), 0, scenario);
        }
        if (scenario !== 'gaps') assert.doesNotMatch(await t.text('.traffic'), /\b0 records/, scenario);
      }
    }],
    ['stale data leads to the last hour that has some', async open => {
      const t = await open({ scenario: 'stale' });
      await t.page.click('.ov-lead a'); await t.settled();
      assert.match(t.page.url(), /minutes=60.*end=\d{8}/); assert.match(await t.text('.traffic'), /decoded records/); assert.match(await t.lead(), /Data stopped/);
    }],
    ['a wait asked for by the service is kept, even for a new range', async open => {
      const t = await open(), wait = { status: 429, data: { error: 'too_many_requests' }, retry: '90' };
      t.api.edit = async () => wait;
      await t.page.selectOption('#preset', '15'); await t.leadIs(/Too many requests/);
      const n = t.api.calls.length; t.api.edit = undefined;
      await t.page.selectOption('#preset', '60'); await t.page.clock.runFor(80000);
      assert.equal(t.api.calls.length, n); assert.equal(await t.page.locator('.ov-lead button').count(), 0);
      t.api.minutes = 1; await t.page.clock.runFor(12000); await t.leadIs(/No warning from the latest/);
    }],
    ['slow answers never leave old numbers under a new range', async open => {
      const g = gate((op, body) => op.startsWith('windows') && minutesOf(body) === 15), t = await open({ edit: g.edit });
      await t.page.selectOption('#preset', '15'); await until(() => g.held.length === 2, 'requests');
      assert.match(await t.text('.traffic'), /Loading/); assert.doesNotMatch(await t.text('.traffic'), /423/); assert.match(await t.lead(), /Loading/);
      g.held.forEach(r => r()); await t.settled(); assert.match(await t.range(), /13:45 to 14:00/);
    }],
    ['answers out of order: only the newest range counts', async open => {
      const g = gate((op, body) => op.startsWith('windows')), t = await open({ edit: g.edit, ready: false });
      await until(() => g.held.length === 2, 'first range');
      await t.page.selectOption('#preset', '15'); await until(() => g.held.length === 4, 'second range');
      g.held[2](); g.held[3](); await t.settled(); const shown = await t.text('.traffic');
      g.held[0](); g.held[1](); await t.page.clock.runFor(500); await new Promise(r => setTimeout(r, 100));
      assert.equal(await t.text('.traffic'), shown); assert.match(await t.range(), /13:45 to 14:00/);
    }],
    ['disconnected: old data stays and is marked, then recovers', async open => {
      const t = await open(); t.api.down = true;
      await t.pass(1); await t.leadIs(/Can’t reach/);
      assert.match(await t.text('.ov-lead'), /Showing data loaded up to 1 Dec, 14:00 UTC/); assert.match(await t.text('.traffic'), /423/); assert.match(await t.text('.collector'), /Unknown/);
      const n = t.api.calls.length; await t.pass(3); assert.ok(t.api.calls.length - n <= 4, 'retries back off');
      t.api.down = false; await t.page.click('.ov-lead button'); await t.leadIs(/No warning from the latest/); await t.settled();
      assert.match(await t.range(), /13:04 to 14:04/); assert.match(await t.text('.collector'), /Up to date/);
    }],
    ['live follows the service clock, whatever the browser believes', async open => {
      for (const skew of [-3, 3]) {
        const t = await open({ skew: skew * 60 * MIN });
        assert.match(await t.range(), /13:00 to 14:00/); await t.pass(1); await until(async () => /13:01 to 14:01/.test(await t.range()), 'next minute');
      }
    }],
    ['pause sends nothing, resume catches up', async open => {
      const t = await open(); await t.page.click('#toggle'); await t.settled();
      const n = t.api.calls.length; await t.pass(5); assert.equal(t.api.calls.length, n); assert.match(await t.range(), /13:00 to 14:00/);
      await t.page.click('#toggle'); await t.settled(); assert.match(await t.range(), /13:05 to 14:05/);
    }],
    ['a hidden page sends nothing until it is seen again', async open => {
      const t = await open(), show = v => t.page.evaluate(x => { Object.defineProperty(document, 'visibilityState', { value: x, configurable: true }); document.dispatchEvent(new Event('visibilitychange')); }, v);
      await show('hidden'); const n = t.api.calls.length; await t.pass(3); assert.equal(t.api.calls.length, n);
      await show('visible'); await until(async () => /13:03 to 14:03/.test(await t.range()), 'catch up');
    }],
    ['a selection survives refreshes of the moving range', async open => {
      const hm = text => [...text.matchAll(/(\d\d):(\d\d)/g)].map(m => +m[1] * 60 + +m[2]).slice(0, 2);
      for (const way of ['drag', 'clicks', 'keys']) {
        const zooms = [];
        for (const refresh of [false, true]) {
          const t = await open(), p = t.page, plot = p.locator('.fc-plot'); await plot.scrollIntoViewIfNeeded();
          const box = await plot.boundingBox(), y = box.y + 100, x = f => box.x + box.width * f;
          // Cross one minute without running the client timeout while the fixture replies.
          // The zoomed label stays fixed, so require a newly rendered comparison too.
          const advance = async (minute, expected) => {
            const comparison = p.locator('.traffic .ov-summary strong');
            const previous = await p.$('.traffic .ov-summary strong');
            assert.ok(previous, 'comparison before refresh');
            const end = (Math.floor(T0 / MIN) + minute) * MIN;
            let received = false;
            const finished = request => {
              if (request.url() !== ORIGIN + '/api/v1/windows/query') return;
              const { from_utc, to_utc } = request.postDataJSON().range;
              if (Date.parse(from_utc) === end - 60 * MIN && Date.parse(to_utc) === end) received = true;
            };
            p.on('requestfinished', finished);
            try {
              t.api.minutes = minute;
              await p.clock.pauseAt(T0 + minute * MIN);
              await until(async () => received && !await previous.evaluate(node => node.isConnected) &&
                await comparison.isVisible() && !await p.locator('.fw-loading').count() &&
                expected.test(await t.range()), 'refresh');
            } finally {
              p.off('requestfinished', finished);
              await previous.dispose();
            }
          };
          const middle = async () => {
            if (!refresh) return;
            await advance(1, /13:01 to 14:01/);
            assert.match(await t.text('#drill'), /busiest time/);
          };
          if (way === 'drag') { await p.mouse.move(x(.3), y); await p.mouse.down(); await p.mouse.move(x(.5), y); await middle(); await p.mouse.move(x(.6), y); await p.mouse.up(); }
          if (way === 'clicks') {
            await p.getByRole('button', { name: 'Select range' }).click();
            const click = f => plot.click({ position: { x: box.width * f, y: 100 } });
            await click(.3);
            const anchor = (await plot.getAttribute('aria-valuetext')).split('Selected ')[1];
            assert.ok(anchor, 'first click opens a selection');
            await middle();
            assert.ok((await plot.getAttribute('aria-valuetext')).endsWith('Selected ' + anchor), 'first point survives');
            await click(.6);
          }
          if (way === 'keys') { await plot.focus(); await p.keyboard.press('Home'); for (let i = 0; i < 9; i++) await p.keyboard.press('ArrowRight'); for (let i = 0; i < 4; i++) await p.keyboard.press('Shift+ArrowRight'); await middle(); for (let i = 0; i < 4; i++) await p.keyboard.press('Shift+ArrowRight'); await p.keyboard.press('Enter'); }
          await p.clock.runFor(100); await until(async () => /zoomed/.test(await t.range()), way + ' zoom');
          assert.match(await t.text('#drill'), /this selection/); zooms.push(hm(await t.range()));
          if (refresh) { const before = await t.range(), href = await p.getAttribute('#drill', 'href'); await advance(2, /zoomed/); await t.settled(); assert.equal(await t.range(), before, 'zoom survives'); assert.equal(await p.getAttribute('#drill', 'href'), href); }
        }
        // The start is held by its time. A pointer picks the other end on the chart as it is now, one minute on.
        const [[from, to], [from2, to2]] = zooms; assert.ok(to > from, way); assert.equal(from2, from, way); assert.equal(to2, way === 'keys' ? to : to + 1, way);
      }
    }],
    ['averages still filling are partial, not missing', async open => {
      const spoken = async t => { await t.page.focus('.fc-plot'); await t.page.keyboard.press('End'); return t.page.getAttribute('.fc-plot', 'aria-valuetext'); };
      for (const [minutes, size] of [[1500, '5 min'], [20160, '1 h']]) {
        const hash = '#page=overview&zone=UTC&minutes=' + minutes, t = await open({ hash, edit: filling() }), p = t.page;
        await t.pass(4); await t.settled(); await until(async () => /to Dec 1, 2026, 14:03/.test(await t.range()), size + ' at 14:03, got ' + await t.range());
        const said = await spoken(t); assert.ok(said.includes(size + ' average. Partial: covers 3 min of'), said); assert.doesNotMatch(said, /missing/i);
        // Select up to the newest average, and let it grow meanwhile.
        for (let i = 0; i < 3; i++) await p.keyboard.press('Shift+ArrowLeft');
        await t.pass(1); await t.settled(); await until(async () => /to Dec 1, 2026, 14:04/.test(await t.range()), size + ' at 14:04');
        await p.keyboard.press('Shift+ArrowLeft'); await p.keyboard.press('Enter'); await p.clock.runFor(100); await until(async () => /zoomed/.test(await t.range()), size + ' zoom');
        // What is really missing, or stopped, stays visible.
        for (const how of ['missing', 'stale', 'interior']) {
          const bad = await open({ hash, edit: filling(how) }); await bad.pass(4); await bad.settled();
          if (how !== 'interior') await until(async () => /to Dec 1, 2026, 14:04/.test(await bad.range()), how + ', got ' + await bad.range());
          const now = await spoken(bad); assert.match(now, how === 'interior' ? /Missing .*14:01/ : /missing/i, size + ' ' + how);
        }
      }
    }],
    ['rankings hold still while in use', async open => {
      // The next minute's data is identical except for its times, so give one refreshed ranking a different key.
      const t = await open({ edit: alter((op, b) => op.startsWith('rankings') && b.dimension === 'dst_port' && b.range?.to_utc === '2026-12-01T14:01:00Z', d => { d.items[0].key = 8443; }) }), p = t.page;
      const handle = await p.$('.ov-item'); assert.ok(handle, 'first ranking before refresh');
      assert.match(await handle.innerText(), /Port 443/); await handle.focus();
      const mark = t.api.calls.length, seen = new Set();
      const finished = request => {
        if (request.url() !== ORIGIN + '/api/v1/rankings/query') return;
        const { range, dimension } = request.postDataJSON();
        if (range.from_utc === '2026-12-01T13:01:00Z' && range.to_utc === '2026-12-01T14:01:00Z') seen.add(dimension);
      };
      p.on('requestfinished', finished);
      try {
        t.api.minutes = 1; await p.clock.pauseAt(T0 + 1 * MIN);
        await until(async () => seen.size === 3 && /13:01 to 14:01/.test(await t.range()) && !await p.locator('.fw-loading').count(), 'refresh');
        await t.settled();
        const fresh = t.api.calls.slice(mark).filter(c => c.op.startsWith('rankings'));
        assert.equal(fresh.length, 3); assert.deepEqual(fresh.map(c => c.body.dimension).sort(), ['address', 'dst_port', 'protocol']);
        assert.ok(await handle.evaluate(node => node.isConnected), 'focused ranking was replaced during refresh'); assert.equal(await handle.evaluate(node => node === document.activeElement), true, 'focused ranking lost focus during refresh');
        assert.match(await handle.innerText(), /Port 443/);
        await p.focus('#ov-compare'); await p.clock.runFor(100);
        await until(async () => !await handle.evaluate(node => node.isConnected) && /Port 8443/.test(await t.text('.top')), 'pending rankings');
        assert.equal(await p.evaluate(() => document.activeElement.id), 'ov-compare');
      } finally {
        p.off('requestfinished', finished); await handle.dispose();
      }
    }],
    ['filters survive range, pause and Back, and stay out of URL and storage', async open => {
      const t = await open(), p = t.page, sent = () => t.api.calls.filter(c => c.op.startsWith('rankings')).at(-1).body.filter;
      const clean = async () => { const x = await p.evaluate(() => JSON.stringify([location.href, history.state, document.title, { ...localStorage }, { ...sessionStorage }])); assert.doesNotMatch(x, /192\.0|address/); };
      await p.click('.ov-item:has-text("192.0.2.14")'); await t.settled();
      assert.deepEqual(sent(), { address: ['192.0.2.14'] }); assert.match(await t.text('.top'), /192\.0\.2\.14 ✕/); await clean();
      assert.equal(await p.evaluate(() => document.activeElement.getAttribute('aria-label')), 'Remove filter 192.0.2.14');
      await p.selectOption('#preset', '15'); await t.settled(); assert.deepEqual(sent(), { address: ['192.0.2.14'] });
      await p.click('#toggle'); await t.settled(); assert.match(await t.text('.top'), /✕/); await clean();
      await p.click('#drill'); assert.match(await t.text('#elsewhere'), /1 filter/); await clean();
      const n = t.count('status'); await p.clock.runFor(6000); await p.goBack(); await t.settled(); assert.ok(t.count('status') > n, 'access is checked again'); assert.match(await t.text('.top'), /✕/);
      await p.goBack(); await p.goBack(); await t.settled(); assert.match(await t.text('.top'), /✕/);
      await p.goBack(); await t.settled(); assert.doesNotMatch(await t.text('.top'), /✕/); assert.equal(sent(), undefined);
      await p.goForward(); await t.settled(); assert.match(await t.text('.top'), /✕/);
      await p.reload(); await t.settled(); assert.match(await t.text('.top'), /filter was cleared/); assert.doesNotMatch(await t.text('.top'), /✕/); await clean();
    }],
    ['drill-down freezes the busiest time', async open => {
      const t = await open(), from = Date.parse('2026-12-01T13:42:00Z') / MIN;
      const hash = new URLSearchParams((await t.page.getAttribute('#drill', 'href')).slice(1));
      assert.deepEqual([hash.get('page'), +hash.get('minutes'), +hash.get('end')], ['investigate', 1, from + 1]);
    }],
    ['losing the session clears everything at once', async open => {
      const t = await open(); await t.page.click('.ov-item:has-text("192.0.2.14")'); await t.settled();
      t.api.scenario = 'signed-out'; await t.pass(1); await t.leadIs(/Sign in/);
      assert.doesNotMatch(await t.page.innerHTML('#page'), /192\.0\.2|423/); assert.ok(await t.page.isHidden('.top'));
      const n = t.api.calls.length; await t.page.clock.runFor(30000); assert.equal(t.api.calls.length, n, 'no retry');
      t.api.scenario = 'healthy'; await t.page.selectOption('#preset', '15'); await t.settled(); // someone else may have signed in
      assert.doesNotMatch(await t.text('.top'), /✕/); assert.ok(t.api.calls.filter(c => c.op.startsWith('rankings')).slice(-3).every(c => !c.body.filter));
    }],
    ['signing out wins over every other answer', async open => {
      const out = { status: 401, data: { error: 'sign_in_required' } }, no = { status: 403, data: { error: 'forbidden' } }, bad = { status: 503, data: { error: 'unavailable' } };
      const gone = async (t, what) => { await t.leadIs(/Sign in/); assert.doesNotMatch(await t.page.innerHTML('#page'), /192\.0\.2|423|Port 443/, what); assert.ok(await t.page.isHidden('.top'), what); };
      const rank = d => (op, b) => op.startsWith('rankings') && b.dimension === d;
      const cases = {
        '403 then 401': [[rank('dst_port'), no], [rank('address'), out]], '401 then 403': [[rank('dst_port'), out], [rank('address'), no]],
        'windows 503': [[(op, b) => op.startsWith('windows') && newest(b), bad], [rank('address'), out, true]], 'windows 403': [[(op, b) => op.startsWith('windows') && newest(b), no], [rank('address'), out, true]],
        'comparison': [[(op, b) => op.startsWith('windows') && !newest(b), out]], 'a sibling still waiting': [[rank('dst_port'), null, true], [rank('address'), out]]
      };
      for (const [name, rules] of Object.entries(cases)) {
        const t = await open(), held = []; await t.page.click('.ov-item:has-text("192.0.2.14")'); await t.settled();
        t.api.edit = async (op, body, ask) => { const rule = rules.find(([when]) => when(op, body)); if (rule?.[2]) await new Promise(r => held.push(r)); return rule?.[1] ?? ask(); };
        t.api.minutes++; await t.page.clock.runFor(42000); // just past the minute, so nothing held has timed out
        if (name.startsWith('windows')) { await until(() => held.length, name); await t.leadIs(name.endsWith('503') ? /not available/ : /have access/); held.pop()(); }
        await gone(t, name);
        held.forEach(r => r()); await t.page.clock.runFor(20000); await new Promise(r => setTimeout(r, 60)); await gone(t, name + ', later'); // a late success restores nothing
        t.api.edit = undefined; await t.page.selectOption('#preset', '15'); await t.settled(); assert.doesNotMatch(await t.text('.top'), /✕/, name);
      }
      // An answer for a range that is no longer asked for says nothing about this one.
      const g = gate((op, body) => op.startsWith('windows') && minutesOf(body) === 15), t = await open({ edit: async (...a) => { const r = await g.edit(...a); return a[0].startsWith('windows') && minutesOf(a[1]) === 15 ? out : r; } });
      await t.page.selectOption('#preset', '15'); await until(() => g.held.length === 2, 'old range'); await t.page.selectOption('#preset', '60'); await t.settled(); g.held.forEach(r => r()); await new Promise(r => setTimeout(r, 60));
      assert.match(await t.lead(), /No warning from the latest/);
    }],
    ['rankings refused or failing leave the rest alone', async open => {
      const refused = await open({ edit: async (op, body, ask) => op.startsWith('rankings') ? { status: 403, data: { error: 'forbidden' } } : ask() });
      assert.ok(await refused.page.isHidden('.top')); assert.match(await refused.lead(), /No warning from the latest/);
      const failing = await open({ edit: async (op, body, ask) => op.startsWith('rankings') && body.dimension === 'address' ? { status: 503, data: { error: 'unavailable' } } : ask() });
      assert.match(await failing.text('.top'), /Port 443/); assert.match(await failing.text('.top'), /not available/); assert.match(await failing.text('.traffic'), /423/);
    }],
    ['changed volume and decode problems lead', async open => {
      const combined = await open({ edit: alter(op => op.startsWith('windows'), (d, b) => {
        if (!newest(b)) d.totals.counts.records = '200';
        else for (const r of d.rows) Object.assign(r.counts, { datagrams: '20', rejected: '0', missing_template: '2' });
      }) });
      await combined.leadIs(/could not be decoded/);
      assert.equal(await combined.text('.ov-lead li'),
        'Traffic is 2.1 times the previous period. This can be normal. Changed sampling can cause it too.');
      const louder = await open({ edit: alter((op, b) => op.startsWith('windows') && !newest(b), d => { d.totals.counts.records = '200'; }) });
      await louder.leadIs(/Traffic is 2\.1 times the previous period/); assert.match(await louder.text('.ov-lead'), /can be normal/); assert.match(await louder.text('.ov-lead'), /Investigate/);
      const broken = await open({ edit: alter((op, b) => op.startsWith('windows') && newest(b), d => { for (const r of d.rows) Object.assign(r.counts, { datagrams: '20', rejected: '0', missing_template: '2' }); }) });
      await broken.leadIs(/could not be decoded/); assert.match(await broken.text('.ov-lead'), /10% of datagrams between 1 Dec, 13:50 UTC and 1 Dec, 14:00 UTC/);
      const quiet = await open({ edit: alter((op, b) => op.startsWith('windows') && newest(b), d => { d.rows.forEach((r, i) => Object.assign(r.counts, { datagrams: i < 40 ? '20' : '0', rejected: '0', invalid: '0', missing_template: i < 40 ? '2' : '0' })); }) });
      await quiet.leadIs(/could not be decoded/); assert.match(await quiet.text('.ov-lead'), /13:40 UTC.*unknown whether this continues/s);
      const odd = await open({ edit: alter((op, b) => op.startsWith('windows') && newest(b), d => { Object.assign(d.rows.at(-1).counts, { datagrams: '10', rejected: '0', missing_template: '11' }); }) });
      await odd.leadIs(/contradict each other/); assert.match(await odd.text('.collector'), /Counts contradict/); assert.doesNotMatch(await odd.text('#page'), /110%/);
    }],
    ['nothing is called unusual or fine before the comparison is in', async open => {
      const g = gate((op, body) => op.startsWith('windows') && !newest(body)), t = await open({ edit: g.edit, ready: false });
      await until(async () => /423/.test(await t.text('.traffic')), 'chart'); assert.match(await t.lead(), /Loading/);
      g.held.forEach(r => r()); await t.leadIs(/No warning from the latest/);
    }],
    ['a failed comparison leaves the chart', async open => {
      const t = await open({ edit: async (op, body, ask) => op.startsWith('windows') && !newest(body) ? { status: 504, data: { error: 'timeout' } } : ask() });
      assert.match(await t.text('.traffic'), /earlier period could not be loaded/); assert.match(await t.text('.traffic'), /423/);
      await t.page.selectOption('#ov-compare', 'none'); await t.settled(); assert.doesNotMatch(await t.text('.traffic'), /earlier period/);
    }],
    ['several sources: one at a time', async open => {
      const other = 'a'.repeat(32), t = await open({ edit: async (op, body, ask) => {
        const a = await ask(body?.source_id ? { ...body, source_id: '0'.repeat(31) + '1' } : body);
        if (op === 'status') a.data.sources.push({ source_id: other, freshness: { ...a.data.freshness, state: 'stale' } });
        if (body?.source_id) for (const r of a.data.rows) r.source_id = body.source_id;
        return a;
      } });
      await t.page.selectOption('#ov-source', other); await t.leadIs(/Data stopped/); await t.settled();
      assert.equal(t.api.calls.filter(c => c.op.startsWith('windows')).at(-1).body.source_id, other); assert.match(await t.text('.top'), /Covers all sources/);
    }],
    ['averages are never called windows, and long ranges have no rankings', async open => {
      const t = await open({ hash: '#page=overview&minutes=10080&zone=UTC', edit: week }), text = await t.text('.traffic');
      assert.match(text, /Highest 5 min average: 0\.5 records\/s/); assert.match(text, /Shorter changes are not visible/); assert.doesNotMatch(text, /highest window/i);
      assert.equal(t.count('rankings'), 0); assert.match(await t.text('.top'), /at most 24 hours/);
    }],
    ['very short windows fall back to 5-minute rows', async open => {
      const t = await open({ edit: async (op, body, ask) => { if (op.startsWith('windows') && !body.bucket_seconds) { const a = await ask(); a.data.next_cursor = 'more'; return a; } return week(op, body, ask); } });
      assert.match(await t.text('.traffic'), /Highest 5 min average/);
    }],
    ['text from the service is only ever text', async open => {
      const t = await open({ edit: alter((op, b) => op.startsWith('rankings') && b.dimension === 'address', d => { d.items[0].key = '<img src=x onerror=alert(1)>'; }) });
      assert.match(await t.text('.top'), /<img src=x/); assert.equal(await t.page.locator('.top img').count(), 0);
    }],
    ['live shell: shows both profiles by the service clock', async open => {
      for (const [scenario, skew, width] of [['healthy', -1, 1280], ['healthy', 1, 390], ['aggregate', 0, 1280], ['viewer', 0, 1280]]) {
        // The next minute's current windows answer is identical except for its times, so give it a different record count.
        const t = await open({ url: LIVE, scenario, skew: skew * 60 * MIN, viewport: { width, height: 900 }, edit: alter((op, b) => op.startsWith('windows') && b.range?.to_utc === '2026-12-01T14:01:00Z', d => { d.totals.counts.records = '424'; }) }), p = t.page;
        assert.match(await t.text('#period'), /Live.*13:00–14:00/); assert.match(await t.lead(), /No warning from the latest/); assert.equal(await p.isHidden('.top'), scenario !== 'healthy'); assert.equal(t.count('rankings'), scenario === 'healthy' ? 3 : 0);
        const mark = t.api.calls.length, seen = new Set();
        const finished = async request => {
          if (!request.url().startsWith(ORIGIN + '/api/v1/windows/query') && !request.url().startsWith(ORIGIN + '/api/v1/rankings/query')) return;
          if (!(await request.response().catch(() => null))?.ok()) return;
          const { range, dimension } = request.postDataJSON();
          if (range.from_utc === '2026-12-01T13:01:00Z' && range.to_utc === '2026-12-01T14:01:00Z') seen.add((request.url().includes('/windows/') ? 'windows' : 'rankings ' + dimension));
          else if (range.from_utc === '2026-12-01T12:01:00Z' && range.to_utc === '2026-12-01T13:01:00Z' && request.url().includes('/windows/')) seen.add('windows prior');
        };
        p.on('requestfinished', finished);
        try {
          t.api.minutes = 1; await p.clock.pauseAt(T0 + skew * 60 * MIN + MIN);
          await until(async () => seen.has('windows') && seen.has('windows prior') && (scenario !== 'healthy' || ['address', 'dst_port', 'protocol'].every(d => seen.has('rankings ' + d))) &&
            /13:01–14:01/.test(await t.text('#period')) && /13:01 to 14:01/.test(await t.range()) && /Average of 424 decoded records/.test(await t.text('.traffic')) && /No warning from the latest/.test(await t.lead()) && !await p.locator('.fw-loading').count(), 'next minute');
          await t.settled();
          const fresh = t.api.calls.slice(mark), freshWindows = fresh.filter(c => c.op.startsWith('windows')), freshRankings = fresh.filter(c => c.op.startsWith('rankings'));
          assert.equal(fresh.filter(c => c.op === 'status').length, 1, 'fresh status');
          assert.equal(freshWindows.length, 2, 'fresh windows'); assert.deepEqual(freshWindows.map(c => c.body.range.from_utc + '-' + c.body.range.to_utc).sort(), ['2026-12-01T12:01:00Z-2026-12-01T13:01:00Z', '2026-12-01T13:01:00Z-2026-12-01T14:01:00Z']);
          assert.equal(freshRankings.length, scenario === 'healthy' ? 3 : 0, 'fresh rankings');
          if (scenario === 'healthy') assert.deepEqual(freshRankings.map(c => c.body.dimension).sort(), ['address', 'dst_port', 'protocol']);
        } finally { p.off('requestfinished', finished); }
        assert.ok(await t.page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
        if (update && width === 1280 && scenario === 'healthy') {
          for (const colorScheme of ['light', 'dark']) {
            const s = await open({ url: LIVE, colorScheme });
            await s.page.evaluate(() => FlowUI.setTheme('system'));
            assert.equal(await s.page.evaluate(() => getComputedStyle(document.body).backgroundColor),
              colorScheme === 'light' ? 'rgb(243, 246, 246)' : 'rgb(8, 19, 39)');
            await shoot(s.page, colorScheme === 'light' ? 'live-shell' : 'live-shell-dark');
          }
        }
      }
    }],
    ['live shell: waits for the service and starts by itself', async open => {
      const t = await open({ url: LIVE, down: true, ready: false }); await t.leadIs(/Can’t reach/);
      assert.ok(await t.page.isHidden('.controls')); assert.match(await t.text('#period'), /Waiting/);
      t.api.down = false; await t.page.clock.runFor(16000); await t.leadIs(/No warning from the latest/); await t.settled(); assert.ok(await t.page.isVisible('.controls'));
    }],
    ['live shell: drill-down and Back keep filter, range and other history keys', async open => {
      const t = await open({ url: LIVE, edit: (op, body, ask) => op === 'flows/query' ? { status: 503, data: { error: 'unavailable' } } : ask() }), p = t.page, state = () => p.evaluate(() => history.state);
      await p.evaluate(() => history.replaceState({ ...history.state, other: 7 }, ''));
      await p.click('.ov-item:has-text("192.0.2.14")'); await t.settled(); assert.equal((await state()).other, 7);
      const target = await p.getAttribute('#drill', 'href'); await p.click('#drill'); await p.waitForSelector('#flows .flow-message button');
      assert.ok(p.url().endsWith(target)); assert.doesNotMatch(p.url() + JSON.stringify(await state()), /192\.0/);
      const n = t.api.calls.length; await t.pass(2); assert.equal(t.api.calls.length, n, 'other pages ask nothing');
      await p.goBack(); await t.settled(); assert.match(await t.text('.top'), /192\.0\.2\.14 ✕/); assert.match(await t.text('#period'), /Paused.*13:00–14:00/); assert.equal((await state()).other, 7);
      t.api.scenario = 'signed-out'; await p.click('#toggle'); await t.leadIs(/Sign in/); assert.doesNotMatch(await p.innerHTML('#main'), /192\.0\.2/);
      t.api.scenario = 'healthy'; await p.goBack(); await t.settled(); assert.doesNotMatch(await t.text('.top'), /✕/);
    }],
    ['live shell: another page stops retries, and tidying a link keeps history keys', async open => {
      const t = await open({ url: LIVE }), p = t.page;
      t.api.down = true; await t.pass(1); await t.leadIs(/Can’t reach/); await p.click('nav [data-page="collector"]:visible'); await until(async () => /Can’t reach/.test(await t.text('#health')), 'other page');
      t.api.down = false;
      let recovered = false;
      const pending = new Set();
      const started = q => { if (q.url().includes('/api/')) pending.add(q); };
      const failed = q => { if (pending.has(q)) pending.delete(q); };
      const finished = async q => {
        if (!pending.has(q)) return;
        try { if (q.url() === ORIGIN + '/api/v1/windows/query' && (await q.response())?.ok()) recovered = true; } finally { pending.delete(q); }
      };
      const healthy = async () => !pending.size && await p.getAttribute('#health > .fw-stack', 'aria-busy') === 'false' && /One brief decode problem/.test(await p.innerText('.he-lead h2')) && await p.locator('.he-strip').isVisible();
      p.on('request', started); p.on('requestfinished', finished); p.on('requestfailed', failed);
      try {
        // The first retry is backoff(0) = 15 s. Pause there so its answers can arrive in real time instead of racing the 15 s request timeout.
        await p.clock.pauseAt(await p.evaluate(() => Date.now()) + 15000);
        await until(async () => recovered && await healthy(), 'the collector page retries');
        const target = await p.evaluate(() => Date.now()) + 120000;
        for (;;) { // Advance in 5 s steps, paused at each, so refreshes (and any hidden retry) also finish in real time.
          const now = await p.evaluate(() => Date.now()); if (now >= target) break;
          await p.clock.pauseAt(Math.min(now + 5000, target));
          await until(healthy, 'answers to settle');
        }
        await until(healthy, 'answers to settle');
      } finally { p.off('request', started); p.off('requestfinished', finished); p.off('requestfailed', failed); }
      assert.equal(t.count('rankings'), 3, 'no retry for a page that is not shown');
      await p.evaluate(() => history.replaceState({ ...history.state, other: 7 }, '', '#page=overview')); await p.reload(); await t.settled();
      assert.match(p.url(), /minutes=60/); assert.equal(await p.evaluate(() => history.state.other), 7);
    }],
    ['live shell: only its own policy allows requests, and only to its origin', async open => {
      const t = await open({ url: LIVE }), policy = f => /Security-Policy" content="([^"]+)"/.exec(fs.readFileSync(path.join(root, 'shell', f), 'utf8'))[1];
      assert.equal(policy('live.html').replace(" connect-src 'self';", ''), policy('index.html')); assert.doesNotMatch(policy('index.html'), /connect-src/);
      assert.equal(await t.page.evaluate(() => fetch('http://elsewhere.test/').then(() => 'sent', () => 'blocked')), 'blocked');
      assert.ok(t.api.problems.some(x => /Security Policy/.test(x)) && !t.api.problems.some(x => /request to/.test(x))); t.api.problems.length = 0;
      const demo = await open({ url: ORIGIN + '/shell/index.html', ready: false }); assert.match(await demo.text('#source'), /Synthetic demo/); await demo.page.clock.runFor(120000); assert.equal(demo.api.calls.length, 0);
    }],
    ['layout holds from 320 px, in every theme', async open => {
      const views = [['desktop-light', 1280, 'light'], ['desktop-dark', 1280, 'dark'], ['phone-light', 390, 'light'], ['phone-dark', 390, 'dark'], [null, 320, 'light'], [null, 768, 'light'], [null, 1440, 'dark']];
      for (const [name, width, colorScheme] of views) {
        const t = await open({ viewport: { width, height: 900 }, colorScheme, scenario: name?.startsWith('phone') ? 'gaps' : 'healthy' });
        assert.ok(await t.page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), width + ' px overflows');
        const small = await t.page.$$eval('#page button, #page a, #page select', n => n.filter(x => x.offsetParent && x.getBoundingClientRect().height < 24).length); assert.equal(small, 0);
        if (name && update) await shoot(t.page, name);
      }
      const aggregate = await open({ scenario: 'aggregate' }); if (update) await shoot(aggregate.page, 'aggregate');
      const forced = await open(); await forced.page.emulateMedia({ forcedColors: 'active' }); if (update) await shoot(forced.page, 'forced-colors');
    }]
  ];
  // A quiet week in 5-minute rows with one busy row. Too long to record.
  async function week(op, body, ask) {
    if (!body?.bucket_seconds) return ask();
    const step = body.bucket_seconds * 1000, a = Date.parse(body.range.from_utc), b = Date.parse(body.range.to_utc), rows = [];
    const counts = records => ({ datagrams: '10', rejected: '0', invalid: '0', missing_template: '0', templates: '0', options: '0', records: String(records), ipv4: '0', ipv6: '0', vlan: '0', interfaces: '0', sampling: '0', octets: '0' });
    for (let t = a; t < b; t += step) rows.push({ source_id: body.source_id, start_utc: new Date(t).toISOString().replace('.000', ''), end_utc: new Date(t + step).toISOString().replace('.000', ''), windows: 5, covered_seconds: step / 1000, counts: counts(rows.length === 6 ? 150 : 30) });
    const status = await answer('healthy', 'status', null), sum = rows.reduce((n, r) => n + +r.counts.records, 0);
    return { status: 200, data: { range: body.range, rows, totals: { windows: rows.length * 5, covered_seconds: rows.length * step / 1000, counts: counts(sum) }, coverage: { state: 'complete', reasons: [], gaps: [], gaps_truncated: false }, freshness: status.data.freshness, next_cursor: null } };
  }
  // The same while the newest bucket is still filling: the last minute is not stored yet. how: 'missing' or 'stale' makes that a real loss, 'interior' adds one.
  const filling = how => async (op, body, ask) => {
    const a = await week(op, body, ask);
    if (how === 'stale' && op === 'status') for (const f of [a.data.freshness, ...a.data.sources.map(x => x.freshness)]) f.state = 'stale';
    if (!body?.bucket_seconds || !newest(body)) return a;
    const { data } = a, to = Date.parse(body.range.to_utc), stored = to - MIN, iso = t => new Date(t).toISOString().replace('.000', '');
    data.rows = data.rows.filter(r => Date.parse(r.start_utc) < stored);
    const last = data.rows.at(-1), gap = (a, b, reason) => ({ source_id: body.source_id, start_utc: iso(a), end_utc: iso(b), reason }), at = Date.parse(last.start_utc);
    last.covered_seconds = Math.min(Date.parse(last.end_utc), stored) / 1000 - at / 1000; last.windows = last.covered_seconds / 60;
    data.coverage = { state: 'partial', reasons: ['not_yet'], gaps: [gap(stored, to, how === 'missing' ? 'missing' : 'not_yet')], gaps_truncated: false };
    if (how === 'missing') data.coverage.reasons = ['missing'];
    if (how === 'interior' && last.windows > 1) { last.windows--; last.covered_seconds -= 60; data.coverage.gaps.unshift(gap(at + MIN, at + 2 * MIN, 'missing')); data.coverage.reasons.push('missing'); }
    if (how === 'stale') data.freshness = { ...data.freshness, state: 'stale' };
    return a;
  };
  async function shoot(page, name) {
    fs.mkdirSync(shots, { recursive: true });
    await page.evaluate(() => document.activeElement.blur());
    await page.screenshot({ path: path.join(shots, name + '.png'), fullPage: true, animations: 'disabled' });
  }

  try {
    // Each check has its own pages, so a few can run at once.
    const queue = [...checks];
    await Promise.all(Array.from({ length: mock ? 1 : 4 }, async () => { while (queue.length) await check(...queue.shift()); }));
    if (mock && !only) fs.writeFileSync(file, JSON.stringify(book) + '\n');
    console.log(results.length + ' overview browser checks passed');
  } finally { await browser.close(); }
})().catch(e => { console.error(e); process.exit(1); });
