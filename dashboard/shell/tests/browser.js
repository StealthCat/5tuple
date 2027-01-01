'use strict';
// Run over file://, with external traffic disabled and a fixed synthetic clock.
const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require('playwright');

const root = path.join(__dirname, '..');
const url = pathToFileURL(path.join(root, 'index.html')).href;
const initial = new Date('2026-12-01T14:00:01Z');
const hash = '#page=overview&minutes=60&zone=UTC';

(async () => {
  const browser = await chromium.launch({ executablePath: process.env.FW_BROWSER });
  try {
    const context = await browser.newContext({
      offline: true, timezoneId: 'America/New_York', reducedMotion: 'reduce', colorScheme: 'light'
    });
    const page = await context.newPage();
    const errors = [];
    page.setDefaultTimeout(4000);
    page.on('request', r => { if (!r.url().startsWith('file:')) errors.push('unexpected network request'); });
    page.on('pageerror', e => errors.push(e.message));
    page.on('console', m => { if (m.type() === 'error') errors.push(m.text()); });
    await page.clock.setFixedTime(initial);
    async function shot(name) {
      await page.mouse.move(1, 1);
      await page.evaluate(() => document.fonts.ready);
      await page.screenshot({
        path: path.join(root, 'screenshots', name + '.png'),
        animations: 'disabled', fullPage: !/^(range|drawer)-/.test(name)
      });
    }
    const focus = id => page.waitForFunction(want => document.activeElement.id === want, id);
    const select = (id, value) => page.selectOption('#' + id, value);
    const apply = () => page.click('#picker [type="submit"]');
    const click = id => page.click('#' + id);
    const text = id => page.textContent('#' + id);
    const fit = async () => {
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth &&
        [...document.querySelectorAll('dialog[open]')].every(d => d.scrollWidth <= d.clientWidth + 1)),
      'overflow at ' + page.viewportSize().width);
    };

    await page.goto(url);
    assert.equal(page.url(), url + hash);
    assert.equal(await page.title(), 'Network overview · 5Tuple');
    assert.equal(await page.getByRole('link', { name: '5Tuple', exact: true }).getAttribute('href'), hash);
    // Keep both occurrences of 01:30 distinct, even if just one field changes.
    const ny = 'America/New_York';
    for (const hour of ['05', '06']) {
      const stop = Date.parse('2026-11-01T' + hour + ':30Z') / 60000;
      const frozen = url + hash + '&end=' + stop;
      await page.goto(frozen);
      await click('range');
      await select('zone', ny);
      assert.equal(await page.inputValue('#end'), '2026-11-01T01:30');
      await select('zone', 'UTC');
      assert.equal(await page.inputValue('#end'), '2026-11-01T' + hour + ':30');
      await apply();
      assert.equal(page.url(), frozen);
      await click('range');
      await select('zone', ny);
      await apply();
      assert.equal(page.url(), frozen.replace('UTC', 'America%2FNew_York'));
    }
    await click('range');
    const original = page.url();
    for (const bad of ['2026-11-01T01:45', '2026-03-08T02:30']) {
      await page.fill('#end', bad);
      await select('zone', 'UTC');
      assert.equal(await page.inputValue('#zone'), ny);
      assert.equal(await page.inputValue('#start'), '2026-11-01T01:30');
      assert.equal(await page.inputValue('#end'), bad);
      await focus('end');
      assert.equal(await page.getAttribute('#end', 'aria-invalid'), 'true');
      await apply();
      assert.equal(page.url(), original);
      assert.equal(await page.getAttribute('#start', 'aria-invalid'), null);
    }
    await page.fill('#end', '2026-11-01T02:30');
    await select('zone', 'UTC');
    assert.equal(await page.inputValue('#start'), '2026-11-01T05:30');
    assert.equal(await page.inputValue('#end'), '2026-11-01T07:30');
    await apply();
    assert.match(page.url(), /minutes=120&zone=UTC/);
    await click('range');
    await select('zone', 'Local');
    await page.fill('#start', '2026-03-08T01:30');
    await page.fill('#end', '2026-03-08T03:30');
    await apply();
    const spring = Date.parse('2026-03-08T07:30Z') / 60000;
    assert.equal(page.url(), url + hash.replace('UTC', 'Local') + '&end=' + spring);
    await page.goto(url + hash);
    await page.mouse.move(1, 1);
    for (const width of [1440, 768, 360, 320]) {
      await page.setViewportSize({ width, height: 844 });
      await fit();
      if (width !== 320) {
        await page.evaluate(() => document.activeElement.blur());
        await shot(width);
      }
      if (width < 900) {
        await click('menu');
        await fit();
        if (width === 360) await shot('drawer-360');
        await page.keyboard.press('Escape');
        await focus('menu');
      }
      await click('range');
      await select('preset', 'custom');
      await fit();
      await page.keyboard.press('Escape');
      await focus('range');
    }

    await click('menu');
    await page.click('#drawer a[data-page="collector"]');
    await focus('title');
    assert.equal(await text('title'), 'Collector health');
    assert.equal(await page.locator('#drawer [aria-current]').textContent(), 'Collector');
    await click('menu');
    await click('mobile-settings');
    await select('theme', 'dark');
    await page.keyboard.press('Escape');
    await focus('menu');
    // The menu closed after the window grew. A close that never comes fails.
    for (const [theme, forcedColors] of [['dark', 'none'], ['oxblood', 'none'], ['dark', 'active']]) {
      await page.emulateMedia({ forcedColors });
      await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
      for (const [width, key, name, next] of [[961, 'Escape', 'Investigate', 'Collector'], [961, 'Enter', 'Collector', 'Synthetic demo'], [960, 'Escape', 'Open navigation', '5Tuple']]) {
        await page.setViewportSize({ width: 960, height: 844 });
        await page.focus('#menu');
        await page.keyboard.press('Enter');
        await page.focus(key === 'Enter' ? '#drawer [data-fw-close]' : '#drawer [data-page=investigate]');
        await page.setViewportSize({ width, height: 844 });
        await page.evaluate(() => {
          window.drawerClosed = new Promise((done, fail) => {
            document.getElementById('drawer').addEventListener('close', () => requestAnimationFrame(() => requestAnimationFrame(done)), { once: true });
            setTimeout(() => fail(new Error('The menu never closed')), 3000);
          });
          window.drawerClosed.catch(() => {});
        });
        const focused = () => page.evaluate(() => {
          const e = document.activeElement;
          return [e.ariaLabel || e.textContent.trim(), e.checkVisibility() && getComputedStyle(e).outlineStyle !== 'none'];
        });
        await page.keyboard.press(key);
        await page.evaluate(() => window.drawerClosed);
        assert.deepEqual(await focused(), [name, true], theme + ' ' + forcedColors + ' ' + width + ' ' + key);
        await page.keyboard.press('Tab');
        assert.deepEqual(await focused(), [next, true]);
      }
    }
    // The settings, opened from the menu or from the header, closed where that button may be hidden.
    for (const [from, to, opener, name] of [[960, 961, 'menu', 'Appearance and keyboard shortcuts'], [390, 390, 'menu', 'Open navigation'], [1280, 390, 'settings', 'Open navigation'], [1280, 1280, 'settings', 'Appearance and keyboard shortcuts']]) {
      await page.setViewportSize({ width: from, height: 844 });
      await page.focus('#' + opener);
      await page.keyboard.press('Enter');
      if (opener === 'menu') {
        await page.focus('#mobile-settings');
        await page.keyboard.press('Enter');
      }
      await page.waitForSelector('#preferences[open]');
      await page.setViewportSize({ width: to, height: 844 });
      // The browser moves focus before the page hears of the close, so wait for the event as well.
      await page.evaluate(() => {
        window.settingsClosed = new Promise((done, fail) => {
          document.getElementById('preferences').addEventListener('close', () => requestAnimationFrame(() => requestAnimationFrame(done)), { once: true });
          setTimeout(() => fail(new Error('The settings never closed')), 3000);
        });
        window.settingsClosed.catch(() => {});
      });
      await page.keyboard.press('Escape');
      await page.evaluate(() => window.settingsClosed);
      const step = from + ' to ' + to + ' from ' + opener;
      assert.equal(await page.evaluate(() => document.activeElement.id), name === 'Open navigation' ? 'menu' : 'settings', step);
      assert.ok(await page.evaluate(() => document.activeElement.checkVisibility() && getComputedStyle(document.activeElement).outlineStyle !== 'none'), step);
      await page.keyboard.press('Tab');
      assert.ok(await page.evaluate(() => document.activeElement.matches('.fw-brand, #toggle') && document.activeElement.checkVisibility()), step + ': next after ' + name);
    }
    // Tab right after Escape, before the page hears of the close. Where that key goes, focus stays.
    const keys = await context.newCDPSession(page);
    const press = (...list) => Promise.all(list.flatMap(([key, code, modifiers = 0]) => ['rawKeyDown', 'keyUp'].map(type =>
      keys.send('Input.dispatchKeyEvent', { type, key, code: key, windowsVirtualKeyCode: code, modifiers }))));
    const ESCAPE = ['Escape', 27], TAB = ['Tab', 9], BACK_TAB = ['Tab', 9, 8];
    const closing = id => page.evaluate(id => {
      window.moves = [];
      window.noteMove = e => {
        if (e.type === 'focusin') window.moves.push(e.target.ariaLabel || e.target.textContent.trim());
        else if (e.key === 'Tab') window.moves.length = 0; // only what follows the key counts
      };
      for (const type of ['focusin', 'keydown']) document.addEventListener(type, window.noteMove, true);
      window.dialogClosed = new Promise((done, fail) => {
        document.getElementById(id).addEventListener('close', () => requestAnimationFrame(() => requestAnimationFrame(done)), { once: true });
        setTimeout(() => fail(new Error(id + ' never closed')), 3000);
      });
      window.dialogClosed.catch(() => {});
    }, id);
    const settled = () => page.evaluate(async () => {
      await window.dialogClosed;
      for (const type of ['focusin', 'keydown']) document.removeEventListener(type, window.noteMove, true);
      const e = document.activeElement;
      return { at: e.ariaLabel || e.textContent.trim(), shown: e.checkVisibility() && getComputedStyle(e).outlineStyle !== 'none', moves: window.moves };
    });
    const MENU = 'Open navigation', SETTINGS = 'Appearance and keyboard shortcuts', RANGE = (await text('range')).trim();
    for (const forcedColors of ['none', 'active']) {
      await page.emulateMedia({ forcedColors, reducedMotion: 'reduce' });
      // Width when it opens and when it closes, the dialog, what opens it, where focus returns, the next control and the one before.
      // Without an opener to start from, the browser picks the next control. Then it only has to stay there.
      for (const [from, to, id, opener, back, next, previous] of [
        [390, 390, 'drawer', 'menu', MENU, '5Tuple', 'Skip to content'],
        [960, 961, 'drawer', 'menu', 'Collector'],
        [390, 390, 'preferences', 'menu', MENU, '5Tuple', 'Skip to content'],
        [800, 800, 'preferences', 'settings', SETTINGS, 'Pause', 'Synthetic demo'],
        [1280, 1280, 'preferences', 'settings', SETTINGS, 'Pause', 'Synthetic demo'],
        [1280, 390, 'preferences', 'settings', MENU],
        [390, 390, 'picker', 'range', RANGE, 'Reset', 'Pause'],
        [1280, 1280, 'picker', 'range', RANGE, 'Reset', 'Pause']
      ]) for (const [key, want] of [[null, back], [TAB, next], [BACK_TAB, previous]]) {
        const step = [id, from, to, forcedColors, key ? (key === TAB ? 'Tab' : 'Shift+Tab') : 'Escape only'].join(' ');
        await page.setViewportSize({ width: from, height: 844 });
        await page.focus('#' + opener);
        await page.keyboard.press('Enter');
        if (id === 'preferences' && opener === 'menu') {
          await page.focus('#mobile-settings');
          await page.keyboard.press('Enter');
        }
        await page.waitForSelector('#' + id + '[open]');
        await page.setViewportSize({ width: to, height: 844 });
        await closing(id);
        await press(ESCAPE, ...(key ? [key] : []));
        const end = await settled();
        assert.ok(end.shown, step + ' ends on ' + end.at);
        assert.deepEqual(end.moves, [end.at], step + ' moves focus once');
        if (want) assert.equal(end.at, want, step);
      }
    }
    await page.emulateMedia({ forcedColors: 'none' });
    await page.evaluate(() => { document.documentElement.dataset.theme = 'dark'; });
    await page.setViewportSize({ width: 768, height: 900 });
    await page.click('.fw-brand');
    await click('range');
    await select('preset', 'custom');
    await select('zone', 'America/New_York');
    assert.equal(await page.inputValue('#start'), '2026-12-01T08:00');
    assert.equal(await page.inputValue('#end'), '2026-12-01T09:00');
    await shot('range-768');
    await page.focus('#start');
    await page.keyboard.press('Alt+Shift+P');
    assert.equal(await text('toggle'), 'Pause');
    await page.fill('#start', '2026-12-01T09:01');
    await apply();
    await focus('end');
    assert.match(await text('end-error'), /after start/);
    assert.equal(await page.getAttribute('#end', 'aria-invalid'), 'true');
    await page.fill('#start', '2026-10-01T08:00');
    await apply();
    assert.match(await text('end-error'), /30 days/);
    await page.fill('#start', '2026-12-01T08:30');
    await page.fill('#end', '2026-12-01T09:10');
    await apply();
    assert.match(await text('end-error'), /future/);
    await page.fill('#end', '2026-12-01T08:55');
    await apply();
    await focus('range');
    assert.equal(await text('toggle'), 'Resume');
    assert.equal(await text('fresh'), 'Stale view');
    assert.match(await text('period'), /08:30.*08:55/);
    const custom = page.url();
    const total = await text('total');
    await page.reload();
    assert.equal(page.url(), custom);
    await click('range');
    await select('zone', 'UTC');
    await apply();
    assert.equal(await text('total'), total);
    assert.match(await text('period'), /13:30.*13:55/);
    await click('toggle');
    await click('range');
    assert.equal(await page.inputValue('#preset'), '25');
    await select('zone', 'Local');
    await apply();
    assert.equal(await text('toggle'), 'Pause');
    assert.match(await text('period'), /09:00/);
    await page.goBack();
    await page.goBack();
    await page.goBack();
    assert.equal(page.url(), custom);
    await page.goForward();
    assert.match(await text('period'), /13:30.*13:55/);

    await page.setViewportSize({ width: 1440, height: 960 });
    await click('reset');
    assert.equal(page.url(), url + hash);
    await page.keyboard.press('Alt+Shift+T');
    await focus('preset');
    await select('preset', '1440');
    await apply();
    await focus('range');
    assert.match(page.url(), /minutes=1440/);
    await page.keyboard.press('Alt+Shift+R');
    assert.equal(page.url(), url + hash);
    await page.keyboard.press('Alt+Shift+P');
    const paused = await text('period');
    assert.match(paused, /Paused/);
    await page.clock.setFixedTime(new Date('2026-12-01T14:04:01Z'));
    await page.waitForFunction(() => document.querySelector('#fresh').textContent === 'Stale view');
    assert.equal(await text('period'), paused);
    await click('toggle');
    assert.match(await text('period'), /14:04/);
    await page.clock.setFixedTime(new Date('2026-12-01T14:05:01Z'));
    await page.waitForFunction(() => document.querySelector('#period').textContent.includes('14:05'));
    const before = await text('total');
    await click('drill');
    assert.equal(await text('title'), 'Investigation');
    assert.match(page.url(), /minutes=5.*end=/);
    assert.equal(await page.locator('#rows .stat').count(), 5);
    await shot('investigate-1440');
    await page.clock.setFixedTime(new Date('2026-12-01T14:10:01Z'));
    await page.goBack();
    await focus('drill');
    assert.equal(await text('total'), before);
    await page.goForward();
    assert.equal(await text('title'), 'Investigation');
    await page.click('.fw-nav [data-page="collector"]');
    assert.equal(await text('title'), 'Collector health');
    assert.match(page.url(), /minutes=5.*end=/);
    await page.setViewportSize({ width: 320, height: 740 });
    await page.goto(url + '#page=investigate&minutes=43200&zone=America%2FNew_York');
    await page.waitForFunction(() => document.querySelector('#period').textContent.includes('New York'));
    await fit();
    await page.goto(url + '#page=collector&minutes=1&end=60000000&zone=UTC');
    await page.waitForURL(url + '#page=collector&minutes=60&zone=UTC');
    await page.goto(url + '#page=constructor&token=TEST-ONLY&search=private&minutes=0&zone=nope');
    await page.waitForURL(url + hash);
    assert.doesNotMatch(await page.content(), /TEST-ONLY/);
    await page.goto(url + '?token=TEST-ONLY#page=collector&minutes=15&search=private');
    await page.waitForURL(url + '#page=collector&minutes=15&zone=UTC');
    assert.deepEqual(await page.evaluate(() => Object.keys(localStorage)), ['flowwatch.theme']);
    await click('source');
    await page.click('#sources a');
    assert.equal(page.url(), new URL('../index.html', url).href);
    await page.goBack();
    await page.waitForSelector('#title');
    assert.equal(await text('title'), 'Collector health');
    assert.deepEqual(errors, []);
    console.log('Offline navigation, ranges, time zones, history, privacy, focus and screenshots passed.');
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
