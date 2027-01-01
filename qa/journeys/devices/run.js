'use strict';
// The Devices page against the real services. usage: node qa/journeys/devices/run.js [--update] [--dashboard DIR]
const { chromium } = require('playwright'), assert = require('node:assert/strict'), fs = require('node:fs'), path = require('node:path'), { start, teardown, HOST, EARLY, LATE, ROOT, sleep } = require('./stack.js');
const arg = n => process.argv.includes(n) ? process.argv[process.argv.indexOf(n) + 1] : null, DASHBOARD = path.resolve(arg('--dashboard') ?? path.join(ROOT, 'dashboard')), shots = process.argv.includes('--update') && path.join(__dirname, 'screenshots');
const TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' }, DETAIL = /\/api\/v1\/(rankings|entities|flows)\/query$/, PRIVATE = /192\.0\.2\.|198\.51\.|203\.0\.113|2001:db8/;
const n = x => x.toLocaleString('en-US'), results = { ok: 0, fail: 0, gap: 0 };
// 1: something failed. 2: nothing failed, but known gaps remain. 0: all clean.
const outcome = r => r.fail ? 1 : r.gap ? 2 : 0;
const until = async (test, what, ms = 12000) => { for (const end = Date.now() + ms; Date.now() < end; await sleep(40)) if (await Promise.resolve().then(test).catch(() => false)) return; throw new Error('never happened: ' + what); };
async function check(name, run) {
  try { await run(); results.ok++; console.log('ok   ' + name); } catch (e) { results.fail++; console.log('FAIL ' + name + '\n     ' + String(e.message).split('\n').slice(0, 12).join('\n     ')); }
}
// A known product gap is counted on its own and never as passed. Anything that is neither right nor the known gap fails.
async function expected(name, issue, { right, known }) {
  if (await known()) { results.gap++; console.log(`GAP  ${name} (${issue})`); } else await check(name, async () => assert.ok(await right(), 'neither right nor the known gap'));
}
// Traffic as whole lines, so that no number can pass as a part of a longer one.
const measure = (list, k) => { const m = sum(list, k); return m.value === null ? k + ' not reported' : `${n(m.value)} ${k}${m.reported < list.length ? `, reported by ${n(m.reported)} of ${n(list.length)} records` : ''}`; };
const lines = list => [`${n(list.length)} ${list.length === 1 ? 'record' : 'records'}`, `${measure(list, 'bytes')}. ${measure(list, 'packets')}.`];
const traffic = p => p.locator('section[aria-label="Traffic"]').evaluate(x => [x.querySelector('.fw-total').textContent, x.querySelector(':scope > p').textContent]);
// Nothing leaves the page for another origin: such a request is refused here and never sent.
const guard = (c, origin, files, problems) => c.route('**/*', r => { const u = new URL(r.request().url()); if (u.origin !== origin) { problems.push('request elsewhere'); return r.abort(); } return u.pathname.startsWith('/api/') ? r.continue() : files(r); });
// Goes back until the given history entry, and proves that it got there.
async function backTo(p, entry, steps = 1) {
  const at = () => p.evaluate(() => history.state?.flowFilter ?? null).catch(() => undefined);
  for (let i = 0; i < steps; i++) { const was = await at() + p.url(); await p.goBack(); await until(async () => await at() + p.url() !== was, 'Back leaves the entry', 4000); if (await at() === entry) return; }
  throw new Error('Back did not reach the entry');
}
const entry = p => p.evaluate(() => history.state.flowFilter);

// What the events say, for one address or for all of them.
const inRange = s => s.events.filter(e => e.at >= s.from && e.at < s.to), sum = (list, k) => { const has = list.filter(e => e[k] !== null); return { value: has.length ? has.reduce((a, e) => a + BigInt(e[k]), 0n) : null, reported: has.length }; };
const of = (s, a) => inRange(s).filter(e => e.src === a || e.dst === a), group = (list, key) => { const m = new Map(); for (const e of list) m.set(key(e), (m.get(key(e)) ?? 0) + 1); return m; };
const shown = m => m.value === null ? 'Not reported' : n(m.value);

