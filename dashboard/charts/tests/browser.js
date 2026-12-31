'use strict';
// Drives demo.html over file:// in Chromium. Needs Playwright.
//   node browser.js                 check behavior and compare the marks with snapshots/
//   node browser.js --update        rewrite snapshots/ and ../screenshots/ after an intended change
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require('playwright');

const UPDATE = process.argv.includes('--update');
const root = path.join(__dirname, '..');
const url = pathToFileURL(path.join(root, 'demo.html')).href;
const folder = pathToFileURL(path.join(root, '..')).href + '/';
const DESKTOP = { width: 1280, height: 900 }, PHONE = { width: 390, height: 844 };

(async () => {
  const browser = await chromium.launch();
  const problems = [];
  async function visit(scene, options, media) {
    const context = await browser.newContext({ viewport: DESKTOP, reducedMotion: 'reduce', colorScheme: 'light', ...options });
    const page = await context.newPage();
    page.on('pageerror', (e) => problems.push(e.message));
    page.on('console', (m) => { if (m.type() === 'error') problems.push(m.text()); });
    page.on('request', (r) => { if (!r.url().startsWith(folder)) problems.push('request ' + r.url()); });
    if (media) await page.emulateMedia(media);
    await page.goto(url);
    await page.selectOption('#scene', scene);
    return page;
  }
  const PLOT = '.fw-chart__plot';
  const words = (page) => page.getAttribute(PLOT, 'aria-valuetext');
  const notes = (page) => page.innerText('.fw-chart__notes');
  const box = (page) => page.locator(PLOT).boundingBox();

  // --- Snapshots of the marks. Text is hidden, so installed fonts do not matter. ---
  async function snapshots() {
    const shots = [];
    for (const scene of ['day', 'month']) for (const colorScheme of ['light', 'dark']) shots.push([`${scene}-${colorScheme}`, scene, { colorScheme }]);
    shots.push(['hour-light', 'hour', {}], ['sampled-dark', 'sampled', { colorScheme: 'dark' }],
      ['day-more-contrast-light', 'day', {}, { contrast: 'more' }], ['day-more-contrast-dark', 'day', { colorScheme: 'dark' }, { contrast: 'more' }],
      ['day-forced-colors', 'day', {}, { forcedColors: 'active' }]);
    await Promise.all(shots.map(async ([name, scene, options, media]) => {
      const page = await visit(scene, options, media);
      await page.evaluate(() => { document.querySelectorAll('.fw-chart svg text').forEach((t) => t.setAttribute('visibility', 'hidden')); document.getElementById('chart').style.width = '900px'; });
      await page.waitForFunction(() => document.querySelector('.fw-chart__plot svg').getAttribute('viewBox').startsWith('0 0 900 '));
      await page.evaluate(() => document.querySelectorAll('.fw-chart svg text').forEach((t) => t.setAttribute('visibility', 'hidden')));
      const actual = await page.locator('.fw-chart__plot svg').screenshot();
      const file = path.join(__dirname, 'snapshots', name + '.png');
      if (UPDATE) { fs.mkdirSync(path.dirname(file), { recursive: true }); fs.writeFileSync(file, actual); return; }
      const different = await page.evaluate(async (pair) => {
        const [a, b] = await Promise.all(pair.map(async (data) => {
          const bytes = Uint8Array.from(atob(data), (c) => c.charCodeAt(0)), image = await createImageBitmap(new Blob([bytes], { type: 'image/png' }));
          const canvas = new OffscreenCanvas(image.width, image.height), g = canvas.getContext('2d');
          g.drawImage(image, 0, 0);
          return g.getImageData(0, 0, image.width, image.height);
        }));
        if (a.width !== b.width || a.height !== b.height) return Infinity;
        // A few strongly changed pixels are a moved line; many slightly changed ones are a changed tint.
        let strong = 0, slight = 0;
        for (let i = 0; i < a.data.length; i += 4) {
          const d = Math.max(...[0, 1, 2].map((k) => Math.abs(a.data[i + k] - b.data[i + k])));
          if (d > 24) strong++;
          if (d > 2) slight++;
        }
        return strong > 40 || slight > 1500 ? slight : 0;
      }, [actual.toString('base64'), fs.readFileSync(file).toString('base64')]);
      if (different) {
        const saved = path.join(fs.mkdtempSync(path.join(os.tmpdir(), 'flowwatch-chart-')), name + '.png');
        fs.writeFileSync(saved, actual);
        assert.fail(`${name}: ${different} pixels differ from the snapshot; see ${saved}`);
      }
    }));
  }

  async function screenshots() {
    if (!UPDATE) return;
    fs.mkdirSync(path.join(root, 'screenshots'), { recursive: true });
    await Promise.all([['desktop-light', 'day', {}], ['desktop-dark', 'month', { colorScheme: 'dark' }], ['phone-light', 'hour', { viewport: PHONE }],
      ['phone-dark', 'day', { viewport: PHONE, colorScheme: 'dark' }]].map(async ([name, scene, options]) => {
      const page = await visit(scene, { deviceScaleFactor: 2, ...options });
      const b = await box(page);
      await page.mouse.move(b.x + b.width * 0.3, b.y + 120);
      await page.locator('section.fw-card').screenshot({ path: path.join(root, 'screenshots', name + '.png') });
    }));
  }

  async function mouse() {
    const page = await visit('day'), b = await box(page);
    await page.mouse.move(b.x + b.width / 2, b.y + 80);
    assert.ok(await page.isVisible('.fw-chart__tip'));
    assert.equal((await page.innerText('.fw-chart__tip')).split('\n').join('. '), await words(page), 'the tooltip and the spoken text agree');
    assert.match(await words(page), /^Average [\d.]+ records\/s\. Prior day: [\d.]+ records\/s\. .* UTC/);
    await page.mouse.move(5, 5);
    assert.ok(await page.isHidden('.fw-chart__tip'));

    await page.mouse.move(b.x + b.width * 0.4, b.y + 80);
    await page.mouse.down();
    await page.mouse.move(b.x + b.width * 0.5, b.y + 90, { steps: 5 });
    assert.match(await words(page), /Selected/);
    await page.mouse.up();
    const zoomed = await notes(page);
    assert.match(zoomed, /^30 Nov 23:\d\d to 1 Dec 0[12]:\d\d UTC\./);
    assert.doesNotMatch(zoomed, /Each point covers/, 'zooming shows single windows');
    assert.match(await page.innerText('[role=status]'), /Zoomed to/);
    await page.click('text=Reset zoom');
    assert.match(await notes(page), /^30 Nov 14:00 to 1 Dec 14:00 UTC/);
    assert.ok(await page.isHidden('text=Reset zoom'));
    await page.mouse.click(b.x + b.width / 2, b.y + 80);
    assert.ok(await page.isHidden('text=Reset zoom'), 'a click is not a selection');
  }

  async function keyboard() {
    const page = await visit('hour');
    await page.focus('text=Select range');
    await page.keyboard.press('Tab');
    assert.ok(await page.evaluate(() => document.activeElement.matches('.fw-chart__plot')));
    assert.match(await words(page), /13:00 to 13:01/);
    await page.keyboard.press('ArrowRight');
    assert.match(await words(page), /13:01 to 13:02/);
    for (let i = 0; i < 10; i++) await page.keyboard.press('ArrowRight');
    assert.match(await words(page), /^0 records\/s.*Measured zero/);
    await page.keyboard.press('End');
    assert.match(await words(page), /^Unknown/, 'gaps are stops too');
    await page.keyboard.press('ArrowLeft');
    assert.match(await words(page), /9,000 records in 23\.4 s/);
    await page.keyboard.press('Home');
    for (let i = 0; i < 4; i++) await page.keyboard.press('Shift+ArrowRight');
    assert.match(await words(page), /Selected 1 Dec 13:00 to 13:05 UTC/);
    await page.keyboard.press('Escape');
    assert.doesNotMatch(await words(page), /Selected/);
    for (let i = 0; i < 4; i++) await page.keyboard.press('Shift+ArrowLeft');
    await page.keyboard.press('Enter');
    assert.match(await notes(page), /^1 Dec 13:00 to 13:05 UTC/);
    assert.ok(await page.evaluate(() => document.activeElement.matches('.fw-chart__plot')), 'focus stays');
    await page.keyboard.press('Escape');
    assert.match(await notes(page), /^1 Dec 13:00 to 14:00 UTC/);
    assert.equal(await page.evaluate(() => getComputedStyle(document.activeElement).outlineWidth), '3px');
  }

  async function touch() {
    // One page per gesture: Chromium swallows a tap that follows a fast swipe, because it stops the fling.
    async function phone() {
      const page = await visit('hour', { viewport: PHONE, hasTouch: true, isMobile: true });
      await page.locator(PLOT).scrollIntoViewIfNeeded();
      const cdp = await page.context().newCDPSession(page);
      const swipe = async (a, z) => {
        const b = await box(page), at = (f) => [{ x: b.x + b.width * f, y: b.y + 90 }];
        await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: at(a) });
        for (let i = 1; i <= 5; i++) await cdp.send('Input.dispatchTouchEvent', { type: 'touchMove', touchPoints: at(a + (z - a) * i / 5) });
        await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
      };
      return { page, swipe };
    }
    const read = await phone();
    await read.swipe(0.3, 0.6);
    assert.ok(await read.page.isVisible('.fw-chart__tip'), 'the last point stays readable after a touch');
    assert.ok(await read.page.isHidden('text=Reset zoom'), 'a swipe reads, it does not zoom');
    const { page, swipe } = await phone();
    await page.tap('text=Select range');
    await page.waitForSelector('.fw-chart [aria-pressed=true]', { timeout: 5000 });
    await swipe(0.3, 0.6);
    assert.ok(await page.isVisible('text=Reset zoom'));
    assert.equal(await page.getAttribute('text=Select range', 'aria-pressed'), 'false');
    assert.equal(await page.evaluate((s) => getComputedStyle(document.querySelector(s)).touchAction, PLOT), 'pan-y', 'the page can still scroll');
  }

  async function honesty() {
    let page = await visit('hour');
    // Follow every subpath and make sure none crosses a gap.
    const crossing = await page.evaluate(() => {
      const holes = [...document.querySelectorAll('.fw-chart__gap')].map((r) => [Number(r.getAttribute('x')), Number(r.getAttribute('x')) + Number(r.getAttribute('width'))]);
      const paths = [...document.querySelectorAll('.fw-trace:not(.fw-trace--prior)')].flatMap((p) => p.getAttribute('d').split('M').slice(1));
      const xs = paths.map((d) => d.split('L').map((q) => Number(q.split(' ')[0])));
      return { holes: holes.length, lines: xs.length, bad: xs.filter((x) => holes.some(([a, b]) => x[0] < a + 1 && x.at(-1) > b - 1)).length };
    });
    assert.deepEqual(crossing, { holes: 4, lines: 4, bad: 0 });
    page = await visit('empty');
    assert.match(await page.textContent('.fw-chart__plot svg'), /No data in this range/);
    assert.match(await notes(page), /unknown, not zero/);
    page = await visit('idle');
    assert.doesNotMatch(await notes(page), /gap/);
    page = await visit('sampled');
    assert.match(await notes(page), /as observed, not scaled up/);
    page = await visit('outlier');
    assert.match(await page.textContent('.fw-chart__plot svg'), /40K/, 'full scale is the default');
    await page.click('text=Focus on typical values');
    assert.match(await notes(page), /The axis stops at 800\. Arrows mark 1 higher point, up to 34,872 records\/s/);
    assert.equal(await page.locator('.fw-chart__over').count(), 1);
  }

  async function table() {
    const page = await visit('hour');
    await page.click('text=Show as table');
    const rows = await page.locator('.fw-chart tbody tr').allInnerTexts();
    const stops = Number(await page.getAttribute(PLOT, 'aria-valuemax'));
    assert.equal(rows.length, stops, 'the table has every point and gap');
    assert.ok(rows.some((r) => /Unknown/.test(r) && /4 min unknown/.test(r)) && rows.some((r) => /Measured zero/.test(r)));
    await page.selectOption('#scene', 'day');
    assert.deepEqual(await page.locator('.fw-chart thead th').allInnerTexts(), ['Time (UTC)', 'Average/s', 'Lowest/s', 'Highest/s', 'Count', 'Measured', 'Prior day/s', 'Notes']);
  }

  async function updates() {
    const page = await visit('hour');
    await page.evaluate(() => {
      document.getElementById('chart').replaceWith(Object.assign(document.createElement('div'), { id: 'chart' }));
      window.zooms = [];
      window.data = FlowChartDemo.scene('hour');
      window.chart = FlowChart.create(document.getElementById('chart'), { label: 'x', metric: 'records', onZoom: (r) => window.zooms.push(r) });
      window.chart.update(window.data);
      // A minute later, one more window has arrived.
      window.later = () => {
        const d = FlowChartDemo.scene('hour');
        d.range = { start: d.range.start + 60000, end: d.range.end + 60000 };
        window.chart.update(d);
      };
    });
    await page.focus(PLOT);
    await page.keyboard.press('Home');
    for (let i = 0; i < 5; i++) await page.keyboard.press('ArrowRight');
    await page.keyboard.press('Shift+ArrowRight');
    const before = await words(page);
    await page.evaluate(() => window.later());
    assert.equal(await words(page), before, 'new data keeps the point and the selection');
    await page.keyboard.press('Escape');

    const b = await box(page);
    await page.mouse.move(b.x + b.width * 0.3, b.y + 80);
    await page.mouse.down();
    await page.mouse.move(b.x + b.width * 0.5, b.y + 80, { steps: 3 });
    await page.evaluate(() => { document.querySelector('.fw-chart__grid').dataset.old = '1'; window.later(); });
    assert.equal(await page.locator('[data-old]').count(), 1, 'the chart holds still during a drag');
    await page.mouse.up();
    const zooms = await page.evaluate(() => window.zooms);
    assert.equal(zooms.length, 1);
    assert.equal(zooms[0].start % 60000, 0, 'a selection covers whole windows');
    await page.evaluate(() => window.later());
    assert.equal(await page.isVisible('text=Reset zoom'), true, 'new data keeps the zoom');
    await page.evaluate(() => window.chart.loading());
    assert.equal(await page.getAttribute('#chart', 'aria-busy'), 'true');
    await page.evaluate(() => { const d = FlowChartDemo.scene('hour'); d.prior.label = '<img src=x onerror=alert(1)>' + 'long'.repeat(60); window.chart.update(d); });
    assert.equal(await page.locator('#chart img').count(), 0, 'labels are text');
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, 'long labels wrap');
    await page.setViewportSize(PHONE);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, 'long labels wrap on a phone');
    await page.evaluate(() => window.chart.destroy());
    assert.equal(await page.evaluate(() => document.getElementById('chart').childElementCount), 0);
  }

  async function layout() {
    const page = await visit('sampled');
    for (const width of [320, 390, 640, 900, 1440]) {
      await page.setViewportSize({ width, height: 800 });
      await page.waitForFunction((s) => { const p = document.querySelector(s); return p.querySelector('svg').getAttribute('viewBox').split(' ')[2] === String(p.clientWidth); }, PLOT);
      const bad = await page.evaluate(() => {
        const out = [], svg = document.querySelector('.fw-chart__plot svg').getBoundingClientRect(), texts = [...document.querySelectorAll('.fw-chart__plot text')].map((t) => t.getBoundingClientRect());
        if (document.documentElement.scrollWidth > innerWidth) out.push('page scrolls sideways');
        for (const t of texts) if (t.left < svg.left - 1 || t.right > svg.right + 1) out.push('label outside the chart');
        const x = texts.filter((t) => t.top > svg.bottom - 24).sort((p, q) => p.left - q.left);
        x.forEach((t, i) => { if (i && t.left < x[i - 1].right + 2) out.push('time labels touch'); });
        for (const b of document.querySelectorAll('.fw-chart button')) if (b.getClientRects().length && b.getBoundingClientRect().height < 24) out.push('small button');
        return out;
      });
      assert.deepEqual(bad, [], `at ${width}px`);
    }
  }

  // Runs alone, so other pages do not disturb the numbers.
  async function cost() {
    const out = [];
    for (const [scene, viewport] of [['day', DESKTOP], ['month', DESKTOP], ['month', PHONE]]) {
      const page = await visit('empty', { viewport }), cdp = await page.context().newCDPSession(page);
      const heap = async () => { await cdp.send('HeapProfiler.collectGarbage'); return (await cdp.send('Runtime.getHeapUsage')).usedSize; };
      await page.evaluate((s) => {
        window.data = FlowChartDemo.scene(s);
        window.chart = FlowChart.create(document.getElementById('chart'), { label: 'x', metric: 'records' });
      }, scene);
      const before = await heap();
      const times = await page.evaluate(async () => {
        const t = [];
        for (let i = 0; i < 21; i++) {
          const a = performance.now();
          window.chart.update(window.data);
          document.querySelector('.fw-chart__plot').getBoundingClientRect(); // include layout
          t.push(performance.now() - a);
          await new Promise((r) => requestAnimationFrame(r));
        }
        return { first: t[0], median: t.slice(1).sort((x, y) => x - y)[10] };
      });
      const kept = (await heap()) - before, windows = await page.evaluate(() => window.data.windows.length);
      const nodes = await page.locator('.fw-chart__plot svg *').count();
      out.push(`${scene} at ${viewport.width}px: ${windows} windows, first draw ${times.first.toFixed(1)} ms, median ${times.median.toFixed(1)} ms, ${(kept / 1048576).toFixed(2)} MB kept, ${nodes} SVG nodes`);
      assert.ok(times.median < 500, `${scene} is slow: ${times.median} ms`);
      assert.ok(kept < 30 * 1048576, `${scene} keeps ${kept} bytes`);
      assert.ok(nodes < 200, `${scene} draws ${nodes} nodes`);
    }
    return out;
  }

  const report = await cost();
  await Promise.all([snapshots(), screenshots(), mouse(), keyboard(), touch(), honesty(), table(), updates(), layout()]);
  assert.deepEqual(problems, []);
  await browser.close();
  console.log(report.join('\n') + '\nchart checks passed');
})().catch((e) => { console.error(e); process.exit(1); });
