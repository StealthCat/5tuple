'use strict';
// Entry point: preview.html from disk, with made-up answers. --update refreshes the screenshots.
const { chromium } = require('playwright'), assert = require('node:assert/strict'), path = require('node:path'), fs = require('node:fs');
const url = require('node:url').pathToFileURL(path.resolve(__dirname, '../preview.html')).href, shots = process.argv.includes('--update') && path.resolve(__dirname, '../screenshots');
if (shots) fs.mkdirSync(shots, { recursive: true });
const PRIVATE = /example\.test|192\.0\.2|203\.0/, checks = [], check = (name, run, options) => checks.push([name, run, options]);
const TITLES = { no_answers: 'No answers recorded', timeline: 'No answers recorded', timeline_cut: 'No answers recorded', timeline_empty: 'No lookups seen', client_unknown: 'May be several devices', reassigned: 'Address changed device', incomplete: 'Not enough history',
  none: 'No lookups seen', blocked_only: 'Only blocked lookups', time_unknown: 'Start time not reported', unmatched: 'No name fits', ambiguous: 'Several names fit', consistent: 'One name fits', no_source: 'No supported read-only source', unavailable: 'could not be loaded',
  disabled: 'switched off', forbidden: 'not available to you', signed_out: 'Sign in' };
const text = p => p.innerText('#dns'), show = (p, r) => p.evaluate(x => view.show(x), typeof r === 'string' ? { name: r } : r), rows = p => p.locator('#dns tbody tr').count();

for (const width of [320, 390, 1280]) for (const theme of ['dark', 'oxblood', 'light', 'system']) check(`every case at ${width} px, ${theme}`, async p => {
  await p.evaluate(t => FlowUI.setTheme(t), theme); assert.equal(await p.evaluate(() => document.documentElement.dataset.theme ?? 'system'), theme);
  assert.deepEqual(await p.locator('#case option').evaluateAll(o => o.map(x => x.value).sort()), Object.keys(TITLES).sort());
  for (const [name, title] of Object.entries(TITLES)) {
    await p.selectOption('#case', name); await p.waitForFunction(t => document.getElementById('dns').innerText.includes(t), title, { timeout: 2000 });
    const t = await text(p), named = await p.locator('#dns li').allInnerTexts();
    assert.ok(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth), name + ' scrolls sideways');
    assert.equal(await p.getByRole('button', { name: 'Try again' }).count(), name === 'unavailable' ? 1 : 0, name);
    assert.deepEqual(named, name === 'consistent' ? ['www.example.test'] : name === 'ambiguous' ? ['cdn.example.test', 'www.example.test'] : [], name + ' names');
    assert.equal(t.includes('Cut off'), ['timeline_cut', 'incomplete'].includes(name), name); assert.equal(t.includes('Gap:'), name === 'timeline_cut', name);
    if (await rows(p)) { assert.match(t, /not that the device connected/); assert.equal(await p.getByRole('row').count(), await rows(p) + 1); assert.equal(await p.getByRole('rowheader').count(), await rows(p)); }
    if (shots && theme === 'dark' && width !== 320 && ['no_answers', 'timeline_cut', 'ambiguous'].includes(name)) await p.screenshot({ path: path.join(shots, `${name}-${width}.png`), fullPage: true });
  }
}, { width });
check('the timeline says when, filters by keyboard and never names a flow', async p => {
  await show(p, 'timeline'); const t = await text(p); assert.match(t, /2026-07-01 11:00:00 to 2026-07-01 12:00:00 UTC/); assert.match(t, /3 of 3 lookups/); assert.match(t, /not confirmed as one device/); assert.doesNotMatch(t, /One name|No name/);
  await p.getByLabel('Name contains').focus(); await p.keyboard.type('ADS'); assert.match(await text(p), /1 of 3/); await p.getByLabel('Name contains').fill('');
  await p.keyboard.press('Tab'); await p.keyboard.type('Blocked'); assert.equal(await rows(p), 1); assert.match(await p.innerText('#dns tbody'), /Blocked · On a block list/);
  await p.getByLabel('Type').selectOption('A'); assert.match(await text(p), /1 of 3/);
});
check('a type that was not reported is its own choice, by keyboard', async p => {
  const row = (name, type) => ({ time_utc: '2026-07-01T12:00:00Z', name, type, decision: 'allowed', reason: 'not_listed', answer: 'not_recorded' }), names = () => p.locator('#dns tbody th').allInnerTexts();
  await show(p, { data: { state: 'ready', events: [row('none.test', ''), row('four.test', 'A'), row('six.test', 'AAAA')] } });
  for (const [key, want] of [['Not', ['none.test']], ['All', ['none.test', 'four.test', 'six.test']], ['A', ['four.test']]]) {
    const pick = p.getByLabel('Type'); await pick.focus();
    await p.keyboard.press('Home'); for (let i = 0; i < 4 && !(await pick.evaluate(s => s.selectedOptions[0].textContent)).split(' ').includes(key); i++) await p.keyboard.press('ArrowDown');
    assert.deepEqual(await names(), want, key);
  }
  await p.keyboard.press('Home'); assert.equal((await names()).length, 3);
});
check('a filter cannot make a result look certain', async p => {
  await show(p, 'ambiguous'); await p.getByLabel('Name contains').fill('www'); assert.equal(await rows(p), 1); assert.match(await text(p), /Several names fit/); assert.equal(await p.locator('#dns li').count(), 2);
});
check('a gap with nothing listed is not "no lookups"', async p => {
  await show(p, { data: { state: 'ready', gap: true, truncated: false, events: [] } }); assert.match(await text(p), /Not enough history/); assert.match(await text(p), /Gap:/); assert.doesNotMatch(await text(p), /No lookups seen/);
});
check('leaving, a newer request and closing the page cancel and drop late answers', async p => {
  await p.evaluate(() => { view.show({ name: 'consistent', hold: true }); view.leave(); release(); }); await p.waitForTimeout(50); assert.equal((await text(p)).trim(), ''); assert.equal(await p.evaluate(() => calls.at(-1).aborted), true);
  await p.evaluate(() => { view.show({ name: 'consistent', hold: true }); const old = release; view.show({ name: 'none' }); old(); }); await p.waitForTimeout(50); assert.match(await text(p), /No lookups seen/); assert.doesNotMatch(await text(p), /www/);
  for (const end of ['view.leave()', "dispatchEvent(new PageTransitionEvent('pagehide'))"]) {
    await show(p, 'consistent'); assert.match(await text(p), /www/); await p.evaluate(end); assert.doesNotMatch(await p.evaluate(() => document.documentElement.innerHTML), PRIVATE, end);
  }
});
check('a session that ends on retry leaves nothing behind', async p => {
  await show(p, 'consistent'); await show(p, 'signed_out'); assert.doesNotMatch(await p.evaluate(() => document.documentElement.innerHTML), PRIVATE);
});
check('failure, retry by keyboard, hostile and unknown values', async p => {
  await show(p, { fail: true }); const before = await p.evaluate(() => calls.length); await p.getByRole('button', { name: 'Try again' }).focus(); await p.keyboard.press('Enter');
  await p.waitForFunction(n => calls.length === n + 1 && !document.querySelector('#dns[aria-busy]'), before); assert.equal(await p.evaluate(() => document.activeElement.textContent), 'DNS lookups');
  await show(p, { data: { state: 'ready', link: 'new', events: [{ time_utc: '2026-07-01T12:00:00Z', name: '<img src=x onerror=alert(1)>', type: 'A', decision: 'constructor', reason: 'toString', answer: '?' }] } });
  assert.equal(await p.locator('#dns img').count(), 0); assert.match(await text(p), /Other · Other/); assert.match(await text(p), /Not enough history/);
  await show(p, { data: null }); assert.match(await text(p), /could not be loaded/);
});

