'use strict';
const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { spawn } = require('node:child_process');
const { createInterface } = require('node:readline');
const { chromium } = require('playwright');

(async () => {
  const browser = await chromium.launch({ executablePath: process.env.FW_BROWSER });
  const bridge = spawn('go', ['run', './features/saved-views/testdata'], {
    cwd: path.resolve(__dirname, '../../../..'), windowsHide: true, stdio: ['pipe', 'pipe', 'inherit'],
    env: { ...process.env, GOPROXY: 'off', GOTOOLCHAIN: 'local' }
  });
  const pending = [];
  createInterface({ input: bridge.stdout }).on('line', line => pending.shift()(JSON.parse(line)));
  let user = 'alpha';
  const problems = [];
  try {
    const page = await browser.newPage({ offline: true, reducedMotion: 'reduce' });
    page.setDefaultTimeout(4500);
    page.on('request', r => { if (!r.url().startsWith('file:')) problems.push('unexpected request'); });
    page.on('pageerror', e => problems.push(e.message));
    page.on('console', m => { if (/192\.0\.2|Morning check/.test(m.text())) problems.push('leak'); });
    page.on('dialog', dialog => dialog.accept());
    await page.exposeFunction('fixtureCommand', command => new Promise(resolve => {
      pending.push(resolve);
      bridge.stdin.write(JSON.stringify({ user, command }) + '\n');
    }));
    const url = pathToFileURL(path.join(__dirname, 'preview.html')).href;
    const byName = name => page.getByRole('button', { name, exact: true });
    const click = name => byName(name).click();
    const wait = text => page.getByRole('status').filter({ hasText: text }).waitFor();
    const name = page.getByLabel('View name');
    async function save() {
      await name.fill('Morning check');
      await name.press('Enter');
      await wait('Private view saved');
      return page.getByText('Private link').getAttribute('href');
    }
    async function clean() {
      const state = await page.evaluate(() => JSON.stringify([location.href, history.state, document.title, { ...localStorage }, { ...sessionStorage }]));
      assert.doesNotMatch(state, /192\.0\.2|address|vlan|Morning|src_addr|2026-12/);
    }
    await page.goto(url); await wait('Only you');
    await page.getByRole('combobox', { name: 'Time' }).selectOption('fixed');
    await page.getByLabel('Protocol', { exact: true }).check();
    const link = await save();
    assert.match(link, /^#saved=[a-f0-9]{32}$/);
    await click('Reset');
    await page.getByText('Private link').click();
    await wait('View restored');
    assert.equal(await page.evaluate(() => selection.end_utc), '2026-12-01T14:00:00Z');
    assert.deepEqual(await page.evaluate(() => selection.filter.vlan), [0]);
    assert.ok(await page.getByLabel('Protocol', { exact: true }).isChecked());
    await clean();
    await click('Compare'); await wait('Comparison complete');
    assert.match(await page.innerText('.sv-stats'), /\+3,300/);
    assert.match(await page.innerText('.sv-stats'), /\+27.50%/);
    for (const width of [1366, 390, 320]) {
      await page.setViewportSize({ width, height: 900 });
      await page.emulateMedia({ colorScheme: width === 1366 ? 'light' : 'dark' });
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'overflow ' + width);
      if (process.argv.includes('--update') && width !== 320) {
        await page.evaluate(() => document.activeElement.blur());
        await page.screenshot({ path: path.join(__dirname, '../screenshots', width + '.png'), fullPage: true });
      }
    }
    await click('Rename'); await name.fill('Updated'); await click('Save name'); await wait('Name updated');
    await page.getByRole('heading', { name: 'Updated' }).waitFor();
    user = 'beta'; await page.reload(); await wait('View unavailable');
    assert.doesNotMatch(await page.innerText('body'), /Updated|192\.0/);
    await click('My views'); await wait('Only you');
    const other = await save();
    assert.notEqual(link, other);
    await click('Open'); await wait('View restored');
    assert.equal(await page.evaluate(() => selection.end_utc), null);
    await click('Delete'); await wait('View deleted');
    await page.goto(url + other); await wait('View unavailable');
    user = 'alpha'; await page.goto(url + link); await wait('View restored');
    await page.evaluate(() => { held = new Promise(resolve => { window.release = resolve; }); });
    await click('Compare'); await page.waitForFunction(() => held === null && lastSignal);
    await page.evaluate(() => { epoch++; handoff.clear(); window.release(); });
    assert.ok(await page.evaluate(() => lastSignal.aborted));
    assert.equal(await page.locator('.sv-stats').count(), 0);
    assert.deepEqual(await page.evaluate(() => selection.filter), {});
    await page.reload(); await wait('View restored');
    await page.evaluate(() => { held = new Promise(resolve => { window.release = resolve; }); });
    await click('Compare'); await page.waitForFunction(() => held === null && lastSignal);
    await page.evaluate(() => { epoch++; window.release(); });
    await wait('Check your access');
    assert.equal(await page.locator('.sv-stats').count(), 0);
    assert.deepEqual(await page.evaluate(() => selection.filter), {});
    await page.goto(url + link); await wait('View restored');
    user = 'revoked';
    await click('Compare'); await wait('Check your access');
    assert.doesNotMatch(await page.innerText('body'), /Updated|Morning check|192\.0/);
    assert.deepEqual(await page.evaluate(() => selection.filter), {});
    await clean();
    assert.deepEqual(problems, []);
    console.log('Passed offline saved views with two owners, link, reset, rename, delete, comparison, revocation and reflow.');
  } finally {
    bridge.stdin.end();
    await browser.close();
  }
})().catch(e => { console.error(e); process.exitCode = 1; });
