'use strict';
const { chromium } = require('playwright');
const assert = require('node:assert/strict');
const { pathToFileURL } = require('node:url');
const { resolve } = require('node:path');
(async () => {
  const browser = await chromium.launch();
  try {
    for (const width of [320, 390, 768, 1440]) {
      const page = await browser.newPage({
        offline: true,
        reducedMotion: 'reduce',
        colorScheme: width === 390 ? 'dark' : 'light',
        viewport: { width, height: 900 }
      });
      page.setDefaultTimeout(3000);
      const errors = [];
      page.on('request', (r) => {
        if (!r.url().startsWith('file:')) errors.push('Network attempted');
      });
      page.on('console', (m) => {
        if (m.type() === 'error') errors.push(m.text());
      });
      page.on('pageerror', (e) => errors.push(e.message));
      await page.goto(pathToFileURL(resolve(__dirname, '../preview.html')).href);
      assert.deepEqual(errors, []);
      const layout = async () =>
        assert.ok(
          await page.evaluate(
            () => document.documentElement.scrollWidth <= innerWidth && !document.getAnimations().length
          )
        );
      await layout();
      assert.ok(
        await page
          .locator('.geo-map button:visible')
          .evaluateAll(
            (nodes) =>
              nodes.length > 0 &&
              nodes.every((b) => b.scrollWidth <= b.clientWidth && b.scrollHeight <= b.clientHeight)
          )
      );
      if (process.argv.includes('--update') && [390, 1440].includes(width))
        await page.screenshot({
          path: resolve(__dirname, '../screenshots/' + width + '.png'),
          fullPage: true
        });
      const marker = page.locator('.geo-map button:visible').first();
      const code = await marker.textContent();
      const key = async (k) => page.keyboard.press(k);
      for (let i = 0; i < 12 && !(await marker.evaluate((b) => b === document.activeElement)); i++)
        await key('Tab');
      assert.ok(await marker.evaluate((b) => b === document.activeElement));
      await key('Enter');
      await key('Tab');
      await key('Space');
      const selected = await page.locator('#pivot li').allTextContents();
      assert.ok(selected.length > 0);
      await page
        .locator('table button')
        .filter({ hasText: code + ' ·' })
        .press('Enter');
      await key('Tab');
      await key('Enter');
      assert.deepEqual(await page.locator('#pivot li').allTextContents(), selected);
      await page.getByLabel('Family').selectOption('6');
      await page.getByRole('combobox', { name: 'Country' }).selectOption('US');
      await page.getByLabel('Rank by').selectOption('bytes');
      assert.equal(await page.locator('table').first().locator('tbody tr').count(), 1);
      await page.locator('table').last().locator('button').first().press('Enter');
      await key('Tab');
      await key('Enter');
      const v6 = await page.locator('#pivot li').allTextContents();
      assert.ok(v6.length && v6.every((s) => s.includes('IPv6')));
      await page.getByLabel('Endpoint').selectOption('src');
      assert.equal(await page.locator('#pivot li').count(), 0);
      await page.selectOption('#provider', 'list');
      assert.equal(await page.locator('.geo-map').count(), 0);
      assert.equal(await page.locator('table').first().locator('tbody tr').count(), 8);
      for (const mode of ['absent', 'stale']) {
        await page.selectOption('#provider', mode);
        assert.equal(await page.locator('.geo-warn').count(), 2);
        assert.equal(await page.locator('tbody tr').count(), 0);
        await page.getByRole('button', { name: /No country match/ }).press('Enter');
        // 132 public destinations from the eight sample countries plus one unmatched.
        assert.equal(await page.locator('#pivot li').count(), 133);
        await layout();
      }
      await page.evaluate(() => demo.leave());
      assert.equal(await page.locator('main *').count(), 0);
      assert.deepEqual(errors, []);
      console.log('PASS', width);
      await page.close();
    }
  } finally {
    await browser.close();
  }
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