(async () => {
  const browser = await chromium.launch(); let failed = 0;
  for (const [name, run, { width = 1280 } = {}] of checks) {
    const c = await browser.newContext({ viewport: { width, height: 900 }, offline: true, reducedMotion: 'reduce', deviceScaleFactor: shots ? 2 : 1 }), p = await c.newPage(), problems = [];
    c.setDefaultTimeout(8000); p.on('pageerror', e => problems.push(e.message)); p.on('console', m => problems.push(m.text())); p.on('dialog', d => { problems.push('dialog'); d.dismiss(); });
    p.on('request', r => { if (!r.url().startsWith('file:')) problems.push('request to ' + r.url()); });
    await p.addInitScript(() => { window.calls = []; window.previewRead = (r, signal) => { calls.push(signal); const a = r.data !== undefined ? r.data : ANSWERS[r.name] ?? { state: r.name };
      return r.hold ? new Promise(done => { window.release = () => done(a); }) : r.fail ? Promise.reject(new Error('x')) : Promise.resolve(a); }; });
    try {
      await p.goto(url); await p.waitForSelector('#dns h2'); await run(p); assert.deepEqual(problems, []);
      assert.doesNotMatch(await p.evaluate(() => JSON.stringify([location.href, history.state, document.title, { ...localStorage }, { ...sessionStorage }])), PRIVATE, 'stored');
      console.log('ok - ' + name);
    } catch (e) { failed++; console.error('FAIL - ' + name + '\n' + (e.stack || e)); }
    await c.close();
  }
  await browser.close(); console.log(`${checks.length - failed} of ${checks.length} browser checks passed`); process.exitCode = failed ? 1 : 0;
})();
