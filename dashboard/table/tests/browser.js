'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require('playwright');
const root = path.resolve(__dirname, '..');
const url = pathToFileURL(path.join(root, 'index.html')).href;

(async () => {
  const browser = await chromium.launch({ channel: process.env.CHANNEL || undefined });
  const errors = [];
  try {
    const page = await browser.newPage({ offline: true, reducedMotion: 'reduce' });
    page.setDefaultTimeout(5000);
    page.on('pageerror', error => errors.push(error.message));
    page.on('request', request => {
      if (!request.url().startsWith('file:')) errors.push(request.url());
    });
    const shot = name => page.screenshot({ path: path.join(root, 'screenshots', name + '.png'), fullPage: !name.startsWith('detail') });
    const first = page.locator('.name').first();
    const names = () => page.locator('.name').allTextContents();
    const status = () => page.locator('[role=status]').innerText();
    const active = () => page.evaluate(() => document.activeElement.textContent);
    const scroll = () => page.locator('.fw-table-wrap').evaluate(el => [el.scrollTop, el.scrollLeft]);
    const fits = () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);
    await page.goto(url);
    await first.waitFor();
    assert.equal(await status(), '1–100 of 50,000');
    assert.equal((await names()).length, 100);
    for (const width of [1440, 768, 390, 360, 320]) {
      await page.setViewportSize({ width, height: width > 768 ? 960 : 844 });
      for (const theme of ['light', 'dark']) {
        await page.selectOption('[data-fw-theme]', theme);
        assert.equal(await fits(), true, width + ' ' + theme);
        if ([1440, 390].includes(width)) await shot((width === 1440 ? 'desktop-' : 'phone-') + theme);
      }
    }
    await page.setViewportSize({ width: 390, height: 844 });
    await page.locator('.name').nth(2).click();
    assert.match(await page.innerText('#detail'), /2001:0db8:0000:0000:0000:0000:0000:0002/);
    assert.ok(await fits());
    await shot('detail-dark');
    await page.keyboard.press('Escape');
    await page.selectOption('#order', 'network+');
    assert.equal(await page.locator('[aria-sort]').getAttribute('aria-sort'), 'ascending');
    await page.click('#density');
    assert.equal(await page.getAttribute('#density', 'aria-pressed'), 'true');
    await page.click('#columns');
    await page.getByRole('checkbox', { name: 'Records', exact: true }).uncheck();
    await page.keyboard.press('Escape');
    assert.equal(await page.locator('thead th').nth(1).innerText(), 'Address');
    assert.ok(await fits());
    await page.setViewportSize({ width: 768, height: 900 });
    await page.reload();
    await first.waitFor();
    const pinned = await first.boundingBox();
    await page.locator('.fw-table-wrap').evaluate(el => { el.scrollLeft = 300; });
    assert.ok((await scroll())[1] > 0);
    assert.equal((await first.boundingBox()).x, pinned.x);
    await page.locator('.fw-table-wrap').evaluate(el => { el.scrollLeft = 0; });
    const before = await names();
    await page.focus('#next');
    await page.keyboard.press('Enter');
    assert.equal(await active(), await first.innerText());
    const second = await names();
    assert.equal(new Set([...before, ...second]).size, 200);
    await page.click('#prev');
    assert.deepEqual(await names(), before);
    const sort = page.getByRole('button', { name: 'Records', exact: true });
    await sort.focus();
    await page.keyboard.press('Enter');
    assert.equal(await active(), 'Records');
    assert.equal(await page.locator('[aria-sort]').getAttribute('aria-sort'), 'ascending');
    await page.keyboard.press('Enter');
    assert.deepEqual(await names(), before);
    // Next and Previous focus the first device. It has to be in the page's view, with room for its outline, and not covered.
    const focused = () => page.evaluate(() => {
      const el = document.activeElement, wrap = document.querySelector('.fw-table-wrap');
      const r = el.getBoundingClientRect(), w = wrap.getBoundingClientRect(), style = getComputedStyle(el);
      const ring = Math.max(0, 3 + (parseFloat(style.outlineOffset) || 0)); // the offset is set only while the outline shows
      const room = Math.max(ring, el === wrap ? 0 : 5);
      return {
        first: el === document.querySelector('.name'),
        room: r.height > 20 && r.top - room >= 0 && r.bottom + room <= innerHeight && r.left - room >= 0 && r.right + room <= innerWidth &&
          (el === wrap || r.top - room >= w.top && r.bottom + room <= w.bottom),
        reached: [[.5, .5], [.02, .1], [.98, .1], [.02, .9], [.98, .9]].every(([x, y]) =>
          el.contains(document.elementFromPoint(r.left + r.width * x, r.top + r.height * y))),
        outlined: el.matches(':focus-visible') && style.outlineStyle === 'solid' && parseFloat(style.outlineWidth) === 3
      };
    });
    const pageY = () => page.evaluate(() => Math.round(scrollY));
    const turned = text => page.waitForFunction(text => document.querySelector('[role=status]').textContent.startsWith(text) &&
      !document.querySelector('.fw-table-wrap').inert, text);
    const unseen = [];
    for (const [width, height, rows] of [[316, 221, ''], [316, 221, 'compact'], [390, 844, ''], [1440, 960, '']]) {
      await page.setViewportSize({ width, height });
      if (rows) await page.click('#density');
      for (const how of ['keyboard', 'pointer', 'partly cut']) {
        for (const [key, range] of [['next', '101–200 of'], ['prev', '1–100 of']]) {
          const button = page.locator('#' + key);
          await button.scrollIntoViewIfNeeded();
          if (how !== 'pointer') await button.focus();
          if (how === 'partly cut') await page.evaluate(() => scrollBy(0, document.querySelector('.name').getBoundingClientRect().top + 10));
          const from = await pageY(), spot = await button.boundingBox();
          if (how === 'pointer') await page.mouse.click(spot.x + spot.width / 2, spot.y + spot.height / 2);
          else await page.keyboard.press('Enter');
          await turned(range);
          const now = await focused();
          if (how === 'pointer') delete now.outlined; // the browser decides after a click
          if (height > 800 && how !== 'partly cut') now.still = await pageY() === from;
          const wrong = Object.keys(now).filter(k => !now[k]);
          if (wrong.length) unseen.push([width, height, rows, how, key, wrong].filter(String).join(' '));
        }
      }
      if (rows) await page.click('#density');
    }
    // A page that is late or fails: the message and the focused region show. Focus that has moved on stays, and so does the page.
    for (const [width, height] of [[316, 221], [390, 844]]) {
      await page.setViewportSize({ width, height });
      for (const [key, ends, moved] of [['next', 'fails', false], ['next', 'empty', false],
        ['next', 'fails', true], ['prev', 'fails', true], ['next', 'loads', true]]) {
        await page.reload();
        await first.waitFor();
        await page.evaluate(([key, ends]) => {
          const read = localPages(rows, columns, 100);
          return investigationTable(document.querySelector('.investigation'), columns, async query => {
            if (query.cursor !== (key === 'next' ? 100 : 0)) return read(query);
            await new Promise(resolve => { window.answer = resolve; });
            if (ends === 'fails') throw new Error('synthetic');
            return ends === 'empty' ? { rows: [], start: 0, total: 0, prev: null, next: null } : read(query);
          });
        }, [key, ends]);
        if (key === 'prev') {
          await page.click('#next');
          await turned('101–200 of');
        }
        await page.focus('#' + key);
        await page.keyboard.press('Enter');
        if (moved) await page.focus('#filter');
        const from = await pageY();
        await page.evaluate(() => window.answer());
        await turned({ fails: 'Could not load rows.', empty: 'No matching rows', loads: '101–200 of' }[ends]);
        let now;
        if (moved) {
          now = { filter: await page.evaluate(() => document.activeElement.id === 'filter'), still: await pageY() === from };
          if (ends === 'fails') { // Compact, Columns, Sort order, Skip to pagination, then the region
            for (let i = 0; i < 5; i++) await page.keyboard.press('Tab');
            const { first: device, ...rest } = await focused();
            Object.assign(now, rest, { region: !device && await page.evaluate(() => document.activeElement.matches('.fw-table-wrap')) });
          }
        } else {
          const { first: device, ...rest } = await focused();
          now = { ...rest, region: !device && await page.evaluate(() => document.activeElement.matches('.fw-table-wrap')),
            message: await page.locator('[role=status]').evaluate(el => {
              const r = el.getBoundingClientRect();
              return r.top >= 0 && r.bottom <= innerHeight && el.contains(document.elementFromPoint(r.left + 5, r.top + 5));
            }),
            heads: await page.locator('thead button').count() === (ends === 'empty' ? 7 : 0) };
        }
        const wrong = Object.keys(now).filter(k => !now[k]);
        if (wrong.length) unseen.push([width, height, key, ends, moved ? 'after focus moved' : '', wrong].filter(String).join(' '));
        if (ends === 'fails') { // a later success leaves no trace of the failure
          await page.fill('#filter', 'Office PC');
          await turned('1–100 of');
          assert.equal(await page.locator('.fw-table-wrap').evaluate(el => el.style.minHeight), '');
        }
      }
    }
    // The same for a failed first load, filter and sort, also in forced colors: the region, its outline and the message show.
    for (const [width, height] of [[316, 221], [390, 844], [1440, 960]]) {
      await page.setViewportSize({ width, height });
      for (const forcedColors of ['none', 'active']) {
        await page.emulateMedia({ forcedColors });
        for (const [what, moved, edge] of [['first load', true], ['filter', true], ['sort', false, 'end'], ['sort', false, 'start'], ['sort', true, 'end']]) {
          await page.reload();
          await first.waitFor();
          await page.evaluate(() => scrollTo(0, 0)); // a reload keeps the old position
          await page.evaluate(what => {
            const read = localPages(rows, columns, 100);
            window.failing = what === 'first load';
            window.loaded = investigationTable(document.querySelector('.investigation'), columns, async query => {
              if (!window.failing) return read(query);
              await new Promise(resolve => { window.answer = resolve; });
              throw new Error('synthetic');
            });
          }, what);
          if (what !== 'first load') {
            await page.evaluate(() => window.loaded);
            await page.evaluate(() => { window.failing = true; });
          }
          if (what === 'filter') {
            await page.focus('#filter');
            await page.keyboard.type('Office');
          } else if (what === 'sort') {
            await page.evaluate(edge => { // the column button at the bottom or at the top of the view
              const button = document.querySelector('[aria-sort] button');
              button.scrollIntoView({ block: edge });
              button.focus({ preventScroll: true });
            }, edge);
            await page.keyboard.press('Enter');
            if (moved) await page.focus('#filter');
          }
          const from = await pageY(), owner = await page.evaluate(() => document.activeElement.id);
          await page.evaluate(() => window.answer());
          await turned('Could not load rows. Change the filter to retry.');
          const now = {};
          if (moved) { // nothing takes the focus or moves the page, then Tab leads from the filter to the region
            now.focus = await page.evaluate(() => document.activeElement.id) === owner;
            now.still = await pageY() === from;
            await page.focus('#filter');
            for (let i = 0; i < (width > 620 ? 4 : 5); i++) await page.keyboard.press('Tab');
          }
          const { first: device, ...rest } = await focused();
          Object.assign(now, rest, await page.evaluate(() => {
            const el = document.querySelector('[role=status]'), r = el.getBoundingClientRect();
            return {
              region: document.activeElement.matches('.fw-table-wrap'), heads: !document.querySelector('thead button'),
              message: r.top >= 0 && r.bottom <= innerHeight && el.contains(document.elementFromPoint(r.left + 5, r.top + 5))
            };
          }));
          const wrong = Object.keys(now).filter(k => !now[k]);
          if (wrong.length) unseen.push([width, height, forcedColors, what, edge, moved ? 'focus elsewhere' : 'focus returned', wrong].filter(Boolean).join(' '));
          // Recovery through the filter clears the failure, for an empty result too.
          await page.evaluate(() => { window.failing = false; });
          await page.fill('#filter', 'absent-row');
          await turned('No matching rows');
          assert.equal(await page.locator('thead button').count(), 7);
          assert.equal(await page.locator('.fw-table-wrap').evaluate(el => el.style.minHeight), '');
          await page.fill('#filter', 'Office PC');
          await turned('1–100 of 6,250');
          assert.equal((await names()).length, 100);
          // A late failure leaves the newer rows alone.
          await page.evaluate(() => {
            window.failing = true;
            document.querySelector('#filter').oninput();
            window.failing = false;
            window.newer = document.querySelector('#filter').oninput();
          });
          await page.evaluate(async () => { await window.newer; window.answer(); await new Promise(resolve => setTimeout(resolve)); });
          assert.equal(await status(), '1–100 of 6,250');
          assert.equal((await names()).length, 100);
          assert.equal(await page.locator('.fw-table-wrap').evaluate(el => el.style.minHeight), '');
        }
      }
    }
    await page.emulateMedia({ forcedColors: 'none' });
    assert.deepEqual(unseen, []);
    await page.setViewportSize({ width: 768, height: 900 });
    await page.reload();
    await first.waitFor();
    await page.fill('#filter', 'Office PC');
    await page.click('#next');
    const target = page.locator('.name').nth(40);
    await target.focus();
    await page.keyboard.press('ArrowDown');
    const name = (await names())[41];
    assert.equal(await active(), name);
    await page.keyboard.press('Shift+Tab');
    await page.keyboard.press('Space');
    await page.keyboard.press('Tab');
    const position = await scroll();
    assert.ok(position[0] > 0);
    await page.keyboard.press('Enter');
    await page.waitForSelector('#detail[open]');
    await page.keyboard.press('Escape');
    await page.waitForSelector('#detail', { state: 'hidden' });
    assert.equal(await active(), name);
    assert.deepEqual(await scroll(), position);
    assert.equal(await page.inputValue('#filter'), 'Office PC');
    assert.equal(await status(), '101–200 of 6,250 · 1 selected');
    await page.click('#prev');
    await page.click('#next');
    assert.ok(await page.locator('tbody input').nth(41).isChecked());
    await page.fill('#filter', 'absent-row');
    assert.match(await status(), /No matching/);
    assert.ok(await page.isDisabled('#next'));
    assert.ok(await page.isDisabled('#prev'));
    // Tab and Shift+Tab through the column buttons: each one, with its outline, is clear of the pinned column and of the edges.
    const focusedHeader = () => page.evaluate(() => {
      const button = document.activeElement, cell = button.closest('th'), wrap = document.querySelector('.fw-table-wrap');
      const pin = document.querySelector('thead th'), name = document.querySelector('.name');
      const r = button.getBoundingClientRect(), edge = wrap.getBoundingClientRect(), style = getComputedStyle(button);
      const ring = parseFloat(style.outlineWidth) + parseFloat(style.outlineOffset), pinned = cell === pin;
      const points = (x0, x1, y0, y1) => [0, .25, .5, .75, 1].flatMap(x => [0, .5, 1].map(y => document.elementFromPoint(x0 + (x1 - x0) * x, y0 + (y1 - y0) * y)));
      const y = (r.top + r.bottom) / 2;
      return {
        label: button.textContent, top: wrap.scrollTop, left: wrap.scrollLeft, device: name.getBoundingClientRect().x,
        outlined: style.outlineStyle !== 'none' && ring > 2,
        clear: (pinned || r.left - ring >= pin.getBoundingClientRect().right) && r.left - ring >= edge.left && r.right + ring <= edge.left + wrap.clientWidth,
        reached: points(r.left + 4, r.right - 4, r.top + 4, r.bottom - 4).every(n => n === button),
        // The outline itself is no element. Its cell has to be on top there.
        uncovered: [r.left - ring + 1, r.right + ring - 1].every(x => document.elementFromPoint(x, y)?.closest('th') === cell)
      };
    });
    const long = () => page.evaluate(() => {
      const labels = { network: 'Network segment by policy', peers: 'P' };
      const fields = columns.map(col => ({ ...col, label: labels[col.key] ?? col.label }));
      const named = rows.slice(0, 300).map((row, i) => i % 9 ? row : { ...row, device: 'A very long synthetic device name that has to wrap ' + i });
      return investigationTable(document.querySelector('.investigation'), fields, localPages(named, fields, 100));
    });
    const hidden = [];
    for (const [width, text, labels] of [[768, '', ''], [640, '', ''], [1000, '', ''], [768, '', 'long'], [640, '', 'long'], [640, '200%', '']]) {
      for (const forcedColors of ['none', 'active']) {
        await page.setViewportSize({ width, height: 900 });
        await page.emulateMedia({ forcedColors });
        await page.reload();
        await first.waitFor();
        if (labels) await long();
        await page.evaluate(size => { document.documentElement.style.fontSize = size; }, text);
        const heads = await page.locator('thead button').allTextContents();
        await page.locator('thead button').first().focus();
        const start = await focusedHeader();
        assert.ok(start.outlined && start.clear && start.reached && start.uncovered);
        const back = heads.slice(0, -1).reverse();
        for (const [key, label] of [...heads.slice(1).map(x => ['Tab', x]), ...back.map(x => ['Shift+Tab', x])]) {
          await page.keyboard.press(key);
          const now = await focusedHeader();
          const wrong = Object.keys(start).filter(k => k !== 'left' && now[k] !== (k === 'label' ? label : start[k]));
          if (wrong.length) hidden.push([width, text, labels, forcedColors, key, label, wrong].filter(String).join(' '));
        }
      }
    }
    assert.deepEqual(hidden, []);
    await page.emulateMedia({ forcedColors: 'none' });
    // The rest keeps its sideways position: names, sorting by key, and a click on a column that is partly in view.
    await page.setViewportSize({ width: 768, height: 900 });
    await page.reload();
    await first.waitFor();
    const sideways = async () => (await scroll())[1];
    await page.locator('thead button').last().focus();
    const far = await sideways();
    assert.ok(far > 0);
    await page.keyboard.press('Enter');
    assert.equal(await active(), 'Last seen (UTC)');
    assert.equal(await sideways(), far);
    assert.ok((await focusedHeader()).clear);
    await page.keyboard.press('Tab');
    await page.keyboard.press('Tab');
    await page.keyboard.press('ArrowDown');
    assert.equal(await active(), (await names())[1]);
    assert.equal(await sideways(), far);
    await page.locator('.fw-table-wrap').evaluate(el => { el.scrollLeft = 120; });
    const partly = await page.getByRole('button', { name: 'Address', exact: true }).boundingBox();
    await page.mouse.click(partly.x + partly.width - 8, partly.y + partly.height / 2);
    assert.equal(await active(), 'Address');
    assert.equal(await sideways(), 120);
    await page.reload();
    await first.waitFor();
    const results = await page.evaluate(async () => {
      const fixture = [
        { id: 'c', name: 'Missing', n: null },
        { id: 'b', name: 'Second', n: 1 },
        { id: 'a', name: '<img src=x onerror=alert(1)>', n: 1 }
      ];
      const fields = [{ key: 'name', label: 'Name' }, { key: 'n', label: 'Value' }];
      const read = localPages(fixture, fields, 1);
      const ids = [];
      for (const descending of [false, true]) {
        let cursor = null;
        do {
          const result = await read({ filter: '', sort: 'n', descending, cursor });
          ids.push(result.rows[0].id);
          cursor = result.next;
        } while (cursor != null);
      }
      const pending = [];
      const root = document.querySelector('.investigation');
      const filter = root.querySelector('#filter');
      const first = investigationTable(root, fields, () => new Promise((resolve, reject) => pending.push({ resolve, reject })));
      const old = filter.oninput();
      const latest = filter.oninput();
      pending[2].resolve({ rows: fixture, start: 0, total: 3 });
      await latest;
      pending[0].resolve({ rows: [], start: 0, total: 0 });
      pending[1].reject(new Error('stale'));
      await Promise.all([first, old]);
      return ids;
    });
    assert.deepEqual(results, ['a', 'b', 'c', 'a', 'b', 'c']);
    assert.equal(await page.locator('tbody img').count(), 0);
    assert.match(await page.innerText('tbody'), /<img src=x/);
    assert.match(await page.innerText('tbody'), /Unknown/);
    assert.equal(await status(), '1–3 of 3');
    await page.reload();
    await first.waitFor();
    await page.evaluate(() => investigationTable(document.querySelector('.investigation'),
      columns, localPages(rows, columns, 1000)));
    assert.equal((await names()).length, 1000);
    await page.click('#next');
    assert.equal(await status(), '1,001–2,000 of 50,000');
    assert.ok(await fits());
    assert.deepEqual(errors, []);
    console.log('PASS: offline Chromium, five widths, two themes, paging, sort, keyboard, return, stale responses, safe text');
  } finally {
    await browser.close();
  }
})().catch(error => { console.error(error); process.exitCode = 1; });
