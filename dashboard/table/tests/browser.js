'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require('playwright');
const root = path.resolve(__dirname, '..');
const url = pathToFileURL(path.join(root, 'index.html')).href;

(async () => {
  const browser = await chromium.launch({ channel: process.env.CHANNEL || undefined });
  const errors = [];
  try {
    const page = await browser.newPage({ offline: true, reducedMotion: 'reduce' });
    page.setDefaultTimeout(5000);
    page.on('pageerror', error => errors.push(error.message));
    page.on('request', request => {
      if (!request.url().startsWith('file:')) errors.push(request.url());
    });
    const shot = name => page.screenshot({ path: path.join(root, 'screenshots', name + '.png'), fullPage: !name.startsWith('detail') });
    const first = page.locator('.name').first();
    const names = () => page.locator('.name').allTextContents();
    const status = () => page.locator('[role=status]').innerText();
    const active = () => page.evaluate(() => document.activeElement.textContent);
    const scroll = () => page.locator('.fw-table-wrap').evaluate(el => [el.scrollTop, el.scrollLeft]);
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);
    await page.goto(url);
    await first.waitFor();
    assert.equal(await status(), '1–100 of 50,000');
    assert.equal((await names()).length, 100);
    for (const width of [1440, 768, 390, 360, 320]) {
      await page.setViewportSize({ width, height: width > 768 ? 960 : 844 });
      for (const theme of ['light', 'dark']) {
        await page.selectOption('[data-fw-theme]', theme);
        assert.equal(await fits(), true, width + ' ' + theme);
        if ([1440, 390].includes(width)) await shot((width === 1440 ? 'desktop-' : 'phone-') + theme);
      }
    }
    await page.setViewportSize({ width: 390, height: 844 });
    await page.locator('.name').nth(2).click();
    assert.match(await page.innerText('#detail'), /2001:0db8:0000:0000:0000:0000:0000:0002/);
    assert.ok(await fits());
    await shot('detail-dark');
    await page.keyboard.press('Escape');
    await page.selectOption('#order', 'network+');
    assert.equal(await page.locator('[aria-sort]').getAttribute('aria-sort'), 'ascending');
    await page.click('#density');
    assert.equal(await page.getAttribute('#density', 'aria-pressed'), 'true');
    await page.click('#columns');
    await page.getByRole('checkbox', { name: 'Records', exact: true }).uncheck();
    await page.keyboard.press('Escape');
    assert.equal(await page.locator('thead th').nth(1).innerText(), 'Address');
    assert.ok(await fits());
    await page.setViewportSize({ width: 768, height: 900 });
    await page.reload();
    await first.waitFor();
    const pinned = await first.boundingBox();
    await page.locator('.fw-table-wrap').evaluate(el => { el.scrollLeft = 300; });
    assert.ok((await scroll())[1] > 0);
    assert.equal((await first.boundingBox()).x, pinned.x);
    await page.locator('.fw-table-wrap').evaluate(el => { el.scrollLeft = 0; });
    const before = await names();
    await page.focus('#next');
    await page.keyboard.press('Enter');
    assert.equal(await active(), await first.innerText());
    const second = await names();
    assert.equal(new Set([...before, ...second]).size, 200);
    await page.click('#prev');
    assert.deepEqual(await names(), before);
    const sort = page.getByRole('button', { name: 'Records', exact: true });
    await sort.focus();
    await page.keyboard.press('Enter');
    assert.equal(await active(), 'Records');
    assert.equal(await page.locator('[aria-sort]').getAttribute('aria-sort'), 'ascending');
    await page.keyboard.press('Enter');
    assert.deepEqual(await names(), before);
    await page.fill('#filter', 'Office PC');
    await page.click('#next');
    const target = page.locator('.name').nth(40);
    await target.focus();
    await page.keyboard.press('ArrowDown');
    const name = (await names())[41];
    assert.equal(await active(), name);
    await page.keyboard.press('Shift+Tab');
    await page.keyboard.press('Space');
    await page.keyboard.press('Tab');
    const position = await scroll();
    assert.ok(position[0] > 0);
    await page.keyboard.press('Enter');
    await page.waitForSelector('#detail[open]');
    await page.keyboard.press('Escape');
    await page.waitForSelector('#detail', { state: 'hidden' });
    assert.equal(await active(), name);
    assert.deepEqual(await scroll(), position);
    assert.equal(await page.inputValue('#filter'), 'Office PC');
    assert.equal(await status(), '101–200 of 6,250 · 1 selected');
    await page.click('#prev');
    await page.click('#next');
    assert.ok(await page.locator('tbody input').nth(41).isChecked());
    await page.fill('#filter', 'absent-row');
    assert.match(await status(), /No matching/);
    assert.ok(await page.isDisabled('#next'));
    assert.ok(await page.isDisabled('#prev'));
    await page.reload();
    await first.waitFor();
    const results = await page.evaluate(async () => {
      const fixture = [
        { id: 'c', name: 'Missing', n: null },
        { id: 'b', name: 'Second', n: 1 },
        { id: 'a', name: '<img src=x onerror=alert(1)>', n: 1 }
      ];
      const fields = [{ key: 'name', label: 'Name' }, { key: 'n', label: 'Value' }];
      const read = localPages(fixture, fields, 1);
      const ids = [];
      for (const descending of [false, true]) {
        let cursor = null;
        do {
          const result = await read({ filter: '', sort: 'n', descending, cursor });
          ids.push(result.rows[0].id);
          cursor = result.next;
        } while (cursor != null);
      }
      const pending = [];
      const root = document.querySelector('.investigation');
      const filter = root.querySelector('#filter');
      const first = investigationTable(root, fields, () => new Promise((resolve, reject) => pending.push({ resolve, reject })));
      const old = filter.oninput();
      const latest = filter.oninput();
      pending[2].resolve({ rows: fixture, start: 0, total: 3 });
      await latest;
      pending[0].resolve({ rows: [], start: 0, total: 0 });
      pending[1].reject(new Error('stale'));
      await Promise.all([first, old]);
      return ids;
    });
    assert.deepEqual(results, ['a', 'b', 'c', 'a', 'b', 'c']);
    assert.equal(await page.locator('tbody img').count(), 0);
    assert.match(await page.innerText('tbody'), /<img src=x/);
    assert.match(await page.innerText('tbody'), /Unknown/);
    assert.equal(await status(), '1–3 of 3');
    await page.reload();
    await first.waitFor();
    await page.evaluate(() => investigationTable(document.querySelector('.investigation'),
      columns, localPages(rows, columns, 1000)));
    assert.equal((await names()).length, 1000);
    await page.click('#next');
    assert.equal(await status(), '1,001–2,000 of 50,000');
    assert.ok(await fits());
    assert.deepEqual(errors, []);
    console.log('PASS: offline Chromium, five widths, two themes, paging, sort, keyboard, return, stale responses, safe text');
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
