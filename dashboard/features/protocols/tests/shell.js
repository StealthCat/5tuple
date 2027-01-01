'use strict';
// The protocols page in the real live shell, with synthetic records. Started by browser.js.
const assert = require('node:assert/strict'), fs = require('node:fs'), path = require('node:path');
const F = require('./fixtures.js'), reads = require('../../../account/live/tests/reads.js');
const root = path.join(__dirname, '../../..'), ORIGIN = 'https://flowwatch.test', SHELL = ORIGIN + '/shell/live.html', T0 = Date.parse('2026-12-01T14:00:20Z'), END = Date.parse('2026-12-01T14:00:00Z') / 60000;
const TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' }, PRIVATE = /192\.0\.2|198\.51\.100|203\.0\.113|2001:db8|TCP 443/, ADDRESS = '192.0.2.14';
const pause = ms => new Promise(r => setTimeout(r, ms));
const until = async (check, what) => { for (let i = 0; i < 240; i++) { if (await check()) return; await pause(25); } throw new Error('Timed out: ' + what); };
const REFUSED = [503, { error: 'unavailable' }], LATE = [60, F.A, F.X, { protocol: 255, bytes_delta: '5', packets_delta: '1' }];

module.exports = async ({ browser, only, shots }) => {
  /* records: what the service holds, changed by tests. options go to the stand-in: gaps, state. edit(path, body) replaces an answer. */
  async function visit({ records = F.flows(), options = {}, edit, signedIn = true, hash = '&minutes=60&zone=UTC', page: start = 'protocols', filter, ...context0 } = {}) {
    const context = await browser.newContext({ viewport: { width: 1280, height: 900 }, locale: 'en-US', ...context0 }); context.setDefaultTimeout(8000);
    const s = { edit, signedIn, now: T0, calls: [], problems: [], open: 0, records }, service = F.service(records, options);
    const answer = async (at, body) => {
      if (!s.signedIn) return [401, { error: 'sign_in_required' }];
      if (!at.startsWith('/api/v1/')) return at.startsWith('/api/session') ? [200, { name: 'synthetic', role: 'admin', permissions: [], idle_ends_utc: new Date(s.now + 1800000).toISOString(), ends_utc: '2026-12-02T02:00:00Z' }] : [404, { error: 'not_found' }];
      const op = at.slice(8).split('/')[0];
      if (op === 'status') return [200, { ...(await service.call('status')).data, now_utc: new Date(s.now).toISOString() }];
      return [200, op === 'rankings' || op === 'flows' ? (await service.call(op, body)).data : reads(at, body, s.now)];
    };
    await context.route('**/*', async route => {
      const q = route.request(), u = new URL(q.url());
      if (u.origin !== ORIGIN) { s.problems.push('request to ' + u.origin); return route.abort(); }
      if (!u.pathname.startsWith('/api/')) { const f = path.join(root, u.pathname); return fs.existsSync(f) ? route.fulfill({ contentType: TYPES[path.extname(f)], body: fs.readFileSync(f) }) : route.fulfill({ status: 404 }); }
      if (u.search) s.problems.push('query in ' + u.pathname);
      const body = q.postDataJSON(); s.calls.push({ at: u.pathname, body }); s.open++;
      const a = await s.edit?.(u.pathname, body) ?? await answer(u.pathname, body);
      await route.fulfill({ status: a[0], contentType: 'application/json', headers: a[2] ?? {}, body: JSON.stringify(a[1]) }).catch(() => {}); s.open--;
    });
    const p = await context.newPage(); await p.clock.install({ time: s.now });
    p.on('pageerror', e => s.problems.push(e.message)); p.on('console', m => m.type() === 'error' && !/Failed to load resource/.test(m.text()) && s.problems.push(m.text()));
    await p.goto(SHELL + '#page=' + (filter ? 'collector' : start) + hash);
    const settled = async () => { for (let quiet = 0, i = 0; quiet < 3; i++) { if (i > 800) throw new Error('Requests never ended'); quiet = s.open ? 0 : quiet + 1; await pause(15); } };
    const t = { p, s, context, settled, text: () => p.innerText('#protocols'), says: re => until(async () => re.test(await p.innerText('#protocols')), String(re)), go: name => p.click('.fw-nav [data-page=' + name + ']'),
      asked: () => s.calls.filter(c => c.at === '/api/v1/rankings/query'), line: k => p.locator(`#protocols [data-key='${JSON.stringify(k)}']`).first(), filter: () => p.evaluate(() => FlowLive.handoff.get().filter),
      pick: async k => { await t.line(k).click(); await until(async () => await p.locator('.pp-ends ol').count() === 2, 'detail of ' + k); },
      async pass(seconds) { for (let left = seconds; left > 0; left -= 5) { const step = Math.min(left, 5) * 1000; s.now += step; await p.clock.runFor(step); await settled(); } } };
    if (filter) { await p.waitForSelector('#health:not([hidden])'); await p.evaluate(f => FlowLive.handoff.set({ filter: f }, { replace: true }), filter); await t.go('protocols'); }
    return t;
  }
  const ranges = calls => [...new Set(calls.map(c => c.body.range.from_utc + ' ' + c.body.range.to_utc))], HOUR = '2026-12-01T13:00:00Z 2026-12-01T14:00:00Z', FIXED = '&minutes=60&zone=UTC&end=' + END;

  const tests = {
    'link, title, address and focus, and no such page in the demo': async open => {
      const t = await open({ page: 'collector' }), p = t.p; await p.waitForSelector('#health:not([hidden])'); await t.settled(); assert.equal(t.asked().length, 0, 'asked only when shown'); await t.go('protocols'); await t.says(/27 records/);
      assert.deepEqual([await p.title(), await p.innerText('h1'), await p.evaluate(() => document.activeElement.id), await p.locator('.fw-nav [aria-current=page]').innerText()], ['Protocols and ports · 5Tuple', 'Protocols and ports', 'title', 'Protocols']);
      assert.equal(new URL(p.url()).hash, '#page=protocols&minutes=60&zone=UTC'); await p.goBack(); await p.waitForSelector('#health:not([hidden])'); assert.equal((await p.textContent('#protocols')).trim(), ''); assert.ok(await p.evaluate(() => document.getElementById('protocols').hidden)); await p.goForward(); await t.says(/27 records/);
      await p.goto(ORIGIN + '/shell/index.html#page=protocols'); await p.waitForSelector('.fw-nav'); assert.equal(await p.locator('[data-page=protocols]').count(), 0); assert.match(p.url(), /page=overview/);
    },
    'a fixed window stays fixed: over time, through the explorer and back': async open => {
      const t = await open({ hash: FIXED }), p = t.p; await t.says(/27 records/); assert.deepEqual(ranges(t.asked()), [HOUR]); assert.equal(await p.locator('.pp-refresh').count(), 0);
      await t.pick([6, 443]); const n = t.asked().length, detail = await p.innerText('.pp-detail'); await t.pass(185); assert.equal(t.asked().length, n, 'time alone asks nothing'); assert.equal(await p.innerText('.pp-detail'), detail); assert.match(await p.innerText('#period'), /^Paused · 1 Dec 2026, 13:00–14:00/);
      const count = (await p.innerText('.pp-open')).match(/\d+/)[0]; await p.click('.pp-open'); await p.locator('.flow-message', { hasText: 'observed records' }).waitFor(); assert.match(await p.innerText('.flow-message'), new RegExp('^' + count + ' observed records'), 'same total in the explorer');
      const flow = t.s.calls.filter(c => c.at === '/api/v1/flows/query')[0].body; assert.equal(ranges([{ body: flow }])[0], HOUR); assert.deepEqual(flow.filter, { protocol: [6], dst_port: [443] }); assert.match(p.url(), /page=investigate.*end=\d{8}/); assert.doesNotMatch(p.url(), /443|192\./);
      await p.goBack(); await t.says(/27 records/); assert.match(p.url(), new RegExp('page=protocols' + FIXED + '$')); assert.deepEqual(await t.filter(), {}); assert.equal(ranges(t.asked().slice(-3))[0], HOUR);
    },
    'pausing and resuming: the window in the header is the one that is read': async open => {
      const t = await open(), p = t.p; await t.says(/27 records/); await t.pass(65); await p.click('#toggle'); await until(async () => /^Paused/.test(await p.innerText('#period')), 'paused');
      const shown = '2026-12-01T13:01:00Z 2026-12-01T14:01:00Z'; assert.match(await p.innerText('#period'), /13:01–14:01/); await until(() => ranges(t.asked()).at(-1) === shown, 'the paused window is read'); await t.says(/Until 2026-12-01 14:01 UTC/); await t.settled(); assert.equal(await p.locator('.pp-refresh').count(), 0);
      const n = t.asked().length; await t.pass(125); assert.equal(t.asked().length, n); await p.click('#toggle'); await until(async () => await p.locator('.pp-refresh').count() === 1, 'live again'); await t.says(/Until 2026-12-01 14:03 UTC/);
    },
    'live: minutes pass without requests, Refresh reads the newest hour': async open => {
      const t = await open({ filter: { family: [4] } }), p = t.p; await t.says(/Filtered by .* 4\./); await t.settled(); const n = t.asked().length; await t.pass(185); assert.equal(t.asked().length, n); await t.says(/Until 2026-12-01 14:00 UTC/);
      await p.click('.pp-refresh'); await t.says(/Until 2026-12-01 14:03 UTC\. Filtered by .* 4\./); assert.ok(t.asked().slice(n).every(c => c.body.range.to_utc === '2026-12-01T14:03:00Z' && c.body.filter.family[0] === 4));
      // The explorer gets the window that was counted, not a newer one.
      await t.pick([17, 53]); await t.pass(65); await p.click('.pp-open'); await p.locator('.flow-message', { hasText: 'observed records' }).waitFor(); assert.equal(t.s.calls.filter(c => c.at === '/api/v1/flows/query')[0].body.range.to_utc, '2026-12-01T14:03:00Z'); assert.deepEqual((await t.filter()).family, [4]);
    },
    'nothing matched and nothing stored are different, keep the filter, and recover': async open => {
      for (const [title, options] of [[/No records observed/, {}], [/unknown for this range/, { gaps: [[0, 60]] }]]) {
        const records = [], t = await open({ records, options, filter: { protocol: [255] } }), p = t.p; await t.says(title); assert.match(await t.text(), /Until 2026-12-01 14:00 UTC\. Filtered by .* 255\./); assert.doesNotMatch(await t.text(), /\b0 records/);
        const n = t.asked().length; await t.pass(65); assert.equal(t.asked().length, n); records.push(...F.flows([LATE])); await p.click('.pp-refresh'); await t.says(/1 records?\. Each/); assert.deepEqual(await t.filter(), { protocol: [255] });
        const fixed = await open({ records: [], options, hash: FIXED, filter: { protocol: [255] } }); await fixed.says(title); await fixed.says(/Filtered by .* 255\./); assert.equal(await fixed.p.locator('.pp-refresh').count(), 0); await fixed.pass(65); assert.deepEqual(ranges(fixed.asked()), [HOUR]);
      }
    },
    'a refused range (503) is an error, never an empty result, and is not repeated': async open => {
      const refuse = (at, body) => at === '/api/v1/rankings/query' && Date.parse(body.range.to_utc) - Date.parse(body.range.from_utc) > 900000 ? REFUSED : undefined; // as with more than 50,000 matching records
      for (const hash of ['&minutes=60&zone=UTC', FIXED]) {
        const t = await open({ edit: refuse, hash, filter: { family: [4] } }), p = t.p; await t.says(/could not be loaded[\s\S]*could not answer\. Please try again later/); assert.doesNotMatch(await t.text(), /shorter|50,000|No records|unknown for this range|\b0\b|Signed out/);
        const n = t.asked().length; assert.equal(n, 1); await t.pass(185); assert.equal(t.asked().length, n, 'no retry by itself'); assert.deepEqual(await t.filter(), { family: [4] }, 'the filter stays');
        await p.getByRole('button', { name: 'Try again' }).click(); await until(() => t.asked().length === n + 1, 'asked by a person'); await t.settled(); assert.equal(ranges(t.asked().slice(-1))[0], hash === FIXED ? HOUR : '2026-12-01T13:03:00Z 2026-12-01T14:03:00Z');
        await p.click('#range'); await p.selectOption('#preset', '15'); await p.click('#picker [type=submit]'); await until(async () => /minutes=15/.test(p.url()), 'shorter'); await t.says(/No records observed|Each counts once/); assert.deepEqual(t.asked().at(-1).body.filter.family, [4]);
      }
      const all = await open({ edit: at => at === '/api/v1/status' ? REFUSED : undefined, page: 'protocols' }); await all.settled(); assert.doesNotMatch(await all.p.innerText('body'), /No records observed|unknown for this range/); assert.equal(all.asked().length, 0);
    },
    'a failed access check is told apart from a failed query, and sends none': async open => {
      for (const [status, hash] of [[503, FIXED], [504, '&minutes=60&zone=UTC']]) {
        const t = await open({ page: 'collector', hash, filter: { family: [4] } }), p = t.p; await t.says(/Each counts once/); const n = t.asked().length; t.s.edit = at => at === '/api/v1/status' ? [status, { error: 'x' }] : undefined;
        await t.pass(35); await t.says(/Access could not be checked[\s\S]*Please try again/); assert.doesNotMatch(await t.text(), /shorter|No records|192\./); await t.pass(65); assert.equal(t.asked().length, n); assert.deepEqual(await t.filter(), { family: [4] });
        t.s.edit = null; await p.getByRole('button', { name: 'Try again' }).click(); await t.says(/Each counts once|No records/); if (hash === FIXED) assert.deepEqual(ranges(t.asked()), [HOUR]); assert.deepEqual(t.asked().at(-1).body.filter.family, [4]);
      }
    },
    'a refusal in the detail leaves the lists, and Try again asks for the detail only': async open => {
      let refuse = true; const t = await open({ hash: FIXED, edit: (at, body) => refuse && body?.filter?.dst_port ? REFUSED : undefined }), p = t.p; await t.says(/27 records/); const n = t.asked().length; await t.line([6, 443]).click(); await until(async () => /could not answer\. Please try again later/.test(await p.innerText('.pp-detail')), 'notice');
      assert.match(await t.text(), /27 records/); assert.match(await p.innerText('.pp-detail'), /^TCP 443/); await t.pass(65); assert.equal(t.asked().length, n + 1, 'no retry by itself');
      refuse = false; await p.getByRole('button', { name: 'Try again' }).click(); await until(async () => await p.locator('.pp-ends ol').count() === 2, 'detail'); assert.ok(t.asked().slice(n + 1).every(c => c.body.filter.dst_port[0] === 443));
    },
    'an ended session clears the page: by a request, by another tab, with an answer on its way, and on Back': async open => {
      const gone = async t => { await until(async () => /Sign in/.test(await t.p.innerText('main')), 'signed out'); assert.doesNotMatch(await t.p.content(), PRIVATE); assert.deepEqual(await t.filter(), {}); };
      const a = await open({ filter: { address: [ADDRESS] } }); await a.says(/Each counts once/); a.s.signedIn = false; await a.line([6, 443]).click(); await gone(a); await a.p.goBack(); await pause(150); assert.doesNotMatch(await a.p.content(), PRIVATE);
      // The shell hears of it too: a click that follows no longer reports activity. The first click is a script's, which never does.
      const w = await open(); await w.says(/27 records/); await w.settled(); w.s.edit = at => at === '/api/v1/rankings/query' ? [401, { error: 'sign_in_required' }] : undefined; await w.line([6, 443]).evaluate(n => n.click()); await gone(w); await w.p.click('#title'); await pause(150); assert.deepEqual(w.s.calls.filter(c => c.at === '/api/session/activity'), []);
      const b = await open(); await b.says(/27 records/); let free; b.s.edit = (at, body) => body?.filter?.dst_port ? new Promise(go => { free = go; }) : undefined; await b.line([6, 443]).click(); await until(() => free, 'held'); b.s.signedIn = false; const other = await b.context.newPage(); await other.goto(ORIGIN + '/ui/mark.svg'); await other.evaluate(() => new BroadcastChannel('flowwatch-session').postMessage('x'));
      free(null); await gone(b);
      const c = await open(); await c.says(/27 records/); c.s.edit = at => at.startsWith('/api/') ? REFUSED : undefined; await c.pass(1900); await until(async () => /This page was cleared/.test(await c.p.innerText('main')), 'cleared'); assert.ok(await c.p.evaluate(() => document.getElementById('protocols').hidden)); assert.doesNotMatch(await c.p.content(), PRIVATE);
    },
    'leaving drops what is on its way, and access without detail asks for none': async open => {
      const t = await open({ page: 'collector' }); await t.p.waitForSelector('#health:not([hidden])'); let free; t.s.edit = at => at === '/api/v1/rankings/query' ? new Promise(go => { free = go; }) : undefined; await t.go('protocols'); await until(() => free, 'held'); await t.go('collector'); t.s.edit = null; free(null); await pause(150); assert.equal((await t.p.textContent('#protocols')).trim(), '');
      for (const [state, text] of [['disabled', /switched off/], ['not_permitted', /Summary access only/]]) { const d = await open({ options: { state } }); await d.says(text); assert.equal(d.asked().length, 0); }
    },
    'access withdrawn while someone reads: gone within a minute, live or paused, and nothing is reloaded before': async open => {
      for (const hash of [FIXED, '&minutes=60&zone=UTC']) for (const [can, text] of [['disabled', /switched off/], ['not_permitted', /Summary access only/]]) {
        const t = await open({ hash, filter: { family: [4] } }); await t.says(/Each counts once/); await t.pick([6, 443]); const n = t.asked().length, url = t.p.url(), checks = () => t.s.calls.filter(c => c.at === '/api/v1/status').length, k = checks(), acts = () => t.s.calls.filter(c => c.at === '/api/session/activity').length, a = acts();
        await t.pass(65); assert.ok(checks() > k, 'asked again'); assert.equal(t.asked().length, n); assert.match(await t.text(), /192\.0\.2/); assert.equal(acts(), a, 'a check never extends the session');
        t.s.edit = at => { if (at !== '/api/v1/status') return; const r = structuredClone(reads(at, null, t.s.now)); r.capabilities.rankings = can; return [200, r]; };
        await t.pass(65); await t.says(text); assert.doesNotMatch(await t.p.content(), PRIVATE); assert.equal(t.asked().length, n); assert.equal(t.p.url(), url); assert.ok(t.s.signedIn);
        const q = checks(); await t.go('networks'); await t.settled(); assert.deepEqual(await t.filter(), can === 'disabled' ? { family: [4] } : {}); assert.ok(q > 0);
      }
    },
    'keyboard alone: from the link to the same records in the explorer, and back': async open => {
      for (const width of [1280, 390]) {
        const t = await open({ page: 'collector', hash: FIXED, viewport: { width, height: 900 }, reducedMotion: 'reduce' }), p = t.p; await p.waitForSelector('#health:not([hidden])'); await t.settled();
        if (width === 390) { await p.focus('#menu'); await p.keyboard.press('Enter'); await p.focus('#drawer [data-page=protocols]'); } else await p.focus('.fw-nav [data-page=protocols]');
        await p.keyboard.press('Enter'); await t.says(/27 records/); await until(async () => await p.evaluate(() => document.activeElement.id) === 'title', 'focus on the title');
        const to = async sel => { for (let i = 0; i < 60; i++) { await p.keyboard.press('Tab'); if (await p.evaluate(s => document.activeElement.matches(s), sel)) return; } throw new Error('Tab never reaches ' + sel); };
        await to(`#protocols [data-key='[6,443]']`); await p.keyboard.press('Enter'); await until(async () => await p.locator('.pp-ends ol').count() === 2, 'detail'); await to('.pp-open'); await p.keyboard.press('Enter'); await p.locator('.flow-message', { hasText: 'observed records' }).waitFor(); await p.goBack(); await t.says(/27 records/);
      }
    },
    'header: eight labels, and source, screen and keyboard agree, also with large text and a long account name': async open => {
      const LINKS = ['Overview', 'Investigate', 'Devices', 'Networks', 'Conversations', 'Protocols', 'Alerts', 'Collector'], t = await open({ hash: FIXED, colorScheme: 'dark' }), p = t.p; await t.says(/27 records/);
      const boxes = () => p.locator('.fw-header :is(a, button):visible').evaluateAll(n => n.map(x => { const r = x.getBoundingClientRect(); return { name: x.textContent.trim() || x.ariaLabel, left: r.left, top: r.top, right: r.right, bottom: r.bottom, cut: x.scrollWidth > x.clientWidth + 1 }; }));
      for (const theme of ['dark', 'oxblood']) for (const [width, size, name] of [[320, 100], [390, 100], [960, 100], [961, 100], [1024, 100], [1280, 100], [1440, 100], [1280, 200], [961, 200], [390, 200], [961, 100, 'synthetic.account.with.a.very.long.name@monitoring.example'], [390, 100, 'synthetic.account.with.a.very.long.name@monitoring.example'], [961, 150, 'Synthetic Account With A Very Long Display Name']]) {
        const at = [theme, width, size + '%', name ? 'long name' : ''].join(' '); await p.setViewportSize({ width, height: 800 });
        await p.evaluate(([theme, size, name]) => { document.documentElement.dataset.theme = theme; document.documentElement.style.fontSize = size + '%'; document.querySelector('.account').textContent = name ?? 'Account'; }, [theme, size, name]);
        const b = await boxes(), wide = width > 960; assert.ok(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth), at + ' overflows'); assert.ok(b.every(x => !x.cut && x.left >= 0 && x.right <= width + .5), at + ' cut');
        for (const [i, x] of b.entries()) for (const y of b.slice(i + 1)) assert.ok(x.right <= y.left + .5 || y.right <= x.left + .5 || x.bottom <= y.top + .5 || y.bottom <= x.top + .5, at + ': ' + x.name + ' over ' + y.name);
        const links = b.filter(x => LINKS.includes(x.name)); assert.deepEqual(links.map(x => x.name), wide ? LINKS : [], at); if (wide && size === 100) assert.equal(new Set(links.map(x => Math.round(x.top))).size, 1, at + ' one line');
        if (wide && size === 100 && !name) assert.equal(Math.round(await p.evaluate(() => document.querySelector('.fw-header__bar').getBoundingClientRect().height)), 94, at);
        // Tab goes through the header as it is written, never back up, and every outline is in view.
        await p.evaluate(() => { scrollTo(0, 0); document.querySelector('#skip').focus(); }); const seen = [];
        for (let i = 0; i < b.length; i++) { await p.keyboard.press('Tab'); seen.push(await p.evaluate(() => { const e = document.activeElement, r = e.getBoundingClientRect(), s = getComputedStyle(e), o = parseFloat(s.outlineWidth) + parseFloat(s.outlineOffset); return { name: e.textContent.trim() || e.ariaLabel, middle: (r.top + r.bottom) / 2, left: r.left, shown: s.outlineStyle !== 'none' && r.top + scrollY - o >= 0 }; })); }
        assert.deepEqual(seen.map(x => x.name), b.map(x => x.name), at); assert.ok(seen.every(x => x.shown), at + ' outline'); for (const [i, x] of seen.entries()) if (i) assert.ok(x.middle > seen[i - 1].middle + 8 || x.middle >= seen[i - 1].middle - 8 && x.left > seen[i - 1].left, at + ': ' + x.name + ' goes back');
      }
      // System fonts differ. DejaVu Sans is the widest common one. Where it is missing this repeats the default.
      await p.evaluate(() => { document.documentElement.style.fontSize = ''; document.documentElement.style.setProperty('--fw-font', '"DejaVu Sans", system-ui, sans-serif'); });
      for (const width of [961, 1024, 1099, 1100, 1280]) { await p.setViewportSize({ width, height: 800 }); const k = (await boxes()).filter(x => LINKS.includes(x.name)); assert.equal(new Set(k.map(x => Math.round(x.top))).size, 1, 'one line with a wide font at ' + width); assert.ok(k.every(x => !x.cut && x.right <= width)); }
      await p.evaluate(() => { document.documentElement.removeAttribute('style'); document.querySelector('.account').textContent = 'Account'; }); await p.setViewportSize({ width: 1280, height: 800 });
      await p.focus('#skip'); await p.keyboard.press('Enter'); assert.equal(await p.evaluate(() => document.activeElement.id), 'main');
      await p.setViewportSize({ width: 390, height: 800 }); await p.focus('#menu'); await p.keyboard.press('Enter'); await p.waitForSelector('#drawer[open]'); assert.deepEqual(await p.locator('#drawer nav a').allInnerTexts(), LINKS); await p.keyboard.press('Escape'); await until(async () => await p.evaluate(() => !document.querySelector('#drawer').open && document.activeElement.id === 'menu'), 'focus back on the menu button');
    },
    'the menu closed after the window grew: focus goes to a visible link, and on from there': async open => {
      const at = p => p.evaluate(() => { const e = document.activeElement, r = e.getBoundingClientRect(); return [e.closest('nav')?.className ?? e.id, e.textContent.trim() || e.ariaLabel, r.width > 0 && getComputedStyle(e).outlineStyle !== 'none']; });
      // Listens before the key is pressed, and a close that never comes fails.
      const arm = p => p.evaluate(() => { const d = document.querySelector('dialog[open]'); window.dialogClosed = new Promise((done, no) => { d.addEventListener('close', () => requestAnimationFrame(() => requestAnimationFrame(done)), { once: true }); setTimeout(() => no(new Error('never closed')), 5000); }); window.dialogClosed.catch(() => {}); });
      for (const [theme, colors] of [['dark', {}], ['oxblood', {}], ['dark', { forcedColors: 'active', reducedMotion: 'reduce' }]]) {
        const t = await open({ hash: FIXED, viewport: { width: 960, height: 800 }, ...colors }), p = t.p; await t.says(/27 records/); await p.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
        const menu = async () => { await p.setViewportSize({ width: 960, height: 800 }); await p.focus('#menu'); await p.keyboard.press('Enter'); await p.waitForSelector('#drawer[open]'); };
        const dismiss = async keys => { await arm(p); for (const k of keys) await p.keyboard.press(k); await p.evaluate(() => window.dialogClosed); };
        const link = async name => { for (let i = 0; i < 12 && await p.evaluate(() => document.activeElement.dataset.page) !== name; i++) await p.keyboard.press('Tab'); assert.equal(await p.evaluate(() => document.activeElement.dataset.page), name); };
        // Dismissed on a link: the same link in the header. With the Close button: the link of this page.
        await menu(); await link('networks'); await p.setViewportSize({ width: 961, height: 800 }); await dismiss(['Escape']); assert.deepEqual(await at(p), ['fw-nav', 'Networks', true]); await p.keyboard.press('Tab'); assert.deepEqual(await at(p), ['fw-nav', 'Conversations', true]);
        await menu(); await link('networks'); await p.setViewportSize({ width: 961, height: 800 }); await p.focus('#drawer [data-fw-close]'); await dismiss(['Enter']); assert.deepEqual(await at(p), ['fw-nav', 'Protocols', true]); await p.keyboard.press('Tab'); assert.deepEqual(await at(p), ['fw-nav', 'Alerts', true]);
        // The settings, opened from the menu and from the header, with the other button or none left when they close.
        const settings = async (from, to, [name, next], opener) => {
          await p.setViewportSize({ width: from, height: 800 }); await p.focus('#' + (opener === 'menu' ? 'menu' : 'settings')); await p.keyboard.press('Enter'); if (opener === 'menu') { await p.waitForSelector('#drawer[open]'); await p.focus('#mobile-settings'); await p.keyboard.press('Enter'); }
          await p.waitForSelector('#preferences[open]'); await p.setViewportSize({ width: to, height: 800 }); await dismiss(['Escape']); assert.deepEqual((await at(p)).slice(1), [name, true], from + ' to ' + to); await p.keyboard.press('Tab'); assert.deepEqual((await at(p)).slice(1), [next, true]);
        };
        const MENU = ['Open navigation', '5Tuple']; await settings(960, 961, ['Appearance and keyboard shortcuts', 'Overview'], 'menu'); await settings(390, 1280, ['Appearance and keyboard shortcuts', 'Overview'], 'menu'); await settings(390, 390, MENU, 'menu'); await settings(960, 960, MENU, 'menu'); await settings(1280, 390, MENU, 'header'); await settings(1280, 1280, ['Appearance and keyboard shortcuts', 'Overview'], 'header'); await settings(800, 800, ['Appearance and keyboard shortcuts', 'Resume'], 'header');
        // At the same width the button that opened it wins, and going to a page still ends on its title.
        await menu(); await link('networks'); await dismiss(['Escape']); assert.deepEqual(await at(p), ['menu', 'Open navigation', true]);
        await menu(); await link('collector'); await p.setViewportSize({ width: 961, height: 800 }); await p.keyboard.press('Enter'); await until(async () => /page=collector/.test(p.url()) && await p.evaluate(() => document.activeElement.id) === 'title', 'title');
      }
    },
    'Tab right after Escape stays where it goes, and Back and an ended session still decide for themselves': async open => {
      const MENU = 'Open navigation', SETTINGS = 'Appearance and keyboard shortcuts';
      for (const colors of [{}, { forcedColors: 'active', reducedMotion: 'reduce' }]) {
        const t = await open({ hash: FIXED, viewport: { width: 1280, height: 800 }, ...colors }), p = t.p; await t.says(/27 records/);
        const keys = await t.context.newCDPSession(p), RANGE = await p.innerText('#range');
        // All keys at once, so that Tab comes before the page hears of the close.
        const press = list => Promise.all(list.flatMap(([key, code, modifiers = 0]) => ['rawKeyDown', 'keyUp'].map(type => keys.send('Input.dispatchKeyEvent', { type, key, code: key, windowsVirtualKeyCode: code, modifiers }))));
        const show = async (id, opener, from, to) => {
          await p.setViewportSize({ width: from, height: 800 }); await p.focus('#' + opener); await p.keyboard.press('Enter');
          if (id === 'preferences' && opener === 'menu') { await p.waitForSelector('#drawer[open]'); await p.focus('#mobile-settings'); await p.keyboard.press('Enter'); }
          await p.waitForSelector('#' + id + '[open]'); await p.setViewportSize({ width: to, height: 800 });
        };
        // The width when it opens and when it closes, and where focus goes with Escape alone, with Tab and with Shift+Tab.
        for (const [id, opener, from, to, back, next, previous] of [
          ['drawer', 'menu', 390, 390, MENU, '5Tuple', 'Skip to content'], ['drawer', 'menu', 960, 961, 'Protocols'],
          ['preferences', 'menu', 390, 390, MENU, '5Tuple', 'Skip to content'], ['preferences', 'settings', 800, 800, SETTINGS, 'Resume', 'Data source'],
          ['preferences', 'settings', 1280, 1280, SETTINGS, 'Overview', 'Data source'], ['preferences', 'settings', 1280, 390, MENU],
          ['picker', 'range', 390, 390, RANGE, 'Reset', 'Resume'], ['picker', 'range', 1280, 1280, RANGE, 'Reset', 'Resume']
        ]) for (const [key, want] of [[null, back], [['Tab', 9], next], [['Tab', 9, 8], previous]]) {
          const step = [id, from, to, key ? (key[2] ? 'Shift+Tab' : 'Tab') : 'Escape only'].join(' ');
          await show(id, opener, from, to);
          await p.evaluate(id => {
            window.moves = []; const stop = new AbortController(), name = e => e.ariaLabel || e.textContent.trim();
            document.addEventListener('focusin', e => window.moves.push(name(e.target)), { signal: stop.signal });
            document.addEventListener('keydown', e => { if (e.key === 'Tab') window.moves.length = 0; }, { signal: stop.signal, capture: true });
            window.ended = new Promise((done, no) => {
              document.getElementById(id).addEventListener('close', () => requestAnimationFrame(() => requestAnimationFrame(() => {
                const e = document.activeElement; stop.abort(); done({ at: name(e), shown: e.checkVisibility() && getComputedStyle(e).outlineStyle !== 'none', moves: window.moves });
              })), { once: true });
              setTimeout(() => no(new Error('never closed')), 5000);
            });
            window.ended.catch(() => {});
          }, id);
          await press([['Escape', 27], ...(key ? [key] : [])]);
          const end = await p.evaluate(() => window.ended);
          assert.ok(end.shown, step + ' ends on ' + end.at); assert.deepEqual(end.moves, [end.at], step + ' moves focus once'); if (want) assert.equal(end.at, want, step);
        }
        // Back closes the dialog and goes to the title.
        await p.setViewportSize({ width: 1280, height: 800 }); await t.go('collector'); await p.waitForSelector('#health:not([hidden])'); await show('preferences', 'settings', 1280, 1280);
        await p.goBack(); await t.says(/27 records/); await p.waitForSelector('#preferences:not([open])', { state: 'attached' }); await pause(100); assert.equal(await p.evaluate(() => document.activeElement.id), 'title');
        // The session ends with the settings open: nothing private comes back, and focus is not in the closed dialog.
        if (colors.forcedColors) continue; // once is enough, it takes half an hour of the page's clock
        await show('preferences', 'settings', 1280, 1280); t.s.edit = at => at.startsWith('/api/') ? REFUSED : undefined; await t.pass(1900);
        await until(async () => /This page was cleared/.test(await p.innerText('main')), 'cleared'); assert.doesNotMatch(await p.content(), PRIVATE); assert.equal(await p.evaluate(() => document.activeElement.id), 'settings');
      }
    },
    'phones: the link is in the menu, and nothing overflows from 320 px': async open => {
      for (const width of [390, 320]) { const t = await open({ page: 'collector', viewport: { width, height: 844 } }), p = t.p; await p.waitForSelector('#health:not([hidden])'); await p.click('#menu'); await p.click('#drawer [data-page=protocols]'); await t.says(/27 records/); await t.pick([6, 443]); assert.ok(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth), width + ' overflows'); }
      for (const width of [768, 960, 961, 1024, 1280, 1440]) { const t = await open({ viewport: { width, height: 900 } }); await t.says(/27 records/); assert.ok(await t.p.evaluate(() => document.documentElement.scrollWidth <= innerWidth), width + ' overflows');
        const link = t.p.locator(width > 960 ? '.fw-nav [data-page=protocols]' : '#menu'); assert.ok(await link.isVisible(), 'the way here at ' + width); if (width > 960) assert.equal((await link.innerText()).trim(), 'Protocols'); }
    }
  };
  if (shots) for (const [name, width] of [['desktop', 1280], ['phone', 390]]) { const t = await visit({ hash: FIXED, viewport: { width, height: 900 }, deviceScaleFactor: 2 }); await t.says(/27 records/); await t.pick([6, 443]); await t.settled(); await t.p.evaluate(() => scrollTo(0, 0)); await t.p.screenshot({ path: path.join(__dirname, '../screenshots/shell-' + name + '.png') }); await t.context.close(); }
  let ran = 0, failed = 0;
  await Promise.all(Object.entries(tests).filter(([name]) => !only || name.includes(only)).map(async ([name, run]) => {
    const all = []; ran++;
    try { await run(async o => { const t = await visit(o); all.push(t); return t; }); for (const t of all) assert.deepEqual(t.s.problems, []); console.log('ok - shell: ' + name); }
    catch (e) { failed++; console.log('not ok - shell: ' + name + '\n ' + e.stack.split('\n').slice(0, 16).join('\n') + all.flatMap(t => t.s.problems).join('\n')); }
    for (const t of all) { await t.context.unrouteAll({ behavior: 'ignoreErrors' }); await t.context.close(); }
  }));
  return { ran, failed };
};
