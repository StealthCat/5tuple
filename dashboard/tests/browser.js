'use strict';
// Drives the local file and an intercepted HTTPS copy in Chromium. Needs Playwright.
const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require('playwright');

const viewer = path.join(__dirname, '../index.html');
const url = pathToFileURL(viewer).href;
const loopback = 'https://127.0.0.1/index.html';
const fixture = (n) => path.join(__dirname, 'fixtures', n);
const shot = (n) => path.join(__dirname, '../screenshots', n);
const NOW = new Date('2026-12-01T14:00:20Z');

(async () => {
  const browser = await chromium.launch();
  const errors = [], requests = [];
  async function visit(options, target = url, blocked = false) {
    const context = await browser.newContext({ deviceScaleFactor: 2, ...options, offline: true });
    const page = await context.newPage();
    if (target === loopback) {
      await page.route(loopback, route => route.fulfill({ path: viewer, contentType: 'text/html' }));
    }
    await page.addInitScript(traceTheme, blocked);
    page.on('pageerror', (e) => errors.push(e.message));
    page.on('console', (m) => { if (m.type() === 'error') errors.push(m.text()); });
    page.on('request', (r) => { if (r.url() !== target && !r.url().startsWith('data:')) requests.push(r.url()); });
    await page.clock.setFixedTime(NOW);
    await page.goto(target);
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
  function traceTheme(blocked) {
    if (blocked) Object.defineProperty(window, 'localStorage', {
      get() { throw new DOMException('Blocked', 'SecurityError'); }
    });
    // Sample the browser's key before the viewer runs. A local file can get a
    // different storage area on navigation, even after a successful write.
    const read = () => blocked ? 'blocked' : localStorage.getItem('flowwatch.theme');
    const trace = window.themeTrace = { initial: read() };
    const sample = () => ({
      key: read(), root: document.documentElement.dataset.theme,
      color: getComputedStyle(document.body).backgroundColor
    });
    // Observe the body as it is parsed, before the first frame can paint.
    const observer = new MutationObserver(() => {
      if (!document.body) return;
      observer.disconnect();
      trace.first = sample();
    });
    observer.observe(document, { childList: true, subtree: true });
    for (const event of ['DOMContentLoaded', 'pageshow']) {
      window.addEventListener(event, () => {
        trace[event] = { ...sample(), selected: document.querySelector('#theme').value };
      });
    }
  }

  const fileReads = { exact: 0, missing: 0, stale: 0 };
  async function checkReload(page, choice, previous = null, blocked = false) {
    const entries = value => value === null ? [] : [['flowwatch.theme', value]];
    const target = page.url();
    const systemColor = await page.evaluate(() => matchMedia('(prefers-color-scheme: dark)').matches) ? colors.dark : colors.light;
    assert.equal(await page.inputValue('#theme'), choice);
    assert.equal(await page.getAttribute('html', 'data-theme'), choice);
    if (!blocked) assert.deepEqual(await page.evaluate(() => Object.entries(localStorage)), entries(choice));
    await page.reload();
    assert.equal(page.url(), target);
    const selected = await page.inputValue('#theme');
    const trace = await page.evaluate(() => window.themeTrace);
    const saved = trace.initial;
    if (blocked) {
      assert.equal(saved, 'blocked');
    } else if (page.url() === url) {
      const result = saved === choice ? 'exact' : saved === null ? 'missing' : 'stale';
      fileReads[result]++;
      if (result !== 'exact') console.log('file reload', result, { choice, saved, selected });
      assert.ok([null, previous, choice].includes(saved), 'only previously written themes may reappear');
      if (process.env.STRICT_FILE_THEME === '1') assert.equal(saved, choice);
    } else {
      assert.equal(saved, choice, 'HTTPS reload must retain the exact choice');
    }
    const expected = blocked || saved === null ? 'dark' : saved;
    const color = expected === 'system' ? systemColor : colors[expected];
    const first = { key: saved, root: expected, color };
    assert.deepEqual(trace.first, first);
    for (const event of ['DOMContentLoaded', 'pageshow']) {
      assert.deepEqual(trace[event], { ...first, selected: expected }, event);
    }
    assert.equal(selected, expected);
    assert.equal(await page.getAttribute('html', 'data-theme'), expected);
    assert.equal(await background(page), color);
    if (!blocked) assert.deepEqual(await page.evaluate(() => Object.entries(localStorage)), entries(saved));
    assert.equal(await page.evaluate(() => sessionStorage.length), 0);
    assert.ok(await page.isHidden('#dash'), 'no traffic is restored');
    assert.equal(await page.inputValue('#file'), '');
  }

  async function gapKeyboard() {
    const p = await visit({});
    const seen = [];
    p.on('request', r => seen.push(r.url()));
    await p.click('#demo');
    await p.focus('#previous-gap');
    await p.keyboard.press('Tab');
    assert.equal(await p.getAttribute('#gap-status', 'role'), 'status');
    assert.equal(await p.getAttribute('#gap-status', 'aria-atomic'), 'true');
    for (const [key, id, position, minutes] of [
      ['Enter', 'inspect-gap', 1, 5], ['Space', 'inspect-gap', 2, 1],
      ['Space', 'inspect-gap', 2, 1], ['Shift+Tab', 'previous-gap', 2, 1],
      ['Enter', 'previous-gap', 1, 5], ['Enter', 'previous-gap', 1, 5]
    ]) {
      await p.keyboard.press(key);
      assert.equal(await p.evaluate(() => document.activeElement.id), id);
      assert.equal(await text(p, '#gap-status'), 'Gap ' + position + ' of 2');
      assert.ok((await text(p, '#tip')).includes(minutes + ' min without'));
      assert.equal(await p.getAttribute('#previous-gap', 'aria-disabled'), String(position === 1));
      assert.equal(await p.getAttribute('#inspect-gap', 'aria-disabled'), String(position === 2));
    }
    await p.keyboard.press('ArrowRight');
    assert.equal(await text(p, '#gap-status'), '2 gaps');
    await p.keyboard.press('ArrowLeft');
    assert.equal(await text(p, '#gap-status'), 'Gap 1 of 2');
    await p.keyboard.press('Escape');
    assert.ok(await p.isHidden('#tip'));
    assert.deepEqual(await p.evaluate(() => [localStorage.length, sessionStorage.length, document.cookie]), [0, 0, '']);
    assert.deepEqual(seen, []);
    assert.deepEqual(errors, [], 'no blocked requests or page errors');
    await p.context().close();
  }

  async function gapFromChart() {
    const p = await visit({});
    await p.click('#demo');
    const plot = p.locator('#plot');
    // 13:40 UTC lies between the two missing intervals in this fixed demo.
    const x = 32 + ((await plot.boundingBox()).width - 40) * (70 / 89.4);
    for (const [button, position] of [['#previous-gap', 1], ['#inspect-gap', 2]]) {
      await plot.click({ position: { x, y: 60 } });
      assert.match(await text(p, '#tip'), /13:40/);
      await p.mouse.move(1, 1, { steps: 8 });
      assert.equal(await text(p, '#inspect-gap'), 'Next gap');
      await p.click(button);
      assert.equal(await text(p, '#gap-status'), 'Gap ' + position + ' of 2');
    }
    await plot.press('ArrowLeft');
    await p.keyboard.press('Shift+Tab'); // peak
    await p.keyboard.press('Shift+Tab'); // next
    assert.equal(await p.evaluate(() => document.activeElement.id), 'inspect-gap');
    await p.keyboard.press('Enter');
    assert.equal(await text(p, '#gap-status'), 'Gap 2 of 2');
    await p.context().close();
  }

  async function gapRanges() {
    const p = await visit({});
    await p.click('#demo');
    await p.click('#inspect-gap');
    await p.click('#inspect-gap');
    await p.selectOption('#range', '900');
    assert.equal(await text(p, '#gap-status'), '1 gap');
    await p.click('#inspect-gap');
    assert.equal(await text(p, '#gap-status'), 'Gap 1 of 1');
    assert.match(await text(p, '#tip'), /1 min without/);
    for (const id of ['#previous-gap', '#inspect-gap']) assert.equal(await p.getAttribute(id, 'aria-disabled'), 'true');
    await p.click('#peak');
    assert.equal(await text(p, '#gap-status'), '1 gap');
    await p.selectOption('#range', 'custom');
    await p.fill('#from', '2026-12-01T13:00');
    await p.fill('#to', '2026-12-01T13:07');
    await p.dispatchEvent('#to', 'change');
    assert.equal(await text(p, '#total'), '0');
    assert.ok(await p.isHidden('#gap-nav'));
    await p.selectOption('#range', 'all');
    await p.click('#inspect-gap');
    await openFile(p, 'all-idle.jsonl');
    assert.ok(await p.isHidden('#gap-nav'));
    assert.equal(await text(p, '#gap-status'), '');
    await p.context().close();
  }

  async function gapLayout() {
    const p = await visit({ viewport: { width: 320, height: 900 }, deviceScaleFactor: 1 });
    await p.click('#demo');
    for (const theme of ['dark', 'oxblood', 'light', 'system', 'forced']) {
      if (theme === 'forced') await p.emulateMedia({ forcedColors: 'active' });
      else await p.selectOption('#theme', theme);
      await p.focus('#previous-gap');
      await p.keyboard.press('Tab');
      await p.keyboard.press('Enter');
      await p.keyboard.press('Space');
      assert.equal(await text(p, '#gap-status'), 'Gap 2 of 2');
      await fits(p);
      for (const id of ['#gap-status', '#previous-gap', '#inspect-gap']) {
        const box = await p.locator(id).boundingBox();
        assert.ok(box.x >= 0 && box.x + box.width <= 320, theme + ' ' + id);
      }
      assert.ok(await p.locator('#inspect-gap').evaluate(el =>
        el.matches(':focus-visible') && getComputedStyle(el).outlineStyle !== 'none'), theme);
      await p.keyboard.press('Escape');
    }
    await p.context().close();
  }

  await gapKeyboard();
  await gapFromChart();
  await gapRanges();
  await gapLayout();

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
      await checkReload(page, 'system', theme === 'dark' ? null : theme);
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
  await checkReload(page, 'oxblood', 'dark');
  console.log('file theme reloads', fileReads);
  await page.keyboard.press('Tab');
  assert.equal(await page.evaluate(() => document.activeElement.className), 'skip');
  await page.keyboard.press('Tab');
  assert.equal(await page.evaluate(() => document.activeElement.id), 'file');

  // Use the very same bytes offline on a stable origin, then deny file storage.
  for (const blocked of [false, true]) {
    for (const choice of ['system', 'oxblood']) {
      const control = await visit({ viewport: sizes.desktop, colorScheme: 'light' }, blocked ? url : loopback, blocked);
      assert.equal(await control.inputValue('#theme'), 'dark');
      await control.click('#demo');
      await control.selectOption('#theme', choice);
      assert.equal(await background(control), choice === 'system' ? colors.light : colors.oxblood);
      await checkReload(control, choice, null, blocked);
      await control.context().close();
    }
  }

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
