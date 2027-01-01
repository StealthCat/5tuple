'use strict';
// The Devices page against the real services. usage: node qa/journeys/devices/run.js [--update] [--dashboard DIR]
const { chromium } = require('playwright'), assert = require('node:assert/strict'), fs = require('node:fs'), path = require('node:path'), { start, HOST, EARLY, LATE, ROOT, sleep } = require('./stack.js');
const arg = n => process.argv.includes(n) ? process.argv[process.argv.indexOf(n) + 1] : null, DASHBOARD = path.resolve(arg('--dashboard') ?? path.join(ROOT, 'dashboard')), shots = process.argv.includes('--update') && path.join(__dirname, 'screenshots');
const TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' }, DETAIL = /\/api\/v1\/(rankings|entities|flows)\/query$/, PRIVATE = /192\.0\.2\.|198\.51\.|203\.0\.113|2001:db8/;
const n = x => x.toLocaleString('en-US'), results = { ok: 0, fail: 0 };
const until = async (test, what, ms = 12000) => { for (const end = Date.now() + ms; Date.now() < end; await sleep(40)) if (await Promise.resolve().then(test).catch(() => false)) return; throw new Error('never happened: ' + what); };
async function check(name, run) {
  try { await run(); results.ok++; console.log('ok   ' + name); } catch (e) { results.fail++; console.log('FAIL ' + name + '\n     ' + String(e.message).split('\n').slice(0, 12).join('\n     ')); }
}

// What the events say, for one address or for all of them.
const inRange = s => s.events.filter(e => e.at >= s.from && e.at < s.to), sum = (list, k) => { const has = list.filter(e => e[k] !== null); return { value: has.length ? has.reduce((a, e) => a + BigInt(e[k]), 0n) : null, reported: has.length }; };
const of = (s, a) => inRange(s).filter(e => e.src === a || e.dst === a), group = (list, key) => { const m = new Map(); for (const e of list) m.set(key(e), (m.get(key(e)) ?? 0) + 1); return m; };
const shown = m => m.value === null ? 'Not reported' : n(m.value);

