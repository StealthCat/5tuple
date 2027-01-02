'use strict';
// Drives demo.html over file:// in Chromium. Compares tests/snapshots and refreshes ../screenshots.
// UPDATE_SNAPSHOTS=1 rewrites the snapshots. Needs Playwright.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require('playwright');

const root = path.join(__dirname, '..');
const url = pathToFileURL(path.join(root, 'demo.html')).href;
const folder = pathToFileURL(path.join(root, '..')).href + '/';
const DESKTOP = { width: 1280, height: 900 }, PHONE = { width: 390, height: 844 };

(async () => {
  const browser = await chromium.launch();
  const problems = [];
  async function visit(options, media, theme = 'system') {
    const context = await browser.newContext({ viewport: DESKTOP, colorScheme: 'light', locale: 'en-US', ...options });
    // The named drawings exercise the device scheme via an explicit System choice.
    await context.addInitScript((value) => localStorage.setItem('flowwatch.theme', value), theme);
    const page = await context.newPage();
    page.on('pageerror', (e) => problems.push(e.message));
    page.on('console', (m) => { if (m.type() === 'error') problems.push(m.text()); });
    page.on('request', (r) => { if (!r.url().startsWith(folder)) problems.push('request ' + r.url()); });
    if (media) await page.emulateMedia(media);
    await page.goto(url);
    assert.equal(await page.inputValue('#theme'), theme);
    if (!media?.forcedColors) assert.equal(await page.evaluate(() => getComputedStyle(document.body).backgroundColor),
      options?.colorScheme === 'dark' ? 'rgb(8, 19, 39)' : 'rgb(243, 246, 246)');
    return page;
  }
  const plot = (id) => `#${id} .fc-plot`;
  const value = (page, id) => page.getAttribute(plot(id), 'aria-valuetext');
  const range = (page, id) => page.evaluate((i) => window.charts[i].range(), id);
  const text = (page, id) => page.innerText('#' + id);

  // The drawing as a standalone SVG with resolved colors. No font measurement is involved, so it is the same on every machine.
  const drawing = (page, id) => page.evaluate((sel) => {
    const live = document.querySelector(sel + ' svg'), copy = live.cloneNode(true), a = live.querySelectorAll('*'), b = copy.querySelectorAll('*');
    a.forEach((n, i) => {
      const s = getComputedStyle(n), c = b[i];
      if (['path', 'rect', 'circle', 'text'].includes(n.localName) && !n.closest('clipPath')) {
        if (!c.hasAttribute('fill')) c.setAttribute('fill', s.fill);
        if (s.stroke !== 'none') { c.setAttribute('stroke', s.stroke); c.setAttribute('stroke-width', s.strokeWidth); }
        if (s.strokeDasharray !== 'none') c.setAttribute('stroke-dasharray', s.strokeDasharray);
        if (s.opacity !== '1') c.setAttribute('opacity', s.opacity);
      }
      c.removeAttribute('class');
    });
    copy.setAttribute('xmlns', 'http://www.w3.org/2000/svg');
    copy.setAttribute('font-family', 'sans-serif'); copy.setAttribute('font-size', '12');
    copy.querySelectorAll('[visibility]').forEach((n) => n.remove());
    const panel = getComputedStyle(live.closest('.fw-card')).backgroundColor;
    return copy.outerHTML.replace(/<defs>/, `<rect width="100%" height="100%" fill="${panel}"/><defs>`).replace(/></g, '>\n<') + '\n';
  }, plot(id));

  async function snapshots() {
    const themes = [['light', { colorScheme: 'light' }], ['dark', { colorScheme: 'dark' }], ['high-contrast', {}, { contrast: 'more' }], ['forced-colors', {}, { forcedColors: 'active' }]];
    const stale = [];
    await Promise.all(themes.map(async ([theme, options, media]) => {
      const page = await visit(options, media);
      for (const id of theme === 'light' || theme === 'dark' ? ['hour', 'day', 'month'] : ['hour']) {
        const file = path.join(__dirname, 'snapshots', `${id}-${theme}.svg`), now = await drawing(page, id);
        if (process.env.UPDATE_SNAPSHOTS) fs.writeFileSync(file, now);
        else if (!fs.existsSync(file) || fs.readFileSync(file, 'utf8').replace(/\r\n/g, '\n') !== now) stale.push(path.basename(file));
      }
    }));
    assert.deepEqual(stale, [], 'drawing changed. If intended, rerun with UPDATE_SNAPSHOTS=1 and review the SVG diff');
  }

  async function screenshots() {
    const shots = [['desktop-light', {}], ['desktop-dark', { colorScheme: 'dark' }], ['phone-light', { viewport: PHONE, hasTouch: true }], ['phone-dark', { viewport: PHONE, hasTouch: true, colorScheme: 'dark' }],
      ['forced-colors', { viewport: { width: DESKTOP.width, height: 5000 } }, { forcedColors: 'active' }]];
    await Promise.all(shots.map(async ([name, options, media]) => {
      const page = await visit({ deviceScaleFactor: name.startsWith('phone') ? 2 : 1, ...options }, media);
      await page.click('#outlier button:has-text("Focus on usual values")');
      await page.focus(plot('hour')); // a mouse was used last, so move once to show the readout
      await page.keyboard.press('Home');
      for (let i = 0; i < 4; i++) await page.keyboard.press('PageUp');
      if (name === 'forced-colors') {
        // fullPage can drop forced colors. Clip only the unused space below the demo.
        const clip = await page.evaluate(async () => {
          await document.fonts.ready;
          const doc = document.documentElement;
          if (scrollX || scrollY || doc.scrollWidth > innerWidth || doc.scrollHeight > innerHeight) return null;
          return { x: 0, y: 0, width: innerWidth, height: document.body.offsetHeight };
        });
        assert.ok(clip, 'forced-colors example must fit in the initial viewport');
        assert.ok(await page.locator(plot('hour')).evaluate(p => p.matches(':focus-visible')), 'hour plot has keyboard focus');
        assert.equal(await value(page, 'hour'), '579.28 records/s, Dec 1, 13:24 to 13:25 UTC. Prior hour: 539.78 records/s');
        assert.ok(await page.isVisible('#hour .fc-tip'));
        await page.screenshot({ path: path.join(root, 'screenshots', name + '.png'), clip, animations: 'disabled' });
        return;
      }
      await page.screenshot({ path: path.join(root, 'screenshots', name + '.png'), fullPage: true });
    }));
  }

  async function keyboard() {
    const page = await visit();
    for (let i = 0; i < 20 && !(await page.evaluate(() => document.activeElement.matches('#hour .fc-plot'))); i++) await page.keyboard.press('Tab');
    assert.match(await value(page, 'hour'), /13:59 to 14:00 UTC.*Prior hour: [\d.,]+ records\/s/, 'focus starts at the newest point');
    assert.ok(await page.isVisible('#hour .fc-tip'));
    await page.keyboard.press('Home');
    assert.match(await value(page, 'hour'), /13:00 to 13:01/);
    await page.keyboard.press('ArrowLeft');
    assert.match(await value(page, 'hour'), /13:00 to 13:01/, 'stops at the edge');
    for (let i = 0; i < 29; i++) await page.keyboard.press('ArrowRight');
    assert.match(await value(page, 'hour'), /^Unknown, Dec 1, 13:29 to 13:33 UTC\. No usable window for 4 min\. Prior hour: [\d.]+/);
    assert.match(await page.innerText('#hour .fc-tip'), /^Unknown\n/);
    await page.keyboard.press('Escape');
    assert.ok(await page.isHidden('#hour .fc-tip'));

    await page.keyboard.press('Home');
    for (let i = 0; i < 4; i++) await page.keyboard.press('Shift+ArrowRight');
    assert.match(await value(page, 'hour'), /Selected Dec 1, 13:00 to 13:05 UTC/);
    await page.keyboard.press('Escape');
    assert.doesNotMatch(await value(page, 'hour'), /Selected/);
    for (let i = 0; i < 4; i++) await page.keyboard.press('Shift+ArrowRight');
    await page.keyboard.press('Enter');
    const zoomed = await range(page, 'hour');
    assert.equal(zoomed.to - zoomed.from, 5 * 60000);
    assert.match(await page.textContent('#hour > .fc > [role=status]'), /Showing Dec 1, 13:04 to 13:09 UTC, 5 points/);
    assert.ok(await page.evaluate(() => document.activeElement.matches('#hour .fc-plot')), 'zoom keeps focus');
    await page.focus('#hour button:has-text("Reset zoom")');
    await page.keyboard.press('Enter');
    assert.equal(await range(page, 'hour'), null);
    assert.ok(await page.evaluate(() => /Reset/.test(document.activeElement.textContent)), 'reset keeps focus');
    // Zooming into a bucketed range must reach single windows and then stop.
    await page.focus(plot('month'));
    await page.keyboard.press('End');
    for (let i = 0; i < 40; i++) await page.keyboard.press('Enter');
    assert.match(await text(page, 'month'), /One point per window/);
    assert.equal(await page.getAttribute(plot('month'), 'aria-valuemax'), '1');
    assert.equal(await page.getAttribute('#month button:has-text("Zoom in")', 'aria-disabled'), 'true');
  }

  async function mouse() {
    const page = await visit();
    await page.locator(plot('day')).evaluate((e) => e.scrollIntoView({ block: 'center' }));
    const box = await page.locator(plot('day')).boundingBox(), y = box.y + 100;
    await page.mouse.move(box.x + 300, y);
    assert.match(await page.innerText('#day .fc-tip'), /records\/s\n.*UTC\nWindows from .* to .*/);
    await page.mouse.move(box.x + 300, box.y - 60);
    assert.ok(await page.isHidden('#day .fc-tip'));
    // Drag right to left, and let go outside the plot.
    await page.mouse.move(box.x + 700, y);
    await page.mouse.down();
    await page.mouse.move(box.x + 400, y, { steps: 5 });
    assert.equal(await page.getAttribute('#day .fc-brush', 'visibility'), 'visible');
    await page.mouse.move(box.x + 400, box.y - 30);
    await page.mouse.up();
    const z = await range(page, 'day'), hours = (z.to - z.from) / 3600000;
    assert.ok(hours > 5 && hours < 8, String(hours));
    assert.match(await text(page, 'day'), /\(zoomed\)/);
    await page.click('#day button:has-text("Reset zoom")');
    assert.equal(await range(page, 'day'), null);
    await page.mouse.click(box.x + 500, y);
    assert.equal(await range(page, 'day'), null, 'a click is not a zoom');

    assert.match(await text(page, 'outlier'), /Highest window: 52,300 records\/s/);
    await page.click('#outlier button:has-text("Focus on usual values")');
    assert.match(await text(page, 'outlier'), /The scale stops at [\d,]+ records\/s\. 1 point marked with a triangle goes higher/);
    assert.equal(await page.locator('#outlier .fc-over').count(), 1);
  }

  async function touch() {
    const page = await visit({ viewport: PHONE, hasTouch: true, isMobile: true });
    await page.locator(plot('hour')).scrollIntoViewIfNeeded();
    const box = await page.locator(plot('hour')).boundingBox(), y = box.y + 90;
    await page.touchscreen.tap(box.x + 100, y);
    assert.ok(await page.isVisible('#hour .fc-tip'), 'tap shows a point');
    const cdp = await page.context().newCDPSession(page);
    // At human speed: Chromium treats an instant swipe as a fling and ignores the next tap.
    const swipe = async (a, b) => {
      await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x: box.x + a, y: box.y + 90 }] });
      for (let i = 1; i <= 6; i++) { await page.waitForTimeout(30); await cdp.send('Input.dispatchTouchEvent', { type: 'touchMove', touchPoints: [{ x: box.x + a + (b - a) * i / 6, y: box.y + 90 }] }); }
      await page.waitForTimeout(150);
      await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
    };
    const before = await value(page, 'hour');
    await swipe(100, 260);
    assert.notEqual(await value(page, 'hour'), before, 'swipe reads along the line');
    assert.equal(await range(page, 'hour'), null, 'swipe alone does not zoom');
    await page.tap('#hour button:has-text("Select range")');
    await page.locator(plot('hour')).evaluate((e) => e.scrollIntoView({ block: 'center' }));
    Object.assign(box, await page.locator(plot('hour')).boundingBox());
    await swipe(100, 220);
    assert.ok(await range(page, 'hour'), 'drag zooms once Select range is on');
    assert.equal(await page.getAttribute('#hour button:has-text("Select range")', 'aria-pressed'), 'false');
    // Two taps select a range without any drag.
    await page.tap('#hour button:has-text("Reset zoom")');
    await page.tap('#hour button:has-text("Select range")');
    await page.locator(plot('hour')).evaluate((e) => e.scrollIntoView({ block: 'center' }));
    Object.assign(box, await page.locator(plot('hour')).boundingBox());
    await page.touchscreen.tap(box.x + 100, box.y + 90);
    assert.equal(await range(page, 'hour'), null);
    assert.equal(await page.getAttribute('#hour .fc-brush', 'visibility'), 'visible');
    assert.match(await page.textContent('#hour > .fc > [role=status]'), /Choose the last point/);
    await page.touchscreen.tap(box.x + 220, box.y + 90);
    const two = await range(page, 'hour');
    assert.ok(two && two.to - two.from > 10 * 60000 && two.to - two.from < 40 * 60000, JSON.stringify(two));
  }

  async function table() {
    const page = await visit();
    const cells = (id) => page.$$eval(`#${id} tbody tr`, (rows) => rows.map((r) => [...r.children].map((c) => c.textContent)));
    const open = async (id) => { await page.click(`#${id} summary`); await page.waitForSelector(`#${id} tbody tr`); };
    await open('hour');
    const rows = await cells('hour');
    assert.equal(rows.length, 57, '56 windows and one gap');
    assert.deepEqual(rows[29].slice(0, 6), ['2026-12-01 13:29:00', '2026-12-01 13:33:00', 'Unknown', 'Unknown', 'Unknown', 'Unknown']);
    assert.equal(rows[29].at(-1), 'No usable window for 4 min');
    await page.focus(plot('hour'));
    await page.keyboard.press('Home');
    assert.ok((await value(page, 'hour')).startsWith(rows[0][2] + ' records/s'), 'table and plot agree');
    await open('day');
    assert.equal((await cells('day')).length, 100);
    await page.click('#day button:has-text("Next page")');
    assert.match(await text(page, 'day'), /Page 2 of 3/);
    await open('idle');
    assert.ok((await cells('idle')).every((r) => r[2] === '0' && /Idle/.test(r.at(-1))));
    await open('empty');
    assert.equal((await cells('empty'))[0][2], 'Unknown');
  }

  // The data table with the keyboard: opened and entered without a pause, and resized while in use.
  async function tableFocus(name, viewport, media) {
    const page = await visit({ viewport }, media), keys = page.keyboard;
    const where = () => page.evaluate(() => {
      const n = document.activeElement, s = n.closest('section');
      return `${s ? s.id : '-'} ${n.matches('.fc-table') ? 'table' : n.matches('summary') ? 'summary' : n.matches('.fc-plot') ? 'plot' : n.textContent.trim() || n.localName}`;
    });
    const at = async (expected, when) => assert.equal(await where(), expected, `${name}: ${when}`);
    const frames = () => page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(done)))));
    const state = (id) => page.evaluate((i) => {
      const s = document.getElementById(i), w = s.querySelector('.fc-table'), pager = s.querySelector('.fc-pager');
      const list = [...w.querySelectorAll('tbody tr')], edge = w.getBoundingClientRect().top;
      return { top: w.scrollTop, max: w.scrollHeight - w.clientHeight, first: list.findIndex((r) => r.getBoundingClientRect().bottom > edge + 1), label: w.getAttribute('aria-label'), page: pager.checkVisibility() ? pager.querySelector('span').textContent : '',
        rows: list.map((r) => [...r.children].map((c) => c.textContent).join('|')), selected: /Selected.*/.exec(s.querySelector('.fc-plot').getAttribute('aria-valuetext'))?.[0] };
    }, id);

    // Fixed order: open, move on, and only then the toggle event. A page cannot press Tab itself, so this takes the first stop after the summary.
    const order = await page.evaluate(async () => {
      const d = document.querySelector('#hour details'), log = [], rows = () => d.querySelectorAll('tbody tr').length;
      log.push('closed ' + rows());
      const toggled = new Promise((done) => d.addEventListener('toggle', () => { log.push('toggle'); done(); }, { once: true }));
      d.querySelector('summary').focus(); d.querySelector('summary').click();
      log.push((d.open ? 'open ' : 'shut ') + rows());
      const next = [...d.querySelectorAll('[tabindex="0"], button')].find((n) => n.checkVisibility());
      if (next) next.focus();
      log.push(next && next.matches('.fc-table') && document.activeElement === next ? 'entered ' + rows() : 'no region to enter');
      if (next) next.scrollTop = 100; // reading has begun
      await toggled; await new Promise((done) => setTimeout(done));
      log.push(document.activeElement === next && next.scrollTop === 100 ? 'stayed ' + rows() : 'focus or place lost');
      d.open = false; await new Promise((done) => d.addEventListener('toggle', () => setTimeout(done), { once: true }));
      log.push('closed ' + rows());
      return log;
    });
    assert.deepEqual(order.map((s) => s.replace(/[1-9]\d+/, 'some')), ['closed 0', 'open 0', 'entered some', 'toggle', 'stayed some', 'closed 0'], name);

    // Real keys, sent together. day has several pages on a desktop. Few points fit on a short screen, so one page there.
    const paged = viewport === DESKTOP;
    for (const id of ['hour', 'day']) for (let i = 0; i < 5; i++) {
      await page.focus(`#${id} summary`);
      await Promise.all([keys.press('Enter'), keys.press('Tab')]);
      await at(id + ' table', 'Enter and Tab');
      await frames();
      await at(id + ' table', 'after the toggle event');
      await keys.press('Shift+Tab');
      await at(id + ' summary', 'back to the summary');
      await Promise.all([keys.press('Enter'), keys.press('Tab')]); // closed again, so Tab leaves the chart
      await at((id === 'hour' ? 'day' : 'month') + ' plot', 'past a closed table');
      await frames();
      assert.equal(await page.locator(`#${id} tbody tr`).count(), 0, name + ': a closed table has no rows');
    }
    await page.focus('#day summary');
    await Promise.all([keys.press('Enter'), keys.press('Tab'), keys.press('Tab')]);
    await at(paged ? 'day Previous page' : 'month plot', 'Enter, Tab, Tab');
    await page.focus('#day summary');
    await keys.press('Enter');
    await frames();

    // Resizing in use. A range with its first point chosen outlives the focus of the plot, so it has to survive as well.
    await page.click('#hour button:has-text("Select range")');
    await page.click(plot('hour'), { position: { x: 120, y: 60 } });
    await page.evaluate(() => { document.querySelectorAll('#hour details, #day details').forEach((d) => { d.open = true; }); });
    await frames();
    const resize = async (by) => {
      const width = page.viewportSize().width + by;
      await page.setViewportSize({ width, height: viewport.height });
      await page.waitForFunction(() => [...document.querySelectorAll('.fc-plot svg')].every((s) => +s.getAttribute('width') === s.parentNode.clientWidth));
      await frames();
    };
    const scrolled = (id, past) => page.waitForFunction(([i, y]) => document.querySelector(`#${i} .fc-table`).scrollTop > y, [id, past]);
    for (const id of ['hour', 'day']) {
      if (id === 'day' && paged) {
        await page.focus('#day .fc-table');
        await keys.press('PageDown');
        await scrolled('day', 0);
        await page.focus('#day button:has-text("Next page")');
        await keys.press('Enter');
        await at('day Next page', 'paging keeps the button');
        await page.waitForTimeout(300); // the scroll by PageDown must not go on in the new page
        assert.equal((await state('day')).top, 0, name + ': a new page starts at the top');
        await keys.press('Shift+Tab'); await keys.press('Shift+Tab');
      } else await page.focus(`#${id} .fc-table`);
      await at(id + ' table', 'in the table');
      await keys.press('PageDown');
      await scrolled(id, 0);
      await page.waitForTimeout(300); // the end of a smooth scroll
      const before = await state(id);
      await page.evaluate((i) => { window.old = document.querySelector(`#${i} .fc-table table`); }, id);
      for (const by of [45, -45]) {
        await resize(by);
        await at(id + ' table', `resized by ${by}`);
        const now = await state(id);
        // Rows get lower in a wider table, and the browser then moves the offset to keep the row at the top. So compare rows, not pixels.
        assert.ok(before.first > 0 && now.top > 0 && now.top <= now.max + 1 && Math.abs(now.first - before.first) <= 1, `${name}: ${id} went from row ${before.first} to ${now.first}`);
        assert.deepEqual([now.label, now.page, now.selected, now.rows], [before.label, before.page, before.selected, before.rows], name + ': the same table after a resize');
      }
      assert.ok(await page.evaluate(() => !window.old.isConnected), name + ': the resize did redraw the table');
      if (id === 'hour') {
        assert.match(before.selected, /^Selected Dec 1, 13:\d\d to 13:\d\d UTC/);
        assert.ok(before.rows.some((r) => /^2026-12-01 13:29:00\|2026-12-01 13:33:00\|Unknown.*No usable window for 4 min$/.test(r)), name + ': gap row');
      } else assert.match(before.page, paged ? /^Page 2 of 3$/ : /^$/);
      const top = (await state(id)).top;
      await keys.press('PageDown');
      await scrolled(id, top);
      // Someone who leaves, before or during the redraw, is not pulled back.
      await keys.press('Shift+Tab');
      await resize(45);
      await at(id + ' summary', 'left before a resize');
      await keys.press('Tab');
      await page.evaluate((i) => new Promise((done) => { // the chart has seen its new width, and redraws in the next frame
        const card = document.getElementById(i);
        let calls = 0;
        const sizes = new ResizeObserver(() => {
          if (!calls++) return setTimeout(() => { card.style.paddingRight = '60px'; });
          sizes.disconnect(); document.querySelector('#month .fc-plot').focus(); done();
        });
        sizes.observe(card.querySelector('.fc-plot'));
      }), id);
      await frames();
      await at('month plot', 'left during a resize');
      await page.evaluate((i) => { document.getElementById(i).style.paddingRight = ''; }, id);
      await resize(-45);
      await at('month plot', 'still there');
    }
    await page.context().close();
  }

  async function updates() {
    const page = await visit();
    const out = await page.evaluate(() => {
      const S = FlowSynthetic, H = 3600000, M = 60000, calls = [], host = document.getElementById('hour');
      const rows = FlowChart.fromSummary(S.windows(120), 'records');
      const c = FlowChart.create(host, { title: '<img src=x onerror=alert(1)>', rows, from: S.NOW - H, to: S.NOW, onrange: (r) => calls.push(r) });
      const a = { from: S.NOW - 40 * M, to: S.NOW - 20 * M };
      c.zoom(a); c.zoom({ from: 5, to: 4 });
      c.update({ from: S.NOW - 50 * M, to: S.NOW + 10 * M });
      const kept = c.range();
      c.update({ from: S.NOW - 30 * M, to: S.NOW + 30 * M });
      const trimmed = c.range();
      c.update({ from: S.NOW, to: S.NOW + H });
      const gone = c.range(), title = host.querySelector('h3').textContent, images = host.querySelectorAll('img').length;
      const rowHole = { start: S.NOW - H, end: S.NOW, seconds: 3000, count: 9000 };
      c.update({ rows: [rowHole], from: S.NOW - H, to: S.NOW, missing: [{ start: S.NOW - 30 * M, end: S.NOW - 20 * M }] });
      const hatched = host.querySelectorAll('.fc-gap-foot').length;
      c.update({ rows: [], from: undefined, to: undefined });
      const none = host.innerText;
      c.destroy();
      return { calls: calls.length, a, kept, trimmed, gone, now: S.NOW, title, images, hatched, none, left: host.childNodes.length };
    });
    assert.deepEqual(out.kept, out.a, 'a live update keeps the zoom');
    assert.deepEqual(out.trimmed, { from: out.now - 30 * 60000, to: out.a.to });
    assert.equal(out.gone, null);
    assert.equal(out.calls, 3);
    assert.equal(out.images, 0);
    assert.match(out.title, /^<img/);
    assert.equal(out.hatched, 1, 'a hole reported inside a returned row is drawn');
    assert.match(out.none, /Nothing is known about this period/);
    assert.equal(out.left, 0);
  }

  // Looks at pixels: something drawn later could cover a gap that is right in the SVG.
  async function gaps() {
    const page = await visit(), decoder = await browser.newPage();
    const openColumns = (png) => decoder.evaluate(async (data) => {
      const img = new Image(); img.src = 'data:image/png;base64,' + data; await img.decode();
      const c = document.createElement('canvas'); c.width = img.width; c.height = img.height;
      const g = c.getContext('2d'); g.drawImage(img, 0, 0);
      const p = g.getImageData(0, 0, c.width, c.height).data;
      let n = 0;
      for (let x = 0; x < c.width; x++) { // columns with no trace-colored pixel (#009980)
        let ink = false;
        for (let y = 0; y < c.height; y++) { const i = (y * c.width + x) * 4; if (p[i] < 60 && p[i + 1] > 130 && p[i + 1] < 175) ink = true; }
        if (!ink) n++;
      }
      return n;
    }, png.toString('base64'));
    for (const [minutes, lost] of [[60, 30], [1440, 700], [43200, 25000]]) {
      const box = await page.evaluate(([n, i]) => {
        const rows = FlowChart.fromSummary(FlowSynthetic.windows(n, { drop: (k) => k === i, rate: () => 500 }), 'records');
        window.charts.hour.update({ rows, prior: null, from: undefined, to: undefined });
        const line = document.querySelector('#hour .fw-trace'), s = line.ownerSVGElement.getBoundingClientRect(), g = line.getBBox();
        return { x: s.left + scrollX + g.x + g.width * (i + 0.5) / n, y: s.top + scrollY + g.y };
      }, [minutes, lost]);
      const png = await page.screenshot({ fullPage: true, clip: { x: Math.round(box.x) - 30, y: Math.round(box.y) - 6, width: 60, height: 12 } });
      const open = await openColumns(png);
      assert.ok(open >= 4, `one missing minute in ${minutes} leaves only ${open} px open`);
    }
    // One second missing inside a returned window, at its own detail and averaged, with and without a reported time.
    for (const minutes of [60, 43200]) for (const known of [false, true]) {
      const lost = minutes / 2;
      const out = await page.evaluate(([n, i, known]) => {
        const rows = FlowChart.fromSummary(FlowSynthetic.windows(n, { rate: () => 500 }), 'records'), r = rows[i], at = r.start + 30000;
        rows[i] = Object.assign({}, r, { seconds: r.seconds - 1, count: 500 * (r.seconds - 1) });
        window.charts.hour.update({ rows, prior: null, from: undefined, to: undefined, missing: known ? [{ start: at, end: at + 1000 }] : [] });
        const host = document.getElementById('hour'), line = host.querySelector('.fw-trace'), s = line.ownerSVGElement.getBoundingClientRect(), g = line.getBBox();
        const plot = host.querySelector('.fc-plot'), said = [], details = host.querySelector('details');
        plot.focus();
        plot.dispatchEvent(new KeyboardEvent('keydown', { key: 'Home', bubbles: true }));
        for (let k = 0; k < +plot.getAttribute('aria-valuemax'); k++) {
          said.push(plot.getAttribute('aria-valuetext'));
          plot.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true }));
        }
        plot.blur();
        return { x: s.left + scrollX + g.x + g.width * (i + 0.5) / n, y: s.top + scrollY + g.y, said: said.filter((t) => /missing/i.test(t)), key: /Missing/.test(host.querySelector('.fw-legend').textContent), hatched: host.querySelectorAll('.fc-gap-foot').length };
      }, [minutes, lost, known]);
      const name = `one second missing in ${minutes} windows, ${known ? 'known' : 'unknown'} time`;
      const png = await page.screenshot({ fullPage: true, clip: { x: Math.round(out.x) - 30, y: Math.round(out.y) - 6, width: 60, height: 12 } });
      const open = await openColumns(png);
      assert.ok(open >= 2, `${name}: only ${open} px open`);
      assert.equal(out.said.length, 1, name);
      assert.match(out.said[0], /^500 records\/s.*Partial: covers 59 s of 1 min\. 1 s missing within this window/, name);
      assert.equal(/Missing .* to .* UTC/.test(out.said[0]), known, name);
      assert.equal(out.hatched, known ? 1 : 0, name);
      assert.equal(out.key, known, name + ': legend');
    }
  }

  // Forced colors replace the canvas but not the fill of SVG text. The labels are read from the screen, because only that
  // shows the color and the canvas together. A pixel that changes when the labels are hidden belongs to a glyph, and the
  // pixel behind it is the canvas. Antialiasing can only lower the contrast, so the best pixels of a label are a safe measure.
  async function forcedLabels() {
    const decoder = await browser.newPage();
    const contrasts = (shown, hidden, boxes) => decoder.evaluate(async ([a, b, list]) => {
      const read = async (data) => {
        const img = new Image(); img.src = 'data:image/png;base64,' + data; await img.decode();
        const c = document.createElement('canvas'); c.width = img.width; c.height = img.height;
        const g = c.getContext('2d'); g.drawImage(img, 0, 0);
        return { width: c.width, at: g.getImageData(0, 0, c.width, c.height).data };
      };
      const ink = await read(a), blank = await read(b);
      const light = (p, i) => [0.2126, 0.7152, 0.0722].reduce((sum, k, n) => { const v = p[i + n] / 255; return sum + k * (v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4); }, 0);
      return list.map(({ x, y, width, height }) => {
        const found = [], corner = (Math.floor(y) * blank.width + Math.floor(x)) * 4;
        for (let r = Math.floor(y); r < y + height; r++) for (let c = Math.floor(x); c < x + width; c++) {
          const i = (r * ink.width + c) * 4;
          if (ink.at[i] === blank.at[i] && ink.at[i + 1] === blank.at[i + 1] && ink.at[i + 2] === blank.at[i + 2]) continue;
          const m = light(ink.at, i), n = light(blank.at, i);
          found.push((Math.max(m, n) + 0.05) / (Math.min(m, n) + 0.05));
        }
        // The fifth best, so that no single pixel decides.
        return { ratio: found.sort((m, n) => n - m)[4] || 0, canvas: [...blank.at.slice(corner, corner + 3)].join() };
      });
    }, [shown.toString('base64'), hidden.toString('base64'), boxes]);

    const jobs = [];
    for (const colorScheme of ['light', 'dark']) for (const theme of ['light', 'dark', 'oxblood']) for (const width of [768, 1280]) jobs.push((async () => {
      // The theme is set before loading. In forced colors, an open page can keep the drawn colors of the earlier theme.
      const page = await visit({ colorScheme, viewport: { width, height: 5000 } }, { colorScheme, forcedColors: 'active' }, theme);
      const where = `${theme} theme on a ${colorScheme} canvas at ${width}px`;
      const paint = (styles) => page.evaluate((o) => document.querySelectorAll('.fc-plot text').forEach((t) => { t.style.fill = o.fill || ''; t.style.visibility = o.visibility || ''; }), styles);
      const labels = await page.$$eval('.fc-plot text', (all) => all.map((t) => {
        const r = t.getBoundingClientRect();
        return { name: `${t.closest('section').id} ${t.textContent}`, kind: t.getAttribute('text-anchor') === 'end' ? 'value' : 'time', x: r.x + scrollX, y: r.y + scrollY, width: r.width, height: r.height };
      }));
      for (const kind of ['value', 'time']) assert.ok(labels.filter((l) => l.kind === kind).length >= 10, 'finds the ' + kind + ' labels');
      assert.ok(labels.every((l) => l.y + l.height < 5000), 'every label is in the picture');
      const shot = () => page.screenshot(); // not fullPage: that turns forced colors off for parts of the picture
      const shown = await shot();
      await paint({ fill: 'var(--fw-text-2)' }); // the color of the theme, as it was before
      const before = await shot();
      await paint({ visibility: 'hidden' });
      const hidden = await shot();
      const now = await contrasts(shown, hidden, labels), old = await contrasts(before, hidden, labels);
      for (const l of [...now, ...old]) assert.equal(l.canvas, colorScheme === 'dark' ? '0,0,0' : '255,255,255', 'canvas on the screen, ' + where);
      assert.deepEqual(labels.filter((l, i) => !(now[i].ratio >= 4.5)).map((l) => l.name), [], 'labels below 4.5:1, ' + where);
      // Control: this check must see the fault where the theme does not suit the canvas.
      if ((theme === 'light') !== (colorScheme === 'light')) assert.ok(old.every((l) => l.ratio > 1 && l.ratio < 4.5), 'the theme color should fail, ' + where);
      await page.context().close();
    })());
    await Promise.all(jobs);
  }

  async function layout() {
    const page = await visit();
    for (const width of [320, 390, 640, 900, 1440]) {
      await page.setViewportSize({ width, height: 700 });
      await page.waitForFunction(() => [...document.querySelectorAll('.fc-plot')].every((p) => !p.querySelector('svg') || +p.querySelector('svg').getAttribute('width') === p.clientWidth));
      const bad = await page.evaluate(() => {
        const out = [];
        if (document.documentElement.scrollWidth > innerWidth) out.push('page scrolls sideways');
        document.querySelectorAll('.fc-plot svg').forEach((s) => {
          const id = s.closest('section').id, box = s.closest('section').getBoundingClientRect();
          const labels = [...s.querySelectorAll('text')].map((t) => [t.textContent, t.getBoundingClientRect()]);
          labels.forEach(([a, r], i) => {
            if (r.left < box.left || r.right > box.right) out.push(id + ' label outside card: ' + a);
            labels.slice(i + 1).forEach(([b, q]) => { if (r.left < q.right && q.left < r.right && r.top + 3 < q.bottom && q.top + 3 < r.bottom) out.push(`${id} labels collide: ${a}, ${b}`); });
          });
        });
        return out;
      });
      assert.deepEqual(bad, [], `at ${width}px`);
      for (const id of ['hour', 'month']) {
        for (const key of ['Home', 'End']) {
          await page.focus(plot(id));
          await page.keyboard.press(key);
          assert.ok(await page.evaluate((s) => { const t = document.querySelector(s + ' .fc-tip').getBoundingClientRect(), b = document.querySelector(s).getBoundingClientRect(); return t.left >= b.left && t.right <= b.right; }, '#' + id), 'readout fits');
        }
      }
    }
    await page.evaluate(() => { document.documentElement.style.fontSize = '200%'; });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'reflows with 200% text');
  }

  const SHORT = { width: 316, height: 221 }, FORCED = { forcedColors: 'active' };
  const tables = [tableFocus('desktop', DESKTOP), tableFocus('short', SHORT), tableFocus('desktop, forced colors', DESKTOP, FORCED), tableFocus('short, forced colors', SHORT, FORCED)];
  const checks = [snapshots(), keyboard(), mouse(), touch(), table(), ...tables, updates(), gaps(), forcedLabels(), layout(), require('./integration.js')(browser, url)];
  if (!process.env.NO_SCREENSHOTS) checks.push(screenshots());
  await Promise.all(checks);
  assert.deepEqual(problems, []);
  await browser.close();
  console.log('chart checks passed');
})().catch((e) => { console.error(e); process.exit(1); });
