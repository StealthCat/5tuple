'use strict';
// Runs over file://, offline, on the evaluator's synthetic fixtures and a simulated service clock.
const assert = require('node:assert/strict'), path = require('node:path'), fs = require('node:fs');
const { pathToFileURL } = require('node:url'), { chromium } = require('playwright');
const root = path.join(__dirname, '..'), url = pathToFileURL(path.join(root, 'preview.html')).href, shots = path.join(root, 'screenshots');
const update = process.argv.includes('--update'), only = process.env.ONLY;
const list = require('./fixtures.js').list, by = s => list.incidents.find(x => x.rule_id.endsWith(s)).id;
const DECODE = by('a1'), STALL = by('b1'), SPIKE = by('c1'), OLD = by('b2'), NAME = { [DECODE]: 'a1', [STALL]: 'b1', [SPIKE]: 'c1', [OLD]: 'b2' }, MIN = 60000;

const tests = [];
const test = (name, run, options = {}) => tests.push({ name, run, options });
const row = id => '[data-key="' + id + '"]', text = (p, s) => p.locator(s).first().innerText();
const focused = p => p.evaluate(() => document.activeElement.dataset.key ?? document.activeElement.id);
const edit = (p, run, arg) => p.evaluate(run, arg);
const reload = p => p.evaluate(() => preview.inbox.refresh());
const notice = p => text(p, '#inbox > div:nth-child(2)');
const titles = async p => (await p.locator('.al-row').evaluateAll(n => n.map(x => x.dataset.key))).map(k => NAME[k]);
const fit = async p => assert.ok(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth && [...document.querySelectorAll('dialog[open]')].every(d => d.scrollWidth <= d.clientWidth + 1)), 'overflow at ' + p.viewportSize().width);

