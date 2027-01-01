'use strict';
/* The live pages against the real sign-in and read services over local TLS, with temporary made-up accounts and synthetic summaries.
   Needs Go, OpenSSL and Playwright. Uses loopback and a temporary folder only, both gone afterwards. No flow store: detail reads stop at 403 or 503. */
const assert = require('node:assert/strict'), fs = require('node:fs'), https = require('node:https'), net = require('node:net'), os = require('node:os'), path = require('node:path');
const { execFileSync, spawn } = require('node:child_process'), { chromium } = require('playwright');
const root = path.join(__dirname, '../../..'), repo = path.join(root, '..'), tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'flowwatch-signin-')), at = f => path.join(tmp, f);
const SOURCE = '0'.repeat(31) + '1', ADMIN = ['synthetic-admin', 'synthetic admin password'], VIEWER = ['synthetic-viewer', 'synthetic viewer password'];
const TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' };
const until = async (check, what) => { for (let i = 0; i < 300; i++) { if (await check()) return; await new Promise(r => setTimeout(r, 50)); } throw new Error('Timed out: ' + what); };
const free = () => new Promise(done => { const s = net.createServer().listen(0, '127.0.0.1', () => { const { port } = s.address(); s.close(() => done(port)); }); });
// The API takes no query, so nothing private can end up in an address. Looks at the raw request target, because a parsed path has lost its query.
const hasQuery = target => target.includes('?');
// Whole origins, because https://127.0.0.1:1234 is also the start of https://127.0.0.1:12345.
const watch = (page, origin, problems) => page.on('request', q => new URL(q.url()).origin === origin || problems.push('request elsewhere'));
let api, front, browser, queried = false; // only whether, never what
const stop = () => new Promise(done => { if (!api || api.exitCode !== null || api.signalCode) return done(); api.once('exit', done); api.kill(); });

