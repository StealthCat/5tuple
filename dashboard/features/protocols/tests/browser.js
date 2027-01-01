// Drives preview.html in Chromium from disk, without network. --update refreshes ../screenshots.
const assert = require('node:assert/strict'), path = require('node:path'), { pathToFileURL } = require('node:url'), { chromium } = require('playwright');
const URL0 = pathToFileURL(path.join(__dirname, '../preview.html')).href, shots = process.argv.includes('--update');
const until = async (check, what) => { for (let i = 0; i < 200; i++) { if (await check()) return; await new Promise(r => setTimeout(r, 25)); } throw new Error('Timed out: ' + what); };
(async () => {
  const browser = await chromium.launch(), failures = [];
  async function visit(options = {}, page0 = {}, setup) {
    const context = await browser.newContext({ viewport: { width: 1280, height: 900 }, locale: 'en-US', colorScheme: 'light', ...page0 }), p = await context.newPage(), problems = []; context.setDefaultTimeout(8000);
    p.on('pageerror', e => problems.push(e.message)); p.on('console', m => m.type() === 'error' && problems.push(m.text())); p.on('request', r => r.url().startsWith('http') && problems.push('request ' + r.url()));
    await p.goto(URL0 + '?test');
    if (setup) await p.evaluate(setup, options); else await p.evaluate(o => start(o), options);
    const t = { p, problems, text: (s = '#page') => p.innerText(s), line: k => p.locator(`[data-key='${JSON.stringify(k)}']`).first(),
      pick: async k => { await t.line(k).click(); await until(async () => await p.locator('.pp-ends ol, .pp-ends p').count() > 0, 'detail of ' + k); } };
    return t;
  }
  const tests = {
    'lists keep transports apart and name what is missing': async open => {
      const t = await open(), ports = await t.text('.pp-ports'), left = await t.text('.pp-columns > section');
      for (const k of [[6, 443], [17, 443], [132, 443], [6, 53], [17, 53]]) assert.equal(await t.p.locator(`[data-key='${JSON.stringify(k)}']`).count() + (await t.p.getByText('Show all').count()) > 0, true);
      assert.match(left, /27 records\. Each counts once/); assert.match(left, /ICMPv6\s+2/); assert.match(left, /Protocol 200/); assert.match(left, /Not identified\s+3/);
      assert.match(ports, /TCP 443\s*https\?\s+3/); assert.match(ports, /UDP 443\s*https\?\s+2/); assert.match(ports, /UDP, no port reported\s+2/); assert.match(ports, /6 records use other protocols/);
      await t.p.getByRole('button', { name: /Show all/ }).click(); const more = await t.text('.pp-ports');
      assert.match(more, /TCP 514\s*shell\?/); assert.match(more, /UDP 514\s*syslog\?/); assert.match(more, /TCP 2222\s+2/); assert.match(more, /SCTP 443\s+1/); assert.match(more, /TCP 0\s+1/); assert.doesNotMatch(more, /ICMPv6 443|Protocol 200 443/);
      assert.ok(await t.p.evaluate(() => document.activeElement.classList.contains('pp-line')), 'focus goes on in the list');
    },
    'evidence: reported, tentative and unavailable': async open => {
      const t = await open(); await t.pick([6, 443]); let proof = await t.text('.pp-proof');
      assert.match(proof, /Reported\s+The records carry IP protocol number 6/); assert.match(proof, /Tentative\s+“https” is the registered name.*not inspected/); assert.match(proof, /Not available\s+.*no application/);
      assert.doesNotMatch(await t.text(), /encrypted|web traffic|browser|QUIC/i);
      await t.p.getByRole('button', { name: /Show all/ }).click(); await t.pick([6, 2222]); proof = await t.text('.pp-proof'); assert.doesNotMatch(proof, /Tentative/); assert.match(proof, /port 2222/);
      await t.pick([58, 'all']); assert.doesNotMatch(await t.text('.pp-proof'), /\bport\b/i);
    },
    'drill-down opens exactly the shown records, or says why not': async open => {
      const t = await open({ filter: { family: [4, 6] }, source: '0'.repeat(31) + '1' }); await t.pick([17, 443]); assert.match(await t.text('.pp-open'), /these 2 records/); await t.p.click('.pp-open');
      assert.deepEqual(await t.p.evaluate(() => opened[0]), { range: { from_utc: '2026-12-01T13:00:00Z', to_utc: '2026-12-01T14:00:00Z' }, filter: { family: [4, 6], protocol: [17], dst_port: [443] }, source: '0'.repeat(31) + '1', reason: '' });
      assert.deepEqual(await t.p.evaluate(() => FlowFilters.unsupported(opened[0].filter)), []); // the explorer takes it as it is
      await t.p.locator('.pp-end').last().click(); const f = await t.p.evaluate(async () => { const x = opened[1], r = await fake.api.flows({ range: x.range, filter: x.filter }); return [x.filter, r.data.totals.records]; }); assert.equal(f[1], '1'); assert.ok(f[0].dst_addr.length === 1 && f[0].protocol[0] === 17);
      const one = await open(); await one.p.getByRole('button', { name: /Show all/ }).click(); await one.pick([6, 0]); assert.equal(await one.text('.pp-open'), 'Show this record');
      await t.pick([null, 'all']); assert.equal(await t.p.locator('.pp-open').count(), 0); assert.match(await t.text('.pp-nolink'), /no filter for a missing protocol/); assert.match(await t.text('.pp-detail'), /A port alone does not say/);
      await t.pick([17, null]); assert.match(await t.text('.pp-nolink'), /missing port/); assert.equal(await t.p.evaluate(() => location.href.includes('192.') || JSON.stringify(history.state ?? '').includes('192.') || localStorage.length + sessionStorage.length > 0), false);
    },
    'bytes: exact, not reported is not zero, order follows': async open => {
      const t = await open(); await t.p.selectOption('#pp-measure', 'bytes'); await until(async () => /report it/.test(await t.text()), 'bytes');
      assert.match(await t.text('.pp-ports .pp-list li:first-child'), /TCP 2222/); assert.match(await t.text('.pp-columns > section'), /Protocol 200\s+Not reported/); assert.equal(await t.p.evaluate(() => document.activeElement.id), 'pp-measure');
      assert.ok(await t.p.evaluate(() => fake.log.filter(c => c.op === 'rankings').slice(-4).every(c => c.body.order_by === 'bytes')));
      const cut = await open({ cap: 2 }); await cut.p.selectOption('#pp-measure', 'bytes'); await until(async () => /report it/.test(await cut.text()), 'cut'); assert.match(await cut.text('.pp-ports'), /Other TCP ports\s+Not separable/); assert.match(await cut.text('.pp-ports'), /TCP, no port reported\s+Not separable/);
    },
    'trend: unknown time is not zero, and is an average': async open => {
      const t = await open({ gaps: [[30, 36]] }); await t.pick([6, 'all']); const trend = await t.text('.pp-detail'); assert.match(trend, /Missing/); assert.match(trend, /5 min average/); assert.doesNotMatch(trend, /highest window/i);
      assert.equal(await t.p.evaluate(() => fake.most), 1); // never two requests at once
    },
    'no detail request without access': async open => {
      for (const [state, text] of [['disabled', /switched off/], ['not_permitted', /Summary access only/], ['unavailable', /not available now/]]) { const t = await open({ state }); assert.match(await t.text(), text); assert.deepEqual(await t.p.evaluate(() => fake.log.map(c => c.op)), ['status']); }
      const long = await open({ range: { from_utc: '2026-11-29T13:00:00Z', to_utc: '2026-12-01T14:00:00Z' } }); assert.match(await long.text(), /at most 24 hours/); assert.equal(await long.p.evaluate(() => fake.log.length), 0);
    },
    'empty, unknown, stale and contradicting answers differ': async open => {
      assert.match(await (await open({ flows: [] })).text(), /No records observed/); assert.match(await (await open({ flows: [], gaps: [[0, 60]] })).text(), /unknown for this range/); assert.match(await (await open({ fresh: 'stale' })).text(), /not live/); assert.match(await (await open({ loss: true })).text(), /Some records were dropped/);
      const bad = await open({}, {}, () => start({ before: (op, b, n, real) => { if (b?.dimension !== 'protocol') return; const r = real(); r.data.without_key = '9'; return r; } })); assert.match(await bad.text(), /contradicts itself/);
    },
    'sign-out clears everything, also from a later request': async open => {
      const t = await open({}, {}, () => start({ before: (op, b) => window.gone ? { ok: false, kind: 'signed_out', retryAfter: null } : undefined }));
      await t.pick([6, 443]); await t.p.evaluate(() => { gone = true; }); await t.line([17, 443]).click(); await until(async () => /Signed out/.test(await t.text()), 'sign-out');
      assert.doesNotMatch(await t.p.innerHTML('#page'), /192\.|198\.|443/); assert.equal(await t.p.evaluate(() => cleared), 1); assert.deepEqual(await t.p.evaluate(() => handoff.get().filter), {}); assert.equal(await t.p.getByRole('link', { name: 'Sign in' }).count(), 1);
    },
    'busy service: waits as told, then gives up': async open => {
      const t = await open({}, {}, () => { window.waits = []; let n = 0; return start({ wait: async ms => { waits.push(ms); }, before: (op, b) => b?.dimension === 'dst_port' && n++ < 2 ? { ok: false, kind: 'throttled', retryAfter: n === 1 ? 7 : null } : undefined }); });
      assert.match(await t.text(), /TCP 443/); assert.deepEqual(await t.p.evaluate(() => waits), [7000, 2000]);
      const never = await open({}, {}, () => start({ wait: async () => {}, before: op => op === 'rankings' ? { ok: false, kind: 'throttled', retryAfter: 1 } : undefined })); assert.match(await never.text(), /busy/); assert.equal(await never.p.evaluate(() => fake.log.length), 5);
    },
    'late answers never replace newer ones': async open => {
      const t = await open({}, {}, () => { window.held = []; return start({ before: (op, b, n, real) => window.hold && b?.filter?.protocol?.[0] === 6 ? new Promise(r => held.push(() => r(real()))) : undefined }); });
      await t.p.evaluate(() => { hold = true; }); await t.line([6, 443]).click(); await until(() => t.p.evaluate(() => held.length === 1), 'held'); await t.pick([17, 443]); const now = await t.text('.pp-detail');
      await t.p.evaluate(() => { hold = false; held.forEach(r => r()); }); await new Promise(r => setTimeout(r, 100)); assert.equal(await t.text('.pp-detail'), now); assert.match(now, /^UDP 443/);
      await t.p.evaluate(() => { hold = true; handoff.set({ filter: { family: [6] } }); page.draw(view, end); }); await until(() => t.p.evaluate(() => held.length === 2), 'held load'); await t.p.evaluate(() => { hold = false; handoff.set({ filter: { family: [4] } }); return page.draw(view, end); }); const list = await t.text(); await t.p.evaluate(() => held[1]()); await new Promise(r => setTimeout(r, 100)); assert.equal(await t.text(), list);
    },
    'live: a new minute changes nothing until Refresh': async open => {
      const t = await open({ live: true, filter: { family: [4] } }); assert.match(await t.text('.pp-scope'), /Until 2026-12-01 14:00 UTC\. Filtered by .* 4\./); await t.pick([6, 443]); const n = await t.p.evaluate(() => fake.log.length);
      await t.p.evaluate(() => page.draw(view, end + 1)); assert.equal(await t.p.evaluate(() => fake.log.length), n); assert.match(await t.text('.pp-detail'), /^TCP 443/);
      await t.p.click('.pp-refresh'); await until(async () => /14:01 UTC/.test(await t.text()), 'refresh'); assert.equal(await t.p.evaluate(() => fake.log.at(-1).body.range.to_utc), '2026-12-01T14:01:00Z');
      const fixed = await open(); assert.equal(await fixed.p.locator('.pp-refresh').count(), 0);
    },
    'live: empty and unknown pages keep range, filter and Refresh': async open => {
      const flow = "[60, FlowFixtures.A, FlowFixtures.X, { protocol: 255, bytes_delta: '5', packets_delta: '1' }]";
      for (const [title, options] of [[/No records observed/, { filter: { protocol: [255] } }], [/unknown for this range/, { gaps: [[0, 60]], filter: { protocol: [255] } }]]) {
        const t = await open(options, {}, new Function('o', 'window.stored = []; return start({ ...o, live: true, flows: stored });')), scope = () => t.text('.pp-scope'), asked = () => t.p.evaluate(() => fake.log.length);
        assert.match(await t.text(), title); assert.match(await scope(), /Until 2026-12-01 14:00 UTC\. Filtered by .* 255\./); const n = await asked();
        await t.p.evaluate(() => page.draw(view, end + 1)); assert.equal(await asked(), n, 'a new minute asks nothing'); assert.match(await scope(), /14:00 UTC/);
        // Still nothing: stored time without a match is not unknown time.
        await t.p.focus('.pp-refresh'); await t.p.keyboard.press('Enter'); await until(async () => /14:01 UTC/.test(await t.text()), 'refresh'); assert.match(await t.text(), /No records observed/); assert.equal(await t.p.evaluate(() => document.activeElement.className.includes('pp-refresh')), true, 'focus stays');
        assert.equal(/Part of this range is missing/.test(await t.text()), !!options.gaps);
        await t.p.evaluate('stored.push(...FlowFixtures.flows([' + flow + '])); page.draw(view, end + 2)'); await t.p.click('.pp-refresh'); await until(async () => /1 records?\. Each/.test(await t.text()), 'populated');
        assert.match(await scope(), /14:02 UTC\. Filtered by .* 255\./); assert.deepEqual(await t.p.evaluate(() => fake.log.filter(c => c.op === 'rankings').at(-1).body.filter), { protocol: [255] });
        // And back: the records are gone again.
        await t.p.evaluate(() => { stored.length = 0; }); await t.p.click('.pp-refresh'); await until(async () => /No records observed/.test(await t.text()), 'empty again'); assert.match(await scope(), / 255\./);
        const fixed = await open({ ...options, flows: [] }); assert.match(await fixed.text(), title); assert.match(await fixed.text('.pp-scope'), /14:00 UTC\. Filtered by .* 255\./); assert.equal(await fixed.p.locator('.pp-refresh').count(), 0);
      }
      const lost = await open({}, {}, () => start({ live: true, before: () => window.back ? undefined : { ok: false, kind: 'offline', retryAfter: null } })); await lost.p.evaluate(() => { back = true; return page.draw(view, end + 1); }); await lost.p.getByRole('button', { name: 'Try again' }).click(); await until(async () => /14:01 UTC/.test(await lost.text()), 'newest range after a failure');
    },
    'showing all ports keeps the open detail': async open => {
      const more = t => t.p.getByRole('button', { name: /Show all/ }), at = t => t.p.evaluate(() => [...document.querySelectorAll('.pp-ports .pp-list:first-of-type .pp-line')].indexOf(document.activeElement));
      const t = await open(); await t.pick([6, 443]); const before = await t.text('.pp-detail'), n = await t.p.evaluate(() => fake.log.length); await more(t).focus(); await t.p.keyboard.press('Enter');
      assert.equal(await t.text('.pp-detail'), before); assert.equal(await t.p.locator('.pp-detail svg, .pp-detail canvas').count() > 0, true); assert.equal(await t.line([6, 443]).getAttribute('aria-pressed'), 'true'); assert.equal(await at(t), 8, 'first new port'); assert.equal(await more(t).count(), 0);
      assert.equal(await t.p.evaluate(() => fake.log.length), n, 'asks nothing again'); await t.p.click('.pp-open'); assert.deepEqual(await t.p.evaluate(() => opened[0].filter), { protocol: [6], dst_port: [443] });
      const none = await open(); await more(none).click(); assert.equal(await none.p.isVisible('.pp-detail'), false); assert.equal(await at(none), 8);
      for (const gone of [false, true]) { // the trend is still on its way
        const d = await open({}, {}, () => { window.held = []; return start({ before: (op, b, n, real) => window.hold && b?.filter?.dst_port ? new Promise(r => held.push(() => r(real()))) : undefined }); });
        await d.p.evaluate(() => { hold = true; }); await d.line([6, 443]).click(); await until(() => d.p.evaluate(() => held.length === 1), 'held'); await more(d).click(); assert.match(await d.text('.pp-detail'), /^TCP 443[\s\S]*Loading trend/); assert.equal(await at(d), 8);
        if (gone) await d.p.evaluate(() => handoff.clear()); const asked = await d.p.evaluate(() => fake.log.length); await d.p.evaluate(() => { hold = false; held[0](); });
        if (gone) { await new Promise(r => setTimeout(r, 150)); assert.equal((await d.text()).trim(), ''); assert.equal(await d.p.evaluate(() => fake.log.length), asked, 'asks nothing more'); }
        else { await until(async () => await d.p.locator('.pp-ends ol').count() === 2, 'detail arrives'); assert.equal(await at(d), 8, 'focus stays'); }
      }
    },
    'handoff: cleared from elsewhere, lost after a reload, unusable filter': async open => {
      const t = await open({ filter: { address: ['192.0.2.14'] } }); await t.pick([6, 443]); await t.p.evaluate(() => handoff.clear()); assert.equal((await t.text()).trim(), ''); await t.p.evaluate(() => page.draw(view, end)); assert.match(await t.text('.pp-scope'), /No filter\..*previous filter was cleared/);
      const bad = await open({ filter: { country: ['X'] } }); assert.match(await bad.text(), /cannot be used here[\s\S]*country/); assert.equal(await bad.p.evaluate(() => fake.log.length), 0);
      const left = await open({}, {}, () => { window.held = []; start({ before: op => op === 'rankings' ? new Promise(r => held.push(r)) : undefined }); }); await until(() => left.p.evaluate(() => held.length === 1), 'held'); await left.p.evaluate(() => { page.leave(); held[0](); }); await new Promise(r => setTimeout(r, 100)); assert.equal((await left.text()).trim(), '');
    },
    'text from the service is only ever text': async open => {
      const t = await open({}, {}, () => start({ before: (op, b, n, real) => { if (b?.dimension !== 'src_addr') return; const r = real(); r.data.items[0].key = '<img src=x onerror=alert(1)>'; return r; } })); await t.pick([6, 443]); assert.equal(await t.p.locator('#page img').count(), 0); assert.match(await t.text('.pp-ends'), /<img src=x/);
      const stray = await open({}, {}, () => start({ flows: FlowFixtures.flows().map(f => ({ ...f, flow: { ...f.flow, application: 'Netflix', application_id: 13 } })) })); await stray.pick([6, 443]); assert.doesNotMatch(await stray.text(), /Netflix/);
    },
    'access withdrawn while someone reads empties the page, also with an answer on its way': async open => {
      const revoke = state => t => t.p.evaluate(state => { const real = fake.api.status; fake.api.status = async s => { const r = await real(s); return typeof state === 'string' ? { ok: false, kind: state } : { ok: true, data: { ...r.data, capabilities: { ...r.data.capabilities, rankings: state.can } } }; }; return page.revalidate(); }, state);
      for (const [state, text, cleared] of [[{ can: 'not_permitted' }, /Summary access only/, 1], [{ can: 'disabled' }, /switched off/, 0], ['signed_out', /Signed out/, 1], ['denied', /No access/, 1], ['unavailable', /Access could not be checked[\s\S]*Please try again later/, 0], ['offline', /Access could not be checked/, 0], ['timeout', /Access could not be checked/, 0]]) {
        const t = await open({ filter: { family: [4] } }); await t.pick([6, 443]); let last = -1; await until(async () => { const k = await t.p.evaluate(() => fake.log.length), same = k === last; last = k; await new Promise(r => setTimeout(r, 40)); return same; }, 'all asked'); const n = await t.p.evaluate(() => fake.log.filter(x => x.op !== 'status').length); await t.p.evaluate(() => { window.was = document.querySelector('.pp-detail'); return page.revalidate(); });
        assert.ok(await t.p.evaluate(() => was.isConnected), 'with access nothing changes'); await revoke(state)(t); assert.match(await t.text(), text); assert.doesNotMatch(await t.p.content(), /192\.0\.2|198\.51|TCP 443/);
        assert.deepEqual(await t.p.evaluate(n => [cleared, Object.keys(handoff.get().filter).length, fake.log.filter(x => x.op !== 'status').length - n], n), [cleared, cleared ? 0 : 1, 0]); await revoke(state)(t); assert.match(await t.text(), text);
      }
      const h = await open({}, {}, () => start({ before: (op, b, n, real) => b?.filter?.dst_port && !window.go ? new Promise(done => { window.go = () => done(real()); }) : undefined })); await h.line([6, 443]).click(); await until(() => h.p.evaluate(() => !!window.go), 'held'); await revoke({ can: 'not_permitted' })(h); await h.p.evaluate(() => go()); await new Promise(r => setTimeout(r, 100)); assert.match(await h.text(), /Summary access only/); assert.doesNotMatch(await h.p.content(), /192\.0\.2|198\.51/);
      const l = await open({}, {}, () => { window.held = []; start({ before: (op, b, n, real) => op === 'rankings' ? new Promise(done => held.push(() => done(real()))) : undefined }); }); await until(() => l.p.evaluate(() => held.length > 0), 'lists held'); await revoke({ can: 'disabled' })(l); await l.p.evaluate(() => { fake.api.status = null; held.forEach(f => f()); }); await new Promise(r => setTimeout(r, 150)); assert.match(await l.text(), /switched off/); assert.equal(await l.p.evaluate(() => held.length), 1, 'asks nothing more');
      const g = await open(); await g.p.evaluate(() => { page.leave(); window.k = fake.log.length; return page.revalidate(); }); assert.equal(await g.p.evaluate(() => fake.log.length - k), 0, 'not when hidden');
    },
    'after a retry or another measure focus is on something useful, and never taken from someone': async open => {
      const at = t => t.p.evaluate(() => { const e = document.activeElement; return e.id || e.textContent.trim().slice(0, 40) || e.tagName; }), says = (t, re) => until(async () => re.test(await t.text()), String(re));
      // mode: what the service does next. 'hold' keeps the answer until release().
      const setup = o => { window.mode = ''; window.held = []; const no = { ok: false, kind: 'unavailable' }; const r = start({ ...o, before: (op, b, n, real) => mode === op ? no : mode === 'hold' && op === 'rankings' ? new Promise(done => held.push(() => done(real()))) : undefined });
        const status = fake.api.status; fake.api.status = s => mode === 'status' ? Promise.resolve(no) : status(s); window.release = () => { mode = ''; held.splice(0).forEach(f => f()); }; return r; };
      const mode = (t, m) => t.p.evaluate(m => { window.mode = m; }, m), held = t => until(() => t.p.evaluate(() => window.held.length > 0), 'held'), rest = () => new Promise(r => setTimeout(r, 120));
      const retry = async t => { await t.p.focus('.pp-retry'); await t.p.keyboard.press('Enter'); }, refuse = async t => { await mode(t, 'rankings'); await t.p.selectOption('#pp-measure', 'bytes'); await says(t, /could not be loaded/); };
      for (const failing of ['status', 'rankings']) for (const live of [false, true]) {
        const t = await open({ live }, {}, setup); await mode(t, failing); await t.p.focus('#pp-measure'); await t.p.selectOption('#pp-measure', 'bytes'); await says(t, /Please try again later/); assert.equal(await at(t), 'Try again', 'after a failure');
        await t.p.evaluate(() => { document.querySelector('.pp-retry').dataset.old = '1'; }); await retry(t); await until(() => t.p.evaluate(() => !!document.querySelector('.pp-retry:not([data-old])')), 'another failure'); assert.equal(await at(t), 'Try again', 'after another');
        await mode(t, ''); await retry(t); await says(t, /Each counts once/); assert.equal(await at(t), live ? 'Refresh' : 'pp-measure', 'after success');
      }
      const none = await open({}, {}, setup); await refuse(none); await none.p.evaluate(() => { mode = ''; const real = fake.api.rankings, zero = FlowFixtures.service([]); fake.api.rankings = zero.api.rankings; }); await retry(none); await says(none, /No records observed/); assert.equal(await at(none), 'No records observed');
      const over = await open({}, {}, setup); await refuse(over); await over.p.evaluate(() => { fake.api.status = async () => ({ ok: false, kind: 'signed_out' }); }); await retry(over); await says(over, /Signed out/); await rest(); assert.ok(await over.p.evaluate(() => document.activeElement === document.body), 'the session ended');
      // Moved on while the answer was on its way: to a control, by a click on plain text, to another page, or out of the session.
      for (const how of ['retry', 'measure']) for (const [move, left] of [['focus', 'elsewhere'], ['back', 'BODY'], ['click', 'BODY'], ['leave', 'BODY'], ['clear', 'BODY'], ['range', 'BODY']]) {
        const t = await open({}, {}, setup), p = t.p; await p.evaluate(() => { const b = document.createElement('button'); b.id = 'elsewhere'; b.textContent = 'x'; document.body.prepend(b); });
        if (how === 'retry') { await refuse(t); await mode(t, 'hold'); await retry(t); } else { await mode(t, 'hold'); await p.focus('#pp-measure'); await p.selectOption('#pp-measure', 'bytes'); } await held(t);
        if (move === 'focus') await p.focus('#elsewhere'); if (move === 'back') await p.evaluate(() => { const b = document.getElementById('elsewhere'); b.focus(); b.blur(); }); if (move === 'click') await p.mouse.click(1275, 5); if (move === 'leave') await p.evaluate(() => page.leave()); if (move === 'clear') await p.evaluate(() => handoff.clear()); if (move === 'range') await p.evaluate(() => { page.draw({ minutes: 30, end: end - 1 }, end - 1); });
        await p.evaluate(() => release()); if (['focus', 'back', 'click', 'range'].includes(move)) await says(t, /Each counts once|No records/); await rest(); assert.equal((await at(t)).startsWith(left) || left === 'BODY' && await p.evaluate(() => document.activeElement === document.body), true, how + ', then ' + move + ': ' + await at(t));
      }
    },
    'keyboard, and layout from 320 px in every theme': async open => {
      const seen = new Set();
      for (const [width, theme, name] of [[1280, 'light', 'desktop-light'], [1280, 'dark', 'desktop-dark'], [390, 'light', 'phone-light'], [320, 'dark'], [320, 'oxblood']]) {
        const t = await open({}, { viewport: { width, height: 900 }, deviceScaleFactor: shots ? 2 : 1 }); seen.add(await t.p.evaluate(theme => { document.documentElement.dataset.theme = theme; return getComputedStyle(document.body).backgroundColor; }, theme)); await t.line([6, 443]).focus(); await t.p.keyboard.press('Enter'); await until(async () => await t.p.locator('.pp-ends ol').count() === 2, 'keyboard');
        assert.equal(await t.p.evaluate(() => document.activeElement.id), 'pp-detail'); assert.equal(await t.line([6, 443]).getAttribute('aria-pressed'), 'true'); assert.ok(await t.p.evaluate(() => document.documentElement.scrollWidth <= innerWidth), width + ' overflows');
        if (shots && name) await t.p.screenshot({ path: path.join(__dirname, '../screenshots/' + name + '.png'), fullPage: true });
      }
      assert.equal(seen.size, 3, 'three themes');
      const f = await open({}, { forcedColors: 'active' }); await f.pick([6, 443]);
    }
  };
  let n = 0;
  await Promise.all(Object.entries(tests).filter(([k]) => !process.env.ONLY || k.includes(process.env.ONLY)).map(async ([name, run]) => {
    const all = [], open = async (...a) => { const t = await visit(...a); all.push(t); return t; };
    try { await run(open); for (const t of all) assert.deepEqual(t.problems, []); n++; } catch (e) { failures.push(name + ': ' + e.stack.split('\n').slice(0, 14).join('\n')); }
    for (const t of all) await t.p.context().close();
  }));
  const shell = await require('./shell.js')({ browser, only: process.env.ONLY, shots }); n += shell.ran - shell.failed; if (shell.failed) failures.push(shell.failed + ' in the live shell, above');
  await browser.close(); console.log(n + ' browser checks passed, ' + failures.length + ' failed'); failures.forEach(f => console.log(f)); process.exitCode = failures.length ? 1 : 0;
})();