(async () => {
  const s = await start(), browser = await chromium.launch(), views = [], problems = [];
  const files = r => { const f = path.join(DASHBOARD, path.normalize(new URL(r.request().url()).pathname)); return fs.existsSync(f) && fs.statSync(f).isFile() ? r.fulfill({ contentType: TYPES[path.extname(f)], body: fs.readFileSync(f) }) : r.fulfill({ status: 404 }); };
  const HASH = `#page=devices&minutes=37&zone=UTC&end=${s.to / 60000}`, SHELL = s.origin + '/shell/live.html', ACCOUNT = s.origin + '/account/live/index.html', RANGE = { from_utc: new Date(s.from).toISOString().replace('.000', ''), to_utc: new Date(s.to).toISOString().replace('.000', '') };
  async function context(size = {}) {
    const c = await browser.newContext({ ignoreHTTPSErrors: true, locale: 'en-US', reducedMotion: 'reduce', ...size }); c.setDefaultTimeout(7000);
    await c.route(u => !u.pathname.startsWith('/api/'), files); // the page and the service share one origin, as behind the proxy
    c.on('page', p => { p.on('pageerror', e => problems.push(e.message)); p.on('console', m => { if (PRIVATE.test(m.text()) || m.type() === 'error' && !/Failed to load resource/.test(m.text())) problems.push('console: ' + m.type()); }); p.on('request', r => { if (!r.url().startsWith(s.origin + '/')) problems.push('request elsewhere'); }); });
    return c;
  }
  const call = (p, method, url, body) => p.evaluate(async a => { const r = await fetch(a.url, { method: a.method, headers: { 'Content-Type': 'application/json' }, body: a.body && JSON.stringify(a.body) }); return { status: r.status, text: await r.text() }; }, { method, url, body });
  async function enter(v, name) { await v.p.goto('about:blank'); await v.p.context().clearCookies(); await v.p.goto(ACCOUNT); await v.p.locator('#login').waitFor(); await v.p.fill('#username', name); await v.p.fill('#password', s.password); await v.p.click('#submit'); await v.p.waitForURL(/shell\/live\.html/); }
  const open = async v => { await v.p.goto('about:blank'); await v.p.goto(SHELL + HASH); };
  const settled = p => p.waitForFunction(() => document.querySelector('#devices > .fw-stack')?.getAttribute('aria-busy') === 'false' && !document.querySelector('#devices .fw-loading'));
  const lead = (v, text) => v.p.locator('#devices .dv-lead').filter({ hasText: text }).waitFor(),
    asked = v => v.p.locator('#main a', { hasText: 'Sign in' }).filter({ visible: true }).first().waitFor(), // a page that starts signed out does not know the time yet, and shows the general prompt
    all = v => v.p.getByRole('button', { name: 'All addresses' }).click();
  const list = async v => { await v.p.locator('.dv-name').first().waitFor(); await settled(v.p); };
  const pick = async (v, a) => { const first = v.p.getByRole('button', { name: 'Previous' }); while (await first.count() && await first.isEnabled()) await first.click(); for (;;) { const b = v.p.locator(`[data-address="${a}"]`); if (await b.count()) { await b.click(); break; } await v.p.getByRole('button', { name: 'Next' }).click(); } await v.p.locator('.dv-title').waitFor(); await settled(v.p); };
  // Nothing private in the document, the address, the title, the history entry or the browser's storage.
  const clean = async (p, page = true) => assert.doesNotMatch(await p.evaluate(x => (x ? document.documentElement.outerHTML + [...document.querySelectorAll('input')].map(i => i.value) : '') + JSON.stringify([location.href, document.title, history.state, { ...localStorage }, { ...sessionStorage }]), page), PRIVATE);
  const exact = v => { assert.equal(new URL(v.p.url()).hash, HASH); const d = v.calls.filter(c => c.detail); assert.ok(d.length); for (const c of d) assert.deepEqual(c.body.range, RANGE); };
  // Both widths at once. Each has its own accounts, and a failed step ends the journey of its width, because the next ones build on it.
  const each = (name, run) => Promise.all(views.map(async v => { if (v.lost) { results.fail++; return console.log(`FAIL ${v.width} px: ${name}: not run`); } await check(`${v.width} px: ${name}`, () => run(v).catch(e => { v.lost = true; throw e; })); }));
  const watch = (v, p) => p.on('response', r => { const u = new URL(r.url()).pathname; if (u.startsWith('/api/')) v.calls.push({ path: u, status: r.status(), detail: DETAIL.test(u), body: DETAIL.test(u) ? r.request().postDataJSON() : null }); });
  // Status, message and private content are asserted and reported separately. One of them failing does not hide the others.
  const part = (v, name, run) => check(`${v.width} px:   ${name}`, run);
  const statuses = (calls, want) => assert.deepEqual([...new Set(calls.filter(c => c.detail).map(c => c.status))], want);
  const since = v => { const from = v.calls.length; return () => v.calls.slice(from); };

  try {
    const owner = await context(), desk = await owner.newPage(); await enter({ p: desk }, 'owner');
    const account = async (name, role) => { const r = await call(desk, 'POST', '/api/accounts', { name, role, password: s.password }); assert.equal(r.status, 201); return JSON.parse(r.text).id; };
    for (const size of [{ viewport: { width: 1280, height: 900 } }, { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true }]) {
      const c = await context({ ...size, deviceScaleFactor: shots ? 2 : 1 }), p = await c.newPage(), v = { width: size.viewport.width, c, p, calls: [] };
      watch(v, p);
      views.push(v);
      for (const who of ['first', 'second', 'third']) v[who] = await account(`${who}-${v.width}`, 'admin');
    }

    // --- Exact range and contributors ---
    await each('signed out, the page asks to sign in and sends no detail request', async v => { await open(v); await asked(v); assert.ok(!v.calls.some(c => c.detail)); });
    await each('every address has the seeded records, bytes, packets and peers', async v => {
      await enter(v, 'first-' + v.width); await open(v); await list(v);
      const want = new Map(), got = new Map();
      for (const a of new Set(inRange(s).flatMap(e => [e.src, e.dst]))) { const l = of(s, a); want.set(a, [n(l.length), shown(sum(l, 'bytes')), shown(sum(l, 'packets')), n(new Set(l.map(e => e.src === a ? e.dst : e.src)).size)]); }
      for (;;) {
        for (const [a, ...x] of await v.p.locator('.dv-table tbody tr').evaluateAll(t => t.map(r => [r.querySelector('.dv-name').dataset.address, ...['Records', 'Bytes', 'Packets', 'Peers'].map(l => r.querySelector(`[data-label="${l}"]`).textContent)]))) got.set(a, x);
        const next = v.p.getByRole('button', { name: 'Next' }); if (!await next.count() || await next.isDisabled()) break; await next.click();
      }
      assert.deepEqual(Object.fromEntries([...got].sort()), Object.fromEntries([...want].sort()));
      for (const a of [EARLY, LATE]) assert.ok(!got.has(a), 'an event outside the range is listed');
      exact(v); await clean(v.p, false);
    });
    if (shots) { fs.mkdirSync(shots, { recursive: true }); for (const v of views) { await open(v); await list(v); await v.p.screenshot({ path: path.join(shots, `list-${v.width}.png`), fullPage: true }); } }
    await each('one address shows its totals, its contributors and its protocols', async v => {
      await pick(v, HOST.busy); const l = of(s, HOST.busy), text = await v.p.innerText('.dv-one');
      for (const x of [`${n(l.length)} records`, `${n(sum(l, 'bytes').value)} bytes`, `${n(sum(l, 'packets').value)} packets`]) assert.ok(text.includes(x), x + ' is missing');
      const bars = name => v.p.locator(`section[aria-label="${name}"] li`).evaluateAll(t => t.map(x => [x.children[0].textContent, x.children[1].textContent.split(' ')[0]]));
      const peers = [...group(l, e => e.src === HOST.busy ? e.dst : e.src)].sort((a, b) => b[1] - a[1]), P = { 1: 'ICMP (1)', 6: 'TCP (6)', 17: 'UDP (17)' };
      assert.equal(new Set(peers.map(x => x[1])).size, peers.length, 'the seeded order must be clear');
      assert.deepEqual(await bars('Top peers'), peers.slice(0, 8).map(([a, c]) => [a, n(c)])); assert.match(await v.p.innerText('section[aria-label="Top peers"]'), new RegExp(`Share of ${n(l.length)} records\\. ${peers.length - 8} more not listed`));
      assert.deepEqual(Object.fromEntries(await bars('Protocols')), Object.fromEntries([...group(l, e => P[e.protocol])].map(([a, c]) => [a, n(c)])));
      for (const [side, key] of [['source', 'src'], ['destination', 'dst']]) { await v.p.selectOption('#dv-side', side); const d = l.filter(e => e[key] === HOST.busy), t = await v.p.innerText('section[aria-label="Traffic"]'); for (const x of [`${n(d.length)} records`, `${n(sum(d, 'bytes').value)} bytes`]) assert.ok(t.includes(x), `${side}: ${x}`); }
      await v.p.selectOption('#dv-side', 'both'); exact(v); await clean(v.p, false);
      if (shots) await v.p.screenshot({ path: path.join(shots, `address-${v.width}.png`), fullPage: true });
    });
    await each('a minute without any event is unknown, not zero', async v => {
      const seen = new Set(inRange(s).map(e => Math.floor(e.at / 60000))), empty = []; for (let t = s.from; t < s.to; t += 60000) if (!seen.has(t / 60000)) empty.push([t, t + 60000]);
      assert.equal(empty.length, 1, 'the seeded events must leave one minute empty');
      const r = JSON.parse((await call(v.p, 'POST', '/api/v1/entities/query', { range: RANGE, entity: { kind: 'address', value: HOST.busy } })).text);
      assert.deepEqual(r.coverage.gaps.map(g => [Date.parse(g.start_utc), Date.parse(g.end_utc), g.reason]), empty.map(x => [...x, 'missing'])); assert.match(await v.p.innerText('.dv-one'), /Part of the range is missing\. Traffic in that time is unknown/);
    });
    await each('bytes that were not reported are not zero, and totals beyond 64 bits are exact', async v => {
      await all(v); await list(v); await pick(v, HOST.silent); assert.match(await v.p.innerText('.dv-one'), /bytes not reported/);
      await all(v); await list(v); await pick(v, HOST.large); const b = sum(of(s, HOST.large), 'bytes'); assert.ok((await v.p.innerText('.dv-one')).includes(`${n(b.value)} bytes, reported by 2 of 3 records`));
      await all(v); await list(v); await pick(v, HOST.six); assert.match(await v.p.innerText('.dv-one'), /^7 records/m);
    });
    await each('matching flows keep the address and the range, and Back and Forward work', async v => {
      await all(v); await list(v); await pick(v, HOST.busy); const k = of(s, HOST.busy).length;
      const flows = async () => { await v.p.locator('.flow-message').filter({ hasText: 'observed records' }).waitFor(); assert.ok((await v.p.innerText('.flow-message')).startsWith(n(k) + ' observed records')); };
      const mark = since(v); await v.p.getByRole('button', { name: 'View matching flows' }).click(); await flows(); assert.ok(await v.p.locator('#devices').isHidden());
      assert.ok(mark().some(c => c.path.includes('flows'))); for (const c of mark().filter(c => c.detail)) { assert.deepEqual(c.body.range, RANGE); assert.deepEqual(c.body.filter.address, [HOST.busy]); }
      await v.p.goBack(); await v.p.locator('.dv-title').waitFor(); await settled(v.p); assert.equal(await v.p.innerText('.dv-title'), HOST.busy); await v.p.goForward(); await flows(); await v.p.goBack(); await v.p.locator('.dv-title').waitFor(); await settled(v.p); exact(v); await clean(v.p, false);
    });

    // --- The database hangs, then is away, then is back ---
    const fails = async (v, status, text) => {
      const mark = since(v); await (await v.p.locator('.dv-back').isVisible() ? all(v) : v.p.getByRole('button', { name: 'Try again' }).click()); await until(() => mark().some(c => c.detail), 'a detail answer'); await settled(v.p);
      await part(v, `status ${status}`, () => statuses(mark(), [status])); await part(v, `message “${text}”`, () => lead(v, text));
      await part(v, 'no address, and not called no traffic', async () => { await clean(v.p); assert.doesNotMatch(await v.p.innerText('#devices'), /No matching traffic|Nothing is known/); }); await part(v, 'range kept', () => exact(v));
    };
    s.database.pause(); await each('504: a database that hangs is a slow service, not an empty list', v => fails(v, 504, 'The service took too long')); s.database.unpause();
    s.database.stop(); await each('503: a database that is away gives no numbers and keeps the range', async v => { await fails(v, 503, 'Devices are not available right now'); if (shots) await v.p.screenshot({ path: path.join(shots, `unavailable-${v.width}.png`), fullPage: true }); });
    await each('503 again on Try again', v => fails(v, 503, 'Devices are not available right now'));
    await s.database.start(); await each('Try again brings the same numbers back', async v => { await v.p.getByRole('button', { name: 'Try again' }).click(); await list(v); assert.equal(await v.p.locator(`tr:has([data-address="${HOST.busy}"]) [data-label="Records"]`).innerText(), n(of(s, HOST.busy).length)); exact(v); });

    // --- A real answer that arrives after the session ended. The reload is refused, so the old page is still there to receive it. ---
    const late = async (v, name, end) => {
      if (name !== 'first') await enter(v, `${name}-${v.width}`); // still signed in
      await v.p.goto('about:blank'); const p = await v.c.newPage(), old = v.p; v.p = p; await old.close();
      watch(v, p);
      await p.addInitScript(() => { const ours = window.fetch; window.got = []; window.fetch = (u, o) => !/rankings|entities/.test(u) ? ours(u, o) : ours(u, { ...o, signal: undefined }).then(r => { const json = r.json.bind(r); r.json = async () => { const d = await json(); window.got.push(JSON.stringify(d)); return d; }; return r; }); });
      await p.goto(SHELL + HASH); await list(v); await pick(v, HOST.busy); await p.evaluate(() => { window.before = true; window.got.length = 0; });
      let go; const gate = new Promise(r => { go = r; }), held = []; await p.route(DETAIL, async r => { const a = await r.fetch(); held.push([a.status(), await a.text()]); await gate; await r.fulfill({ response: a }); });
      let reloads = 0; await p.route(u => u.pathname === '/shell/live.html', r => { reloads++; return r.fulfill({ status: 204 }); });
      await all(v); await until(() => held.length === 1, 'a held answer'); assert.equal(held[0][0], 200); assert.match(held[0][1], PRIVATE);
      await end(v); await until(() => reloads > 0, 'the page notices'); await part(v, 'no address before the answer arrives', () => clean(p));
      go(); await until(() => p.evaluate(() => window.got.length === 1), 'the late answer'); await sleep(300); assert.match(await p.evaluate(() => window.got[0]), PRIVATE, 'the answer did arrive');
      assert.ok(await p.evaluate(() => window.before), 'still the old page'); await part(v, 'no address after it arrived', () => clean(p));
      const q = await v.c.newPage(); await p.close(); v.p = q; watch(v, q);
      await open(v); await part(v, 'message “Sign in”', () => asked(v)); await part(v, 'no address when opened again', () => clean(q));
    };
    const role = (v, who, role) => call(desk, 'PATCH', '/api/accounts/' + v[who], { role }).then(r => assert.equal(r.status, 200));
    await each('a late answer after signing out in another tab shows nothing', v => late(v, 'first', async () => { const q = await v.c.newPage(); await q.goto(ACCOUNT); await q.locator('#leave').click(); await q.locator('#login').waitFor(); await q.close(); }));
    await each('a late answer after losing the administrator role shows nothing', v => late(v, 'second', async () => { await role(v, 'second', 'viewer'); await v.p.evaluate(() => { document.dispatchEvent(new Event('visibilitychange')); }); }));

    // --- 401 and 403 ---
    await each('401: a role that was taken away ends the session on the next click, and Back brings nothing', async v => {
      await enter(v, 'third-' + v.width); await open(v); await list(v); await pick(v, HOST.busy); await role(v, 'third', 'viewer'); const mark = since(v);
      await all(v); await part(v, 'message “Sign in to see devices”', () => lead(v, 'Sign in to see devices'));
      await part(v, 'status 401, and no detail answer', () => { assert.ok(mark().some(c => c.status === 401)); assert.ok(!mark().some(c => c.detail && c.status === 200)); });
      await part(v, 'no address, range kept', async () => { await clean(v.p); assert.equal(new URL(v.p.url()).hash, HASH); });
      await v.p.goBack(); await sleep(500); await part(v, 'no address after Back', () => clean(v.p));
    });
    await each('403: a viewer is told so, the page sends no detail request, and the service refuses one', async v => {
      await enter(v, 'third-' + v.width); const mark = since(v); await open(v); await part(v, 'message “You don’t have access to devices”', () => lead(v, 'You don’t have access to devices')); await settled(v.p); await part(v, 'no detail request from the page, and no address', async () => { assert.ok(!mark().some(c => c.detail)); await clean(v.p); });
      await part(v, 'status 403 for a direct request, the same for a seen and an unseen address', async () => { for (const [url, body] of [['rankings', { range: RANGE, dimension: 'address' }], ['entities', { range: RANGE, entity: { kind: 'address', value: HOST.busy } }], ['entities', { range: RANGE, entity: { kind: 'address', value: EARLY } }]]) { const r = await call(v.p, 'POST', `/api/v1/${url}/query`, body); assert.deepEqual(r, { status: 403, text: '{"error":"forbidden"}\n' }); } });
    });

    // --- Detail is withdrawn while an address is open ---
    // The owner's session again: the service allows one client ten sign-ins in a row, and this run already needs nine.
    for (const v of views) { await v.p.goto('about:blank'); await v.c.clearCookies(); await v.c.addCookies(await owner.cookies()); await open(v); await list(v); await pick(v, HOST.busy); }
    await s.withdraw(); assert.equal(await s.stored(), s.events.length, 'the events are still stored, so only the policy hides them');
    for (const v of views) console.log(`     ${v.width} px: a fixed range asks for nothing by itself, and ${PRIVATE.test(await v.p.innerText('#devices')) ? 'keeps' : 'does not keep'} the open address until the next click`);
    await each('withdrawn in the stored policy: the next answer has no address, and is not called no traffic', async v => {
      const mark = since(v); await all(v); await until(() => mark().some(c => c.detail), 'an answer'); await settled(v.p); const text = await v.p.innerText('#devices');
      await part(v, 'status 200', () => statuses(mark(), [200])); await part(v, 'message “Nothing is known about this range”', () => { assert.match(text, /Nothing is known about this range\. That is not the same as no traffic/); assert.doesNotMatch(text, /No matching traffic/); });
      await part(v, 'no address, range kept', async () => { await clean(v.p); exact(v); }); if (shots) await v.p.screenshot({ path: path.join(shots, `withdrawn-${v.width}.png`), fullPage: true });
    });
    await each('history after the withdrawal: Back and Forward ask again', async v => {
      const back = since(v); await v.p.goBack(); await until(() => back().filter(c => c.detail).length === 3, 'the answers'); await settled(v.p); const text = await v.p.innerText('.dv-one');
      await part(v, 'Back: only the address the person had opened, no peer and no count', () => { assert.doesNotMatch(text.replaceAll(HOST.busy, ''), PRIVATE); assert.match(text, /Unknown for this range/); assert.doesNotMatch(text, /[1-9][\d,]* (records|bytes|packets)\b/); });
      if (shots) await v.p.screenshot({ path: path.join(shots, `withdrawn-back-${v.width}.png`), fullPage: true });
      if (/^0 records$/m.test(text)) console.log(`     ${v.width} px: note: the address page says “0 records” although nothing is known`);
      const on = since(v); await v.p.goForward(); await until(() => on().some(c => c.detail), 'an answer'); await settled(v.p); await part(v, 'Forward: no address', () => clean(v.p));
    });
    await s.serve(false);
    await each('served without detail: the open page signs out, and then says that details are switched off', async v => {
      await v.p.reload(); await part(v, 'message “Sign in”, no address', async () => { await asked(v); await clean(v.p); }); await enter(v, 'owner'); const mark = since(v); await open(v);
      await part(v, 'message “Device details are switched off”', () => lead(v, 'Device details are switched off')); await part(v, 'no detail request, no address', async () => { assert.ok(!mark().some(c => c.detail)); await clean(v.p); });
      for (let i = 0; i < 3; i++) { await v.p.goBack(); await sleep(400); if (v.p.url().startsWith(s.origin)) await part(v, `no address after Back ${i + 1}`, () => clean(v.p)); } await open(v);
      await part(v, 'status 403 for a direct request', async () => assert.equal((await call(v.p, 'POST', '/api/v1/rankings/query', { range: RANGE, dimension: 'address' })).status, 403));
    });
    await check('no address in the service log, and no page error or foreign request', () => { assert.doesNotMatch(s.log(), PRIVATE); assert.deepEqual(problems, []); });
  } finally { await browser.close(); await s.stop(); }
  console.log(`${results.ok} passed, ${results.fail} failed`); process.exitCode = results.fail ? 1 : 0;
})().catch(e => { console.error('stopped: ' + String(e.message).split('\n')[0]); process.exitCode = 1; });
