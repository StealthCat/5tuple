'use strict';
// Run by features/alerts/page_test.go against the real service on loopback TLS. All data and accounts are made up.
const assert = require('node:assert/strict'), { chromium } = require('playwright');
const { ALERTS_URL: origin, ALERTS_ADMIN: admin, ALERTS_VIEWER: viewer } = process.env;
const page = origin + '/features/alerts/live.html';
(async () => {
  const browser = await chromium.launch({ executablePath: process.env.FW_BROWSER, args: ['--no-proxy-server'] });
  const errors = [];
  async function person(name, password) {
    const context = await browser.newContext({ ignoreHTTPSErrors: true }); // the test certificate is self-signed
    const p = await context.newPage();
    p.setDefaultTimeout(6000);
    p.on('request', r => { if (!r.url().startsWith(origin + '/')) errors.push('request outside the service'); });
    p.on('pageerror', e => errors.push(e.message));
    await p.goto(page); await p.waitForFunction(() => /Signed out/.test(document.querySelector('#inbox').innerText));
    const code = await p.evaluate(async b => (await fetch('/api/session', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(b) })).status, { name, password });
    assert.equal(code, 200);
    await p.reload(); await p.waitForSelector('.al-row');
    return p;
  }
  const has = (p, text) => p.waitForFunction(t => document.querySelector('#inbox').innerText.includes(t), text);
  const choose = (p, kind) => p.locator('.al-row', { hasText: kind }).click();
  const ok = text => console.log('ok - ' + text);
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
    await a.selectOption('#al-snooze', '60'); await a.click('[data-key=snooze]'); await has(a, 'Snoozed until'); await a.click('[data-key=unsnooze]'); await has(a, 'Snooze ended'); ok('snooze and end snooze');
    await a.click('[data-key$="a1"]'); await a.waitForFunction(() => /Would have opened 1 alert/.test(document.querySelector('dialog').innerText));
    await a.selectOption('#al-limit', '0.05'); await a.selectOption('#al-hold', '0'); await a.waitForFunction(() => /Would have opened 2 alerts/.test(document.querySelector('dialog').innerText));
    await a.click('dialog .fw-button--primary'); await has(a, 'Limits changed'); ok('preview past data and change the limits');
    await a.click('[data-key=maintenance]'); await a.selectOption('#al-which', { label: 'Source 0002' }); await a.click('dialog .fw-button--primary'); await has(a, 'Maintenance updated'); ok('maintenance');
    await v.evaluate(() => fetch('/api/session', { method: 'DELETE' })); await v.click('[data-key=refresh]'); await has(v, 'Signed out');
    assert.doesNotMatch(await v.textContent('#inbox'), /Source 0/); ok('sign-out clears the page');
    await b.click('[data-key=back]', { force: true }).catch(() => {}); await b.keyboard.press('Escape');
    await b.selectOption('#al-show', 'resolved'); await b.locator('.al-row', { hasText: 'Unusual volume' }).click(); await b.click('[data-key=pivot]');
    await b.waitForURL(/shell\/live\.html#page=overview&minutes=\d+&zone=UTC&end=\d{8}$/); ok('the pivot opens the live overview for that period');
    assert.deepEqual(errors, []);
  } finally { await browser.close(); }
})().catch(e => { console.error(e.message); process.exit(1); });
