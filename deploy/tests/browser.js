// Signs in and out the way a person does. Started by run.py --browser.
// usage: browser.js ORIGIN summary|detail RECORDS API_CONTAINER
const { chromium } = require('playwright'), { execFileSync } = require('node:child_process');
const [origin, mode, records, api] = process.argv.slice(2), detail = mode === 'detail';
const login = origin + '/account/live/index.html', overview = origin + '/shell/live.html', password = 'synthetic-password-0001';
let failed = 0;
const same = (what, got, want) => {
  const ok = JSON.stringify(got) === JSON.stringify(want);
  failed += !ok;
  console.log(`${ok ? 'ok  ' : 'FAIL'} browser ${mode} ${what}${ok ? '' : `: ${JSON.stringify(got)}, expected ${JSON.stringify(want)}`}`);
};
const until = async (test, ms = 10000) => {
  for (const end = Date.now() + ms; Date.now() < end; await new Promise(r => setTimeout(r, 50))) if (await test().catch(() => false)) return true;
  return false;
};
const must = async (what, test) => { if (!await until(test)) throw new Error('never confirmed: ' + what); }; // the steps after it would prove nothing

(async () => {
  const browser = await chromium.launch(), errors = [], outside = [];
  const open = async () => {
    const context = await browser.newContext({ ignoreHTTPSErrors: true }); // the synthetic CA is not installed here; run.py verifies it
    context.on('page', p => {
      p.on('pageerror', e => errors.push(e.message));
      p.on('console', m => m.type() === 'error' && !/Failed to load resource/.test(m.text()) && errors.push(m.text().slice(0, 200)));
      p.on('request', r => r.url().startsWith(origin + '/') || outside.push(r.url().slice(0, 80)));
    });
    return context;
  };
  const context = await open(), page = await context.newPage(), title = t => until(async () => await page.innerText('#title') === t);
  const text = () => page.innerText('main'), totals = async () => /decoded records/.test(await text());
  const enter = async word => { await page.fill('#username', 'admin'); await page.fill('#password', word); await page.press('#password', 'Enter'); };
  const has = (n, t) => new RegExp(`(^|\\D)${Number(n).toLocaleString('en-US')} decoded records`).test(t);

  await page.goto(origin + '/');
  same('start page is the overview and asks to sign in', [page.url().startsWith(overview), await until(async () => /Sign in/.test(await text())), await totals()], [true, true, false]);
  await page.locator('main').getByRole('link', { name: 'Sign in' }).first().click();
  same('its link opens the real sign-in page', [await title('Sign in'), page.url().split(/[?#]/)[0]], [true, login]);
  await enter('wrong-password-000');
  same('wrong password', [await until(async () => /username or password is not right/.test(await text())), (await context.cookies()).length], [true, 0]);
  await enter(password);
  await page.waitForURL(overview + '**');
  same(`overview shows ${records} records`, await until(async () => has(records, await text())), true);
  const c = (await context.cookies())[0];
  same('cookie', [c.name.startsWith('__Host-'), c.secure, c.httpOnly, c.sameSite], [true, true, true, 'Strict']);

  await page.locator('.fw-header').getByRole('link', { name: 'Account' }).click();
  same('the Account link opens the account page', [await title('Signed in'), page.url().split(/[?#]/)[0], await page.innerText('#name'), await page.innerText('#detail')],
    [true, login, 'admin', detail ? 'Available' : 'Not available']);
  await page.click('#leave');
  same('sign out', [await until(async () => /You are signed out/.test(await text())), (await context.cookies()).length], [true, 0]);
  await page.goBack();
  await page.waitForTimeout(1000);
  same('Back shows no totals', await totals(), false);

  await page.goto(login);
  await title('Sign in');
  await enter(password);
  await page.waitForURL(overview + '**');
  same('sign in again', await until(totals), true);

  // Nobody is there: from here on no click, no key, and no reload by this script. Every tab opens the account page first, so that Back
  // has a known place to go. Then a restart of the API ends the session. Four kinds of tab, for each page that shows private data:
  //   paused     shows its data and has to notice by itself
  //   early      gets its held answer after the session has ended, but before it notices
  //   cancelled  notices first, so the browser cancels its request
  //   late       the same, but the request cannot be cancelled and the old page is kept, so the answer does arrive after clearing
  const views = [{ view: 'overview', hash: '', ask: '/api/v1/windows/query', shows: t => has(records, t) }], tabs = [];
  if (detail) views.push({ view: 'investigation', hash: '#page=investigate', ask: '/api/v1/flows/query', shows: t => t.includes('192.0.2.66') });
  const DATA = /\/api\/v1\/\w+\/query$/, settle = ms => new Promise(r => setTimeout(r, ms)), gate = () => { let open; return { done: new Promise(go => { open = go; }), open: () => open() }; };
  const visit = async (v, kind, account = true) => {
    const t = { ...v, kind, name: `${v.view}, ${kind}`, page: await context.newPage(), held: [], data: [], active: false, looks: 0, reloads: 0, gate: gate() }, p = t.page;
    t.private = async () => v.shows(await p.innerText('body')) || v.shows(await p.content()); // rendered, or only in the document
    p.on('request', r => { if (r.url().endsWith('/api/session/activity')) t.active = true; });
    p.on('response', r => { if (DATA.test(r.url()) && r.status() === 200) t.data.push(r.request()); if (r.url().endsWith('/api/session') && r.status() === 200) t.looks++; });
    p.on('requestfailed', r => { const h = t.held.find(x => x.request === r); if (h) Object.assign(h, { end: r.failure().errorText, at: Date.now() }); });
    p.on('requestfinished', r => { const h = t.held.find(x => x.request === r); if (h) h.end = 'finished'; });
    if (account) { await p.goto(login); await must(`${t.name}: signed-in account page`, async () => await p.innerText('#title') === 'Signed in' && await p.isVisible('#account')); }
    if (kind === 'late') await p.addInitScript(ask => {
      const ours = window.fetch;
      window.got = [];
      window.fetch = (url, o) => url !== ask ? ours(url, o) : ours(url, { ...o, signal: undefined }).then(r => {
        const json = r.json.bind(r);
        r.json = async () => { const d = await json(); window.got.push(JSON.stringify(d)); return d; };
        return r;
      });
    }, v.ask);
    if (['early', 'cancelled', 'late'].includes(kind)) await p.route('**' + v.ask, async r => {
      const h = { request: r.request(), since: Date.now() };
      t.held.push(h);
      const answer = await r.fetch();
      Object.assign(h, { status: answer.status(), text: await answer.text() });
      await t.gate.done;
      await r.fulfill({ response: answer }).catch(() => { h.refused = true; }); // the page no longer wants it
    });
    await p.goto(overview + v.hash);
    tabs.push(t);
    return t;
  };
  // What the page says, in words that only its signed-out state has
  const state = async p => {
    const at = p.url().split(/[?#]/)[0];
    if (at === login) return ['account', await p.innerText('#title'), await p.isVisible('#login'), await p.textContent('#name')];
    if (at !== overview) return [at];
    return ['shell', await p.locator('main').getByRole('link', { name: 'Sign in' }).first().isVisible() || /Sign in again|Sign in to/.test(await p.innerText('main'))];
  };
  const ACCOUNT = ['account', 'Sign in', true, ''], SHELL = ['shell', true], equal = (a, b) => JSON.stringify(a) === JSON.stringify(b);
  // One step in the history. Nothing is caught, so a navigation that fails stops the journey.
  const step = async (t, way, want) => {
    const p = t.page, from = p.url();
    await p.evaluate(() => { window.before = true; });
    const answer = await p[way]();
    await until(async () => equal(await state(p), want));
    await settle(1000); // not until the network is idle: the browser counts an unread 401 as open for 15 s
    return [p.url() !== from, answer?.status() ?? null, !await p.evaluate(() => window.before), await state(p), await t.private(), t.active];
  };

  for (const v of views) {
    const t = await visit(v, 'paused');
    await until(t.private);
    await t.page.evaluate(() => document.getElementById('toggle').click());
    await until(async () => await t.page.innerText('#toggle') === 'Resume');
    await until(t.private);
    same(`${t.name}: shows its data`, [await t.page.innerText('#toggle'), await t.private()], ['Resume', true]);
    v.hash = new URL(t.page.url()).hash; // the other tabs open on this fixed range, because a live one also asks by itself
  }
  const told = await visit(views[0], 'told'); // control: the session seems to go on
  await until(told.private);
  await until(async () => told.looks > 0);
  const session = await (await context.request.get(origin + '/api/session')).text();
  await told.page.route('**/api/session', r => r.fulfill({ status: 200, contentType: 'application/json', body: session }));
  const stray = await visit(views[0], 'stray', false); // control: no account page before it
  for (const v of views) for (const kind of ['early', 'cancelled', 'late']) { // one after another, because one account may ask for details only once at a time
    const t = await visit(v, kind);
    const held = await until(async () => t.looks > 0 && t.held.length > 0 && t.held.every(h => h.text));
    same(`${t.name}: a 200 with data is held`, [held, t.held.every(h => h.status === 200 && h.text.length > 200), t.held.some(h => h.end), await t.private()], [true, true, false, false]);
  }
  await settle(300);
  const shell = u => u.href.split(/[?#]/)[0] === overview;
  for (const t of tabs) {
    await t.page.evaluate(() => { window.before = true; });
    t.active = false; t.looks = 0; t.data.length = 0;
    if (t.kind === 'late') await t.page.route(shell, r => { t.reloads++; return r.fulfill({ status: 204 }); }); // no new page, so the old one stays
  }
  execFileSync('docker', ['restart', '-t', '2', api]);
  await must('401 after the session ended', async () => (await context.request.get(origin + '/api/v1/status')).status() === 401);
  const ended = Date.now(), of = kind => tabs.filter(t => t.kind === kind), old = t => t.page.evaluate(() => !!window.before);

  for (const t of of('early')) t.gate.open();
  for (const t of of('early')) {
    await until(async () => t.held.every(h => h.end) && t.shows(await t.page.innerText('main')));
    same(`${t.name}: the answer arrives before the tab notices, and is shown`, [t.held.every(h => h.end === 'finished' && !h.refused), t.shows(await t.page.innerText('main')), await old(t)], [true, true, true]);
  }
  // A tab looks at its session every 30 s and when it comes back into view. The second keeps this within the page's 15 s for a request.
  for (const t of of('cancelled')) Object.assign(t, { open: t.held.every(h => !h.end), back: Date.now() });
  for (const t of [...of('cancelled'), ...of('late')]) await t.page.evaluate(() => { document.dispatchEvent(new Event('visibilitychange')); });
  for (const t of of('cancelled')) {
    await until(async () => t.held.every(h => h.end));
    // The browser gives the same reason for both, so the age at the moment it ended decides: well below the page's 15 s limit.
    const wrong = t.held.filter(h => !(h.at >= t.back && h.at - h.since < 10000)).map(h => h.at ? `${h.at - h.since} ms old` : 'still open');
    same(`${t.name}: clearing cancels the request, not its time limit`, [t.open, [...new Set(t.held.map(h => h.end))], wrong], [true, ['net::ERR_ABORTED'], []]);
    t.gate.open();
  }
  for (const t of of('late')) {
    const wiped = await until(async () => await t.page.evaluate(() => ['overview', 'flows'].every(id => document.getElementById(id).hidden)));
    await until(async () => t.reloads > 0);
    const waiting = t.reloads > 0 && t.held.every(h => !h.end);
    t.gate.open();
    await until(async () => t.held.every(h => h.end) && await t.page.evaluate(() => window.got.length) === t.held.length);
    await settle(500);
    const got = await t.page.evaluate(() => window.got), sent = t.held.map(h => JSON.stringify(JSON.parse(h.text)));
    same(`${t.name}: the answer arrives after clearing, and is not shown`, [wiped, waiting, equal(got.sort(), sent.sort()), await old(t), await t.private()], [true, true, true, true, false]);
    await t.page.unroute(shell);
    await t.page.reload();
  }
  const mine = tabs.filter(t => t !== told && t !== stray);
  await Promise.all([...mine, stray].map(async t => { await until(async () => equal(await state(t.page), SHELL) && !await old(t), 75000); t.after = Math.round((Date.now() - ended) / 1000); }));
  for (const t of mine) same(`${t.name}: cleared and signed out, with nobody active`, [await state(t.page), await old(t), await t.private(), t.active], [SHELL, false, false, false]);
  console.log(`     browser ${mode} tabs cleared within ${Math.max(...mine.map(t => t.after))} s`);
  await until(async () => told.looks > 0, 40000);
  same('control: a tab that is told its session goes on keeps its data', [told.looks > 0, await told.private(), await old(told)], [true, true, true]);
  await told.page.close();

  const walks = await Promise.all(mine.map(async t => {
    const paused = t.kind === 'paused', walk = []; // pausing added an entry of its own
    const go = async (where, way, want, fresh) => walk.push([`${way === 'goBack' ? 'Back' : 'Forward'} to ${where}`, await step(t, way, want), [true, fresh ? 200 : null, fresh, want, false, false]]);
    if (paused) await go('the entry before the pause', 'goBack', SHELL, false);
    await go('the account page', 'goBack', ACCOUNT, true);
    await go('the shell', 'goForward', SHELL, true);
    if (paused) await go('the paused entry', 'goForward', SHELL, false);
    return walk;
  }));
  // Data and activity are judged last, after every tab has finished its walk
  walks.forEach((walk, i) => walk.push(['no other data answer since the session ended', [mine[i].data.filter(r => !mine[i].held.some(h => h.request === r)).length, mine[i].active], [0, false]]));
  walks.forEach((walk, i) => walk.forEach(([what, got, want]) => same(`${mine[i].name}: ${what}`, got, want)));
  await stray.page.goBack();
  same('control: without the account page Back leads nowhere, which the steps above refuse', [stray.page.url(), equal(await state(stray.page), ACCOUNT)], ['about:blank', false]);
  same('page errors', errors, []);
  same('requests to other places', outside, []);
  await browser.close();
  process.exit(failed ? 1 : 0);
})().catch(e => { console.log('FAIL browser', mode, e.message); process.exit(1); });
