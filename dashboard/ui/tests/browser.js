'use strict';
// Drives gallery.html over file:// in Chromium and refreshes ../screenshots. Needs Playwright.
const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require('playwright');

const root = path.join(__dirname, '..');
const url = pathToFileURL(path.join(root, 'gallery.html')).href;
const folder = pathToFileURL(root).href + '/';
const DESKTOP = { width: 1280, height: 900 }, PHONE = { width: 390, height: 844 };

(async () => {
  const browser = await chromium.launch();
  const problems = [];
  async function visit(options, media) {
    const context = await browser.newContext({ viewport: DESKTOP, reducedMotion: 'reduce', ...options });
    const page = await context.newPage();
    page.on('pageerror', (e) => problems.push(e.message));
    page.on('console', (m) => { if (m.type() === 'error') problems.push(m.text()); });
    page.on('request', (r) => { if (!r.url().startsWith(folder)) problems.push('request ' + r.url()); });
    if (media) await page.emulateMedia(media);
    await page.goto(url);
    return page;
  }
  const active = (page) => page.evaluate(() => document.activeElement.id || document.activeElement.className || document.activeElement.tagName);
  const background = (page) => page.evaluate(() => getComputedStyle(document.body).backgroundColor);
  const LIGHT = 'rgb(243, 246, 246)', DARK = 'rgb(12, 24, 28)';

  async function screenshots() {
    const shots = [
      ['desktop-light', { viewport: DESKTOP, colorScheme: 'light' }], ['desktop-dark', { viewport: DESKTOP, colorScheme: 'dark' }],
      ['phone-light', { viewport: PHONE, colorScheme: 'light' }], ['phone-dark', { viewport: PHONE, colorScheme: 'dark' }],
      ['high-contrast-light', { viewport: DESKTOP, colorScheme: 'light' }, { contrast: 'more' }],
      ['forced-colors', { viewport: DESKTOP, colorScheme: 'dark' }, { forcedColors: 'active' }],
      ['zoom-200', { viewport: { width: 640, height: 450 }, deviceScaleFactor: 2, colorScheme: 'light' }],
    ];
    await Promise.all(shots.map(async ([name, options, media]) => {
      const page = await visit(options, media);
      await page.screenshot({ path: path.join(root, 'screenshots', name + '.png'), fullPage: true });
      await page.context().close();
    }));
  }

  async function themes() {
    const page = await visit({ colorScheme: 'light' });
    assert.equal(await background(page), LIGHT);
    await page.emulateMedia({ colorScheme: 'dark' });
    assert.equal(await background(page), DARK, 'system theme follows the device');
    await page.selectOption('#theme', 'light');
    assert.equal(await background(page), LIGHT);
    await page.reload();
    assert.equal(await background(page), LIGHT, 'choice survives a reload');
    assert.equal(await page.inputValue('#theme'), 'light');
    assert.deepEqual(await page.evaluate(() => Object.entries(localStorage)), [['flowwatch.theme', 'light']]);
    await page.selectOption('#theme', 'system');
    assert.equal(await page.evaluate(() => localStorage.length), 0);
    assert.equal(await background(page), DARK);
    await page.evaluate(() => localStorage.setItem('flowwatch.theme', '"><img>'));
    await page.reload();
    assert.equal(await page.inputValue('#theme'), 'system', 'unexpected stored values are ignored');

    const blocked = await browser.newContext();
    await blocked.addInitScript(() => Object.defineProperty(window, 'localStorage', { get() { throw new Error('blocked'); } }));
    const p = await blocked.newPage();
    await p.goto(url);
    await p.selectOption('#theme', 'dark');
    assert.equal(await background(p), DARK, 'works without storage');
  }

  async function dialogs() {
    const page = await visit();
    for (const close of ['Escape', 'Enter']) { // Enter activates the close button, which has first focus
      await page.focus('#open-dialog');
      await page.keyboard.press('Enter');
      assert.ok(await page.isVisible('#dialog'));
      assert.ok(await page.evaluate(() => document.getElementById('dialog').contains(document.activeElement)));
      await page.keyboard.press(close);
      assert.ok(await page.isHidden('#dialog'));
      assert.equal(await active(page), 'open-dialog', close + ' returns focus');
    }
    await page.click('#open-remove');
    await page.click('#confirm-remove');
    // The browser fires close asynchronously, so wait for the fallback instead of reading at once.
    await page.waitForFunction(() => document.activeElement.id === 'main', null, { timeout: 2000 });
  }

  async function forms() {
    const page = await visit();
    await page.focus('#f-name');
    await page.keyboard.press('Enter');
    assert.equal(await active(page), 'f-name');
    assert.equal(await page.getAttribute('#f-name', 'aria-describedby'), 'f-name-hint f-name-error');
    assert.match(await page.innerText('#f-name-error'), /Enter a name/);
    await page.fill('#f-name', 'Morning');
    await page.fill('#f-bad', '60');
    await page.keyboard.press('Enter');
    assert.equal(await page.locator('[aria-invalid]').count(), 0);
    assert.equal(await page.getAttribute('#f-name', 'aria-describedby'), 'f-name-hint');
    assert.match(await page.innerText('#form-status'), /Saved/);

    await page.clock.install();
    await page.evaluate(() => { window.clicks = 0; document.getElementById('busy').addEventListener('click', () => { window.clicks++; }); });
    await page.focus('#busy');
    await page.keyboard.press('Enter');
    await page.keyboard.press('Enter');
    assert.equal(await page.evaluate(() => window.clicks), 1, 'busy buttons ignore repeat presses');
    assert.equal(await active(page), 'busy', 'busy buttons keep focus');
    assert.match(await page.innerText('#busy'), /Reading/);
    await page.clock.runFor(1500);
    assert.match(await page.innerText('#busy'), /Read file/);
  }

  async function layout() {
    const page = await visit();
    for (const width of [320, 390, 640, 768, 900, 1100, 1440]) { // 640 is 200% zoom on a 1280 px window, 320 is 400%
      await page.setViewportSize({ width, height: 700 });
      const over = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
      assert.ok(over <= 0, `page scrolls sideways at ${width}px by ${over}`);
      const clipped = await page.evaluate(() => [...document.querySelectorAll('button, .fw-badge, .fw-notice, h1, h2, dd')]
        .filter((e) => e.getClientRects().length && e.scrollWidth > e.clientWidth + 1).map((e) => e.textContent));
      assert.deepEqual(clipped, [], `clipped text at ${width}px`);
    }
    // Text enlarged through browser settings rather than zoom.
    await page.setViewportSize(DESKTOP);
    await page.evaluate(() => { document.documentElement.style.fontSize = '200%'; });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'reflows with 200% text');
  }

  async function accessibility() {
    const page = await visit();
    const seen = [];
    for (let i = 0; i < 100; i++) {
      await page.keyboard.press('Tab');
      const f = await page.evaluate(() => {
        const e = document.activeElement, s = getComputedStyle(e), r = (e.closest('label') || e).getBoundingClientRect();
        if (e === document.body) return null;
        if (e.dataset.seen) return null;
        e.dataset.seen = 1;
        const name = e.getAttribute('aria-label') || (e.labels && e.labels[0] && e.labels[0].textContent) || e.getAttribute('aria-labelledby') || e.textContent;
        return { name: (name || '').trim(), outline: s.outlineStyle + ' ' + s.outlineWidth, w: r.width, h: r.height };
      });
      if (!f) break;
      seen.push(f);
    }
    const expected = await page.evaluate(() => [...document.querySelectorAll('a[href], button, input, select, textarea, [tabindex="0"]')].filter((e) => !e.disabled && e.getClientRects().length).length);
    assert.equal(seen.length, expected, 'Tab reaches every control');
    for (const f of seen) {
      assert.ok(f.name, 'control without a name');
      assert.equal(f.outline, 'solid 3px', f.name + ' has visible focus');
      assert.ok(f.w >= 24 && f.h >= 24, `${f.name} is too small: ${f.w}x${f.h}`);
    }
    const bare = await page.evaluate(() => [...document.querySelectorAll('.fw-badge, .fw-notice, .fw-field__error')].filter((e) => !e.querySelector('svg') || !e.textContent.trim()).length);
    assert.equal(bare, 0, 'every status has an icon and words');
    const spinning = () => page.evaluate(() => getComputedStyle(document.querySelector('.fw-loading'), '::before').animationName);
    assert.equal(await spinning(), 'none');
    assert.equal(await page.evaluate(() => getComputedStyle(document.querySelector('.fw-button')).transitionDuration.split(',')[0]), '0s');
    await page.emulateMedia({ reducedMotion: 'no-preference' });
    assert.equal(await spinning(), 'fw-spin');
    const row = () => page.evaluate(() => document.querySelector('.fw-table tbody tr:nth-child(3)').getBoundingClientRect().height);
    const tall = await row();
    await page.click('#density');
    assert.ok(await row() < tall, 'compact rows are shorter');
  }

  await Promise.all([screenshots(), themes(), dialogs(), forms(), layout(), accessibility()]);
  assert.deepEqual(problems, []);
  await browser.close();
  console.log('component gallery checks passed');
})().catch((e) => { console.error(e); process.exit(1); });
