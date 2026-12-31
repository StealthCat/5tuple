'use strict';
// Prints draw time and memory for the 24-hour and 30-day datasets. Timings depend on the machine, so nothing is asserted.
const path = require('node:path');
const { pathToFileURL } = require('node:url');
const { chromium } = require('playwright');
const RUNS = 30;

(async () => {
  const browser = await chromium.launch();
  console.log(`Chromium ${browser.version()}, ${RUNS} runs each`);
  console.log('view | range | rows | points | SVG elements | first draw ms | redraw median / worst ms | pointer move median ms | rows heap MB | chart heap MB');
  for (const [view, viewport, slow] of [['desktop', { width: 1280, height: 900 }, 1], ['phone, 4x slower CPU', { width: 390, height: 844 }, 4]]) {
    for (const range of ['day', 'month']) {
      const page = await browser.newPage({ viewport }), cdp = await page.context().newCDPSession(page);
      await page.goto(pathToFileURL(path.join(__dirname, '../demo.html')).href);
      await page.evaluate(() => { Object.values(window.charts).forEach((c) => c.destroy()); window.charts = null; });
      const heap = async () => { for (let i = 0; i < 3; i++) { await page.waitForTimeout(200); await cdp.send('HeapProfiler.collectGarbage'); } return (await cdp.send('Runtime.getHeapUsage')).usedSize; };
      const base = await heap();
      await page.evaluate((r) => { window.rows = FlowChart.fromSummary(FlowSynthetic[r](), 'records'); }, range);
      const loaded = await heap();
      await cdp.send('Emulation.setCPUThrottlingRate', { rate: slow });
      const r = await page.evaluate(([name, runs]) => {
        const host = document.getElementById('hour'), hours = name === 'day' ? 24 : 720, now = FlowSynthetic.NOW;
        // Reading layout afterwards includes style and layout work, not only script.
        const time = (f) => { const t = performance.now(); f(); document.body.getBoundingClientRect(); return performance.now() - t; };
        const first = time(() => { window.chart = FlowChart.create(host, { title: 'Measured', rows: window.rows, from: now - hours * 3600000, to: now }); });
        const again = [], moves = [], plot = host.querySelector('.fc-plot'), box = plot.getBoundingClientRect();
        for (let i = 0; i < runs; i++) again.push(time(() => window.chart.update({})));
        for (let i = 0; i < runs; i++) moves.push(time(() => plot.dispatchEvent(new PointerEvent('pointermove', { pointerType: 'mouse', clientX: box.left + 60 + i * 7, clientY: box.top + 50 }))));
        const mid = (a) => a.sort((x, y) => x - y)[a.length >> 1];
        return { rows: window.rows.length, points: plot.getAttribute('aria-valuemax'), nodes: plot.querySelectorAll('svg *').length, first, median: mid(again), worst: again[again.length - 1], move: mid(moves) };
      }, [range, RUNS]);
      await cdp.send('Emulation.setCPUThrottlingRate', { rate: 1 });
      const drawn = await heap(), mb = (n) => (n / 1e6).toFixed(1), ms = (n) => n.toFixed(1);
      console.log([view, range, r.rows, r.points, r.nodes, ms(r.first), ms(r.median) + ' / ' + ms(r.worst), ms(r.move), mb(loaded - base), mb(drawn - loaded)].join(' | '));
      await page.close();
    }
  }
  await browser.close();
})().catch((e) => { console.error(e); process.exit(1); });
