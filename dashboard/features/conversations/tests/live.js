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
  const statusPath = '/api/v1/status', flowPath = '/api/v1/flows/query';
  p.setDefaultTimeout(6000);
  p.on('pageerror', e => problems.push(e.message));
  await p.clock.install({ time: new Date('2026-12-01T14:00:20Z') });
  let now = status.now_utc;
  await p.route('**/*', route => {
    const request = route.request(), url = new URL(request.url()), name = url.pathname;
    const file = path.join(root, name);
    if (url.origin !== origin || url.search || !file.startsWith(root + path.sep) || /tests|preview/.test(name)) {
      problems.push(name);
      return route.abort();
    }
    if (!name.startsWith('/api/')) return route.fulfill({ path: file });
    if (name === flowPath) requests.push(request.postDataJSON());
    if (name === statusPath) return route.fulfill(statusUnavailable ? { status: 503, json: {} } : { json: { ...status, now_utc: now } });
    if (name !== flowPath) return route.fulfill({ status: 503, json: {} });
    const body = request.postDataJSON();
    if (body.limit !== 200) return route.fulfill({ json: { ...flows, range: body.range } });
    if (code !== 200) return route.fulfill({ status: code, json: {} });
    const { rows, coverage } = F.mixed();
    return route.fulfill({ json: { range: body.range, flows: rows, coverage, next_cursor: 'page-two' } });
  });

  const end = Date.parse(F.range.to_utc) / 60000;
  const input = p.getByLabel('Focus endpoint');
  const range = { from_utc: '2026-12-01T13:00:00Z', to_utc: F.range.to_utc };
  const field = p.locator('#conversations input');
  async function fresh(width, minutes = 60) {
    await p.goto('about:blank');
    await p.setViewportSize({ width, height: 900 });
    await p.goto(origin + '/shell/live.html#page=conversations&minutes=' + minutes + '&zone=UTC&end=' + end);
    await input.waitFor();
    assert.equal(await input.inputValue(), '');
  }

  async function activate(nav, width) {
    const link = nav.getByRole('link', { name: 'Conversations' });
    const drawer = width <= 960 && await p.evaluateHandle(() => {
      const state = { closed: false, controller: new AbortController() };
      document.getElementById('drawer').addEventListener('close', () => { state.closed = true; },
        { once: true, signal: state.controller.signal });
      return state;
    });
    try {
      await link.press('Enter');
      if (drawer) await p.waitForFunction(state => state.closed, drawer);
      await p.getByRole('heading', { level: 1, name: 'Conversations' }).waitFor();
      assert.equal(await p.evaluate(() => document.activeElement.id), 'title');
    } finally {
      if (drawer) {
        await drawer.evaluate(state => state.controller.abort());
        await drawer.dispose();
      }
    }
  }

  async function results(before, draft = F.focus, expectedRange = range) {
    await p.getByText(/Partial visibility/).waitFor();
    const graph = await p.locator('.cv-map button').evaluateAll(nodes => nodes.map(b => b.title.split(' · ').slice(0, 2)));
    assert.equal(graph.length, 6);
    assert.deepEqual(graph, await p.locator('.cv-list button').evaluateAll(nodes =>
      nodes.map(b => [b.children[1].firstChild.textContent, b.lastElementChild.textContent])));
    assert.equal(requests.length, before + 1);
    assert.deepEqual(requests[before].filter, { address: [F.focus] });
    assert.deepEqual(requests[before].range, expectedRange);
    assert.equal(await input.inputValue(), draft);
  }

  // Hold exactly one intercepted response. Never rely on a particular network latency.
  async function pending(path, trigger, inspect, replacement = { json: status }) {
    const url = origin + path;
    const gate = Promise.withResolvers();
    const intercept = route => {
      if (path === flowPath) requests.push(route.request().postDataJSON());
      gate.resolve(route);
    };
    await p.route(url, intercept, { times: 1 });
    let timer;
    try {
      await trigger();
      const route = await Promise.race([gate.promise, new Promise((_, reject) => {
        timer = setTimeout(() => reject(Error('Missing request ' + path)), 6000);
      })]);
      try { await inspect(); }
      finally { await route.fulfill(replacement); }
    } finally {
      clearTimeout(timer);
      await p.unroute(url, intercept);
    }
  }

  // Queue the mobile close event so real keyboard input can precede its delivery.
  // Desktop activates the same link synchronously, after the input.
  async function queuedActivation(width, nav) {
    if (width > 960) return () => activate(nav, width);
    await p.locator('#menu').press('Enter');
    const drawer = p.locator('#drawer');
    await drawer.evaluate(d => d.addEventListener('close', event => {
      event.stopImmediatePropagation();
      d.dataset.queued = 'yes';
    }, { capture: true, once: true }));
    await nav.getByRole('link', { name: 'Conversations' }).press('Enter');
    await p.locator('#drawer[data-queued]').waitFor({ state: 'attached' });
    return () => drawer.dispatchEvent('close', { bubbles: false });
  }

  async function early(width) {
    const nav = p.locator(width <= 960 ? '#drawer nav' : '.fw-nav');
    const enter = async () => {
      if (width <= 960) await p.locator('#menu').press('Enter');
      await activate(nav, width);
    };
    await fresh(width);
    const before = requests.length;
    // Edit immediately while same-route access is pending, then explicitly submit.
    await pending(statusPath, enter, async () => {
      assert.ok(await field.isVisible());
      await input.fill(F.focus);
      assert.ok(await field.evaluate(n => document.activeElement === n));
      assert.equal(requests.length, before);
    });
    await p.locator('#conversations form[aria-busy]').waitFor({ state: 'detached' });
    assert.equal(await field.inputValue(), F.focus);
    assert.ok(await field.evaluate(n => document.activeElement === n));
    assert.equal(requests.length, before);
    await input.press('Enter');
    await results(before);

    const { rows, coverage } = F.mixed();
    const answer = { json: { range, flows: rows, coverage, next_cursor: null } };
    for (const stage of ['draft', 'access', 'query']) {
      await fresh(width);
      const start = requests.length;
      const deliver = await queuedActivation(width, nav);
      await input.focus();
      await p.keyboard.type(F.focus);
      const redraw = async () => {
        await pending(statusPath, deliver, async () => {
          assert.equal(await field.inputValue(), F.focus);
          assert.equal(await p.evaluate(() => document.activeElement.id), 'title');
          assert.equal(await p.locator('#conversations form').getAttribute('aria-busy'), 'true');
        });
        await p.locator('#conversations form[aria-busy]').waitFor({ state: 'detached' });
        assert.equal(await field.inputValue(), F.focus);
        assert.equal(requests.length, start + Number(stage === 'query'));
      };
      if (stage === 'draft') {
        await redraw();
        await input.press('Enter');
      } else {
        const access = stage === 'access';
        await pending(access ? statusPath : flowPath, () => input.press('Enter'), redraw,
          access ? { json: status } : answer);
      }
      await results(start);
    }

    await fresh(width);
    const count = requests.length;
    await pending(statusPath, enter, () => input.fill(F.focus),
      { json: { ...status, capabilities: { ...status.capabilities, flows: 'not_permitted' } } });
    await p.getByText(/Access to individual flows was withdrawn/).waitFor();
    assert.equal(requests.length, count);
    assert.ok(await field.isHidden());
    assert.equal(await field.inputValue(), '');

    for (const loss of ['route', 'selection', 'session']) {
      await fresh(width);
      await input.fill(F.focus);
      await pending(flowPath, () => input.press('Enter'), async () => {
        if (loss === 'route') {
          await p.goto(origin + '/shell/live.html#page=overview&minutes=60&zone=UTC&end=' + end);
          await p.getByRole('heading', { level: 1, name: 'Network overview' }).waitFor();
        } else if (loss === 'selection') {
          await p.evaluate(() => {
            FlowLive.handoff.set({ filter: { protocol: [17] } });
            window.dispatchEvent(new PopStateEvent('popstate'));
          });
          await p.getByText(/Choose one IPv4/).waitFor();
        } else {
          await pending(statusPath, enter, async () => {}, { status: 401, json: {} });
          await p.getByText('Signed out.', { exact: false }).first().waitFor();
        }
        assert.equal(await field.inputValue(), '');
      }, answer);
      assert.equal(await field.inputValue(), '');
      assert.equal(await p.locator('.cv-map button, .cv-list button').count(), 0);
    }
    console.log('PASS Conversations early input and withdrawal', width);
  }

  async function rolling(width) {
    const toggle = p.locator('#toggle');
    const advance = async () => {
      now = '2026-12-01T14:01:01Z';
      await p.clock.runFor(21000);
    };
    for (const submitted of [false, true]) {
      now = '2026-12-01T14:00:40Z';
      await fresh(width);
      const start = requests.length;
      if (submitted) {
        await input.fill(F.focus);
        await input.press('Enter');
        await results(start);
      }
      await input.fill(F.peer);
      // Resume, Pause and Resume again at the same minute, with an unsent edit.
      for (const label of ['Resume', 'Pause', 'Resume']) {
        assert.equal(await toggle.innerText(), label);
        const before = requests.length;
        await toggle.press('Enter');
        if (submitted) await results(before, F.peer);
        else {
          await p.getByText(/Choose one IPv4/).waitFor();
          assert.equal(requests.length, start);
          assert.equal(await input.inputValue(), F.peer);
        }
      }
      await input.focus();
      const before = requests.length;
      await pending(statusPath, advance, async () => {
        assert.equal(await field.inputValue(), F.peer);
        assert.match(await p.innerText('#conversations'), /Checking access/);
        assert.equal(requests.length, before);
      }, { json: { ...status, now_utc: '2026-12-01T14:01:01Z' } });
      if (submitted) await results(before, F.peer, {
        from_utc: '2026-12-01T13:01:00Z', to_utc: '2026-12-01T14:01:00Z'
      });
      else {
        await p.getByText(/Choose one IPv4/).waitFor();
        assert.equal(requests.length, start);
      }
      assert.ok(await field.evaluate(n => document.activeElement === n));
      assert.equal(await field.inputValue(), F.peer);
    }
    console.log('PASS Conversations drafts, Pause/Resume and live minute', width);
  }

  for (const width of [320, 390, 960, 961, 1440]) {
    await fresh(width);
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
    await activate(nav, width);
    await input.waitFor();
    assert.equal(await input.inputValue(), '');
    const before = requests.length;
    await input.fill(F.focus);
    await input.press('Enter');
    await results(before);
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
  await fresh(1440, 1440);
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
  for (const width of [390, 961]) await early(width);
  for (const width of [390, 961]) await rolling(width);
  assert.deepEqual(problems, []);
  await p.close();
};