(async () => {
  const go = (dir, out, pkg) => execFileSync('go', ['build', '-o', at(out), pkg], { cwd: path.join(repo, dir), stdio: 'inherit' });
  go('api', 'api', './cmd/flowwatch-api'); go('api', 'accounts', './auth/cmd/flowwatch-accounts'); go('services/summary', 'history', './cmd/flowwatch-history');
  execFileSync('openssl', ['req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1', '-subj', '/CN=127.0.0.1', '-addext', 'subjectAltName=IP:127.0.0.1', '-keyout', at('key'), '-out', at('crt')], { stdio: 'ignore' });
  execFileSync(at('accounts'), ['bootstrap', '-file', at('accounts.json'), '-name', ADMIN[0]], { input: ADMIN[1] + '\n', stdio: ['pipe', 'ignore', 'inherit'] });
  const now = Math.floor(Date.now() / 60000) * 60000, lines = [];
  for (let i = 90; i >= 0; i--) lines.push(JSON.stringify({ schema: 1, end_utc: new Date(now - i * 60000).toISOString(), seconds: 60, datagrams: 60, rejected: 0, invalid: 0, missing_template: 0, templates: 1, options: 0, records: 600 + i, ipv4: 500, ipv6: 100, vlan: 0, interfaces: 600, sampling: 0, octets: 600 }));
  execFileSync(at('history'), ['ingest', '-db', at('history.db'), '-source', SOURCE, '-retain', '24h'], { input: lines.join('\n') + '\n', stdio: ['pipe', 'ignore', 'ignore'] });

  // The browser opens one address. Files come from the dashboard, /api goes to the service, like a reverse proxy.
  const inner = await free(), outer = await free(), ORIGIN = 'https://127.0.0.1:' + outer, seen = [], ca = fs.readFileSync(at('crt'));
  async function start() {
    api = spawn(at('api'), ['-listen', '127.0.0.1:' + inner, '-cert', at('crt'), '-key', at('key'), '-accounts', at('accounts.json'), '-history', at('history.db'), '-source', SOURCE, '-summary-retention', '24h',
      '-contracts', path.join(repo, 'contracts/api'), '-detail-url', 'http://127.0.0.1:1', '-detail-retention', '24h'], { env: { ...process.env, FLOWWATCH_FLOW_OUTPUT: 'on', FLOWWATCH_DETAIL_STORAGE: 'on', FLOWWATCH_READ_USER: 'synthetic', FLOWWATCH_READ_PASSWORD: 'synthetic' }, stdio: 'ignore' });
    await until(() => new Promise(done => { const s = net.connect(inner, '127.0.0.1', () => { s.destroy(); done(true); }).on('error', () => done(false)); }), 'service');
  }
  await start();
  front = https.createServer({ key: fs.readFileSync(at('key')), cert: ca }, (q, r) => {
    const u = new URL(q.url, ORIGIN);
    if (u.pathname.startsWith('/api/')) {
      if (hasQuery(q.url)) { queried = true; q.resume(); r.writeHead(400); return r.end(); } // neither forwarded nor recorded
      const up = https.request({ host: '127.0.0.1', port: inner, path: q.url, method: q.method, headers: q.headers, ca }, a => { seen.push([q.method, u.pathname, a.statusCode]); r.writeHead(a.statusCode, a.headers); a.pipe(r); });
      up.on('error', () => { if (!r.headersSent) r.writeHead(502); r.end(); }); return q.pipe(up);
    }
    const f = path.join(root, path.normalize(u.pathname));
    if (!fs.existsSync(f) || !fs.statSync(f).isFile()) { r.writeHead(404); return r.end(); }
    r.writeHead(200, { 'Content-Type': TYPES[path.extname(f)] ?? 'application/octet-stream', 'X-Content-Type-Options': 'nosniff', 'X-Frame-Options': 'DENY' }); fs.createReadStream(f).pipe(r);
  });
  await new Promise(done => front.listen(outer, '127.0.0.1', done));

  browser = await chromium.launch();
  const problems = [], SHELL = ORIGIN + '/shell/live.html', LIVE = ORIGIN + '/account/live/index.html';
  async function profile() {
    const context = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 1280, height: 900 } }), open = async url => { const p = await context.newPage(); p.on('pageerror', e => problems.push(e.message)); p.on('console', m => m.type() === 'error' && !/Failed to load resource/.test(m.text()) && problems.push(m.text())); watch(p, ORIGIN, problems); await p.goto(url); return p; };
    return { context, open };
  }
  const title = (p, s) => until(async () => await p.locator('#title').innerText().catch(() => '') === s, 'title ' + s), says = (p, re) => until(async () => re.test(await p.locator('main').innerText().catch(() => '')), re);
  const loaded = p => until(async () => /records/i.test(await p.innerText('#overview')) && /\d[\d,]{3,}/.test(await p.innerText('#overview')), 'overview data');
  const ask = (p, path, method = 'GET', body) => p.evaluate(async ([path, method, body]) => (await fetch(path, { method, headers: body ? { 'Content-Type': 'application/json' } : {}, body: body && JSON.stringify(body) })).status, [path, method, body]);
  async function signIn(p, [name, password]) { await title(p, 'Sign in'); await p.fill('#username', name); await p.fill('#password', password); await p.press('#password', 'Enter'); }
  const ranking = { range: { from_utc: new Date(now - 3600000).toISOString().replace('.000', ''), to_utc: new Date(now).toISOString().replace('.000', '') }, dimension: 'protocol' };
  const step = s => console.log('ok  ' + s);

  // Both safeguards must notice what they are for. The second page is answered here, so nothing leaves for the other port.
  const c = await profile(), control = await c.open(ORIGIN + '/nothing-here'), noticed = [];
  for (const target of ['/api/session?synthetic=1', '/api/session?']) { queried = false; assert.equal(await ask(control, target), 400); assert.ok(queried, 'query'); } assert.equal(seen.length, 0); queried = false;
  const fake = await c.context.newPage(); watch(fake, 'https://127.0.0.1:1234', noticed); await fake.route('**/*', q => new URL(q.request().url()).port === '1234' ? q.fulfill({ contentType: 'text/html', body: '' }) : q.abort());
  await fake.goto('https://127.0.0.1:1234/'); assert.equal(noticed.length, 0); await fake.evaluate(() => fetch('https://127.0.0.1:12345/').catch(() => {})); assert.equal(noticed.length, 1); await c.context.close();

  // The offline demo on the same origin stays apart: no request, no session.
  const d = await profile(), demo = await d.open(ORIGIN + '/account/index.html'); await demo.fill('#username', 'alex'); await demo.fill('#password', 'synthetic-demo-only'); await demo.press('#password', 'Enter'); await demo.locator('#private').waitFor();
  assert.deepEqual([seen.length, (await d.context.cookies()).length], [0, 0]); await d.context.close();
  step('the demo signs in to nothing');

  const a = await profile(), admin = await a.open(SHELL);
  for (const view of ['overview', 'investigate', 'collector', 'alerts']) { // every link that offers to sign in leads to the live page
    await admin.goto('about:blank'); await admin.goto(SHELL + '#page=' + view); await admin.locator('.fw-header').getByRole('link', { name: 'Account' }).waitFor();
    if (view === 'overview' || view === 'alerts' || view === 'collector' && await admin.locator('#health').count()) await admin.locator('main').getByRole('link', { name: 'Sign in' }).waitFor(); else await admin.waitForTimeout(700);
    for (const link of await admin.getByRole('link', { name: /Sign in|Account/, includeHidden: true }).all()) assert.equal(await link.evaluate(n => n.href), LIVE, view);
  }
  await admin.goto('about:blank'); await admin.goto(SHELL);
  await says(admin, /Sign in/); assert.doesNotMatch(await admin.innerText('#overview'), /\d[\d,]{3,}/); assert.equal(await ask(admin, '/api/v1/status'), 401);
  await admin.locator('#overview').getByRole('link', { name: 'Sign in' }).click(); await admin.waitForURL(LIVE);
  await signIn(admin, [ADMIN[0], 'not the password at all']); await says(admin, /not right/); await signIn(admin, ADMIN); await admin.waitForURL(SHELL + '**'); await loaded(admin);
  await admin.click('.fw-nav [data-page=alerts]'); await admin.locator('#alerts').getByText('Alerts are off').waitFor(); await admin.click('.fw-nav [data-page=overview]'); await loaded(admin); // this service runs without them
  const cookie = (await a.context.cookies())[0]; assert.deepEqual([cookie.name, cookie.secure, cookie.httpOnly, cookie.sameSite, cookie.path], ['__Host-flowwatch', true, true, 'Strict', '/']);
  step('signed-out overview, sign-in link, wrong password, sign-in, overview with data');
  assert.equal(await ask(admin, '/api/accounts', 'POST', { name: VIEWER[0], password: VIEWER[1], role: 'viewer' }), 201); assert.equal(await ask(admin, '/api/v1/rankings/query', 'POST', ranking), 503); // permitted, but no flow store here

  const b = await profile(), viewer = await b.open(LIVE); await signIn(viewer, VIEWER); await viewer.waitForURL(SHELL + '**'); await loaded(viewer);
  assert.equal(await ask(viewer, '/api/v1/rankings/query', 'POST', ranking), 403); assert.equal(await ask(viewer, '/api/accounts'), 403); assert.equal(await ask(admin, '/api/accounts'), 200);
  const va = await b.open(LIVE); await title(va, 'Signed in'); assert.match(await va.innerText('#account'), /synthetic-viewer[\s\S]*Viewer[\s\S]*Not available/); const aa = await a.open(LIVE); await title(aa, 'Signed in'); assert.match(await aa.innerText('#account'), /synthetic-admin[\s\S]*Administrator[\s\S]*Available/);
  const end = await aa.innerText('#idle'); await aa.waitForTimeout(1100); await aa.click('#stay'); await says(aa, /extended/); assert.notEqual(await aa.innerText('#idle'), end);
  step('two profiles: viewer and administrator see and may do different things');

  // An answer on its way while the session ends, in the same tab and then Back.
  await aa.close(); let hold; await admin.route('**/api/v1/windows/query', async r => { const x = await r.fetch(); await new Promise(go => { hold = go; }); await r.fulfill({ response: x }).catch(() => {}); });
  await admin.evaluate(() => location.reload()); await until(() => hold, 'held answer'); await admin.locator('.fw-header').getByRole('link', { name: 'Account' }).click(); await title(admin, 'Signed in'); await admin.click('#leave'); await says(admin, /You are signed out/); hold(); await admin.unroute('**/api/v1/windows/query');
  assert.equal(await ask(admin, '/api/v1/status'), 401); await admin.goBack(); await admin.waitForURL(SHELL + '**'); await says(admin, /Sign in/); assert.doesNotMatch(await admin.innerText('main'), /\d[\d,]{3,}|synthetic/); await admin.goForward(); await title(admin, 'Sign in');
  assert.equal(await ask(viewer, '/api/v1/status'), 200);
  step('sign-out with a late answer, Back and Forward stay empty, the other profile stays signed in');

  // Sign-out in one tab clears the overview in another at once.
  await va.click('#leave'); await says(va, /You are signed out/); await until(async () => /Sign in/.test(await viewer.locator('#overview').innerText().catch(() => '')) && !/\d[\d,]{3,}/.test(await viewer.innerText('#overview')), 'other tab to clear');
  step('another tab of the same browser clears too');

  // A person's own click moves the idle end at the service. Looking, reloading and script events do not. The absolute end stays.
  const times = p => p.evaluate(async () => { const s = await (await fetch('/api/session')).json(); return [s.idle_ends_utc, s.ends_utc]; }), acts = () => seen.filter(([m, p]) => m === 'POST' && p === '/api/session/activity').length;
  await signIn(va, VIEWER); await va.waitForURL(SHELL + '**'); await loaded(va); const began = await times(va), sent = acts(); await va.waitForTimeout(1100);
  await va.evaluate(() => { document.getElementById('toggle').click(); document.body.dispatchEvent(new Event('pointerdown', { bubbles: true })); dispatchEvent(new PopStateEvent('popstate')); }); await va.reload(); await loaded(va); assert.deepEqual([await times(va), acts()], [began, sent]);
  await va.click('#toggle'); await until(() => acts() === sent + 1, 'activity'); for (let i = 0; i < 5; i++) await va.click('#toggle'); const after = await times(va); assert.ok(Date.parse(after[0]) > Date.parse(began[0])); assert.equal(after[1], began[1]); assert.equal(acts(), sent + 1);
  step('only a click extends the session, once, and never its absolute end');

  // An ended session is found by the next click, although the paused page asks for nothing itself.
  await va.reload(); await loaded(va); if (await va.innerText('#toggle') === 'Pause') { await va.evaluate(() => document.getElementById('toggle').click()); await loaded(va); } await stop(); await start(); assert.match(await va.innerText('#overview'), /\d[\d,]{3,}/);
  await va.keyboard.press('Shift'); await says(va, /Sign in/); assert.doesNotMatch(await va.innerText('main'), /\d[\d,]{3,}/); await va.goto(LIVE);
  step('a session that ended at the service clears the live page');

  // Sessions live in memory: a restart ends them. Then the service is away.
  await signIn(va, VIEWER); await va.waitForURL(SHELL + '**'); await loaded(va); await stop(); await start(); const ended = await b.open(LIVE); await title(ended, 'Sign in'); await va.reload(); await says(va, /Sign in/);
  await stop(); await ended.reload(); await says(ended, /not available/); await start(); await ended.click('#again'); await title(ended, 'Sign in');
  step('ended session and unavailable service');
  for (let i = 0; i < 5; i++) { await signIn(ended, [VIEWER[0], 'wrong password ' + i]); await says(ended, /not right/); await until(async () => await ended.getAttribute('#submit', 'aria-busy') === null, 'answer'); }
  await signIn(ended, VIEWER); await says(ended, /Too many attempts\. Try again in/); assert.ok(await ended.isDisabled('#submit'));
  step('throttled by the real service');
  for (const c of [a, b]) for (const p of c.context.pages()) { assert.doesNotMatch(p.url(), /synthetic|password/); assert.deepEqual(await p.evaluate(() => [localStorage.length, sessionStorage.length]), [0, 0]); }
  assert.deepEqual(problems, []); assert.ok(!queried, 'a query reached the API address');
  console.log('Live sign-in works against the real service. ' + seen.length + ' API requests.');
})().catch(e => { console.error(e); process.exitCode = 1; }).finally(async () => { await browser?.close(); front?.closeAllConnections(); front?.close(); await stop(); fs.rmSync(tmp, { recursive: true, force: true }); });
