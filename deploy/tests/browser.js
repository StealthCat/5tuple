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

  // Nobody is there: from here on no click, no key and no reload. One tab is paused and shows its data, another still waits for an
  // answer. A restart of the API ends its sessions, and the pages have to notice by themselves.
  const views = [{ what: 'overview', url: overview, ask: '**/api/v1/windows/query', secret: /decoded records/, page }], tabs = [];
  if (detail) views.push({ what: 'investigation', url: overview + '#page=investigate', ask: '**/api/v1/flows/query', secret: /192\.0\.2\.66/, page: await context.newPage() });
  for (const v of views) {
    const late = await context.newPage(), watch = (what, page) => {
      const tab = { what: v.what + ', ' + what, page, holds: async () => v.secret.test(await page.content()) };
      page.on('request', r => { if (r.url().endsWith('/api/session/activity')) tab.active = true; });
      tabs.push(tab);
      return tab;
    };
    const paused = watch('paused', v.page), waiting = watch('waiting', late);
    if (v.page !== page) await v.page.goto(v.url);
    await until(paused.holds);
    await v.page.evaluate(() => document.getElementById('toggle').click());
    await until(async () => await v.page.innerText('#toggle') === 'Resume');
    same(`${v.what}: a paused tab shows its data`, [await until(paused.holds), await v.page.innerText('#toggle')], [true, 'Resume']);
    await late.route(v.ask, async r => {
      const answer = await r.fetch();
      await new Promise(go => { waiting.release = go; waiting.status = answer.status(); });
      await r.fulfill({ response: answer }).catch(() => {});
    });
    await late.goto(v.url);
    same(`${v.what}: another tab waits for its answer`, [await until(async () => !!waiting.release), waiting.status, await waiting.holds()], [true, 200, false]);
  }
  for (const t of tabs) await t.page.evaluate(() => { window.before = true; });
  execFileSync('docker', ['restart', '-t', '2', api]);
  const start = Date.now();
  await Promise.all(tabs.map(async t => {
    const cleared = await until(async () => /Sign in/.test(await t.page.innerText('main')) && !await t.page.evaluate(() => window.before), 75000);
    same(`${t.what}: clears by itself when the session has ended`, [cleared, await t.holds(), !!t.active], [true, false, false]);
    console.log(`     browser ${mode} ${t.what}: after ${Math.round((Date.now() - start) / 1000)} s`);
    t.release?.();
    const after = [];
    for (const way of [null, 'goBack', 'goForward']) {
      if (way) await t.page[way]({ waitUntil: 'commit' }).catch(() => {});
      await t.page.waitForTimeout(700);
      after.push(await t.holds());
    }
    same(`${t.what}: nothing returns later, with Back or with Forward`, after, [false, false, false]);
  }));
  same('page errors', errors, []);
  same('requests to other places', outside, []);
  await browser.close();
  process.exit(failed ? 1 : 0);
})().catch(e => { console.log('FAIL browser', mode, e.message); process.exit(1); });
