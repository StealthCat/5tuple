'use strict';
/* Alerts on the assembled stack: the real API program, its real summary history and alert evaluation, and the live dashboard over local TLS.
   No answer and no clock is simulated. Accounts, windows and markers are made up. One thing is done by hand: the service writes its alert
   state once, and the times in it are moved 13.5 hours back. The next start then catches up as after downtime. A new state would judge nothing old. Uses loopback and a temporary folder only, both gone afterwards.
   Needs Linux, Go, OpenSSL and Playwright. Output is fixed text and counts, never a marker, cookie or response.
     node qa/privacy/alerts/run.js */
const fs = require('node:fs'), https = require('node:https'), net = require('node:net'), os = require('node:os'), path = require('node:path');
const assert = require('node:assert/strict'), { execFileSync, spawn } = require('node:child_process'), { chromium } = require('playwright');
const repo = path.join(__dirname, '../../..'), dashboard = path.join(repo, 'dashboard'), tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'flowwatch-alerts-')), at = f => path.join(tmp, f);
const MINUTE = 60000, SOURCE = '0'.repeat(31) + '1', id = s => s.padStart(32, '0'), pause = ms => new Promise(r => setTimeout(r, ms));
const TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' };
// Every marker is sent somewhere on purpose. None may turn up anywhere else.
const MARK = { name: 'marker-admin-16', password: 'marker password sixteen', viewer: 'marker-viewer-16', viewerPassword: 'marker viewer password', second: 'marker-second-16', address: '192.0.2.1', ipv6: '2001:db8::1', device: 'device-16.invalid', query: 'lookup-16.invalid', token: 'TEST-ONLY-16' };
const forms = s => [s, encodeURIComponent(s), Buffer.from(s).toString('base64').replace(/=+$/, ''), Buffer.from(s).toString('hex')].map(x => x.toLowerCase());
const found = (text, marks = Object.keys(MARK)) => marks.filter(k => forms(MARK[k]).some(f => text.toLowerCase().includes(f)));
const until = async (check, what, seconds = 15) => { for (const end = Date.now() + seconds * 1000; Date.now() < end;) { if (await check()) return; await pause(50); } throw new Error('Timed out: ' + what); };
const free = () => new Promise(done => { const s = net.createServer().listen(0, '127.0.0.1', () => { const { port } = s.address(); s.close(() => done(port)); }); });

const results = [];
async function check(ref, name, run) {
  try { await run(); results.push(true); console.log('PASS  ' + ref + '  ' + name); } catch (e) {
    results.push(false); const line = /run\.js:(\d+)/.exec(e.stack?.split('\n').filter(l => /^\s+at /.test(l)).join('\n'))?.[1]; console.log('FAIL  ' + ref + '  ' + name + ' (line ' + (line ?? '?') + ')');
    if (process.env.DEBUG) console.log(e.stack);
  }
}

// Three hours of ordinary minutes, and two periods with decoding problems: one old enough to delete early, one still open. In between a silence.
const now = Math.floor(Date.now() / MINUTE) * MINUTE, seed = new Map();
const window = (ago, bad) => seed.set(now - ago * MINUTE, { schema: 1, end_utc: new Date(now - ago * MINUTE).toISOString(), seconds: 60, datagrams: bad ?? 60, rejected: 0, invalid: bad ? bad / 4 : 0, missing_template: 0, templates: 1, options: 0, records: 600, ipv4: 500, ipv6: 100, vlan: 0, interfaces: 600, sampling: 0, octets: 600 });
for (let m = 13 * 60 + 30; m >= 12 * 60 + 40; m--) window(m, m <= 13 * 60 + 10 && m > 13 * 60 ? 73316 : 0 || undefined); // 73316 appears nowhere else
for (let m = 180; m >= 0; m--) if (m > 120 || m <= 100) window(m, m <= 10 ? 200 : undefined);
const DECODE = id('a1'), STALL = id('b1'), VOLUME = id('c1'), rules = { version: 1, rules: [
  { id: DECODE, source_id: SOURCE, kind: 'decode', threshold: .2, hold_seconds: 0, severity: '', enabled: true }, { id: STALL, source_id: SOURCE, kind: 'stall', threshold: 180, hold_seconds: 300, severity: 'critical', enabled: true },
  { id: VOLUME, source_id: SOURCE, kind: 'volume', threshold: 3, hold_seconds: 300, severity: '', enabled: true }] };

