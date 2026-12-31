'use strict';
const { chromium } = require('playwright');
const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const fs = require('node:fs');
const root = path.join(__dirname, '..');
const url = pathToFileURL(path.join(root, 'index.html')).href;
const good = fs.readFileSync(path.join(root, '../tests/fixtures/fractional-interval.jsonl'), 'utf8');
const file = body => ({ name: 'TEST-ONLY.jsonl', mimeType: 'application/json', buffer: Buffer.from(body) });

(async () => {
  const browser = await chromium.launch({ executablePath: process.env.FW_BROWSER });
  try {
    const page = await browser.newPage({ offline: true, reducedMotion: 'reduce', colorScheme: 'light' });
    page.setDefaultTimeout(4000);
    const errors = [];
    page.on('pageerror', e => errors.push(e.message));
    page.on('console', m => { if (m.type() === 'error') errors.push(m.text()); });
    page.on('request', r => { if (!r.url().startsWith('file:')) errors.push('external request'); });
    await page.clock.setFixedTime(new Date('2026-12-01T14:00:00Z'));
    await page.goto(url);
    const key = k => page.keyboard.press(k);
    const focus = id => page.waitForFunction(id => document.activeElement.id === id, id);
    const text = id => page.textContent('#' + id);
    const mode = name => page.waitForFunction(n => document.querySelector('#source').textContent === n, name);
    async function capture(width, name) {
      await page.setViewportSize({ width, height: 844 });
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      if (process.env.UPDATE_SCREENSHOTS === '1' && name) {
        await page.screenshot({ fullPage: true, path: path.join(root, 'screenshots', name + '.png') });
      }
    }
    await capture(1440, 'demo');
    await capture(320);
    await capture(360, 'phone');
    await capture(768);
    for (let i = 0; i < 2; i++) {
      if (!i) await key('Tab');
      await focus('help');
      await key('Enter');
      await page.waitForSelector('#guide[open]');
      await page.evaluate(() => {
        window.closedGuide = new Promise(resolve => document.querySelector('#guide').addEventListener('close', () => resolve(true), { once: true }));
      });
      await key('Escape');
      await page.evaluate(() => window.closedGuide);
      await focus('help');
    }
    await key('Tab');
    await key('Tab');
    await focus('file');
    const chooser = page.waitForEvent('filechooser');
    await key('Enter');
    await (await chooser).setFiles(file(good));
    await mode('Local file');
    const previous = await text('metrics');
    await key('Tab');
    await key('Tab');
    await focus('replace');
    const replacement = page.waitForEvent('filechooser');
    await key('Enter');
    await (await replacement).setFiles(file(good + '\nTEST-ONLY'));
    await page.waitForSelector('#failure');
    assert.equal(await text('metrics'), previous);
    assert.equal(await text('source'), 'Local file');
    assert.doesNotMatch(await page.content(), /TEST-ONLY/);
    await capture(1440, 'failed-import');
    await page.setInputFiles('#input', file(good));
    await page.waitForSelector('#failure', { state: 'hidden' });
    await page.waitForFunction(() => !document.querySelector('#file-label').textContent.includes('Checking'));
    await page.click('#demo');
    await mode('Synthetic demo');
    await page.click('#file');
    assert.equal(await text('metrics'), previous);
    await page.click('#live');
    await mode('Live source · Simulated');
    for (const [value, label] of Object.entries({
      empty: 'No data yet', idle: 'No datagrams', pending: 'Waiting for a template',
      blocked: 'Sender rejected', stale: 'Stale source', healthy: 'Healthy data'
    })) {
      await page.selectOption('#scenario', value);
      assert.equal(await text('badge'), label);
      await capture(360, value === 'pending' ? 'pending' : null);
    }
    await page.click('#clear');
    await focus('file');
    await mode('Synthetic demo');
    assert.equal(await page.isVisible('#actions'), false);
    assert.equal(await page.inputValue('#input'), '');
    assert.doesNotMatch(await text('file-label'), /checked/);
    assert.notEqual(await text('metrics'), previous);
    await page.setInputFiles('#input', file('bad'));
    await page.waitForSelector('#failure');
    await mode('Synthetic demo');
    await page.setInputFiles('#input', file(good));
    await mode('Local file');
    // Simulate a read that completes after cancellation. Its callback must not
    // restore either the old import or the pending replacement.
    await page.evaluate(() => {
      window.FileReader = class {
        readAsArrayBuffer(blob) { window.finishRead = async () => {
          this.result = await blob.arrayBuffer();
          this.onload();
        }; }
        abort() { window.readAborted = true; }
      };
    });
    await page.setInputFiles('#input', file(good));
    await page.click('#clear');
    assert.ok(await page.evaluate(() => window.readAborted));
    await page.evaluate(() => window.finishRead());
    await mode('Synthetic demo');
    assert.equal(await page.isVisible('#actions'), false);
    assert.doesNotMatch(await text('file-label'), /checked/);
    await page.reload();
    await page.setInputFiles('#input', file(good));
    await mode('Local file');
    await page.reload();
    await mode('Synthetic demo');
    assert.equal(await page.isVisible('#actions'), false);
    assert.deepEqual(await page.evaluate(() => [localStorage.length, sessionStorage.length]), [0, 0]);
    assert.equal(page.url(), url);
    await page.click('#explore');
    await page.waitForSelector('#title');
    assert.equal(await text('title'), 'Network overview');
    assert.deepEqual(errors, []);
    console.log('Offline keyboard setup, help, recovery, clearing, live states, reflow and demo navigation passed.');
  } finally { await browser.close(); }
})().catch(err => { console.error(err); process.exitCode = 1; });
