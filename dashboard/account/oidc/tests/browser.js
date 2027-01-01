'use strict';
const assert = require('node:assert/strict');
const path = require('node:path');
const fs = require('node:fs');
const { pathToFileURL } = require('node:url');
const { chromium } = require('playwright');

async function run() {
  const browser = await chromium.launch();
  try {
    for (const width of [1440, 360, 320, 768]) {
      const page = await browser.newPage({
        offline: true, reducedMotion: 'reduce', viewport: { width, height: width > 768 ? 900 : 800 },
        colorScheme: width === 360 ? 'dark' : 'light'
      });
      const errors = [];
      page.on('pageerror', error => errors.push(error.message));
      page.on('request', request => {
        if (!request.url().startsWith('file:')) errors.push('Unexpected network request');
      });
      await page.goto(pathToFileURL(path.resolve(__dirname, '../index.html')).href);
      const managed = page.locator('#managed');
      const scenario = page.locator('#scenario');
      const local = page.locator('#local');
      const notice = page.locator('#notice');
      async function check(state) {
        assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
        if (process.argv.includes('--update') && [1440, 360].includes(width)) {
          const dir = path.resolve(__dirname, '../screenshots');
          fs.mkdirSync(dir, { recursive: true });
          await page.screenshot({ path: path.join(dir, state + '-' + width + '.png'), fullPage: true, animations: 'disabled' });
        }
      }
      assert(await managed.isHidden() && await local.isVisible());
      await scenario.selectOption('viewer');
      await managed.focus();
      await check('options');
      await page.keyboard.press('Enter');
      assert.equal(await page.locator(':focus').textContent(), 'Signed in as a viewer');
      assert(await local.isHidden() && await scenario.isDisabled());
      await page.keyboard.press('Tab');
      assert(await page.locator('#end:focus').count());
      await page.keyboard.press('Enter');
      assert(await page.locator('#managed:focus').count());
      await scenario.selectOption('denied');
      await managed.click();
      assert.match(await notice.innerText(), /no access/);
      await scenario.selectOption('outage');
      await managed.click();
      assert.match(await notice.innerText(), /unavailable/);
      await check('outage');
      await page.keyboard.press('Tab');
      await page.keyboard.press('Tab');
      assert(await page.locator('#local:focus').count());
      await page.keyboard.press('Enter');
      await page.waitForURL('**/account/index.html');
      assert(await page.locator('#login').isVisible());
      assert.deepEqual(errors, []);
      await page.close();
      console.log(width + 'px disabled, viewer, logout, denial, outage and local recovery passed');
    }
  } finally {
    await browser.close();
  }
}

run().catch(error => { console.error(error); process.exitCode = 1; });