test('list, filters and the count announcement', async p => {
  assert.deepEqual(await titles(p), ['a1', 'b1']);
  await p.focus('#al-show'); await p.selectOption('#al-show', 'all');
  assert.deepEqual(await titles(p), ['a1', 'b1', 'c1', 'b2']);
  assert.equal(await text(p, '#inbox > [role=status]'), '4 alerts');
  assert.equal(await focused(p), 'show');
  await p.selectOption('#al-source', { label: 'Source 0002' });
  assert.deepEqual(await titles(p), ['b1', 'b2']);
  await p.selectOption('#al-severity', 'critical');
  assert.deepEqual(await titles(p), ['b1']);
  await p.selectOption('#al-show', 'active');
  assert.match(await text(p, '.fw-empty'), /No alerts match/);
  await p.click('[data-key=clear]');
  assert.deepEqual(await titles(p), ['a1', 'b1']);
  assert.equal(await focused(p), 'list');
});
test('every status has words and an icon', async p => {
  await p.selectOption('#al-show', 'all');
  for (const b of await p.locator('.fw-badge').all()) { assert.ok((await b.innerText()).trim()); assert.equal(await b.locator('svg[aria-hidden=true]').count(), 1); }
});
test('evidence, limit and timeline match the evaluator', async p => {
  await p.click(row(DECODE));
  const d = await text(p, '.al-detail');
  for (const want of [/Measured\s+25%/, /at least 20% of datagrams, lasting 10 min/, /Recovers at\s+5% or less/, /Invalid\s+10/, /Missing template\s+40/, /Limit reached[\s\S]*Alert opened/]) assert.match(d, want);
  await p.click(row(STALL));
  assert.match(await text(p, '.al-detail'), /Measured\s+8 min[\s\S]*No window arrived[\s\S]*Acknowledged/);
});
test('triage by keyboard alone', async p => {
  await p.focus(row(DECODE));
  await p.keyboard.press('ArrowDown'); assert.equal(await focused(p), STALL);
  await p.keyboard.press('ArrowDown'); assert.equal(await focused(p), STALL);
  await p.keyboard.press('ArrowUp'); await p.keyboard.press('Enter');
  assert.equal(await focused(p), 'heading');
  for (let i = 0; i < 8 && await focused(p) !== 'acknowledge'; i++) await p.keyboard.press('Tab');
  assert.equal(await focused(p), 'acknowledge');
  await p.keyboard.press('Enter');
  await p.waitForFunction(() => /Acknowledged\. The alert stays open/.test(document.querySelector('#inbox').innerText));
  assert.equal(await focused(p), 'heading');
  await p.keyboard.press('Escape');
  assert.equal(await focused(p), DECODE);
});
test('a concurrent change applies nothing and shows the newer state', async p => {
  await p.click(row(DECODE));
  await edit(p, () => { const x = preview.mock.data.incidents.find(x => x.phase === 'active'); x.phase = 'resolved'; x.revision++; x.resolved_utc = '2026-12-01T14:00:10Z'; x.timeline.push({ at_utc: x.resolved_utc, to: 'resolved', reason: 'recovered', evidence: x.timeline[1].evidence }); });
  await p.click('[data-key=acknowledge]');
  await p.waitForFunction(() => /changed before your action/.test(document.querySelector('#inbox').innerText));
  assert.match(await text(p, '.al-detail'), /Resolved[\s\S]*Recovered/);
  assert.equal(await p.locator('[data-key=acknowledge]').count(), 0);
  assert.equal(await edit(p, () => preview.mock.audit.filter(a => a.result === 'ok').length), 0);
});
test('a double press sends one action', async p => {
  await p.click(row(DECODE));
  await edit(p, () => { preview.mock.state.delay = new Promise(r => { window.release = r; }); const b = document.querySelector('[data-key=acknowledge]'); b.click(); b.click(); });
  await edit(p, () => { preview.mock.state.delay = null; release(); });
  await p.waitForFunction(() => /stays open until/.test(document.querySelector('#inbox').innerText));
  assert.equal(await edit(p, () => preview.mock.state.calls.filter(c => c === 'act').length), 1);
});
test('a snooze hides, then returns by itself at its exact time', async p => {
  await p.click(row(DECODE)); await p.selectOption('#al-snooze', '60'); await p.click('[data-key=snooze]');
  await p.waitForSelector('[data-key=unsnooze]');
  await p.keyboard.press('Escape'); await p.selectOption('#al-show', 'active');
  assert.deepEqual(await titles(p), []);
  const go = ms => edit(p, t => { const m = preview.mock; m.set(Date.parse('2026-12-01T14:00:20Z') + t); m.data.evaluated_through_utc = new Date(m.at()).toISOString(); return preview.inbox.refresh().then(() => preview.inbox.tick()); }, ms);
  await go(60 * MIN - 1); assert.deepEqual(await titles(p), []);
  await edit(p, () => { preview.mock.set(preview.mock.at() + 1); preview.inbox.tick(); }); // no new answer
  assert.deepEqual(await titles(p), ['a1']);
  assert.equal(await text(p, '#inbox > [role=status]'), 'Alerts updated.');
});
test('maintenance blocks acknowledgment and keeps the alert open', async p => {
  await p.click('[data-key=maintenance]'); await p.selectOption('#al-which', { label: 'Source 0001' }); await fit(p);
  await p.click('dialog .fw-button--primary');
  await p.waitForFunction(() => /Maintenance updated/.test(document.querySelector('#inbox').innerText));
  assert.equal(await focused(p), 'maintenance');
  assert.deepEqual(await titles(p), ['a1', 'b1']);
  await p.click(row(DECODE));
  assert.match(await text(p, '.al-detail'), /cannot be acknowledged until it ends/);
  assert.equal(await p.locator('[data-key=acknowledge]').count(), 0);
});
test('two administrators starting maintenance: the second is told', async p => {
  await p.click('[data-key=maintenance]');
  await edit(p, () => { preview.mock.data.rules.forEach(r => { r.maintenance_revision++; }); return preview.inbox.refresh(); }); // a background refresh must not renew the dialog
  await p.click('dialog .fw-button--primary');
  await p.waitForFunction(() => /Maintenance changed before your action arrived/.test(document.querySelector('#inbox').innerText));
  assert.equal(await p.locator('dialog[open]').count(), 0);
});
test('maintenance that starts elsewhere refuses an acknowledgment already on screen', async p => {
  await p.click(row(DECODE));
  await edit(p, () => { preview.mock.data.rules[0].quiet_until_utc = '2026-12-01T15:00:00Z'; });
  await p.click('[data-key=acknowledge]');
  await p.waitForFunction(() => /This source is in maintenance/.test(document.querySelector('#inbox').children[1].innerText));
});
test('preview past data, then change the limits', async p => {
  await p.click('[data-key$="a1"]');
  await p.waitForFunction(() => /Would have opened 1 alert/.test(document.querySelector('dialog').innerText));
  assert.match(await text(p, 'dialog'), /30 min of this period has no data and was not judged/);
  assert.ok(await p.isDisabled('dialog .fw-button--primary')); // unchanged limits
  await p.selectOption('#al-limit', '0.05'); await p.selectOption('#al-hold', '0');
  await p.waitForFunction(() => /Would have opened 2 alerts/.test(document.querySelector('dialog').innerText));
  assert.equal(await edit(p, () => preview.mock.data.rules[0].revision), list.rules[0].revision); // trying changes nothing
  await p.click('dialog .fw-button--primary');
  await p.waitForFunction(() => /Limits changed/.test(document.querySelector('#inbox').innerText));
  assert.match(await text(p, '.al-rules li'), /Waiting for the first data[\s\S]*at least 5%/);
  assert.deepEqual(await titles(p), ['b1']);
  await p.selectOption('#al-show', 'resolved'); await p.click(row(DECODE));
  assert.match(await text(p, '.al-detail'), /Closed because the limits changed, not because it recovered/);
});
test('a preview says why it cannot judge, and a late answer never replaces a newer one', async p => {
  await p.click('[data-key$="a2"]');
  await p.waitForFunction(() => /Cannot preview[\s\S]*Sampling is unknown[\s\S]*does not mean that the limit is safe/.test(document.querySelector('dialog').innerText));
  await p.keyboard.press('Escape'); await p.click('[data-key$="d2"]');
  await p.waitForFunction(() => /Not enough past data/.test(document.querySelector('dialog').innerText));
  await p.keyboard.press('Escape'); assert.match(await focused(p), /d2$/);
  await p.click('[data-key$="a1"]');
  await p.waitForFunction(() => /Would have/.test(document.querySelector('dialog').innerText));
  await edit(p, () => { const m = preview.mock, s = document.querySelector('#al-limit'), pick = v => { s.value = v; s.onchange(); }; m.state.delay = new Promise(r => { window.release = r; }); pick('0.05'); m.state.delay = null; pick('0.5'); });
  await p.waitForFunction(() => /Would not have opened/.test(document.querySelector('dialog').innerText));
  await edit(p, async () => { release(); await new Promise(r => setTimeout(r, 30)); });
  assert.match(await text(p, 'dialog'), /Would not have opened/);
});
test('the pivot keeps filters, zone and selection, and puts no identifier in the address', async p => {
  await p.goto(url + '#page=alerts&minutes=1440&zone=Europe%2FBerlin'); await p.reload(); await p.waitForSelector('.al-row');
  await p.selectOption('#al-show', 'resolved'); await p.selectOption('#al-source', { label: 'Source 0003' });
  await p.click('.al-row'); const before = p.url(); await p.click('[data-key=pivot]');
  assert.equal(new URL(p.url()).hash, '#page=overview&minutes=21&zone=Europe%2FBerlin&end=' + Date.parse('2026-12-01T12:56:00Z') / MIN);
  assert.equal(await edit(p, () => preview.handoff.source_id), '0'.repeat(31) + '3');
  await p.goBack(); await p.waitForSelector('.al-row');
  assert.equal(p.url(), before);
  assert.deepEqual([await p.inputValue('#al-show'), await titles(p), await p.locator('.al-detail').count()], ['resolved', ['c1'], 1]);
  const stored = await edit(p, () => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, history.state, document.title, document.cookie]));
  assert.doesNotMatch(stored + p.url(), /0{10}|resolved/);
});
test('a viewer sees evidence but no controls, and a forged action is refused', async p => {
  await p.click(row(DECODE));
  assert.match(await text(p, '.al-detail'), /Measured\s+25%[\s\S]*Only an administrator/);
  assert.deepEqual(await p.locator('#inbox button').evaluateAll(n => n.map(x => x.dataset.key).filter(k => !/^0{20}/.test(k))), ['refresh', 'back']);
  const answer = await edit(p, () => preview.mock.act({ id: preview.mock.data.incidents.find(x => x.phase === 'active').id, revision: 1, action: 'acknowledge' }));
  assert.equal(answer.kind, 'denied');
}, { query: '?role=viewer' });
test('losing the admin role mid-action removes the controls', async p => {
  await p.click(row(DECODE)); await edit(p, () => { preview.mock.state.role = 'viewer'; }); await p.click('[data-key=acknowledge]');
  await p.waitForFunction(() => /cannot do that[\s\S]*Only an administrator/.test(document.querySelector('#inbox').innerText));
});
test('sign-out clears everything, and a late answer restores nothing', async p => {
  await p.selectOption('#al-show', 'all'); await p.click(row(DECODE));
  await edit(p, async () => { const m = preview.mock; m.state.delay = new Promise(r => { window.release = r; }); const late = preview.inbox.refresh(); m.state.delay = null; m.state.role = null; await preview.inbox.refresh(); m.state.role = 'admin'; release(); await late; });
  const all = await text(p, '#inbox');
  assert.match(all, /Signed out/); assert.doesNotMatch(all, /Source|Decoding/);
  await reload(p); assert.equal(await p.inputValue('#al-show'), 'open');
});
test('sign-out during an action or a dialog also clears', async p => {
  await p.click('[data-key$="a1"]'); await p.waitForFunction(() => /Would have/.test(document.querySelector('dialog').innerText));
  await edit(p, () => { preview.mock.state.role = null; }); await p.selectOption('#al-limit', '0.05');
  await p.waitForFunction(() => /Signed out/.test(document.querySelector('#inbox').innerText));
  assert.equal(await p.locator('dialog[open]').count(), 0);
  assert.doesNotMatch(await edit(p, () => document.querySelector('#inbox').textContent), /Source 0/);
});
test('loading, failure, recovery and stale data', async p => {
  await edit(p, () => { const m = preview.mock; m.state.fail = 'unavailable'; return preview.inbox.refresh(); });
  assert.match(await text(p, '#inbox'), /Could not refresh[\s\S]*may be out of date/);
  assert.equal((await titles(p)).length, 2);
  await edit(p, () => { const m = preview.mock; m.state.fail = null; m.set(m.at() + 10 * 60000); return preview.inbox.refresh(); });
  assert.doesNotMatch(await text(p, '#inbox'), /Could not refresh/);
  assert.match(await text(p, '#inbox'), /Rules were last checked at .*Newer problems are not shown/);
});
test('first load: loading, then an error that claims nothing about the network, then retry', async p => {
  const make = fail => edit(p, f => { const host = document.createElement('div'); document.querySelector('#inbox').replaceWith(host); host.id = 'inbox';
    const m = window.m = AlertMock.create(ALERT_FIXTURES); m.state.fail = f; m.state.delay = new Promise(r => { window.release = r; });
    const i = AlertInbox.create(host, { api: m, clock: m.at, pivot() {} }); i.draw({ page: 'alerts', minutes: 1440, zone: 'UTC', end: null }, Math.floor(m.at() / 60000)); i.refresh(); }, fail);
  await make('timeout'); assert.match(await text(p, '#inbox'), /Loading alerts/);
  await edit(p, () => { m.state.delay = null; release(); });
  await p.waitForFunction(() => /Cannot load alerts[\s\S]*says nothing about your network/.test(document.querySelector('#inbox').innerText));
  await edit(p, () => { m.state.fail = null; }); await p.click('[data-key=retry]'); await p.waitForSelector('.al-row');
});
test('empty states never claim health without a working rule', async p => {
  const state = run => edit(p, `(() => { const d = preview.mock.data; d.incidents = []; (${run})(d); return preview.inbox.refresh(); })()`);
  await state('() => {}'); assert.match(await text(p, '.fw-empty'), /No open alerts[\s\S]*3 of 7 rules can judge/);
  await state('d => { d.evaluated_through_utc = "2026-12-01T13:00:00Z"; }'); assert.match(await text(p, '.fw-empty'), /as of the last check/);
  await state('d => { d.rules.forEach(r => { r.reason = "insufficient history"; }); }'); assert.match(await text(p, '.fw-empty'), /Nothing can be judged/);
  await state('d => { d.rules.forEach(r => { r.phase = "disabled"; }); }'); assert.match(await text(p, '.fw-empty'), /No rules are on/);
  await state('d => { d.rules = []; }'); assert.match(await text(p, '.fw-empty'), /No rules are on/);
});
test('a refresh keeps focus, and outside text is never markup', async p => {
  await p.focus(row(STALL)); await reload(p); assert.equal(await focused(p), STALL);
  await edit(p, () => { preview.mock.data.incidents.find(x => x.phase === 'active').source_id = '<img src=x onerror=alert(1)>'; return preview.inbox.refresh(); });
  assert.equal(await p.locator('#inbox img').count(), 0);
});
// Sends all keys at once, so that Tab normally comes before the page hears that the dialog closed. Says if it did, and where focus went after it.
// Judges two frames after both the close and the release of the last key: a busy browser can deliver that key well after the close.
const TAB = ['Tab', 9], BACK_TAB = ['Tab', 9, 8];
const dismiss = async (p, key) => {
  const sequence = [['Escape', 27], ...(key ? [key] : [])], [last, , shift = 0] = sequence.at(-1);
  await p.evaluate(([last, shift]) => {
    let closed = false, early = false, released = false; const moves = [], stop = new AbortController(), name = n => n.dataset.key ?? n.id, note = { signal: stop.signal, capture: true };
    addEventListener('focusin', e => moves.push(name(e.target)), note);
    addEventListener('keydown', e => { if (e.key === 'Tab') { moves.length = 0; early = !closed; } }, note);
    addEventListener('close', () => { closed = true; }, note);
    window.dismissed = new Promise((done, fail) => {
      const finish = (settle, result) => { clearTimeout(limit); stop.abort(); settle(result); };
      const limit = setTimeout(() => finish(fail, new Error(closed ? 'The last key never arrived: ' + (shift ? 'Shift+' : '') + last : 'The dialog never closed')), 3000);
      const judge = () => { if (closed && released) requestAnimationFrame(() => requestAnimationFrame(() => finish(done, { at: name(document.activeElement), shown: document.activeElement.checkVisibility(), moves, early }))); };
      document.querySelector('dialog[open]').addEventListener('close', judge, note);
      addEventListener('keyup', e => { if (e.key === last && e.shiftKey === !!shift) { released = true; judge(); } }, note);
    });
    window.dismissed.catch(() => {});
  }, [last, shift]);
  const keys = await p.context().newCDPSession(p);
  try {
    await Promise.all(sequence.flatMap(([key, code, modifiers = 0]) => ['rawKeyDown', 'keyUp'].map(type => keys.send('Input.dispatchKeyEvent', { type, key, code: key, windowsVirtualKeyCode: code, modifiers }))));
    return await p.evaluate(() => window.dismissed);
  } finally { await keys.detach(); }
};
const RULE = 'rule-' + list.rules[0].id, NEXT_RULE = 'rule-' + list.rules[1].id, LAST_RULE = 'rule-' + list.rules.at(-1).id;
for (const [width, media] of [[1280, { reducedMotion: 'reduce' }], [1280, { reducedMotion: 'no-preference' }], [360, { reducedMotion: 'reduce' }], [360, { reducedMotion: 'reduce', forcedColors: 'active' }]]) test('a dialog closed after a refresh replaced its opener moves focus once, ' + [width, ...Object.values(media)].join(' '), async p => {
  await p.setViewportSize({ width, height: 800 }); await p.emulateMedia(media);
  // A control after the page, for a Tab that goes on from the closed dialog.
  await p.evaluate(() => { const b = document.createElement('button'); b.id = 'after'; b.textContent = 'After'; document.querySelector('main').append(b); });
  for (const refresh of [false, true]) for (const [opener, next, previous] of [['maintenance', RULE, STALL], [RULE, NEXT_RULE, 'maintenance']]) for (const key of [null, TAB, BACK_TAB]) {
    const step = [opener, refresh ? 'replaced' : 'kept', key ? (key[2] ? 'Shift+Tab' : 'Tab') : 'Escape only'].join(', ');
    await p.focus(row(opener)); await p.keyboard.press('Enter'); await p.waitForSelector('#al-dialog[open]');
    const replaced = await p.evaluate(async ([key, refresh]) => { const old = document.querySelector(`[data-key="${key}"]`); if (refresh) await preview.inbox.refresh(); return !old.isConnected; }, [opener, refresh]);
    assert.equal(replaced, refresh, step);
    const end = await dismiss(p, key);
    assert.deepEqual(end.moves, [end.at], step + ' moves focus once'); assert.ok(end.shown, step);
    // With the opener gone, an early Tab goes on from where the dialog stands, at the end of the page.
    const want = !key ? opener : refresh && end.early ? (key === TAB ? 'after' : LAST_RULE) : key === TAB ? next : previous;
    assert.equal(end.at, want, step);
  }
});
test('a dialog whose opener is gone for good, or whose session ended, gives focus to the main part', async p => {
  const show = async key => { await p.focus(row(key)); await p.keyboard.press('Enter'); await p.waitForSelector('#al-dialog[open]'); };
  await show(RULE); await edit(p, () => { preview.mock.data.rules.shift(); return preview.inbox.refresh(); });
  assert.equal((await dismiss(p)).at, 'main');
  await show(NEXT_RULE); await edit(p, () => { preview.mock.state.role = null; return preview.inbox.refresh(); });
  await p.waitForFunction(() => document.activeElement.id === 'main');
  assert.equal(await p.locator('dialog[open], .al-row, [data-key^=rule-], [data-key=maintenance]').count(), 0);
  assert.equal(await p.evaluate(() => document.querySelector('#al-dialog').textContent), ''); assert.doesNotMatch(await text(p, '#inbox'), /Source \d/);
});
test('reflow, targets, names and text size from 320 px', async p => {
  for (const width of [320, 360, 768, 801, 1440]) {
    await p.setViewportSize({ width, height: 800 }); await fit(p);
    await p.click(row(DECODE)); await fit(p);
    assert.equal(await p.isVisible('.al-left'), width > 800);
    const bad = await p.evaluate(() => [...document.querySelectorAll('#inbox :is(button,select,a)')].filter(n => n.offsetParent).filter(n => { const r = n.getBoundingClientRect(); return r.height < 24 || r.width < 24 || !(n.textContent.trim() || n.ariaLabel) || n.matches('select') && !n.labels.length; }).map(n => n.outerHTML.slice(0, 80)));
    assert.deepEqual(bad, []);
    if (width <= 800) { await p.click('[data-key=back]'); assert.equal(await focused(p), DECODE); } else { await p.focus('[data-key=heading]'); await p.keyboard.press('Escape'); }
  }
  await p.setViewportSize({ width: 360, height: 800 }); await p.evaluate(() => { document.documentElement.style.fontSize = '200%'; }); await fit(p); await p.click(row(DECODE)); await fit(p);
});
test('labels stay whole and the list clears the filters', async p => {
  const gap = await p.evaluate(() => document.querySelector('.al-list').getBoundingClientRect().top - document.querySelector('.al-filters').getBoundingClientRect().bottom);
  assert.ok(gap >= 12, 'gap ' + gap);
  await p.setViewportSize({ width: 320, height: 800 }); await p.click(row(DECODE));
  assert.deepEqual(await p.evaluate(() => [...document.querySelectorAll('.al-detail dt')].filter(n => { const r = document.createRange(); r.selectNodeContents(n); return new Set([...r.getClientRects()].map(x => x.top)).size > 1; }).map(n => n.textContent)), []);
});
test('expired measurements say so', async p => {
  await edit(p, () => { const x = preview.mock.data.incidents.find(x => x.phase === 'active'); x.timeline = []; return preview.inbox.refresh(); });
  await p.click(row(DECODE));
  const d = await text(p, '.al-detail');
  assert.match(d, /measurements have expired/); assert.doesNotMatch(d, /Measured/);
});
// The page follows the saved theme, not the operating system, unless that theme is System.
const THEMES = [['light', 'light'], ['light', 'dark'], ['dark', 'light'], ['oxblood', 'light'], ['system', 'light'], ['system', 'dark']];
// No reload: a file:// page can read an older stored value right after one (#133).
const theme = async (p, name) => { assert.equal(await p.evaluate(v => { localStorage.setItem('flowwatch.theme', v); dispatchEvent(new StorageEvent('storage', { key: 'flowwatch.theme' })); return document.documentElement.dataset.theme; }, name), name); await p.evaluate(() => preview.inbox.refresh()); };
const contrast = (p, within) => p.evaluate(within => {
  const ctx = Object.assign(document.createElement('canvas'), { width: 1, height: 1 }).getContext('2d', { willReadFrequently: true });
  const rgba = c => { ctx.clearRect(0, 0, 1, 1); ctx.fillStyle = c; ctx.fillRect(0, 0, 1, 1); return [...ctx.getImageData(0, 0, 1, 1).data]; };
  const lum = c => { const [r, g, b] = c.map(v => (v /= 255) <= .04045 ? v / 12.92 : ((v + .055) / 1.055) ** 2.4); return .2126 * r + .7152 * g + .0722 * b; };
  const all = [...document.querySelectorAll(within + ' *')].filter(n => n.getClientRects().length && !n.matches('option,.fw-sr,:disabled') && (n.matches('select') || [...n.childNodes].some(c => c.nodeType === 3 && c.data.trim()))).map(n => {
    let b = n; while (b && rgba(getComputedStyle(b).backgroundColor)[3] < 255) b = b.parentElement;
    const a = lum(rgba(getComputedStyle(n).color).slice(0, 3)), z = lum(rgba(getComputedStyle(b ?? document.documentElement).backgroundColor).slice(0, 3));
    return [(Math.max(a, z) + .05) / (Math.min(a, z) + .05), n.textContent.slice(0, 30)];
  });
  return { seen: all.length, low: all.filter(([r]) => r < 4.5), back: getComputedStyle(document.body).backgroundColor };
}, within);
test('contrast of the page and every dialog in every theme', async p => {
  const backs = {};
  for (const [name, colorScheme] of THEMES) {
    const where = name + ' on a ' + colorScheme + ' system', clear = async (within, least) => { const c = await contrast(p, within); assert.ok(c.seen >= least, where + ' ' + within + ' looked at ' + c.seen); assert.deepEqual(c.low, [], where + ' ' + within); return c.back; };
    await edit(p, () => { preview.mock.data.evaluation = { state: 'running', reason: null }; });
    await p.emulateMedia({ colorScheme }); await theme(p, name);
    await p.selectOption('#al-show', 'all'); await p.click(row(DECODE));
    backs[name + ' ' + colorScheme] = await clear('#inbox', 60);
    await p.click('[data-key=maintenance]'); await clear('#al-dialog[open]', 6); await p.keyboard.press('Escape');
    await p.click('[data-key$="a1"]'); await p.waitForFunction(() => /Would have opened/.test(document.querySelector('dialog').innerText)); await clear('#al-dialog[open]', 9);
    await p.selectOption('#al-limit', '0.05'); await p.selectOption('#al-hold', '0'); await p.waitForFunction(() => /2 alerts/.test(document.querySelector('dialog').innerText));
    assert.ok(await p.isEnabled('dialog .fw-button--primary')); await clear('#al-dialog[open]', 11); await p.keyboard.press('Escape');
    await p.click('[data-key$="a2"]'); await p.waitForFunction(() => /Cannot preview/.test(document.querySelector('dialog').innerText)); await clear('#al-dialog[open]', 9); await p.keyboard.press('Escape');
    await edit(p, () => { preview.mock.data.evaluation = { state: 'suspended', reason: 'state_damaged' }; return preview.inbox.refresh(); }); await clear('#inbox', 60);
  }
  // Proof that the themes were really different ones.
  assert.equal(backs['light light'], backs['light dark']); assert.equal(backs['light light'], backs['system light']); assert.equal(backs['dark light'], backs['system dark']);
  assert.equal(new Set([backs['light light'], backs['dark light'], backs['oxblood light']]).size, 3);
});
test('suspended evaluation is said plainly and never looks like health', async p => {
  const halt = (reason, more = {}) => edit(p, ([reason, more]) => { Object.assign(preview.mock.data, { evaluation: { state: 'suspended', reason } }, more); return preview.inbox.refresh(); }, [reason, more]);
  await halt('history_unavailable');
  assert.match(await text(p, '#inbox'), /Rules are not being checked since [\s\S]*history cannot be read[\s\S]*Cannot judge/);
  assert.equal((await titles(p)).length, 2); // open alerts stay
  await p.click(row(DECODE)); assert.equal(await p.locator('[data-key=acknowledge]').count(), 1); // this one ends by itself
  await halt('state_replaced');
  assert.match(await text(p, '.al-detail'), /cannot be changed until rules are checked again/); assert.equal(await p.locator('[data-key=acknowledge], [data-key=snooze], [data-key=maintenance], [data-key^=rule-]').count(), 0);
  await halt('state_missing', { incidents: [], evaluated_through_utc: null });
  const all = await text(p, '#inbox');
  assert.match(all, /Rules are not being checked, so new problems are not shown\. There is no saved alert state[\s\S]*not a sign of health/); assert.doesNotMatch(all, /Watching|No open alerts|Within limits/);
  await halt('<img src=x>'); assert.match(await text(p, '#inbox'), /no known reason/); assert.equal(await p.locator('#inbox img').count(), 0);
});
test('limits that need confirmation can be confirmed as they are', async p => {
  await edit(p, () => { const r = preview.mock.data.rules[0]; r.reason = 'limits need confirmation'; return preview.inbox.refresh(); });
  assert.match(await text(p, '.al-rules li'), /configured limits changed[\s\S]*Cannot judge/);
  await p.click('[data-key$="a1"]'); await p.waitForFunction(() => /Would have/.test(document.querySelector('dialog').innerText));
  await p.click('dialog .fw-button--primary');
  await p.waitForFunction(() => /Limits changed/.test(document.querySelector('#inbox').innerText));
});
test('a configured limit outside the usual choices is offered', async p => {
  await edit(p, () => { Object.assign(preview.mock.data.rules[0].limits, { threshold: .15, hold_seconds: 120 }); return preview.inbox.refresh(); });
  await p.click('[data-key$="a1"]');
  assert.deepEqual([await p.inputValue('#al-limit'), await p.inputValue('#al-hold')], ['0.15', '120']);
});

