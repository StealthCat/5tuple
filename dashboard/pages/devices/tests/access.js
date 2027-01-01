'use strict';
/* Access that ends while a page is open, and zero against unknown. Drives the real live shell with made-up answers. browser.js runs this. */
const assert = require('node:assert/strict'), fs = require('node:fs'), path = require('node:path'), X = require('./fixtures.js');
const root = path.join(__dirname, '../../..'), O = 'http://flowwatch.test', MIN = 60000, A = '192.0.2.14', PRIVATE = /192\.0\.2|198\.51|203\.0|2001:db8|\.invalid/i;
const TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' }, pause = ms => new Promise(r => setTimeout(r, ms));
const until = async (check, what) => { for (let i = 0; i < 200; i++) { if (await check()) return; await pause(25); } throw new Error('Timed out: ' + what); };
const HASH = `#page=devices&minutes=60&zone=UTC&end=${Math.floor(X.NOW / MIN)}`;

async function visit(browser, width) {
  const context = await browser.newContext({ viewport: { width, height: 860 }, locale: 'en-US' }), p = await context.newPage(), t = { p, width, now: X.NOW, calls: [], problems: [], edit: null, answer: {}, held: null, hold: () => false };
  p.setDefaultTimeout(5000); p.on('pageerror', e => t.problems.push(e.message)); p.on('console', m => { if (PRIVATE.test(m.text())) t.problems.push('private text in console'); });
  await p.route('**/*', async r => {
    const u = new URL(r.request().url()), body = r.request().postDataJSON();
    if (u.origin !== O || u.search) { t.problems.push('unexpected destination'); return r.abort(); }
    if (!u.pathname.startsWith('/api/')) { const f = path.join(root, u.pathname); return fs.existsSync(f) ? r.fulfill({ contentType: TYPES[path.extname(f)], body: fs.readFileSync(f) }) : r.fulfill({ status: 404 }); }
    const op = u.pathname.replace(/^\/api\/(v1\/)?/, ''), fixed = t.answer[op]; t.calls.push(op);
    let a = op.startsWith('session') ? { status: 200, data: { name: 'synthetic', role: 'admin', permissions: ['read_detail', 'read_summary'], idle_ends_utc: new Date(X.NOW + 30 * MIN).toISOString(), ends_utc: new Date(X.NOW + 600 * MIN).toISOString() } }
      : op === 'windows/query' ? { status: 503, data: { error: 'unavailable' } } : X.service('named', t.now)(op, body);
    t.edit?.(op, a.data, body);
    if (t.hold(op)) await new Promise(go => t.held.push(go));
    if (fixed === 'offline') return r.abort('connectionrefused').catch(() => {});
    if (fixed) a = { status: fixed, data: { error: 'x' } };
    await r.fulfill({ status: a.status, json: a.data }).catch(() => {});
  });
  await p.clock.install({ time: X.NOW });
  Object.assign(t, {
    ready: () => p.waitForFunction(() => document.querySelector('#devices > .fw-stack').getAttribute('aria-busy') === 'false' && !document.querySelector('#devices .fw-loading')),
    open: async () => { await p.click(`[data-address="${A}"]`); await t.ready(); },
    all: () => p.getByRole('button', { name: 'All addresses' }).click(),
    returns: () => p.evaluate(() => { document.dispatchEvent(new Event('visibilitychange')); }),
    text: () => p.innerText('#devices'), count: op => t.calls.filter(c => c === op).length, details: () => t.calls.filter(c => /query$/.test(c)).length,
    go: async n => { if (width < 960) { await p.click('#menu'); await p.click(`#drawer [data-page="${n}"]`); } else await p.click(`.fw-nav [data-page="${n}"]`); },
    picked: () => p.evaluate(() => JSON.stringify(FlowLive.handoff.get())),
    // Nothing private in the whole page, its fields, the address, history, storage or the shared selection.
    clean: async () => assert.doesNotMatch(await p.evaluate(() => document.documentElement.outerHTML + [...document.querySelectorAll('input')].map(x => x.value) + JSON.stringify([location.href, document.title, history.state, FlowLive.handoff.get(), { ...localStorage }, { ...sessionStorage }])), PRIVATE),
    hide: on => p.evaluate(on => Object.defineProperty(document, 'hidden', { configurable: true, get: () => on }), on),
    done: async () => { assert.deepEqual(t.problems, []); await context.close(); }
  });
  await p.goto(O + '/shell/live.html' + HASH); await p.locator('.dv-name').first().waitFor(); await t.ready();
  return t;
}
const capability = x => (op, d) => { if (op === 'status') for (const k of ['rankings', 'entities', 'flows']) d.capabilities[k] = x; };
// The answers of an address without records, for a range that is known fully, partly or not at all.
function quiet(state, { tail = 0, stale = false } = {}) { // tail: the newest minutes are still on their way
  const none = m => ({ ...m, value: null, reported_records: '0' }), side = x => ({ ...x, records: '0', bytes: none(x.bytes), packets: none(x.packets) });
  return (op, d) => {
    if (op !== 'entities/query' && op !== 'rankings/query') return;
    if (op === 'entities/query') { d.as_source = side(d.as_source); d.as_destination = side(d.as_destination); d.first_seen_utc = d.last_seen_utc = null; for (const s of d.series) { s.as_source = side(s.as_source); s.as_destination = side(s.as_destination); } if (state === 'none') d.series = []; }
    else { d.items = []; d.total_keys = '0'; d.totals = { ...d.totals, records: '0', bytes: none(d.totals.bytes), packets: none(d.totals.packets) }; }
    const from = Date.parse(d.range.from_utc), to = Date.parse(d.range.to_utc), gap = (a, b) => ({ source_id: X.service()('status').data.sources[0].source_id, start_utc: new Date(a).toISOString(), end_utc: new Date(b).toISOString(), reason: 'missing' });
    d.coverage = { ...d.coverage, state, reasons: state === 'complete' ? [] : ['missing'], gaps: state === 'none' ? [gap(from, to)] : state === 'partial' ? [gap(from + 10 * MIN, from + 20 * MIN)] : [], gaps_truncated: false };
    if (tail) { d.coverage.reasons = ['not_yet']; d.coverage.gaps = [{ ...gap(to - tail * MIN, to), reason: 'not_yet' }]; if (stale) d.freshness = { ...d.freshness, state: 'stale', newest_window_end_utc: new Date(to - tail * MIN).toISOString() }; }
  };
}

