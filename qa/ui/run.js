'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require('playwright');
const compare = require('./compare');
const { audit, keyboard } = require('./accessibility');

const update = process.argv[2] === '--update';
const sizes = { phone: [360, 844], tablet: [768, 1024], desktop: [1440, 960] };
const longName = 'Synthetic conference room wireless access point on the upper gallery level';
const failures = [];
let captures = 0;

async function exercise(page, label, capture) {
  const open = async (area, file = 'index.html') => {
    const url = pathToFileURL(path.resolve(__dirname, '../../dashboard', area, file));
    await page.goto(url.href);
    if (label.startsWith('zoom-')) {
      await page.evaluate(() => { document.documentElement.style.zoom = '2'; });
      assert.equal(await page.evaluate(() => getComputedStyle(document.documentElement).zoom), '2');
    }
    await page.evaluate(() => document.fonts.ready.then(() => true));
    // Allow chart ResizeObservers to redraw after zoom and font layout.
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))));
    const palette = await page.evaluate(() => [document.documentElement.dataset.theme, getComputedStyle(document.body).backgroundColor]);
    assert.deepEqual(palette, ['system', label.endsWith('-dark') ? 'rgb(8, 19, 39)' : 'rgb(243, 246, 246)'], label + ' ' + area);
  };
  async function check(state, target, modal = false) {
    const name = label + '-' + state;
    await page.mouse.move(1, 1);
    await audit(page, target, name);
    if (!capture) return;
    const image = await page.screenshot({ fullPage: !modal, animations: 'disabled', caret: 'hide' });
    captures++;
    try {
      compare(name, image, update);
    } catch (error) {
      failures.push(error.message);
    }
  }

  await open('shell');
  assert.match(page.url(), /#page=overview&minutes=60&zone=UTC/);
  await check('overview', '#range');
  await page.click('#range');
  await page.selectOption('#preset', 'custom');
  await page.getByRole('dialog', { name: 'Time range' }).waitFor();
  await page.getByRole('combobox', { name: 'Time zone' }).waitFor();
  await page.locator('#start').waitFor();
  await check('filters', '#picker [type=submit]', true);
  await page.keyboard.press('Escape');

  await open('table');
  // Requery the demo's local data provider so both row and dialog use the fixture.
  await page.evaluate(value => { rows[2].device = value; }, longName);
  await page.fill('#filter', 'Synthetic');
  await page.locator('.name').filter({ hasText: longName }).click();
  await page.getByRole('dialog', { name: longName }).waitFor();
  assert.match(await page.innerText('#detail'), /2001:0db8:.*:0002/);
  await check('details', '#detail button', true);
  await page.evaluate(() => {
    window.detailClosed = new Promise(resolve =>
      document.querySelector('#detail').addEventListener('close', () => resolve(true), { once: true }));
  });
  await page.keyboard.press('Escape');
  await page.evaluate(() => window.detailClosed);
  await page.fill('#filter', 'absent-row');
  assert.match(await page.getByRole('status').innerText(), /No matching/);
  assert.ok(await page.isDisabled('#next'));
  await page.locator('#filter').blur();
  await check('empty', '#filter');

  await open('onboarding');
  await page.getByRole('button', { name: /^Synthetic demo/, pressed: true }).waitFor();
  await check('first-run', '#demo');
  await keyboard(page);
  await page.setInputFiles('#input', {
    name: 'invalid.jsonl', mimeType: 'text/plain', buffer: Buffer.from('invalid synthetic input')
  });
  await page.getByRole('alert').filter({ hasText: 'Invalid file' }).waitFor();
  assert.ok(await page.innerText('#reason'));
  await check('error', '#file');

  await open('charts', 'demo.html');
  const plot = page.locator('#hour').getByRole('slider', { name: /.+/ });
  await plot.waitFor();
  await check('charts', '#theme');
  await plot.press('Home');
  const first = await plot.getAttribute('aria-valuetext');
  await plot.press('PageUp');
  assert.ok(first && await plot.getAttribute('aria-valuetext') !== first);
}

(async () => {
  const browser = await chromium.launch({ executablePath: process.env.FW_BROWSER });
  console.log(process.platform, browser.version(), update ? 'update' : 'compare');
  try {
    for (const colorScheme of ['light', 'dark']) {
      for (const [size, [width, height]] of Object.entries({ ...sizes, reflow: [320, 844], zoom: [1440, 960] })) {
        const label = size + '-' + colorScheme;
        const page = await browser.newPage({
          viewport: { width, height }, deviceScaleFactor: 1, colorScheme,
          offline: true, reducedMotion: 'reduce', timezoneId: 'UTC', locale: 'en-US'
        });
        page.setDefaultTimeout(4000);
        // A fresh profile is Navy even on a light OS. Exercise both system palettes explicitly.
        await page.addInitScript(() => localStorage.setItem('flowwatch.theme', 'system'));
        page.on('request', r => {
          if (!r.url().startsWith('file:')) failures.push(label + ' external request');
        });
        page.on('pageerror', e => failures.push(label + ' ' + e.message));
        await page.clock.setFixedTime(new Date('2026-12-01T14:00:20Z'));
        try {
          await exercise(page, label, Object.hasOwn(sizes, size));
          console.log(label, 'checks complete');
        } finally {
          await page.context().close();
        }
      }
    }
    assert.equal(captures, 42);
    if (failures.length) throw Error(failures.join('\n'));
    console.log(captures, update ? 'baselines written' : 'images matched');
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