async function journey({ start: begin = start, launch = () => chromium.launch() } = {}) {
  const s = await begin(), views = [], problems = [];
  let browser = null, broken = null;
  try { browser = await launch(); await steps(s, browser, views, problems); } catch (e) { broken = e; }
  await teardown([['browser', () => browser?.close()], ['services', () => s.stop()]], broken);
}
async function steps(s, browser, views, problems) {
  const files = r => { const f = path.join(DASHBOARD, path.normalize(new URL(r.request().url()).pathname)); return fs.existsSync(f) && fs.statSync(f).isFile() ? r.fulfill({ contentType: TYPES[path.extname(f)], body: fs.readFileSync(f) }) : r.fulfill({ status: 404 }); };
  const HASH = `#page=devices&minutes=37&zone=UTC&end=${s.to / 60000}`, SHELL = s.origin + '/shell/live.html', ACCOUNT = s.origin + '/account/live/index.html', RANGE = { from_utc: new Date(s.from).toISOString().replace('.000', ''), to_utc: new Date(s.to).toISOString().replace('.000', '') };
  async function context(size = {}) {
    const c = await browser.newContext({ ignoreHTTPSErrors: true, locale: 'en-US', reducedMotion: 'reduce', ...size }); c.setDefaultTimeout(7000);
    await guard(c, s.origin, files, problems); // the page and the service share one origin, as behind the proxy
    c.on('page', p => { p.on('pageerror', e => problems.push(e.message)); p.on('console', m => { if (PRIVATE.test(m.text()) || m.type() === 'error' && !/Failed to load resource/.test(m.text())) problems.push('console: ' + m.type()); }); });
    return c;
  }
  const call = (p, method, url, body) => p.evaluate(async a => { const r = await fetch(a.url, { method: a.method, headers: { 'Content-Type': 'application/json' }, body: a.body && JSON.stringify(a.body) }); return { status: r.status, text: await r.text() }; }, { method, url, body });
  async function login(p, name) { await p.locator('#login').waitFor(); await p.fill('#username', name); await p.fill('#password', s.password); await p.click('#submit'); await p.waitForURL(/shell\/live\.html/); }
  async function enter(v, name) { await v.p.goto('about:blank'); await v.p.context().clearCookies(); await v.p.goto(ACCOUNT); await login(v.p, name); }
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
    await pick(v, HOST.busy); const l = of(s, HOST.busy); assert.deepEqual(await traffic(v.p), lines(l));
    const bars = name => v.p.locator(`section[aria-label="${name}"] li`).evaluateAll(t => t.map(x => [x.children[0].textContent, x.children[1].textContent.split(' ')[0]]));
    const peers = [...group(l, e => e.src === HOST.busy ? e.dst : e.src)].sort((a, b) => b[1] - a[1]), P = { 1: 'ICMP (1)', 6: 'TCP (6)', 17: 'UDP (17)' };
    assert.equal(new Set(peers.map(x => x[1])).size, peers.length, 'the seeded order must be clear');
    assert.deepEqual(await bars('Top peers'), peers.slice(0, 8).map(([a, c]) => [a, n(c)])); assert.match(await v.p.innerText('section[aria-label="Top peers"]'), new RegExp(`Share of ${n(l.length)} records\\. ${peers.length - 8} more not listed`));
    assert.deepEqual(Object.fromEntries(await bars('Protocols')), Object.fromEntries([...group(l, e => P[e.protocol])].map(([a, c]) => [a, n(c)])));
    for (const [side, key] of [['source', 'src'], ['destination', 'dst']]) { await v.p.selectOption('#dv-side', side); assert.deepEqual(await traffic(v.p), lines(l.filter(e => e[key] === HOST.busy)), side); }
    await v.p.selectOption('#dv-side', 'both'); exact(v); await clean(v.p, false);
    if (shots) await v.p.screenshot({ path: path.join(shots, `address-${v.width}.png`), fullPage: true });
  });
  await each('every minute of the timeline equals the events: a minute without any is unknown, one without this address is zero', async v => {
    const seen = new Set(inRange(s).map(e => Math.floor(e.at / 60000))), empty = []; for (let t = s.from; t < s.to; t += 60000) if (!seen.has(t / 60000)) empty.push([t, t + 60000]);
    assert.equal(empty.length, 1, 'the seeded events must leave one minute empty');
    const r = JSON.parse((await call(v.p, 'POST', '/api/v1/entities/query', { range: RANGE, entity: { kind: 'address', value: HOST.busy } })).text);
    await v.p.locator('.fc-data summary').click(); await v.p.locator('.fc-data tbody tr').first().waitFor(); const per = group(of(s, HOST.busy), e => Math.floor(e.at / 60000)), rows = [];
    for (let t = s.from; t < s.to; t += 60000) rows.push([new Date(t).toISOString().slice(0, 19).replace('T', ' '), seen.has(t / 60000) ? n(per.get(t / 60000) ?? 0) : 'Unknown']);
    assert.ok(rows.some(x => x[1] === '0'), 'the seeded events must also leave a real zero'); assert.deepEqual(await v.p.locator('.fc-data tbody tr').evaluateAll(t => t.map(r => [r.children[0].textContent, r.children[3].textContent])), rows); await v.p.locator('.fc-data summary').click();
    assert.deepEqual(r.coverage.gaps.map(g => [Date.parse(g.start_utc), Date.parse(g.end_utc), g.reason]), empty.map(x => [...x, 'missing'])); assert.match(await v.p.innerText('.dv-one'), /Part of the range is missing\. Traffic in that time is unknown/);
  });
  await each('bytes that were not reported are not zero, and totals beyond 64 bits are exact', async v => {
    for (const a of [HOST.silent, HOST.large, HOST.six]) { await all(v); await list(v); await pick(v, a); assert.deepEqual(await traffic(v.p), lines(of(s, a))); }
    assert.match(lines(of(s, HOST.silent))[1], /^bytes not reported\./); assert.match(lines(of(s, HOST.large))[1], /reported by 2 of 3 records/); // the seeded cases are what they claim to be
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

  // --- A real answer that arrives after the session ended. Another tab's sign-out must restart the page. After a lost role, Devices may hear the 401 before the shell does:
  // then a 401 and the visible sign-in prompt count as well. The reload is refused, so the old page is still there to receive it. ---
  const late = async (v, name, end, { promptCounts = false } = {}) => {
    if (name !== 'first') await enter(v, `${name}-${v.width}`); // still signed in
    await v.p.goto('about:blank'); const p = await v.c.newPage(), old = v.p; v.p = p; await old.close();
    watch(v, p);
    await p.addInitScript(() => { const ours = window.fetch; window.got = []; window.fetch = (u, o) => !/rankings|entities/.test(u) ? ours(u, o) : ours(u, { ...o, signal: undefined }).then(r => { const json = r.json.bind(r); r.json = async () => { const d = await json(); window.got.push(JSON.stringify(d)); return d; }; return r; }); });
    await p.goto(SHELL + HASH); await list(v); await pick(v, HOST.busy); const address = await entry(p); await p.evaluate(() => { window.before = true; window.got.length = 0; });
    let go; const gate = new Promise(r => { go = r; }), held = []; const ours = u => u.origin === s.origin && DETAIL.test(u.pathname); await p.route(ours, async r => { const a = await r.fetch({ maxRedirects: 0 }); held.push([a.status(), await a.text()]); await gate; await r.fulfill({ response: a }); });
    let reloads = 0; await p.route(u => u.pathname === '/shell/live.html', r => { reloads++; return r.fulfill({ status: 204 }); });
    await all(v); await until(() => held.length === 1, 'a held answer'); assert.equal(held[0][0], 200); assert.match(held[0][1], PRIVATE);
    const mark = since(v), prompted = async () => promptCounts && mark().some(c => c.status === 401) && await p.locator('#devices .dv-lead').filter({ hasText: 'Sign in to see devices' }).isVisible();
    await end(v); await until(async () => reloads > 0 || await prompted(), 'the page notices'); await part(v, 'no address before the answer arrives', () => clean(p));
    // Every change of the page is watched from here. The shell may clear a wrongly drawn answer within milliseconds, and that would still be too late.
    await p.evaluate(re => { const has = new RegExp(re); window.drawn = false; new MutationObserver(() => { window.drawn ||= has.test(document.documentElement.outerHTML); }).observe(document, { subtree: true, childList: true, characterData: true, attributes: true }); }, PRIVATE.source);
    go(); await until(() => p.evaluate(() => window.got.length === 1), 'the late answer'); await sleep(300); assert.match(await p.evaluate(() => window.got[0]), PRIVATE, 'the answer did arrive');
    assert.ok(await p.evaluate(() => window.before), 'still the old page'); await part(v, 'no address when it arrives, not even for a moment', async () => assert.equal(await p.evaluate(() => window.drawn), false)); await part(v, 'no address after it arrived', () => clean(p));
    await backTo(p, address); await sleep(300); await part(v, 'Back to the entry of the address on the old page: no address', () => clean(p));
    const q = await v.c.newPage(); await p.close(); v.p = q; watch(v, q);
    await open(v); await part(v, 'message “Sign in”', () => asked(v)); await part(v, 'no address when opened again', () => clean(q));
  };
  const role = (v, who, role) => call(desk, 'PATCH', '/api/accounts/' + v[who], { role }).then(r => assert.equal(r.status, 200));
  await each('a late answer after signing out in another tab shows nothing', v => late(v, 'first', async () => { const q = await v.c.newPage(); await q.goto(ACCOUNT); await q.locator('#leave').click(); await q.locator('#login').waitFor(); await q.close(); }));
  await each('a late answer after losing the administrator role shows nothing', v => late(v, 'second', async () => {
    // The status answers first, so Devices has to clear itself. Otherwise the shell's restart could hide that it does not.
    const mark = since(v); await v.p.route(u => u.origin === s.origin && u.pathname === '/api/session', async r => { await until(() => mark().some(c => c.path.endsWith('/status') && c.status === 401), 'a status 401').catch(() => {}); await r.continue().catch(() => {}); });
    await role(v, 'second', 'viewer'); await v.p.evaluate(() => { document.dispatchEvent(new Event('visibilitychange')); }); }, { promptCounts: true }));

  // --- 401 and 403 ---
  await each('401: a role that was taken away ends the session on the next click, and Back brings nothing', async v => {
    await enter(v, 'third-' + v.width); await open(v); await list(v); await pick(v, HOST.busy); const address = await entry(v.p); await role(v, 'third', 'viewer'); const mark = since(v);
    await all(v); await part(v, 'message “Sign in to see devices”', () => lead(v, 'Sign in to see devices'));
    await part(v, 'status 401, and no detail answer', () => { assert.ok(mark().some(c => c.status === 401)); assert.ok(!mark().some(c => c.detail && c.status === 200)); });
    await part(v, 'no address, range kept', async () => { await clean(v.p); assert.equal(new URL(v.p.url()).hash, HASH); });
    const back = since(v); await backTo(v.p, address); await until(() => back().some(c => c.status === 401), 'an answer after Back'); await settled(v.p); // the entry of the open address
    await part(v, 'Back to the entry of the address: status 401, and no detail answer', () => { assert.ok(back().length); assert.ok(back().every(c => c.status === 401)); });
    await part(v, 'Back to the entry of the address: message “Sign in to see devices”', () => lead(v, 'Sign in to see devices')); await part(v, 'Back to the entry of the address: no address', async () => { assert.equal(await entry(v.p), address); await clean(v.p); });
  });
  await each('403: a viewer is told so, the page sends no detail request, and the service refuses one', async v => {
    await enter(v, 'third-' + v.width); const mark = since(v); await open(v); await part(v, 'message “You don’t have access to devices”', () => lead(v, 'You don’t have access to devices')); await settled(v.p); await part(v, 'no detail request from the page, and no address', async () => { assert.ok(!mark().some(c => c.detail)); await clean(v.p); });
    await part(v, 'status 403 for a direct request, the same for a seen and an unseen address', async () => { for (const [url, body] of [['rankings', { range: RANGE, dimension: 'address' }], ['entities', { range: RANGE, entity: { kind: 'address', value: HOST.busy } }], ['entities', { range: RANGE, entity: { kind: 'address', value: EARLY } }]]) { const r = await call(v.p, 'POST', `/api/v1/${url}/query`, body); assert.deepEqual(r, { status: 403, text: '{"error":"forbidden"}\n' }); } });
  });

  // --- Detail is withdrawn while an address is open ---
  // The owner's session again: the service allows one client ten sign-ins in a row, and this run already needs nine.
  for (const v of views) { await v.p.goto('about:blank'); await v.c.clearCookies(); await v.c.addCookies(await owner.cookies()); await open(v); await list(v); await pick(v, HOST.busy); v.address = await entry(v.p); }
  await s.withdraw(); assert.equal(await s.stored(), s.events.length, 'the events are still stored, so only the policy hides them');
  await check('a wrong leading digit is not accepted as the same traffic', async () => { const real = await traffic(views[0].p); assert.deepEqual(real, lines(of(s, HOST.busy))); for (const i of [0, 1]) assert.notDeepEqual(real.map((x, k) => k === i ? '1' + x : x), lines(of(s, HOST.busy))); });
  await each('withdrawn in the stored policy, session still valid, nothing clicked', async v => {
    await v.p.evaluate(() => { document.dispatchEvent(new Event('visibilitychange')); }); await sleep(1000); // as when returning to the tab
    const r = await call(v.p, 'GET', '/api/v1/status'), text = () => v.p.innerText('#devices'); assert.equal(r.status, 200); const { rankings, entities } = JSON.parse(r.text).capabilities, detail = [rankings, entities];
    await expected(`${v.width} px:   the service no longer says that detail is available`, '#173', { right: () => detail.every(x => ['disabled', 'unavailable'].includes(x)), known: () => detail.every(x => x === 'available') });
    await expected(`${v.width} px:   the open address and its peers leave the paused page`, '#173', { right: async () => !PRIVATE.test(await text()), known: async () => (await text()).includes(HOST.busy) });
  });
  await each('withdrawn in the stored policy: the next answer has no address, and is not called no traffic', async v => {
    const mark = since(v); await all(v); await until(() => mark().some(c => c.detail), 'an answer'); await settled(v.p); const text = await v.p.innerText('#devices');
    await part(v, 'status 200', () => statuses(mark(), [200])); await part(v, 'message “Nothing is known about this range”', () => { assert.match(text, /Nothing is known about this range\. That is not the same as no traffic/); assert.doesNotMatch(text, /No matching traffic/); });
    await part(v, 'no address, range kept', async () => { await clean(v.p); exact(v); }); if (shots) await v.p.screenshot({ path: path.join(shots, `withdrawn-${v.width}.png`), fullPage: true });
  });
  await each('history after the withdrawal: Back and Forward ask again', async v => {
    const back = since(v); await backTo(v.p, v.address); await until(() => back().filter(c => c.detail).length === 3, 'the answers'); await settled(v.p); const text = await v.p.innerText('.dv-one');
    await part(v, 'Back: status 200', () => statuses(back(), [200])); await part(v, 'Back: no address but the one the person had opened', () => { assert.doesNotMatch(text.replaceAll(HOST.busy, ''), PRIVATE); assert.match(text, /Unknown for this range/); });
    await part(v, 'Back: unknown traffic is not shown as a measured zero, in no card', async () => { assert.equal((await traffic(v.p))[0], 'Unknown'); assert.doesNotMatch(text, /\b0 records|Not seen/); });
    if (shots) await v.p.screenshot({ path: path.join(shots, `withdrawn-back-${v.width}.png`), fullPage: true });
    const on = since(v); await v.p.goForward(); await until(() => on().some(c => c.detail), 'an answer'); await settled(v.p); await part(v, 'Forward: no address', () => clean(v.p));
  });
  await s.serve(false);
  await each('served without detail: the open page signs out, and then says that details are switched off', async v => {
    await v.p.reload(); await asked(v); await part(v, 'message “Sign in”, no address', () => clean(v.p));
    // Signs in through the page's own link, so that the entry of the address stays in the history.
    await v.p.locator('#main a', { hasText: 'Sign in' }).filter({ visible: true }).first().click(); await login(v.p, 'owner');
    const mark = since(v); await backTo(v.p, v.address, 6); await until(() => mark().some(c => c.path.endsWith('/status') && c.status === 200), 'an answer after Back');
    await part(v, 'Back to the entry of the address, signed in: message “Device details are switched off”', () => lead(v, 'Device details are switched off')); await settled(v.p);
    await part(v, 'Back to the entry of the address: no detail request, no address', async () => { assert.equal(await entry(v.p), v.address); assert.ok(!mark().some(c => c.detail)); await clean(v.p); });
    await part(v, 'status 403 for a direct request', async () => assert.equal((await call(v.p, 'POST', '/api/v1/rankings/query', { range: RANGE, dimension: 'address' })).status, 403));
  });
  await check('no address in the service log, and no page error or foreign request', () => { assert.doesNotMatch(s.log(), PRIVATE); assert.deepEqual(problems, []); });
}
module.exports = { results, outcome, check, expected, journey, guard, backTo, traffic, lines };
if (require.main === module) journey().catch(e => { results.fail++; console.error('stopped: ' + String(e.message).split('\n')[0]); })
  .then(() => { console.log(`${results.ok} passed, ${results.fail} failed, ${results.gap} known gaps`); process.exitCode = outcome(results); });