const REFUSALS = { disabled: [capability('disabled'), null, /switched off/], 'not permitted': [capability('not_permitted'), null, /don’t have access/], 403: [null, 403, /don’t have access/], 503: [null, 503, /could not be confirmed/] };
const live = async t => { await t.p.click('#toggle'); await t.ready(); assert.doesNotMatch(t.p.url(), /end=/); };
const minutes = async t => { for (let i = 0; i < 26; i++) { t.now += 5000; await t.p.clock.runFor(5000); await pause(15); } }; // more than two

const CASES = {
  'an allowed check changes nothing, on return and every 30 seconds': async t => {
    await t.open(); await t.p.getByRole('button', { name: 'View matching flows' }).focus(); const look = () => t.p.evaluate(() => [document.querySelector('.dv-one').innerHTML, document.activeElement.textContent, history.state.flowFilter, location.href]), before = await look(), d = t.details();
    for (const again of [t.returns, () => t.p.clock.runFor(30000)]) { const n = t.count('status'); await again(); await until(() => t.count('status') > n, 'a status read'); await pause(150); assert.deepEqual(await look(), before); }
    assert.equal(t.details(), d, 'no detail request'); assert.equal(t.count('session/activity'), 1, 'only the click on the address extends the session');
  },
  ...Object.fromEntries([['disabled', capability('disabled'), null, /switched off/], ['not permitted', capability('not_permitted'), null, /don’t have access/], ['unavailable', capability('unavailable'), null, /could not be confirmed/],
    ['403', null, 403, /don’t have access/], ['503', null, 503, /could not be confirmed/], ['504', null, 504, /could not be confirmed/], ['429', null, 429, /could not be confirmed/], ['500', null, 500, /could not be confirmed/], ['offline', null, 'offline', /could not be confirmed/], ['unreadable', (op, d) => { if (op === 'status') delete d.capabilities; }, null, /could not be confirmed/]
  ].map(([name, edit, answer, says]) => ['status ' + name + ' clears an open address, and only a person asks again', async t => {
    await t.open(); const d = t.details(); t.edit = edit; t.answer = answer ? { status: answer } : {}; await t.returns(); await t.p.locator('.dv-lead').filter({ hasText: says }).waitFor(); await t.clean();
    assert.doesNotMatch(await t.text(), /\d records|Showing the last data/); assert.equal(new URL(t.p.url()).hash, HASH, 'the range stays');
    t.edit = null; t.answer = {}; await t.p.clock.runFor(95000); await pause(100); assert.equal(t.details(), d, 'no detail request by itself'); await t.clean();
    await t.p.getByRole('button', { name: 'Try again' }).click(); await t.p.locator('.dv-name').first().waitFor(); assert.equal(new URL(t.p.url()).hash, HASH);
  }])),
  ...Object.fromEntries(Object.entries(REFUSALS).map(([name, [edit, answer, says]]) => ['live, ' + name + ': stays cleared when access is back, until a person asks', async t => {
    await live(t); await t.open(); let d = t.details(); await minutes(t); await until(() => t.details() > d, 'a live range asks each minute'); await t.ready(); // control
    const refuse = on => { t.edit = on ? edit : null; t.answer = on && answer ? { status: answer } : {}; }, notice = t.p.locator('.dv-lead').filter({ hasText: says }), again = t.p.getByRole('button', { name: 'Try again' });
    refuse(true); await t.returns(); await notice.waitFor(); await t.clean(); d = t.details();
    const stays = async () => { await minutes(t); await t.returns(); await pause(100); assert.equal(t.details(), d, 'no detail request by itself'); await t.clean(); assert.match(await t.text(), says); };
    refuse(false); await stays();
    await t.p.evaluate(() => FlowLive.handoff.clear()); await stays(); // another page clears the shared selection
    refuse(true); let from = t.calls.length; await again.click(); await until(() => t.calls.slice(from).includes('status'), 'a status read'); await pause(100); assert.equal(t.details(), d, 'still refused, so nothing is asked for'); await t.clean();
    refuse(false); await stays();
    from = t.calls.length; await again.click(); await t.p.locator('.dv-name').first().waitFor(); const asked = t.calls.slice(from).filter(c => c === 'status' || /query$/.test(c)); assert.equal(asked[0], 'status', 'access comes first'); assert.doesNotMatch(t.p.url(), /end=/);
  }])),
  ...Object.fromEntries([['disabled', true], ['503', true], ['disabled', false], ['503', false]].map(([name, on]) => [(on ? 'live, ' : 'paused, ') + name + ': the keyboard stays on Try again while minutes pass, and Enter asks once', async t => {
    const [edit, answer, says] = REFUSALS[name], refuse = x => { t.edit = x ? edit : null; t.answer = x && answer ? { status: answer } : {}; }, focus = () => t.p.evaluate(() => { const e = document.activeElement; return [e.textContent.trim().slice(0, 20), e === window.kept, e.matches(':focus-visible'), getComputedStyle(e).outlineStyle !== 'none']; });
    const kept = ['Try again', true, true, true], tab = async () => { await t.p.locator('.dv-lead').focus(); await t.p.keyboard.press('Tab'); await t.p.evaluate(() => { window.kept = document.activeElement; }); assert.deepEqual(await focus(), kept); };
    const step = async ms => { t.now += ms; await t.p.clock.runFor(ms); await pause(30); };
    if (on) await live(t); await step((118 - Math.floor(X.NOW / 1000) % 60) % 60 * 1000); await t.ready(); await t.open(); refuse(true); await t.returns(); await t.p.locator('.dv-lead').filter({ hasText: says }).waitFor(); await tab(); refuse(false);
    const d = t.details(), activity = t.count('session/activity'), still = async () => { assert.equal(t.details(), d, 'no detail request by itself'); await t.clean(); };
    assert.equal(new Date(t.now).getUTCSeconds(), 58); await step(3000); assert.deepEqual(await focus(), kept, 'the next minute'); await still(); await minutes(t); await t.returns(); await pause(100); assert.deepEqual(await focus(), kept, 'more minutes'); await still(); assert.equal(t.count('session/activity'), activity, 'passing time does not extend the session');
    // Refused again. The button keeps the focus, also while the answer is on its way.
    refuse(true); t.held = []; t.hold = op => op === 'status'; await t.p.keyboard.press('Enter'); await until(() => t.held.length, 'a held status'); assert.deepEqual(await focus(), kept, 'waiting'); await still(); t.hold = () => false; t.held.forEach(go => go()); await pause(150); assert.deepEqual(await focus(), kept, 'refused again'); await still();
    // Another control keeps the focus too.
    await t.p.focus('#toggle'); await minutes(t); assert.equal(await t.p.evaluate(() => document.activeElement.id), 'toggle'); await still(); await tab();
    refuse(false); t.held = []; t.hold = op => op === 'status'; const from = t.calls.length, body = []; t.edit = (op, x, asked) => { if (op === 'rankings/query') body.push(asked.range); }; await t.p.keyboard.press('Enter'); await until(() => t.held.length, 'a held status'); await still(); t.hold = () => false; t.held.forEach(go => go()); await t.p.locator('.dv-name').first().waitFor();
    assert.deepEqual(t.calls.slice(from).filter(c => c === 'status' || /query$/.test(c)), ['status', 'rankings/query'], 'one try, access first'); const end = Math.floor((on ? t.now : X.NOW) / MIN) * MIN; assert.deepEqual(body.map(r => [Date.parse(r.from_utc), Date.parse(r.to_utc)]), [[end - 60 * MIN, end]], 'the range shown now');
    assert.equal(JSON.parse(await t.picked()).device ?? null, null); assert.equal(await t.p.evaluate(() => document.activeElement.textContent), 'Addresses', 'the focus moves to what appeared');
    if (on) { await t.p.focus('#toggle'); const n = t.details(); await minutes(t); await until(() => t.details() > n, 'new data'); await t.ready(); assert.equal(await t.p.evaluate(() => document.activeElement.id), 'toggle', 'new data takes no focus'); }
  }])),
  'live, switched off: a session that ends while Try again has the focus leads to signing in': async t => {
    await live(t); t.edit = capability('disabled'); await t.returns(); await t.p.locator('.dv-lead').filter({ hasText: 'switched off' }).waitFor(); await t.p.locator('.dv-lead').focus(); await t.p.keyboard.press('Tab'); const d = t.details();
    t.edit = null; t.answer = { status: 401, session: 401 }; await t.p.keyboard.press('Enter'); await t.p.locator('#main a', { hasText: 'Sign in' }).filter({ visible: true }).first().waitFor(); await t.clean(); assert.equal(t.details(), d);
  },
  'live, switched off: another range asks for access first, then shows addresses': async t => {
    await live(t); t.edit = capability('disabled'); await t.returns(); await t.p.locator('.dv-lead').filter({ hasText: 'switched off' }).waitFor(); t.edit = null; const from = t.calls.length;
    await t.p.click('#toggle'); await t.p.locator('.dv-name').first().waitFor(); assert.equal(t.calls.slice(from).filter(c => c === 'status' || /query$/.test(c))[0], 'status');
  },
  'live, switched off: Back asks for access first, then shows addresses without the old selection': async t => {
    await live(t); await t.open(); await t.all(); await t.ready(); t.edit = capability('disabled'); await t.returns(); await t.p.locator('.dv-lead').filter({ hasText: 'switched off' }).waitFor();
    for (const on of [false, true]) { if (on) t.edit = null; const from = t.calls.length, d = t.details(); await (on ? t.p.goForward() : t.p.goBack()); await until(() => t.calls.slice(from).includes('status'), 'a status read'); if (on) await t.p.locator('.dv-name').first().waitFor(); else { await pause(100); assert.equal(t.details(), d); await t.clean(); }
      assert.equal(t.calls.slice(from).filter(c => c === 'status' || /query$/.test(c))[0], 'status'); assert.equal(await t.p.locator('.dv-title').count(), 0); }
  },
  'live, switched off: a session that ends still leads to signing in': async t => {
    await live(t); t.edit = capability('disabled'); await t.returns(); await t.p.locator('.dv-lead').filter({ hasText: 'switched off' }).waitFor(); t.edit = null; const d = t.details();
    t.answer = { status: 401, session: 401 }; await t.returns(); await t.p.locator('#main a', { hasText: 'Sign in' }).filter({ visible: true }).first().waitFor(); await t.clean(); assert.equal(t.details(), d);
  },
  'a session that ended clears the page, whichever answer comes first': async t => {
    for (const first of ['status', 'session']) {
      await t.open(); t.held = []; t.hold = op => op === (first === 'status' ? 'session' : 'status'); t.answer = { status: 401, session: 401 }; await t.returns(); await until(() => t.held.length, 'the other answer waits');
      if (first === 'session') { t.hold = () => false; t.held.forEach(go => go()); } await t.p.locator('#main a', { hasText: 'Sign in' }).filter({ visible: true }).first().waitFor(); await t.clean();
      t.hold = () => false; t.held.forEach(go => go()); await pause(150); await t.clean(); t.answer = {}; await t.p.goto('about:blank'); await t.p.goto(O + '/shell/live.html' + HASH); await t.p.locator('.dv-name').first().waitFor(); await t.ready();
    }
  },
  'the list is cleared too, by the 30 second look alone': async t => { t.edit = capability('disabled'); await t.p.clock.runFor(31000); await t.p.locator('.dv-lead').filter({ hasText: 'switched off' }).waitFor(); await t.clean(); },
  'a session request that never answers does not stop the check': async t => { await t.open(); t.held = []; t.hold = op => op === 'session'; await t.returns(); await until(() => t.held.length, 'a stuck session'); t.edit = capability('disabled'); await t.p.clock.runFor(31000); await t.p.locator('.dv-lead').filter({ hasText: 'switched off' }).waitFor(); await t.clean(); t.held.forEach(go => go()); },
  'overlapping checks are one, and a hidden tab or another page asks nothing': async t => {
    await t.open(); t.held = []; t.hold = op => op === 'status'; const n = t.count('status'); for (let i = 0; i < 4; i++) await t.returns(); await until(() => t.held.length, 'a check'); await pause(100); assert.equal(t.count('status'), n + 1); t.hold = () => false; t.held.forEach(go => go()); await pause(100);
    await t.hide(true); let m = t.count('status'); await t.returns(); await t.p.clock.runFor(31000); await pause(100); assert.equal(t.count('status'), m, 'hidden'); await t.hide(false);
    m = t.count('status'); await t.returns(); await until(() => t.count('status') > m, 'visible again');
  },
  'answers on their way when access ends are never drawn': async t => {
    await t.open(); t.held = []; t.hold = op => /query$/.test(op); await t.all(); await until(() => t.held.length, 'a held list'); t.edit = capability('disabled'); await t.returns(); await t.p.locator('.dv-lead').filter({ hasText: 'switched off' }).waitFor(); await t.clean();
    t.held.forEach(go => go()); await pause(200); await t.clean(); assert.match(await t.text(), /switched off/);
  },
  'a check that answers after leaving the page clears nothing': async t => {
    await t.open(); const picked = await t.picked(); t.held = []; t.hold = op => op === 'status'; t.answer = { status: 503 }; await t.returns(); await until(() => t.held.length, 'a held check');
    t.hold = () => false; t.answer = {}; await t.go('collector'); await pause(100); t.held.forEach(go => go()); await pause(200); assert.equal(JSON.parse(await t.picked()).device, A); assert.equal(JSON.parse(picked).device, A); await t.go('devices'); await t.p.locator('.dv-title').waitFor(); await t.ready(); assert.match(await t.text(), PRIVATE);
  },
  'Back after access ended brings nothing': async t => { await t.open(); await t.all(); await t.ready(); t.edit = capability('disabled'); await t.returns(); await t.p.locator('.dv-lead').filter({ hasText: 'switched off' }).waitFor(); await t.p.goBack(); await pause(200); await t.ready(); await t.clean(); assert.equal(await t.p.locator('.dv-title').count(), 0); },
  ...Object.fromEntries([['none', 'none'], ['a part missing', 'partial'], ['30 stale minutes on their way', 'partial', { tail: 30, stale: true }], ['19 stale minutes on their way', 'partial', { tail: 19, stale: true }], ['19 fresh minutes on their way', 'partial', { tail: 19 }], ['the newest minute on its way', 'partial', { tail: 1 }], ['start no longer kept', 'complete', {}, true], ['all', 'complete']].map(([name, state, tail, short]) => ['no records, range known: ' + name, async t => {
    const know = short ? 'partial' : state, [total, seen, says, cards] = { none: ['Unknown', 'Unknown', /Nothing is known about this range/, /Unknown for this range/], partial: ['None seen', 'Not in the known part', /The rest is unknown/, /No peers were seen in the part that is known.*No protocols were seen in the part that is known/s], complete: ['0 records', 'Not seen', /fully known/, /No peers were seen\..*No protocols were seen\./s] }[know];
    const body = []; await t.open(); await t.all(); await t.ready(); const answers = quiet(state, tail); t.edit = (op, d, asked) => { if (/query$/.test(op)) body.push(asked.range); if (short && op === 'status') d.retention.detail_seconds = 2400; answers(op, d); }; await t.p.goBack(); await t.ready();
    const say = async () => { assert.equal(await t.p.textContent('.dv-one .fw-total'), total); assert.deepEqual((await t.p.locator('.dv-one dd').allTextContents()).slice(-2), [seen, seen]); assert.match(await t.p.innerText('section[aria-label="Traffic"]'), says); assert.match(await t.text(), cards); if (know !== 'complete') assert.doesNotMatch(await t.text(), /\b0 records|Not seen|fully known/); };
    await say(); for (const side of ['source', 'destination', 'both']) { await t.p.selectOption('#dv-side', side); await say(); }
    const end = Math.floor(X.NOW / MIN) * MIN; assert.equal(body.length, 3); for (const r of body) { assert.equal(Date.parse(r.to_utc), end); if (!short) assert.equal(Date.parse(r.from_utc), end - 60 * MIN); } assert.equal(new URL(t.p.url()).hash, HASH, 'the range stays');
    await t.all(); await t.ready(); assert.match(await t.p.innerText('.dv-list'), { none: /Nothing is known/, partial: /No matching traffic was seen in the part that is known/, complete: /No matching traffic was seen\./ }[know]);
  }]))
};
module.exports = async browser => {
  const queue = [1280, 390].flatMap(width => Object.entries(CASES).map(([name, run]) => [width, name, run])), total = queue.length, failed = [];
  await Promise.all([1, 2, 3, 4].map(async () => { for (let c; (c = queue.shift());) { const t = await visit(browser, c[0]); try { await c[2](t); await t.done(); } catch (e) { failed.push(c[0] + ' px: ' + c[1]); console.error('FAIL ' + c[0] + ' px: ' + c[1] + ': ' + e.message.slice(0, 700)); await t.p.context().close(); } } }));
  console.log(`${total - failed.length} of ${total} access checks passed`); assert.deepEqual(failed, []);
};
if (require.main === module) (async () => { const b = await require('playwright').chromium.launch(); await module.exports(b).finally(() => b.close()); })().catch(() => process.exit(1));
