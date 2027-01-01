'use strict';
const assert = require('node:assert/strict');
const path = require('node:path');
const { status, flows } = require('../../../pages/flows/tests/fixtures.json');
const F = require('./fixtures.js');

module.exports = async function live(browser) {
  const root = path.resolve(__dirname, '../../..'), origin = 'https://flowwatch.test';
  const p = await browser.newPage({ reducedMotion: 'reduce', timezoneId: 'UTC' });
  const problems = [], requests = [];
  let code = 200;
  let statusUnavailable = false;
  p.setDefaultTimeout(6000);
  p.on('pageerror', e => problems.push(e.message));
  await p.clock.setFixedTime(new Date('2026-12-01T14:00:20Z'));
  await p.route('**/*', route => {
    const request = route.request(), url = new URL(request.url()), name = url.pathname;
    const file = path.join(root, name);
    if (url.origin !== origin || url.search || !file.startsWith(root + path.sep) || /tests|preview/.test(name)) {
      problems.push(name);
      return route.abort();
    }
    if (!name.startsWith('/api/')) return route.fulfill({ path: file });
    if (name === '/api/v1/status') return route.fulfill(statusUnavailable ? { status: 503, json: {} } : { json: status });
    if (name !== '/api/v1/flows/query') return route.fulfill({ status: 503, json: {} });
    const body = request.postDataJSON();
    requests.push(body);
    if (body.limit !== 200) return route.fulfill({ json: { ...flows, range: body.range } });
    if (code !== 200) return route.fulfill({ status: code, json: {} });
    const { rows, coverage } = F.mixed();
    return route.fulfill({ json: { range: body.range, flows: rows, coverage, next_cursor: 'page-two' } });
  });

  const end = Date.parse(F.range.to_utc) / 60000;
  const input = p.getByLabel('Focus endpoint');
  for (const width of [320, 390, 960, 961, 1440]) {
    await p.setViewportSize({ width, height: 900 });
    await p.goto(origin + '/shell/live.html#page=conversations&minutes=60&zone=UTC&end=' + end);
    await input.waitFor();
    if (width <= 960) await p.locator('#menu').press('Enter');
    const nav = p.locator(width <= 960 ? '#drawer nav' : '.fw-nav');
    const links = nav.getByRole('link');
    assert.deepEqual(await links.allInnerTexts(), ['Overview', 'Investigate', 'Devices', 'Networks', 'Conversations', 'Protocols', 'Alerts', 'Collector']);
    assert.equal(await nav.locator('[aria-current]').innerText(), 'Conversations');
    assert.ok(await links.evaluateAll(nodes => nodes.every((a, i) => {
      const r = a.getBoundingClientRect();
      return r.left >= 0 && r.right <= innerWidth && r.height >= 24 && a.scrollWidth <= a.clientWidth + 1 &&
        nodes.slice(0, i).every(b => {
          const s = b.getBoundingClientRect();
          return s.right <= r.left || r.right <= s.left || s.bottom <= r.top || r.bottom <= s.top;
        });
    })), 'navigation at ' + width);
    await nav.getByRole('link', { name: 'Conversations' }).press('Enter');
    await input.fill(F.focus);
    await input.press('Enter');
    await p.getByText(/Partial visibility/).waitFor();
    const graph = await p.locator('.cv-map button').evaluateAll(nodes => nodes.map(b => b.title.split(' · ').slice(0, 2)));
    assert.equal(graph.length, 6);
    assert.deepEqual(graph, await p.locator('.cv-list button').evaluateAll(nodes =>
      nodes.map(b => [b.children[1].firstChild.textContent, b.lastElementChild.textContent])));
    await p.locator('.cv-map button').first().press('Enter');
    await p.locator('article summary').first().press('Enter');
    await p.locator('article details details summary').first().waitFor();
    assert.deepEqual(await p.locator('article').first().locator('details details summary').evaluateAll(nodes =>
      nodes.map(n => n.textContent.split(' ')[0])), ['fixture-a', 'fixture-b', 'fixture-c']);
    assert.ok(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth && !document.getAnimations().length));
    console.log('PASS live Conversations', width);
  }
  for (const reply of [410, 200]) {
    code = reply;
    await p.getByText('Load next page').click();
    await p.getByText(/Snapshot expired/).waitFor();
    assert.equal(requests.at(-1).cursor, 'page-two');
    assert.equal(await p.locator('.cv-map button').count(), 0);
    if (code === 410) {
      code = 200;
      await input.press('Enter');
    }
  }
  await p.goto(origin + '/shell/live.html#page=conversations&minutes=1440&zone=UTC&end=' + end);
  await input.fill(F.focus);
  const unavailable = 'Flow data unavailable. Please try again later.';
  statusUnavailable = true;
  const before = requests.length;
  await input.press('Enter');
  await p.getByText(/Unable to check flow access/).waitFor();
  assert.ok(await input.isHidden());
  assert.equal(requests.length, before);
  assert.equal(await p.locator('.cv-map button').count(), 0);
  statusUnavailable = false;
  for (const [error, message] of [[503, unavailable], [504, /timed out/], [429, /Too many requests/]]) {
    code = error;
    const count = requests.length;
    if (error === 503) await p.getByRole('button', { name: 'Retry access check' }).press('Enter');
    else await input.press('Enter');
    await p.getByText(message, { exact: true }).waitFor();
    assert.equal(requests.length, count + 1);
    assert.deepEqual(requests.at(-1), { ...requests[0], range: { from_utc: '2026-11-30T14:00:00Z', to_utc: F.range.to_utc } });
  }
  assert.deepEqual(requests[0].filter, { address: [F.focus] });
  assert.deepEqual(requests[0].range, { from_utc: '2026-12-01T13:00:00Z', to_utc: F.range.to_utc });
  code = 200;
  await input.press('Enter');
  await p.getByRole('button', { name: /Explore broader flows/ }).press('Enter');
  await p.locator('.flow-message').filter({ hasText: 'observed records' }).waitFor();
  assert.deepEqual(requests.at(-1).range, requests.at(-2).range);
  assert.deepEqual(requests.at(-1).filter, requests[0].filter);
  assert.ok(!p.url().includes(F.focus));
  assert.deepEqual(problems, []);
  await p.close();
};
