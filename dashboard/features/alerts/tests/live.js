'use strict';
// Run by api/alerts/session_test.go against the real service on loopback TLS. All data and accounts are made up.
const assert = require('node:assert/strict'), { chromium } = require('playwright');
const { ALERTS_URL: origin, ALERTS_ADMIN: admin, ALERTS_VIEWER: viewer } = process.env;
const reads = require('../../../account/live/tests/reads.js');
// The real shell, account page, sign-in and alert service. Only the read API is made up, because this test service does not have one.
// Failures are reported by fixed labels only. The texts of Playwright's errors can hold a session cookie.
const errors = [], answers = new Set(); // answers: made-up ones still being prepared
const fail = label => { errors.push(label); process.exitCode = 1; };
process.on('uncaughtException', () => fail('unexpected error')); // rejections too
(async () => {
  const browser = await chromium.launch({ executablePath: process.env.FW_BROWSER, args: ['--no-proxy-server'] });
  async function person(name, password) {
    const context = await browser.newContext({ ignoreHTTPSErrors: true }); // the test certificate is self-signed
    await context.route('**/api/v1/**', route => {
      const answer = (async () => {
        const q = route.request(), signedIn = (await context.request.get(origin + '/api/session')).ok();
        await route.fulfill(signedIn ? { json: reads(new URL(q.url()).pathname, q.postDataJSON(), Date.now()) } : { status: 401, json: { error: 'sign_in_required' } });
      })().catch(() => fail('a made-up answer failed')).finally(() => answers.delete(answer));
      answers.add(answer); return answer;
    });
    const p = await context.newPage();
    p.setDefaultTimeout(6000);
    p.on('request', r => { if (!r.url().startsWith(origin + '/')) fail('request outside the service'); });
    p.on('pageerror', () => fail('error in the page'));
    await p.goto(origin + '/shell/live.html#page=alerts'); await p.getByRole('link', { name: 'Sign in' }).click();
    await p.fill('#username', name); await p.fill('#password', password); await p.press('#password', 'Enter'); await p.waitForURL(/shell\/live\.html/);
    await p.goto(origin + '/shell/live.html#page=alerts&minutes=1440&zone=UTC'); await p.waitForSelector('.al-row');
    return p;
  }
  const has = (p, text) => p.waitForFunction(t => document.querySelector('#alerts').innerText.includes(t), text);
  const choose = (p, kind) => p.locator('.al-row', { hasText: kind }).click();
  let done = 0;
  const ok = text => { done++; console.log('ok - ' + text); };
  // Closing the browser while an answer looks up the session would fail that answer. So let the answers finish, close the pages
  // so that nothing new is asked, and wait once more. With two open, unrouteAll() in Playwright 1.63 releases one when the other ends.
  const idle = async () => { while (answers.size) await Promise.all(answers); };
  const drain = async () => { await idle(); await Promise.all(browser.contexts().flatMap(c => c.pages()).map(p => p.close())); await idle(); };
  try {
    const a = await person('operator', admin), b = await person('operator', admin), v = await person('reader', viewer);
    assert.equal(await a.locator('.al-row').count(), 2); ok('signed-out page shows nothing, signed-in page lists the alerts');
    await choose(v, 'Decoding problems'); await has(v, 'Only an administrator');
    assert.equal(await v.locator('[data-key=acknowledge], [data-key=maintenance], [data-key^=rule-]').count(), 0);
    const forged = await v.evaluate(async () => { const c = AlertClient.create(), x = (await c.alerts()).data.incidents.find(x => x.phase === 'active'); return [await c.act({ id: x.id, revision: x.revision, action: 'acknowledge' }), (await c.alerts()).data.incidents.find(y => y.id === x.id).phase]; });
    assert.deepEqual(forged, [{ ok: false, kind: 'denied', retryAfter: null }, 'active']); ok('the service refuses a forged viewer action');
    await choose(a, 'Decoding problems'); await choose(b, 'Decoding problems');
    await a.click('[data-key=acknowledge]'); await has(a, 'stays open until it recovers');
    await b.click('[data-key=acknowledge]'); await has(b, 'changed before your action'); await has(b, 'Acknowledged'); ok('the second of two administrators is told, and nothing is applied twice');
    await a.selectOption('#al-snooze', '60'); await a.click('[data-key=snooze]'); await has(a, 'Snoozed until'); await a.click('[data-key=unsnooze]'); await has(a, 'Snooze ended');
    await a.waitForFunction(() => document.activeElement.dataset.key === 'heading'); ok('snooze and end snooze');
    // By its whole key. Alert ids are random, and one that ends in a1 would come first.
    await a.click(`[data-key="rule-${'0'.repeat(30)}a1"]`); await a.waitForFunction(() => /Would have opened 1 alert/.test(document.querySelector('#al-dialog').innerText));
    await a.selectOption('#al-limit', '0.05'); await a.selectOption('#al-hold', '0'); await a.waitForFunction(() => /Would have opened 2 alerts/.test(document.querySelector('#al-dialog').innerText));
    await a.click('#al-dialog .fw-button--primary'); await has(a, 'Limits changed'); ok('preview past data and change the limits');
    await a.click('[data-key=maintenance]'); await a.selectOption('#al-which', { label: 'Source 0002' }); await a.click('#al-dialog .fw-button--primary'); await has(a, 'Maintenance updated'); ok('maintenance');
    const account = await v.context().newPage(); await account.goto(origin + '/account/live/index.html'); await account.click('#leave');
    await v.getByRole('link', { name: 'Sign in' }).waitFor(); assert.doesNotMatch(await v.content(), /Source 0|Decoding/); ok('sign-out in another tab clears the page');
    await b.click('[data-key=back]', { force: true }).catch(() => {}); await b.keyboard.press('Escape');
    await b.selectOption('#al-show', 'resolved'); await b.locator('.al-row', { hasText: 'Unusual volume' }).click(); await b.click('[data-key=pivot]');
    await b.waitForURL(/shell\/live\.html#page=overview&minutes=\d+&zone=UTC&end=\d{8}$/); await b.waitForSelector('#overview:not([hidden])'); assert.equal(await b.textContent('#alerts'), ''); ok('the pivot opens the live overview for that period');
  } catch (e) {
    errors.unshift(`failed after ${done} of 8 steps: ${{ AssertionError: 'wrong result', TimeoutError: 'timeout' }[e?.name] ?? 'error'}, line ${/live\.js:(\d+)/.exec(e?.stack)?.[1] ?? 'unknown'}`); // first, before what it led to
    process.exitCode = 1;
  }
  await drain().catch(() => fail('open answers or pages did not finish'));
  await browser.close().catch(() => fail('the browser did not close'));
})().catch(() => fail('the browser did not start')).finally(() => { for (const label of new Set(errors)) console.error(label); process.exit(); });
