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
  const LIGHT = 'rgb(243, 246, 246)', NAVY = 'rgb(8, 19, 39)', OXBLOOD = 'rgb(24, 14, 20)';

  async function screenshots() {
    const shots = [
      ['desktop-light', { viewport: DESKTOP, colorScheme: 'light' }], ['desktop-dark', { viewport: DESKTOP, colorScheme: 'dark' }],
      ['phone-light', { viewport: PHONE, colorScheme: 'light' }], ['phone-dark', { viewport: PHONE, colorScheme: 'dark' }],
      ['desktop-oxblood', { viewport: DESKTOP }], ['phone-oxblood', { viewport: PHONE }],
      ['high-contrast-light', { viewport: DESKTOP, colorScheme: 'light' }, { contrast: 'more' }],
      ['forced-colors', { viewport: DESKTOP, colorScheme: 'dark' }, { forcedColors: 'active' }],
      ['zoom-200', { viewport: { width: 640, height: 450 }, deviceScaleFactor: 2, colorScheme: 'light' }],
    ];
    await Promise.all(shots.map(async ([name, options, media]) => {
      const page = await visit(options, media);
      const id = name.endsWith('oxblood') ? 'oxblood' : options.colorScheme;
      await page.selectOption('#theme', id);
      if (!media?.forcedColors) assert.equal(await background(page), { light: LIGHT, dark: NAVY, oxblood: OXBLOOD }[id]);
      await page.screenshot({ path: path.join(root, 'screenshots', name + '.png'), fullPage: true });
      await page.context().close();
    }));
  }

  async function themes() {
    const page = await visit({ colorScheme: 'light' });
    assert.equal(await background(page), NAVY, 'Navy is the default even on light systems');
    assert.deepEqual(await page.locator('#theme option').allTextContents(), ['Navy', 'Oxblood', 'Light', 'System']);
    assert.equal(await page.evaluate(() => localStorage.length), 0);
    await page.focus('#theme');
    await page.keyboard.press('ArrowDown');
    assert.equal(await active(page), 'theme');
    assert.equal(await background(page), OXBLOOD);
    await page.reload();
    assert.equal(await background(page), OXBLOOD);
    await page.selectOption('#theme', 'system');
    await page.reload();
    assert.deepEqual(await page.evaluate(() => Object.entries(localStorage)), [['flowwatch.theme', 'system']]);
    assert.equal(await background(page), LIGHT);
    await page.emulateMedia({ colorScheme: 'dark' });
    assert.equal(await background(page), NAVY, 'system theme follows the device');
    await page.selectOption('#theme', 'light');
    assert.equal(await background(page), LIGHT);
    await page.reload();
    assert.equal(await background(page), LIGHT, 'choice survives a reload');
    assert.equal(await page.inputValue('#theme'), 'light');
    assert.deepEqual(await page.evaluate(() => Object.entries(localStorage)), [['flowwatch.theme', 'light']]);
    await page.evaluate(() => localStorage.setItem('flowwatch.theme', 'dark'));
    await page.reload();
    assert.equal(await page.locator('#theme option:checked').innerText(), 'Navy');
    assert.equal(await background(page), NAVY);
    await page.evaluate(() => localStorage.setItem('flowwatch.theme', '"><img>'));
    await page.reload();
    assert.equal(await page.inputValue('#theme'), 'dark', 'unexpected stored values are ignored');
    await page.context().close();

    const blocked = await browser.newContext();
    await blocked.addInitScript(() => Object.defineProperty(window, 'localStorage', { get() { throw new Error('blocked'); } }));
    const p = await blocked.newPage();
    await p.goto(url);
    assert.equal(await background(p), NAVY);
    await p.selectOption('#theme', 'oxblood');
    assert.equal(await background(p), OXBLOOD, 'works without storage');
    await blocked.close();
  }

  async function tabs() {
    // Give the two tabs a shared origin without starting a service or sending a request.
    const context = await browser.newContext({ offline: true, colorScheme: 'light' });
    const origin = 'https://flowwatch.test';
    await context.route('**/*', route => {
      const request = route.request().url();
      if (request === origin + '/') return route.fulfill({ contentType: 'text/html', body:
        '<link rel="stylesheet" href="/tokens.css"><script src="/ui.js"></script>' +
        '<script>window.initialTheme = document.documentElement.dataset.theme</script>' +
        '<select data-fw-theme aria-label="Theme"></select>' });
      if (request === origin + '/tokens.css') return route.fulfill({ path: path.join(root, 'tokens.css') });
      if (request === origin + '/ui.js') return route.fulfill({ path: path.join(root, 'ui.js') });
      return route.abort();
    });
    const a = await context.newPage(), b = await context.newPage();
    await Promise.all([a.goto(origin), b.goto(origin)]);
    assert.equal(await a.evaluate(() => window.initialTheme), 'dark', 'applies in the head before body parsing');
    await a.selectOption('select', 'oxblood');
    await b.waitForFunction(() => document.querySelector('select').value === 'oxblood');
    await b.reload();
    assert.equal(await b.evaluate(() => window.initialTheme), 'oxblood');
    await b.selectOption('select', 'light');
    await a.waitForFunction(() => document.querySelector('select').value === 'light');
    await a.evaluate(() => localStorage.clear());
    await b.waitForFunction(() => document.querySelector('select').value === 'dark');
    await context.close();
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
    // Opened again before the page hears that it closed: the next close still returns focus, once.
    const settle = () => page.evaluate(() => new Promise(done => setTimeout(() => requestAnimationFrame(() => requestAnimationFrame(done)))));
    await page.evaluate(() => {
      const dialog = document.getElementById('dialog'), opener = document.getElementById('open-dialog');
      FlowUI.openDialog(dialog, opener); dialog.close();
      document.getElementById('theme').focus(); FlowUI.openDialog(dialog, opener);
    });
    await settle();
    assert.ok(await page.evaluate(() => document.getElementById('dialog').contains(document.activeElement)), 'focus stays in the open dialog');
    await page.evaluate(() => document.getElementById('dialog').close());
    await settle();
    assert.equal(await active(page), 'open-dialog', 'the opener, not where the browser left focus');
    // What happens between the close and its event: focus that moved on stays, and nothing else gets in the way of the opener.
    const between = (act, opener = 'open-dialog') => page.evaluate(([act, id]) => {
      const dialog = document.getElementById('dialog'), opener = document.getElementById(id);
      opener.focus(); FlowUI.openDialog(dialog, opener); dialog.close(); new Function('opener', act)(opener);
    }, [act, opener]).then(settle).then(() => active(page));
    assert.equal(await between(''), 'open-dialog');
    assert.equal(await between("document.getElementById('theme').focus()"), 'theme', 'a control that took the focus keeps it');
    assert.equal(await between("document.activeElement.blur()"), 'open-dialog', 'focus on nothing goes to the opener');
    assert.equal(await between("const t = document.getElementById('theme'); t.focus(); t.style.visibility = 'hidden'"), 'open-dialog', 'a hidden control does not keep it');
    await page.evaluate(() => { document.getElementById('theme').style.visibility = ''; });
    assert.equal(await between("FlowUI.openDialog(document.getElementById('remove-dialog'), document.getElementById('open-remove'))").then(() => page.evaluate(() => document.getElementById('remove-dialog').contains(document.activeElement))), true, 'a dialog opened since keeps it');
    await page.keyboard.press('Escape');
    await settle();
    assert.equal(await active(page), 'open-remove');
    // An opener that cannot take focus: what the page names, else the main part.
    for (const act of ["opener.disabled = true", "opener.style.display = 'none'"]) {
      await page.evaluate(() => FlowUI.setFallback(document.getElementById('dialog'), () => document.getElementById('theme')));
      assert.equal(await between(act), 'theme', act);
      await page.evaluate(() => { const o = document.getElementById('open-dialog'); o.disabled = false; o.style.display = ''; FlowUI.setFallback(document.getElementById('dialog'), () => null); });
      assert.equal(await between(act), 'main', act);
      await page.evaluate(() => { const o = document.getElementById('open-dialog'); o.disabled = false; o.style.display = ''; });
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

    // Keep the busy state observable until the explicit advance, even on a slow runner.
    await page.clock.install({ time: new Date('2026-12-01T13:00:00Z') });
    await page.clock.pauseAt(new Date('2026-12-01T14:00:00Z'));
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

  await Promise.all([screenshots(), themes(), tabs(), dialogs(), forms(), layout(), accessibility()]);
  assert.deepEqual(problems, []);
  await browser.close();
  console.log('component gallery checks passed');
})().catch((e) => { console.error(e); process.exit(1); });
