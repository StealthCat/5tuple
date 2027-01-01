'use strict';
const { chromium } = require('playwright');
const assert = require('node:assert/strict');
const { pathToFileURL } = require('node:url');
const { resolve } = require('node:path');
(async () => {
  const browser = await chromium.launch();
  try {
    await require('./live.js')(browser);
    for (const width of [320, 390, 768, 1440]) {
      const page = await browser.newPage({
        offline: true,
        reducedMotion: 'reduce',
        colorScheme: width === 390 ? 'dark' : 'light',
        viewport: { width, height: 920 }
      });
      page.setDefaultTimeout(3500);
      const errors = [];
      page.on('pageerror', (e) => errors.push(e.message));
      page.on('console', (msg) => {
        if (msg.type() === 'error') errors.push(msg.text());
      });
      page.on('request', (r) => {
        if (!r.url().startsWith('file:')) errors.push('unexpected network');
      });
      await page.goto(pathToFileURL(resolve(__dirname, '../preview.html')).href);
      assert.deepEqual(errors, []);
      const check = async (n) => {
        const sets = await page.evaluate(() =>
          ['.cv-map', '.cv-list'].map((s) =>
            Array.from(document.querySelectorAll(s + ' button'), (b) => [
              b.dataset.rank,
              b.getAttribute('aria-pressed')
            ]).sort()
          )
        );
        assert.equal(sets[0].length, n);
        assert.deepEqual(...sets);
        assert.ok(
          await page.evaluate(
            () => document.documentElement.scrollWidth <= innerWidth && !document.getAnimations().length
          )
        );
      };
      await check(6);
      if (process.argv.includes('--update') && [390, 1440].includes(width))
        await page.screenshot({
          path: resolve(__dirname, '../screenshots/' + width + '.png'),
          fullPage: true
        });
      await page.locator('article summary').first().click();
      await page.locator('article details details summary').first().waitFor();
      assert.deepEqual(
        await page
          .locator('article')
          .first()
          .locator('details details summary')
          .evaluateAll((nodes) => nodes.map((n) => n.textContent.split(' ')[0])),
        ['fixture-a', 'fixture-b', 'fixture-c']
      );
      await page.locator('article details details summary').first().click();
      assert.match(await page.locator('pre').innerText(), /18446744073709551615/);
      await page.locator('.cv-map button').nth(2).press('Enter');
      await check(6);
      assert.match(await page.locator('.cv-detail h2').innerText(), /203.0.113.11/);
      await page.locator('.cv-list button').first().press('Space');
      await check(6);
      await page.locator('.cv-detail button').click();
      assert.deepEqual(await page.evaluate(() => preview.getPivot().filter), { address: ['192.0.2.14'] });
      await page.selectOption('#fixture', 'many');
      for (let i = 1; i < 21; i++) await page.getByText('Load next page').click();
      await page.getByText(/4,096 peers ·/).waitFor();
      await page.getByLabel('Show').selectOption('12');
      await check(12);
      assert.match(await page.locator('.cv-foot').innerText(), /4,084 other peers · 4,084 records \(99.70%/);
      await page.getByLabel('Rank by').selectOption('bytes');
      const coords = () =>
        page
          .locator('.cv-map button')
          .evaluateAll((bs) => bs.map((b) => [b.title, b.offsetLeft, b.offsetTop]));
      const positions = await coords();
      for (const [, x, y] of positions)
        assert.equal(positions.filter(([, a, b]) => Math.hypot(x - a, y - b) < 42).length, 1);
      await page.getByLabel('Sort').selectOption('peer');
      assert.deepEqual(await coords(), positions);
      await check(12);
      await page.selectOption('#fixture', 'partial');
      await page.getByText(/No distinct peer ·/).waitFor();
      await check(1);
      await page.selectOption('#fixture', 'empty');
      await check(0);
      if (width === 390) {
        for (const manyGroups of [true, false]) {
          await page.evaluate((manyGroups) => {
            preview.api.flows = async ({ cursor = 0, limit }) => {
              const start = Number(cursor),
                end = start + limit;
              const flows = Array.from({ length: limit }, (_, i) =>
                Fixtures.row(String(start + i).padStart(4, '0'), {
                  src_port: manyGroups ? 1024 + start + i : 1024
                })
              );
              return {
                ok: true,
                data: { flows, next_cursor: end < 5000 ? String(end) : null, coverage: { state: 'complete' } }
              };
            };
            preview.refresh();
          }, manyGroups);
          for (let i = 1; i < 25; i++) await page.getByText('Load next page').click();
          await check(1);
          await page.getByText(/5,000 grouped records/).waitFor();
          await page.getByRole('button', { name: /Explore broader/ }).waitFor();
          if (!manyGroups) await page.locator('article summary').first().press('Enter');
          const pager = page.getByRole('group', { name: manyGroups ? 'Groups' : 'Contributors' });
          await pager.getByText('Next').press('Enter');
          await pager.getByText('Previous').press('Enter');
          await pager.getByText('Last').press('Enter');
          assert.match(await pager.locator('strong').innerText(), /5,000 of 5,000/);
          if (manyGroups) await page.locator('article').last().locator('summary').press('Enter');
          await page.getByText(/^fixture-4999/).press('Enter');
          assert.match(await page.locator('pre').innerText(), /fixture-4999/);
          assert.equal(await page.locator('article').count(), manyGroups ? 10 : 1);
          const nodes = await page.locator('*').count();
          console.log(manyGroups ? '5000 groups' : '5000 contributors', nodes, 'nodes');
          assert.ok(nodes < 400);
          await page.evaluate((many) => (many ? preview.page.leave() : preview.handoff.clear()), manyGroups);
          assert.equal(await page.locator('article,[role=group],pre').count(), 0);
          await page.evaluate(() => preview.refresh());
          if (!manyGroups) await page.locator('article summary').first().press('Enter');
          assert.match(await pager.locator('strong').innerText(), / 1–/);
        }
        await page.reload();
      }
      await page.selectOption('#fixture', 'mixed');
      await page.selectOption('#fixture', 'many');
      await page.evaluate(() => {
        preview.api.flows = async (q) => ({ ok: false, kind: q.cursor ? 'expired' : 'broken' });
      });
      await page.getByText('Load next page').click();
      await check(0);
      assert.match(await page.locator('[role=status]').innerText(), /expired/);
      await page.evaluate(() => preview.handoff.clear());
      await check(0);
      assert.ok(
        await page.evaluate(
          () =>
            !JSON.stringify([history.state, localStorage, sessionStorage, location.href]).includes(
              'fixture-a'
            )
        )
      );
      for (const kind of ['expired', 'denied', 'signed_out', 'disabled']) {
        await page.evaluate((kind) => {
          preview.api.status = async () => ({
            ok: true,
            data: { capabilities: { flows: kind === 'disabled' ? kind : 'available' } }
          });
          preview.api.flows = async () => ({ ok: false, kind });
          preview.refresh();
        }, kind);
        await check(0);
        assert.match(
          await page.locator('[role=status]').innerText(),
          /expired|withdrawn|Signed out|disabled/
        );
      }
      assert.equal(
        await page.evaluate(async () => {
          let answer;
          preview.api.status = async () => ({ ok: true, data: { capabilities: { flows: 'available' } } });
          preview.api.flows = () => new Promise((resolve) => (answer = resolve));
          preview.refresh();
          await Promise.resolve();
          preview.handoff.clear();
          answer({ ok: true, data: { flows: Fixtures.mixed().rows } });
          await Promise.resolve();
          return document.querySelector('#feature').textContent.includes(Fixtures.focus);
        }),
        false
      );
      assert.deepEqual(errors, []);
      await page.close();
      console.log('PASS', width);
    }
  } finally {
    await browser.close();
  }
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