let api, front, browser; const answers = [], problems = [], logs = () => fs.readFileSync(at('api.log'), 'utf8');
const stop = () => new Promise(done => { if (!api || api.exitCode !== null || api.signalCode) return done(); api.once('exit', done); api.kill(); });

async function main() {
  fs.chmodSync(tmp, 0o700);
  const go = (dir, out, pkg) => new Promise((done, no) => spawn('go', ['build', '-o', at(out), pkg], { cwd: path.join(repo, dir), stdio: 'ignore' }).on('exit', c => c ? no(new Error('build')) : done()));
  await Promise.all([go('api', 'api', './cmd/flowwatch-api'), go('api', 'accounts', './auth/cmd/flowwatch-accounts'), go('api', 'alerts', './cmd/flowwatch-alerts'), go('services/summary', 'history', './cmd/flowwatch-history')]);
  execFileSync('openssl', ['req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1', '-subj', '/CN=127.0.0.1', '-addext', 'subjectAltName=IP:127.0.0.1', '-keyout', at('key'), '-out', at('crt')], { stdio: 'ignore' });
  execFileSync(at('accounts'), ['bootstrap', '-file', at('accounts.json'), '-name', MARK.name], { input: MARK.password + '\n', stdio: ['pipe', 'ignore', 'ignore'] });
  // Unknown fields carry markers into the history. They must be dropped.
  const lines = [...seed.values()].map((w, i) => JSON.stringify(i % 50 ? w : { ...w, exporter: MARK.address, host: MARK.device, note: MARK.ipv6 }));
  const ingest = text => execFileSync(at('history'), ['ingest', '-db', at('history.db'), '-source', SOURCE, '-retain', '24h'], { input: text + '\n', stdio: ['pipe', 'ignore', 'pipe'] });
  ingest('');
  fs.writeFileSync(at('rules.json'), JSON.stringify(rules), { mode: 0o600 });
  execFileSync(at('alerts'), ['init', '-state', at('alerts.json')], { stdio: 'ignore' });

  const inner = await free(), outer = await free(), ORIGIN = 'https://127.0.0.1:' + outer, ca = fs.readFileSync(at('crt'));
  async function start(alerts = true) {
    const log = fs.openSync(at('api.log'), 'a');
    api = spawn(at('api'), ['-listen', '127.0.0.1:' + inner, '-cert', at('crt'), '-key', at('key'), '-accounts', at('accounts.json'), '-history', at('history.db'), '-source', SOURCE, '-summary-retention', '24h', '-contracts', path.join(repo, 'contracts/api'),
      ...alerts ? ['-alert-rules', at('rules.json'), '-alert-state', at('alerts.json')] : []], { env: { ...process.env, FLOWWATCH_FLOW_OUTPUT: 'off', FLOWWATCH_DETAIL_STORAGE: 'off' }, stdio: ['ignore', log, log] });
    fs.closeSync(log);
    await until(() => new Promise(done => { const s = net.connect(inner, '127.0.0.1', () => { s.destroy(); done(true); }).on('error', () => done(false)); }), 'service');
  }
  await start(); await until(() => /"Through":"20/.test(fs.readFileSync(at('alerts.json'), 'utf8')), 'the first evaluation'); await stop();
  const back = (13 * 60 + 31) * MINUTE; fs.writeFileSync(at('alerts.json'), fs.readFileSync(at('alerts.json'), 'utf8').replace(/"(20\d\d-\d\d-\d\dT\d\d:\d\d:\d\d)/g, (_, t) => '"' + new Date(Date.parse(t + 'Z') - back).toISOString().slice(0, 19)));
  ingest(lines.join('\n')); await start();
  // Files come from the dashboard and /api from the service, like behind a reverse proxy. Keeps every answer in memory for the marker search.
  front = https.createServer({ key: fs.readFileSync(at('key')), cert: ca }, (q, r) => {
    const u = new URL(q.url, ORIGIN);
    if (u.pathname.startsWith('/api/')) {
      const entry = { method: q.method, path: u.pathname, target: q.url, sent: '', body: '' }; q.on('data', d => { entry.sent += d; });
      const up = https.request({ host: '127.0.0.1', port: inner, path: q.url, method: q.method, headers: q.headers, ca }, a => { entry.status = a.statusCode; entry.headers = a.headers; a.on('data', d => { entry.body += d; }); a.on('end', () => answers.push(entry)); r.writeHead(a.statusCode, a.headers); a.pipe(r); });
      up.on('error', () => { if (!r.headersSent) r.writeHead(502); r.end(); }); return q.pipe(up);
    }
    const f = path.join(dashboard, path.normalize(u.pathname));
    if (!fs.existsSync(f) || !fs.statSync(f).isFile()) { r.writeHead(404); return r.end(); }
    r.writeHead(200, { 'Content-Type': TYPES[path.extname(f)] ?? 'application/octet-stream' }); fs.createReadStream(f).pipe(r);
  });
  await new Promise(done => front.listen(outer, '127.0.0.1', done));

  // One request without a browser. slow runs between the two halves of the body.
  const ask = (cookie, method, route, body, { origin = ORIGIN, slow, raw } = {}) => new Promise((done, no) => {
    const text = raw ?? (body === undefined ? '' : JSON.stringify(body));
    const q = https.request(ORIGIN + route, { method, ca, headers: { ...origin && { Origin: origin }, ...cookie && { Cookie: cookie }, ...text && { 'Content-Type': 'application/json', 'Content-Length': Buffer.byteLength(text) } } }, r => { let b = ''; r.on('data', d => { b += d; }); r.on('end', () => { let data; try { data = JSON.parse(b); } catch {} done({ status: r.statusCode, body: b, data, headers: r.headers }); }); }).on('error', no);
    if (slow) { q.write(text.slice(0, 5)); pause(200).then(slow).then(() => q.end(text.slice(5)), no); } else q.end(text);
  });
  const signIn = async (name, password) => { const r = await ask(null, 'POST', '/api/session', { name, password }); assert.equal(r.status, 200); return r.headers['set-cookie'][0].split(';')[0]; };
  const list = async c => { const r = await ask(c, 'GET', '/api/alerts'); assert.equal(r.status, 200); return r.data; };
  const admin = await signIn(MARK.name, MARK.password), made = async (name, password, role) => { const r = await ask(admin, 'POST', '/api/accounts', { name, password, role }); assert.equal(r.status, 201); return r.data.id; };
  await made(MARK.viewer, MARK.viewerPassword, 'viewer'); const second = await made(MARK.second, MARK.password, 'admin'), viewer = await signIn(MARK.viewer, MARK.viewerPassword);
  await until(async () => (await list(admin)).evaluated_through_utc && (await list(admin)).incidents.some(x => x.rule_id === DECODE && x.phase === 'active'), 'the evaluation', 40);
  const open = async () => (await list(admin)).incidents.find(x => x.rule_id === DECODE && x.phase === 'active'), frozen = async () => { const a = await list(admin); return JSON.stringify([a.rules.map(r => [r.id, r.revision, r.maintenance_revision, r.limits, r.quiet_until_utc]), a.incidents.map(x => [x.id, x.revision, x.phase, x.snoozed_until_utc])]); };
  const until24 = h => new Date(Date.now() + h * 3600000).toISOString().replace(/\.\d+/, '');
  const ruleNow = async () => (await list(admin)).rules.find(r => r.id === DECODE);
  const changes = async () => { const x = await open(), r = await ruleNow(); return { '/api/alerts/actions': { id: x.id, revision: x.revision, action: 'acknowledge' }, '/api/alerts/maintenance': { source_id: SOURCE, revision: r.maintenance_revision, until_utc: until24(1) }, '/api/alerts/preview': { rule_id: DECODE, threshold: .1, hold_seconds: 0 }, '/api/alerts/rules': { rule_id: DECODE, threshold: .1, hold_seconds: 0, revision: r.revision } }; };
  const routes = ['/api/alerts/actions', '/api/alerts/maintenance', '/api/alerts/preview', '/api/alerts/rules'];

  await check('#43', 'the evaluator opens exactly the alerts that the seeded history holds', async () => {
    const a = await list(admin), of = r => a.incidents.filter(x => x.rule_id === r); assert.equal(a.evaluation.state, 'running');
    assert.deepEqual([of(DECODE).length, of(DECODE).filter(x => x.phase === 'resolved').length, of(VOLUME).length], [2, 1, 0]);
    assert.equal(Date.parse(of(DECODE).find(x => x.phase === 'active').started_utc) % MINUTE, 0); assert.ok(of(STALL).length >= 1 && of(STALL).every(x => x.phase === 'resolved'));
  });
  await check('P2', 'anonymous, viewer and administrator on all five routes, with valid requests', async () => {
    const all = await changes(), before = await frozen();
    assert.deepEqual([(await ask(null, 'GET', '/api/alerts')).status, (await ask('__Host-flowwatch=invalid', 'GET', '/api/alerts')).status, (await ask(viewer, 'GET', '/api/alerts')).status], [401, 401, 200]);
    for (const route of routes) assert.deepEqual([(await ask(null, 'POST', route, all[route])).status, (await ask(viewer, 'POST', route, all[route])).status], [401, 403], route);
    assert.equal(await frozen(), before); const v = await list(viewer); assert.deepEqual(v.can, { triage: false, rules: false });
    assert.equal((await ask(admin, 'POST', '/api/alerts/preview', all['/api/alerts/preview'])).status, 200); assert.equal(await frozen(), before);
  });
  await check('P2', 'a denial is the same for a real and an invented alert, and comes before the body is judged', async () => {
    const x = await open(), b = o => ({ revision: 1, action: 'acknowledge', ...o });
    for (const c of [null, viewer]) { const r = [b({ id: x.id, revision: x.revision }), b({ id: id('dead') }), { nonsense: true }]; const got = []; for (const body of r) { const a = await ask(c, 'POST', '/api/alerts/actions', body); got.push(a.status + a.body); } got.push(await ask(c, 'POST', '/api/alerts/actions', undefined, { raw: '{' }).then(a => a.status + a.body)); assert.equal(new Set(got).size, 1); }
  });
  await check('P2', 'a request from another origin changes nothing, even with an administrator\'s cookie', async () => {
    const all = await changes(), before = await frozen(); for (const route of routes) assert.equal((await ask(admin, 'POST', route, all[route], { origin: 'https://other.invalid' })).status, 403, route); assert.equal(await frozen(), before);
  });
  await check('P2', 'sign-out, demotion and a disabled account end access at once, also while a request is arriving', async () => {
    const before = await frozen(), x = await open(), ack = { id: x.id, revision: x.revision, action: 'acknowledge' };
    let c = await signIn(MARK.second, MARK.password); assert.equal((await ask(c, 'POST', '/api/alerts/actions', ack, { slow: () => ask(c, 'DELETE', '/api/session') })).status, 401);
    c = await signIn(MARK.second, MARK.password); assert.equal((await ask(c, 'POST', '/api/alerts/rules', (await changes())['/api/alerts/rules'], { slow: async () => assert.equal((await ask(admin, 'PATCH', '/api/accounts/' + second, { role: 'viewer' })).status, 200) })).status, 401); assert.equal((await ask(c, 'GET', '/api/alerts')).status, 401);
    c = await signIn(MARK.second, MARK.password); assert.equal((await ask(c, 'POST', '/api/alerts/actions', ack)).status, 403); assert.equal((await ask(c, 'GET', '/api/alerts')).status, 200);
    assert.equal((await ask(admin, 'PATCH', '/api/accounts/' + second, { disabled: true })).status, 200); assert.equal((await ask(c, 'GET', '/api/alerts')).status, 401); assert.equal(await frozen(), before);
  });
  await check('P2', 'alerts open no way to details, and every answer forbids caching', async () => {
    const minute = t => new Date(t).toISOString().replace('.000', ''), q = { range: { from_utc: minute(now - 60 * MINUTE), to_utc: minute(now) }, dimension: 'protocol' };
    for (const c of [viewer, admin]) { const r = await ask(c, 'POST', '/api/v1/rankings/query', q); assert.deepEqual([r.status, r.body.trim()], [403, '{"error":"forbidden"}']); }
    assert.ok(answers.length > 40); assert.ok(answers.every(a => a.headers['cache-control'] === 'no-store'));
  });
  await check('P3', 'rejected input is neither repeated nor kept', async () => {
    const from = answers.length, x = await open(), dirty = { address: MARK.address, ipv6: MARK.ipv6, device: MARK.device, query: MARK.query, token: MARK.token };
    for (const [route, body] of [['actions', { id: MARK.query, revision: 1, action: MARK.token }], ['actions', { id: x.id, revision: x.revision, action: MARK.device }], ['actions', { id: x.id, revision: x.revision, action: 'acknowledge', ...dirty }], ['maintenance', { source_id: MARK.address, revision: 1, until_utc: MARK.ipv6 }], ['rules', { rule_id: MARK.device, threshold: 1, hold_seconds: 0, revision: 1, ...dirty }], ['preview', { rule_id: MARK.query, threshold: MARK.token, hold_seconds: 0 }]])
      assert.equal((await ask(admin, 'POST', '/api/alerts/' + route, body)).status, 400, route);
    assert.equal((await ask(admin, 'POST', '/api/alerts/actions', undefined, { raw: '{"' + MARK.token })).status, 400); await ask(admin, 'GET', '/api/alerts?q=' + encodeURIComponent(MARK.query)); await ask(null, 'GET', '/api/alerts/' + MARK.device);
    const sent = answers.slice(from); assert.deepEqual(found(sent.map(a => a.sent + a.target).join()).sort(), Object.keys(dirty).sort(), 'the markers were sent'); assert.deepEqual(found(sent.map(a => a.body + JSON.stringify(a.headers)).join()), []);
    assert.equal((await open()).revision, x.revision);
  });

  // ---- the browser, desktop and phone ----
  browser = await chromium.launch({ executablePath: process.env.FW_BROWSER, args: ['--no-proxy-server'] });
  const SHELL = ORIGIN + '/shell/live.html', text = (p, s) => p.innerText(s), says = (p, s, re) => until(async () => re.test(await text(p, s).catch(() => '')), 'text in ' + s);
  async function visit(name, password, viewport) {
    const context = await browser.newContext({ ignoreHTTPSErrors: true, viewport }), p = await context.newPage(); p.setDefaultTimeout(8000);
    p.on('pageerror', () => problems.push('page error')); p.on('request', q => new URL(q.url()).origin === ORIGIN || problems.push('request elsewhere'));
    await p.goto(SHELL); await p.locator('main').getByRole('link', { name: 'Sign in' }).click(); await p.fill('#username', name); await p.fill('#password', password); await p.press('#password', 'Enter'); await p.waitForURL(SHELL + '**');
    await p.goto(SHELL + '#page=alerts&minutes=1440&zone=UTC'); await p.waitForSelector('.al-row'); return p;
  }
  const clean = async p => found(await p.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, history.state, location.href, document.title, document.cookie]))), row = (p, kind) => p.locator('.al-row', { hasText: kind });
  let phone, desk, pivoted, total;
  for (const [what, viewport] of [['desktop', { width: 1280, height: 900 }], ['phone', { width: 390, height: 844 }]]) await check('#43', 'sign in, alert, evidence, collection for that period and back: ' + what, async () => {
    const p = await visit(MARK.name, MARK.password, viewport); if (what === 'phone') phone = p; else desk = p;
    await row(p, 'Decoding problems').click(); await says(p, '.al-detail', /Measured\s+25%[\s\S]*Accepted datagrams\s+200[\s\S]*Invalid\s+50/); const before = p.url(), from = answers.length;
    await p.click('[data-key=pivot]'); await p.waitForSelector('#health:not([hidden])'); const m = /page=collector&minutes=(\d+)&zone=UTC&end=(\d+)$/.exec(p.url()); assert.ok(m);
    // The same period in the address, the request, the answer, the seeded windows and on the page.
    const end = m[2] * MINUTE, start = end - m[1] * MINUTE, started = Date.parse((await open()).started_utc); assert.equal(start, started - 5 * MINUTE); assert.ok(end <= Date.now() && end > Date.now() - 2 * MINUTE); // an open alert: from five minutes before it until now
    const expected = [...seed].filter(([t]) => t > start && t <= end).reduce((n, [, w]) => n + w.datagrams, 0); let read;
    await until(() => (read = answers.slice(from).filter(a => a.path === '/api/v1/windows/query' && a.status === 200).map(a => ({ range: JSON.parse(a.sent).range, data: JSON.parse(a.body) })).find(a => Date.parse(a.range.from_utc) === start && Date.parse(a.range.to_utc) === end)), 'the read for that period');
    assert.deepEqual([Date.parse(read.data.range.from_utc), Date.parse(read.data.range.to_utc), String(read.data.totals.counts.datagrams)], [start, end, String(expected)], 'the answer');
    const figure = () => p.locator('#health dl > div').evaluateAll(rows => rows.filter(x => x.querySelector('dt')?.textContent === 'Datagrams received').map(x => x.querySelector('dd').textContent));
    await until(async () => JSON.stringify(await figure()) === JSON.stringify([expected.toLocaleString('en-US')]), 'the exact figure'); if (p === desk) { pivoted = p.url(); total = expected.toLocaleString('en-US'); } // the phone may be a minute later
    await p.goBack(); await p.waitForSelector('.al-detail'); assert.equal(p.url(), before); await says(p, '.al-detail', /Decoding problems[\s\S]*25%/); assert.ok(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth)); assert.deepEqual(await clean(p), []);
  });
  await check('#43', 'a viewer sees the same evidence and no controls', async () => {
    const p = await visit(MARK.viewer, MARK.viewerPassword, { width: 1280, height: 900 }); await row(p, 'Decoding problems').click(); await says(p, '.al-detail', /25%[\s\S]*Only an administrator/); assert.equal(await p.locator('[data-key=acknowledge], [data-key=maintenance], [data-key^=rule-]').count(), 0); await says(p, '#alerts', /Cannot judge/); await p.context().close();
  });
  await check('#43', 'an acknowledgment is saved, and the other browser sees it', async () => {
    await desk.click('[data-key=acknowledge]'); await says(desk, '#alerts', /stays open until it recovers/); await phone.click('[data-key=back]'); await phone.click('[data-key=refresh]'); await says(phone, '.al-list', /Acknowledged/);
    assert.ok(JSON.stringify(JSON.parse(fs.readFileSync(at('alerts.json')))).includes('acknowledged')); assert.match(logs(), /action=acknowledge result=ok/);
  });
  await check('P3', 'sign-out in one tab empties the other, Forward and Back bring nothing back and nothing is stored', async () => {
    const p = desk, other = await p.context().newPage(); await other.goto(ORIGIN + '/account/live/index.html'); await other.click('#leave'); await p.locator('main').getByRole('link', { name: 'Sign in' }).waitFor();
    const empty = async () => { assert.doesNotMatch(await p.content(), /Source 0|Decoding|Input stopped/); assert.ok(!(await p.content()).includes(total)); assert.deepEqual(found(await p.content()), []); assert.deepEqual(await clean(p), []); }; await empty();
    // Both pages that had shown data, over the browser's own history. Each step must really arrive there.
    const alerts = p.url(); assert.notEqual(alerts, pivoted); assert.match(alerts, /#page=alerts&/);
    for (const [go, url] of [['goForward', pivoted], ['goBack', alerts]]) { await p[go](); await p.waitForURL(url); await p.locator('main').getByRole('link', { name: 'Sign in' }).first().waitFor(); await pause(300); await empty(); }
    assert.deepEqual(await p.evaluate(async () => [localStorage.length, sessionStorage.length, (await caches.keys()).length, (await indexedDB.databases()).length, (await navigator.serviceWorker.getRegistrations()).length]), [0, 0, 0, 0, 0]); assert.equal((await p.context().cookies()).filter(c => c.value).length, 0);
  });

  // ---- restart, early deletion, off ----
  await check('#43', 'after a restart the session is over and the acknowledged alert is still there', async () => {
    await stop(); await start(); await phone.click('[data-key=refresh]'); await phone.locator('main').getByRole('link', { name: 'Sign in' }).waitFor(); assert.doesNotMatch(await phone.content(), /Source 0|Decoding/); assert.equal((await ask(admin, 'GET', '/api/alerts')).status, 401);
  });
  const again = await signIn(MARK.name, MARK.password);
  await check('P6', 'early deletion takes the measurements off the open page and out of the answers and the state file, and a restart does not bring them back', async () => {
    const held = () => fs.readFileSync(at('alerts.json'), 'utf8').includes('73316'), shown = async () => JSON.stringify(await list(again)).includes('73316'); await until(shown, 'the alerts', 40); assert.ok(held());
    const look = async () => { const p = await visit(MARK.name, MARK.password, { width: 1280, height: 900 }); await p.selectOption('[data-key=show]', 'resolved'); await row(p, 'Decoding problems').click(); await p.waitForSelector('.al-detail'); return p; };
    const seen = await look(); await says(seen, '.al-detail', /73,316/);
    const one = (await list(again)).incidents.filter(x => x.rule_id === DECODE).length; execFileSync(at('history'), ['expire', '-db', at('history.db'), '-lead', '12h'], { stdio: 'ignore' });
    await until(async () => !await shown() && !held(), 'the withdrawal', 75); assert.equal((await list(again)).incidents.filter(x => x.rule_id === DECODE).length, one); assert.ok(!fs.existsSync(at('alerts.json.staging')));
    await seen.click('[data-key=refresh]'); await until(async () => !/73,?316/.test(await seen.content()), 'the open page'); await says(seen, '.al-detail', /Decoding problems/); await seen.context().close();
    await stop(); await start(); const later = await look(); assert.doesNotMatch(await later.content(), /73,?316/); await later.context().close(); const c = await signIn(MARK.name, MARK.password); assert.ok(!JSON.stringify(await list(c)).includes('73316') && !held()); assert.ok((await list(c)).incidents.some(x => x.phase === 'acknowledged'));
  });
  await check('P3', 'no marker in the service log, the alert state or the history, and the log names nobody', async () => {
    const log = logs(); assert.match(log, /result=ok/); assert.match(log, /result=denied/); assert.match(log, /result=refused/);
    for (const f of fs.readdirSync(tmp).filter(f => /^(api\.log|alerts\.json.*|history\.db.*|rules\.json)$/.test(f))) assert.deepEqual(found(fs.readFileSync(at(f), 'latin1')), [], f);
    assert.doesNotMatch(log, /127\.0\.0\.1|__Host|Mozilla|cookie/i); assert.equal(fs.statSync(at('alerts.json')).mode & 0o777, 0o600);
    const kept = answers.filter(a => !/^\/api\/(session|accounts)/.test(a.path)); assert.deepEqual(found(kept.map(a => a.body + JSON.stringify(a.headers)).join()), []);
  });
  await check('P4', 'switched off, the service has no alert routes for anyone and the page says so', async () => {
    await stop(); const before = fs.readFileSync(at('alerts.json'), 'utf8'); await start(false); const c = await signIn(MARK.name, MARK.password); for (const who of [null, c]) { assert.equal((await ask(who, 'GET', '/api/alerts')).status, 404); for (const route of routes) assert.equal((await ask(who, 'POST', route, {})).status, 404); }
    const p = phone; await p.goto('about:blank'); await p.goto(SHELL); await p.locator('main').getByRole('link', { name: 'Sign in' }).click(); await p.fill('#username', MARK.name); await p.fill('#password', MARK.password); await p.press('#password', 'Enter'); await p.waitForURL(SHELL + '**'); await p.goto(SHELL + '#page=alerts'); await says(p, '#alerts', /Alerts are off[\s\S]*not a sign of health/);
    assert.equal(fs.readFileSync(at('alerts.json'), 'utf8'), before);
  });
  await check('P1', 'a damaged state stops the evaluation and is shown as such, never as healthy', async () => {
    await stop(); fs.writeFileSync(at('alerts.json'), '{', { mode: 0o600 }); await start(); const c = await signIn(MARK.name, MARK.password), a = await list(c); assert.deepEqual([a.evaluation, a.can.triage], [{ state: 'suspended', reason: 'state_damaged' }, false]);
    for (const [route, body] of [['rules', { rule_id: DECODE, threshold: .1, hold_seconds: 0, revision: a.rules.find(r => r.id === DECODE).revision }], ['maintenance', { source_id: SOURCE, revision: a.rules[0].maintenance_revision, until_utc: until24(1) }]]) assert.equal((await ask(c, 'POST', '/api/alerts/' + route, body)).status, 503, route); assert.equal(fs.readFileSync(at('alerts.json'), 'utf8'), '{'); assert.equal((await ask(c, 'GET', '/api/v1/status')).status, 200);
  });
  await check('self', 'the marker search finds every marker in every form, and no page asked another address', async () => {
    for (const k of Object.keys(MARK)) for (const f of forms(MARK[k])) assert.ok(found('x' + f + 'x').includes(k)); assert.deepEqual(problems, []);
  });
}

(async () => {
  let crashed = null;
  try { await main(); } catch (e) { crashed = e; }
  await browser?.close().catch(() => {}); front?.closeAllConnections(); front?.close(); await stop(); fs.rmSync(tmp, { recursive: true, force: true });
  if (crashed) { console.log('FAIL  setup did not finish'); if (process.env.DEBUG) console.log(crashed.stack); }
  console.log(results.filter(Boolean).length + ' of ' + results.length + ' checks passed. Temporary files left: ' + (fs.existsSync(tmp) ? 'yes' : 'none') + '.'); process.exit(crashed || results.includes(false) ? 1 : 0);
})();
