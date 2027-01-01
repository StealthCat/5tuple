'use strict';
// Two ways a page uses the chart: rows the API has already averaged, and a refresh while someone selects.
// Real input events, synthetic data, no network. browser.js runs this. Every case runs before any failure is reported.
const assert = require('node:assert/strict');
const H = 3600000, M = 60000;

module.exports = async (browser, demo) => {
  const failures = [], running = [];
  function check(name, run, options) { running.push(one(name, run, options)); }
  async function one(name, run, options) {
    const page = await browser.newPage({ viewport: { width: 900, height: 800 }, ...options });
    const errors = [];
    page.on('pageerror', (e) => errors.push(e.message));
    try {
      await page.goto(demo);
      await page.evaluate(() => {
        const S = FlowSynthetic;
        document.body.innerHTML = '<main style="padding:20px"><div id="c"></div></main>';
        window.to = S.NOW - 60000; window.calls = [];
        window.all = FlowChart.fromSummary(S.windows(180, { rate: () => 500 }), 'records');
        window.chart = FlowChart.create(document.getElementById('c'), { title: 'Test', rows: all, from: to - 3600000, to, onrange: (r) => calls.push(r) });
        // What a live page does: one more minute, range moved along.
        window.refresh = (minutes) => { to += minutes * 60000; chart.update({ rows: all, from: to - 3600000, to }); };
      });
      await run(page);
      assert.deepEqual(errors, []);
    } catch (e) { failures.push(name + ': ' + e.message.split('\n')[0]); }
    await page.close();
  }

  // --- Rows that are averages already ---
  // A day at 100 records/s, except one minute at 6,000. The hour holding it averages about 198.
  // size: seconds a row. windows: collector windows in it, as the read API reports.
  const show = (page, size, windows, days = 1, until) => page.evaluate(([size, windows, days, until]) => {
    const start = Date.UTC(2026, 11, 1), step = size / 60, end = start + (until || days * 1440) * 60000, rows = [];
    for (let i = 0; start + i * 60000 < end; i += step) {
      const covered = Math.min(step, (end - start) / 60000 - i);
      let n = 0;
      for (let k = i; k < i + covered; k++) n += (k === 90 ? 6000 : 100) * 60;
      rows.push({ source_id: 'a', start_utc: new Date(start + i * 60000).toISOString(), end_utc: new Date(start + (i + step) * 60000).toISOString(),
        covered_seconds: covered * 60, windows: windows === 1 ? 1 : covered, counts: { records: String(n), datagrams: '0', sampling: '0' } });
    }
    chart.update({ rows: FlowChart.fromQuery(rows, 'records'), from: start, to: end });
    document.querySelector('.fc-data').open = true;
  }, [size, windows, days, until]);
  // Everything a reader can meet: sentences, legend, readout, spoken value and table.
  async function words(page) {
    await page.locator('.fc-plot').focus();
    await page.keyboard.press('Home');
    await page.waitForSelector('.fc-table');
    return page.evaluate(() => {
      const get = (s) => document.querySelector(s).innerText.replace(/\s+/g, ' ');
      return { note: get('.fc-note'), legend: get('.fw-legend'), tip: get('.fc-tip'), said: document.querySelector('.fc-plot').getAttribute('aria-valuetext'), head: get('.fc-table thead'), row: get('.fc-table tbody tr') };
    });
  }
  check('hourly rows are called 1 h averages everywhere', async (page) => {
    await show(page, 3600, 60);
    const w = await words(page);
    assert.match(w.note, /One point per 1 h average\. Highest 1 h average: 198\.33 records\/s, from Dec 1, 01:00 UTC\. Shorter changes are not visible/);
    for (const k of ['tip', 'said', 'row']) assert.match(w[k], /1 h average/, k + ': ' + w[k]);
    assert.match(w.head, /Lowest 1 h average.*Highest 1 h average/i);
    assert.doesNotMatch(Object.values(w).join(' '), /window|6,000/i);
  });
  check('averages the chart averages again keep their size', async (page) => {
    await show(page, 3600, 60, 30);
    const w = await words(page);
    assert.match(w.note, /Each point averages up to .*Highest 1 h average: 198\.33/);
    assert.match(w.legend, /Lowest to highest 1 h average/);
    assert.match(w.tip, /Lowest to highest 1 h average: .*Combines \d+ rows, each a 1 h average/);
    assert.match(w.said, /each a 1 h average/);
    assert.doesNotMatch(Object.values(w).join(' '), /window/i);
  });
  check('a real 5-minute window is still a window, a 5-minute average is not', async (page) => {
    await show(page, 300, 1);
    assert.match((await words(page)).note, /Highest window: 1,280 records\/s/);
    await show(page, 300, 5);
    assert.match((await words(page)).note, /Highest 5 min average: 1,280 records\/s/);
  });
  check('the hour in progress is partial, and nothing is called missing', async (page) => {
    await show(page, 3600, 60, 1, 100); // up to 01:40, so the highest hour is 40 minutes long
    const w = await words(page);
    await page.keyboard.press('End');
    assert.match(w.note, /Highest 1 h average: 247\.5 records\/s, from Dec 1, 01:00 UTC, partly covered\./);
    const said = await page.getAttribute('.fc-plot', 'aria-valuetext');
    assert.match(said, /Partial: covers 40 min of 1 h/);
    assert.doesNotMatch(said + w.legend, /missing/i);
  });
  check('minute rows keep their wording, and their true peak', async (page) => {
    await page.setViewportSize({ width: 500, height: 800 });
    await show(page, 60, 1);
    const w = await words(page);
    assert.match(w.note, /Highest window: 6,000 records\/s, from Dec 1, 01:30 UTC\.$/);
    assert.match(w.legend, /Lowest to highest window/);
    assert.match(w.tip, /Windows from/);
  });

  // --- Refresh while selecting ---
  const point = async (page, part) => {
    const box = await page.locator('.fc-plot').boundingBox(), clip = await page.locator('.fc-plot clipPath rect').evaluate((r) => ({ x: +r.getAttribute('x'), w: +r.getAttribute('width') }));
    return [box.x + clip.x + clip.w * part, box.y + box.height / 2];
  };
  const range = (page) => page.evaluate(() => { const r = chart.range(); return r && { from: r.from, to: r.to, end: to }; });
  const selecting = (page) => page.evaluate(() => document.querySelector('.fc-brush').getAttribute('visibility') === 'visible');
  // A quarter to three quarters of an hour, give or take the window under each end.
  function near(r, moved, what) {
    assert.ok(r, what + ': nothing was selected');
    const start = r.end - moved * M - H; // where the hour began when the selection did
    assert.ok(Math.abs(r.from - (start + 15 * M)) <= M, what + ': starts ' + (r.from - start) / M + ' min in, not 15');
    assert.ok(Math.abs(r.to - (start + 45 * M)) <= (moved + 1) * M, what + ': ends ' + (r.to - start) / M + ' min in, not about 45');
  }
  async function drag(page, during) {
    await page.mouse.move(...await point(page, 0.25));
    await page.mouse.down();
    await page.mouse.move(...await point(page, 0.5), { steps: 4 });
    await during();
    await page.mouse.move(...await point(page, 0.75), { steps: 4 });
    await page.mouse.up();
  }
  check('control: a drag without a refresh selects', async (page) => {
    await drag(page, async () => {});
    near(await range(page), 0, 'drag');
  });
  for (const minutes of [0, 1]) check('mouse drag survives a refresh that moves the range by ' + minutes + ' min', async (page) => {
    await drag(page, async () => {
      await page.evaluate((n) => refresh(n), minutes);
      assert.ok(await selecting(page), 'the highlighted range disappears on refresh');
    });
    near(await range(page), minutes, 'drag');
    assert.equal(await page.evaluate(() => calls.length), 1);
  });
  check('releasing right after a refresh, without moving, still selects', async (page) => {
    await page.mouse.move(...await point(page, 0.25));
    await page.mouse.down();
    await page.mouse.move(...await point(page, 0.75), { steps: 4 });
    await page.evaluate(() => refresh(1));
    await page.mouse.up();
    near(await range(page), 1, 'drag');
  });
  check('keyboard selection survives a refresh', async (page) => {
    await page.locator('.fc-plot').focus();
    for (const k of ['Home', ...Array(15).fill('ArrowRight'), ...Array(20).fill('Shift+ArrowRight')]) await page.keyboard.press(k);
    await page.evaluate(() => refresh(1));
    for (let i = 0; i < 9; i++) await page.keyboard.press('Shift+ArrowRight');
    await page.keyboard.press('Enter');
    near(await range(page), 1, 'Shift+arrows');
  });
  check('Select range by two taps survives a refresh between them', async (page) => {
    await page.getByRole('button', { name: 'Select range' }).tap();
    await page.touchscreen.tap(...await point(page, 0.25));
    await page.evaluate(() => refresh(1));
    await page.touchscreen.tap(...await point(page, 0.75));
    near(await range(page), 1, 'two taps');
  }, { hasTouch: true });
  check('Escape still cancels a selection after a refresh', async (page) => {
    await page.locator('.fc-plot').focus();
    for (const k of ['Home', 'Shift+ArrowRight', 'Shift+ArrowRight']) await page.keyboard.press(k);
    await page.evaluate(() => refresh(1));
    await page.keyboard.press('Escape');
    assert.equal(await selecting(page), false);
    assert.equal(await range(page), null);
  });
  check('a drag whose data disappears ends quietly', async (page) => {
    await drag(page, () => page.evaluate(() => chart.update({ rows: [], from: undefined, to: undefined })).then(() => page.evaluate(() => refresh(0))).then(() => {}));
    assert.equal(await range(page), null);
  });

  // --- What a refresh can change under a selection ---
  const clock = (r) => r && [r.from, r.to].map((t) => new Date(t).toISOString().slice(11, 19)).join('-');
  const message = (page) => page.evaluate(() => { const n = document.querySelector('.fc [role=status]'); return n.className === 'fc-status' && n.offsetHeight > 10 ? n.textContent : ''; });
  const coarser = (page) => page.evaluate(() => {
    const f = [], n = to - 3600000; // the same hour as 5-minute averages
    for (let t = n; t < to; t += 300000) f.push({ start: t, end: t + 300000, seconds: 300, windows: 5, count: 150000 });
    window.fives = f; window.minutes = all; chart.update({ rows: f });
  });
  async function press(page, from, part) {
    await page.mouse.move(...await point(page, from)); await page.mouse.down(); await page.mouse.move(...await point(page, part), { steps: 4 });
  }
  check('a reverse drag survives a refresh', async (page) => {
    await press(page, 0.75, 0.5);
    await page.evaluate(() => refresh(1));
    await page.mouse.move(...await point(page, 0.25), { steps: 4 });
    await page.mouse.up();
    const r = await range(page), start = r.end - M - H;
    assert.ok(Math.abs(r.to - start - 45 * M) <= M && Math.abs(r.from - start - 16 * M) <= M, clock(r));
  });
  check('new row sizes keep both ends to the second', async (page) => {
    await press(page, 0.21, 0.71);
    const before = await page.getAttribute('.fc-plot', 'aria-valuetext');
    await coarser(page);
    const after = await page.getAttribute('.fc-plot', 'aria-valuetext'), selected = /Selected .* UTC/;
    assert.equal(after.match(selected)[0], before.match(selected)[0]);
    await page.evaluate(() => chart.update({ rows: minutes }));
    await page.mouse.up();
    const r = await range(page);
    assert.deepEqual([r.from - (r.end - H), r.to - (r.end - H)], [12 * M, 43 * M], clock(r));
  });
  check('a click stays a click when its row grows', async (page) => {
    await press(page, 0.55, 0.55);
    await coarser(page);
    await page.mouse.move((await point(page, 0.55))[0] + 1, (await point(page, 0.55))[1]);
    await page.mouse.up();
    assert.equal(await range(page), null);
  });
  check('a start that leaves the chart is cut off, and the page says so', async (page) => {
    await press(page, 0.25, 0.75);
    await page.evaluate(() => refresh(30));
    assert.match(await message(page), /^Part of the selection is no longer on the chart\. It was shortened to .* UTC\.$/);
    assert.ok(await selecting(page));
    await page.mouse.up();
    const r = await range(page);
    assert.equal(r.from, r.end - H);
    assert.ok(Math.abs(r.to - (r.end - H + 15 * M)) <= M, clock(r));
    assert.equal(await message(page), '');
    assert.equal(await page.evaluate(() => calls.length), 1);
  });
  for (const [name, change, why] of [
    ['its time has left the chart', () => refresh(60), /^Selection canceled\. Its time is no longer on the chart\.$/],
    ['its data is gone', () => chart.update({ rows: all.filter((r) => r.end < to - 50 * 60000) }), /^Selection canceled\. There is no data left in it\.$/],
    ['no data is left at all', () => chart.update({ rows: [], from: undefined, to: undefined }), /^Selection canceled\. There is no data left on the chart\.$/]
  ]) {
    check('a drag is canceled aloud when ' + name, async (page) => {
      await press(page, 0.25, 0.75);
      await page.evaluate(change);
      assert.match(await message(page), why);
      await page.evaluate(() => refresh(0));
      await page.mouse.move(...await point(page, 0.9), { steps: 3 });
      await page.mouse.up();
      assert.equal(await range(page), null);
      assert.equal(await selecting(page), false);
      assert.equal(await page.evaluate(() => calls.length), 0);
    });
  }
  check('two taps start over when the first point has left', async (page) => {
    const pick = page.getByRole('button', { name: 'Select range' });
    await pick.tap();
    await page.touchscreen.tap(...await point(page, 0.25));
    await page.evaluate(() => refresh(30));
    assert.match(await message(page), /^Selection canceled/);
    assert.equal(await pick.getAttribute('aria-pressed'), 'false');
    await page.touchscreen.tap(...await point(page, 0.75));
    assert.equal(await range(page), null);
  }, { hasTouch: true });
  check('several refreshes in one drag end on the newest data', async (page) => {
    await drag(page, () => page.evaluate(() => { for (let i = 0; i < 5; i++) refresh(1); chart.update({ rows: all.map((r) => ({ ...r, count: 42000 })) }); }));
    const r = await range(page);
    assert.ok(r && Math.abs(r.from - (r.end - 5 * M - H + 15 * M)) <= M, clock(r));
    assert.match(await page.innerText('.fc-note'), /Highest window: 700 records\/s/);
  });
  check('a canceled pointer leaves nothing behind, and updates go on', async (page) => {
    await press(page, 0.25, 0.75);
    await page.evaluate(() => document.querySelector('.fc-plot').dispatchEvent(new PointerEvent('pointercancel', { pointerType: 'mouse' })));
    await page.evaluate(() => { refresh(1); chart.update({ rows: all.map((r) => ({ ...r, count: 42000 })) }); });
    assert.equal(await selecting(page), false);
    await page.mouse.up();
    assert.equal(await range(page), null);
    assert.match(await page.innerText('.fc-note'), /700 records\/s/);
  });
  check('a finished zoom survives a refresh', async (page) => {
    await drag(page, async () => {});
    const before = clock(await range(page));
    await page.evaluate(() => refresh(1));
    assert.equal(clock(await range(page)), before);
    assert.equal(await page.evaluate(() => calls.length), 1);
  });

  await Promise.all(running);
  assert.deepEqual(failures, [], failures.length + ' of ' + running.length + ' integration checks failed');
  return running.length;
};