(async () => {
  const browser = await chromium.launch({ executablePath: process.env.FW_BROWSER });
  let failed = 0, ran = 0;
  const open = async (options = {}, size = { width: 1280, height: 900 }) => {
    const context = await browser.newContext({ offline: true, viewport: size, timezoneId: 'America/New_York', reducedMotion: 'reduce', colorScheme: 'light', ...options.context });
    const page = await context.newPage(), errors = [];
    page.setDefaultTimeout(4000);
    page.on('request', r => { if (!r.url().startsWith('file:')) errors.push('network request'); });
    page.on('pageerror', e => errors.push(e.message));
    page.on('console', m => { if (m.type() === 'error') errors.push(m.text()); });
    await page.goto(url + (options.query ?? '')); await page.waitForSelector('.al-row');
    return { page, errors, context };
  };
  try {
    for (const t of tests) {
      if (only && !t.name.includes(only)) continue;
      ran++;
      const { page, errors, context } = await open(t.options);
      try { await t.run(page); assert.deepEqual(errors, []); console.log('ok - ' + t.name); } catch (e) { failed++; console.log('not ok - ' + t.name + '\n' + e.message.split('\n').slice(0, 14).join('\n')); }
      await context.close();
    }
    const inShell = await require('./shell.js')({ browser, contrast, only, update, shots }); ran += inShell.ran; failed += inShell.failed;
    if (update) {
      fs.mkdirSync(shots, { recursive: true });
      const shoot = async (name, width, { theme: look = 'light', ...context }, act) => { const s = await open({ context: { deviceScaleFactor: 2, ...context } }, { width, height: 900 }); await theme(s.page, look); await act?.(s.page); await s.page.mouse.move(1, 1); await s.page.screenshot({ path: path.join(shots, name + '.png'), fullPage: !name.startsWith('preview') }); await s.context.close(); };
      const pick = p => p.click(row(DECODE));
      await shoot('desktop-light', 1440, {}, pick); await shoot('desktop-dark', 1440, { theme: 'dark' }, pick);
      await shoot('phone-list', 360, {}); await shoot('phone-evidence', 360, {}, pick); await shoot('forced-colors', 1440, { forcedColors: 'active' }, pick);
      await shoot('preview-limits', 768, {}, async p => { await p.click('[data-key$="a1"]'); await p.selectOption('#al-limit', '0.05'); await p.selectOption('#al-hold', '0'); await p.waitForFunction(() => /2 alerts/.test(document.querySelector('dialog').innerText)); });
    }
  } finally { await browser.close(); }
  console.log(ran - failed + ' of ' + ran + ' browser checks passed');
  process.exitCode = failed ? 1 : 0;
})();
