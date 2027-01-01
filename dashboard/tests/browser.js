'use strict';
// Drives the page over file:// in Chromium and refreshes ../screenshots. Needs Playwright.
const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require('playwright');

const url = pathToFileURL(path.join(__dirname, '../index.html')).href;
const fixture = (n) => path.join(__dirname, 'fixtures', n);
const shot = (n) => path.join(__dirname, '../screenshots', n);
const NOW = new Date('2026-12-01T14:00:20Z');

(async () => {
  const browser = await chromium.launch();
  const errors = [], requests = [];
  async function visit(options) {
    const context = await browser.newContext({ deviceScaleFactor: 2, ...options });
    const page = await context.newPage();
    page.on('pageerror', (e) => errors.push(e.message));
    page.on('console', (m) => { if (m.type() === 'error') errors.push(m.text()); });
    page.on('request', (r) => { if (r.url() !== url && !r.url().startsWith('data:')) requests.push(r.url()); });
    await page.clock.setFixedTime(NOW);
    await page.goto(url);
    return page;
  }
  const fits = async (page) => assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'page scrolls sideways');
  const openFile = async (page, name) => {
    await page.setInputFiles('#file', fixture(name));
    await page.waitForFunction((n) => document.getElementById('live').textContent.startsWith(n), name);
  };
  const text = (page, sel) => page.locator(sel).innerText();

  const sizes = { desktop: { width: 1280, height: 900 }, mobile: { width: 390, height: 844 } };
  const colors = { light: 'rgb(243, 246, 246)', dark: 'rgb(8, 19, 39)', oxblood: 'rgb(24, 14, 20)' };
  const background = page => page.evaluate(() => getComputedStyle(document.body).backgroundColor);
  for (const [size, viewport] of Object.entries(sizes)) {
    for (const [theme, color] of Object.entries(colors)) {
      const page = await visit({ viewport, colorScheme: 'light', reducedMotion: 'reduce' });
      assert.equal(await background(page), colors.dark, 'a fresh viewer starts in Navy');
      assert.equal(await page.inputValue('#theme'), 'dark');
      assert.deepEqual(await page.locator('#theme option').allTextContents(), ['Navy', 'Oxblood', 'Light', 'System']);
      assert.equal(await page.evaluate(() => localStorage.length), 0);
      if (theme !== 'dark') await page.selectOption('#theme', theme);
      assert.equal(await background(page), color);
      await page.click('#demo');
      assert.ok(await page.isVisible('#demo-banner'));
      await fits(page);
      assert.equal(await page.evaluate(() => document.getAnimations().length), 0);
      assert.equal(await text(page, '#total'), '9,324');
      assert.equal(await text(page, '#mean'), 'Average 1.86/s');
      await page.screenshot({ path: shot(`demo-${size}-${theme}.png`), fullPage: true });
      await page.click('#inspect-gap');
      assert.match(await page.getAttribute('#plot', 'aria-valuetext'), /Gap/);
      await page.selectOption('#theme', 'system');
      assert.equal(await background(page), colors.light);
      await page.emulateMedia({ colorScheme: 'dark' });
      assert.equal(await background(page), colors.dark);
      assert.equal(await text(page, '#total'), '9,324');
      assert.match(await page.getAttribute('#plot', 'aria-valuetext'), /Gap/);
      await page.reload();
      assert.equal(await page.inputValue('#theme'), 'system');
      assert.deepEqual(await page.evaluate(() => Object.entries(localStorage)), [['flowwatch.theme', 'system']]);
      assert.ok(await page.isHidden('#dash'), 'no traffic is restored');
      await page.context().close();
    }
  }

  const touch = await visit({ viewport: { width: 320, height: 844 }, hasTouch: true, forcedColors: 'active', deviceScaleFactor: 1 });
  await touch.tap('#demo');
  await fits(touch);
  await touch.tap('#plot');
  assert.ok(await touch.isVisible('#tip'));
  await touch.tap('#inspect-gap');
  assert.match(await text(touch, '#tip'), /Gap: value unknown/);
  await touch.keyboard.press('Escape');
  assert.ok(await touch.isHidden('#tip'));
  await touch.emulateMedia({ forcedColors: 'none', reducedMotion: 'reduce' });
  await touch.setViewportSize({ width: 768, height: 1024 });
  await touch.focus('#peak');
  await touch.keyboard.press('Enter');
  assert.match(await text(touch, '#tip'), /^3\.42 records\/s/);
  const cursor = await touch.getAttribute('#plot', 'aria-valuetext');
  await touch.evaluate(() => { document.documentElement.style.zoom = 2; });
  await touch.waitForFunction(() => +document.querySelector('#svg').getAttribute('viewBox').split(' ')[2] < 400);
  assert.equal(await touch.getAttribute('#plot', 'aria-valuetext'), cursor);
  assert.equal(await touch.evaluate(() => document.activeElement.id), 'plot');
  await fits(touch);
  await touch.context().close();

  // Measure local refresh work including synchronous layout. Leave frames between
  // updates so the previous range can paint. No machine-specific pass threshold.
  const bench = await visit({ viewport: sizes.desktop, deviceScaleFactor: 1, reducedMotion: 'no-preference' });
  const timing = await bench.evaluate(async () => {
    const frame = () => new Promise(resolve => requestAnimationFrame(resolve));
    const demo = document.getElementById('demo'), range = document.getElementById('range');
    const plot = document.getElementById('plot'), elapsed = [];
    demo.click();
    range.focus();
    for (let i = 0; i < 45; i++) {
      await frame();
      const start = performance.now();
      range.value = i % 2 ? '900' : 'all';
      range.dispatchEvent(new Event('change'));
      plot.getBoundingClientRect();
      if (i >= 5) elapsed.push(performance.now() - start);
    }
    elapsed.sort((a, b) => a - b);
    return { median: elapsed[19], p95: elapsed[37], focus: document.activeElement.id,
      current: plot.querySelectorAll('.area').length, animations: plot.getAnimations({ subtree: true }).length };
  });
  assert.equal(timing.focus, 'range');
  assert.equal(timing.current, 1);
  assert.equal(timing.animations, 1, 'only the latest range enters');
  console.log(`40 range refreshes through layout, median ${timing.median.toFixed(1)} ms, p95 ${timing.p95.toFixed(1)} ms`);
  await bench.context().close();

  const page = await visit({ viewport: sizes.desktop, reducedMotion: 'reduce' });
  await openFile(page, 'all-idle.jsonl');
  assert.match(await text(page, '#notices'), /All idle/);
  assert.match(await text(page, '#notices'), /Stale data/);
  assert.match(await text(page, '#tiles'), /None in range/);
  assert.equal(await text(page, '#total'), '0');
  assert.match(await text(page, '#evidence'), /Not measurable/);
  assert.ok(await page.isHidden('#demo-banner'));
  await page.screenshot({ path: shot('all-idle-desktop.png'), fullPage: true });

  await openFile(page, 'truncated-last-line.jsonl');
  assert.match(await text(page, '#notices'), /Truncated last line/);

  await openFile(page, 'fractional-interval.jsonl');
  await page.focus('#plot');
  await page.keyboard.press('End');
  assert.match(await text(page, '#tip'), /^2 records\/s[\s\S]*25 records in 12\.5 s/);
  assert.match(await page.getAttribute('#plot', 'aria-valuetext'), /2 records\/s/);

  await openFile(page, 'hostile-text.jsonl');
  await page.click('#issues summary');
  assert.match(await text(page, '#issue-rows'), /<img src=x/);
  assert.equal(await page.evaluate(() => window.pwned), undefined);
  assert.equal(await page.locator('main img').count(), 0);

  await openFile(page, 'unsupported-schema.jsonl');
  assert.ok(await page.isHidden('#dash'), 'old figures must not remain');
  assert.equal(await page.locator('#svg path, #tiles svg').count(), 0);
  assert.match(await text(page, '#empty'), /No usable windows/);
  await page.setViewportSize(sizes.mobile);
  await fits(page);
  await page.screenshot({ path: shot('unsupported-schema-mobile.png'), fullPage: true });

  // Range filter, window table and theme, by keyboard where that matters.
  await page.setViewportSize(sizes.desktop);
  await page.click('#demo');
  const before = await text(page, '#tiles');
  await page.selectOption('#range', '900');
  assert.notEqual(await text(page, '#tiles'), before);
  await page.selectOption('#range', 'custom');
  await page.fill('#from', '2026-12-01T13:25');
  await page.fill('#to', '2026-12-01T13:26');
  await page.dispatchEvent('#to', 'change');
  assert.match(await text(page, '#tiles'), /No data/, 'a range inside a gap must not read as zero');
  assert.ok(await page.isHidden('#peak'));
  assert.ok(await page.isHidden('#mean-key'));
  assert.equal(await text(page, '#total'), 'No data');
  await page.fill('#from', '2026-12-01T13:55');
  await page.dispatchEvent('#from', 'change');
  assert.match(await text(page, '#range-text'), /start must be before/);
  await page.selectOption('#range', 'all');
  await page.focus('#table-card summary');
  await page.keyboard.press('Enter');
  await page.waitForSelector('#table-rows tr');
  assert.equal(await page.locator('#table-rows .gaprow').count(), 2);
  await page.selectOption('#theme', 'dark');
  assert.equal(await background(page), colors.dark);
  await page.focus('#theme');
  await page.keyboard.press('ArrowDown');
  assert.equal(await background(page), colors.oxblood);
  const wide = JSON.stringify({schema: 1, seconds: 1, datagrams: 1, rejected: 0, invalid: 0, missing_template: 0,
    templates: 0, options: 0, records: 1, ipv4: 1, ipv6: 0, vlan: 0, interfaces: 0, sampling: 0, octets: 99})
    .replace('"octets":99', '"octets":18446744073709551615');
  const windows = [1, 3].map(n => '{"end_utc":"2026-12-01T12:00:0' + n + '.100Z",' + wide.slice(1));
  await page.setInputFiles('#file', { name: 'wide.jsonl', mimeType: 'application/json', buffer: Buffer.from(windows.join('\n')) });
  await page.waitForFunction(() => document.getElementById('live').textContent.startsWith('wide.jsonl'));
  assert.equal(await page.locator('#table-rows .gaprow').count(), 1);
  assert.match(await text(page, '#table-rows'), /18,446,744,073,709,551,615/);
  assert.equal(await page.locator('#svg path').last().getAttribute('d').then(d => d.split('M').length - 1), 2);
  await page.reload();
  assert.equal(await page.inputValue('#theme'), 'oxblood');
  assert.equal(await background(page), colors.oxblood);
  assert.deepEqual(await page.evaluate(() => Object.entries(localStorage)), [['flowwatch.theme', 'oxblood']]);
  await page.keyboard.press('Tab');
  assert.equal(await page.evaluate(() => document.activeElement.className), 'skip');
  await page.keyboard.press('Tab');
  assert.equal(await page.evaluate(() => document.activeElement.id), 'file');

  // No earlier page may use even the exact URL of the policy probe.
  assert.deepEqual(requests, []);
  assert.deepEqual(errors, []);
  const probe = 'https://example.invalid/';
  assert.equal(await page.evaluate(target => fetch(target).then(() => 'sent', () => 'blocked'), probe), 'blocked');
  assert.ok(errors.length && errors.every(e => /Content Security Policy/i.test(e)), errors.join('\n'));
  // Chromium can report a blocked attempt. Allow only one exact probe.
  if (requests.length) assert.deepEqual(requests, [probe]);
  await browser.close();
  console.log('browser checks passed');
})().catch((e) => { console.error(e); process.exit(1); });
