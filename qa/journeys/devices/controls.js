'use strict';
// Shows that the journey fails when it should, and cleans up when something breaks. Uses stand-ins: no Docker, no services. usage: node qa/journeys/devices/controls.js
const { chromium } = require('playwright'), assert = require('node:assert/strict'), fs = require('node:fs'), http = require('node:http'), os = require('node:os'), path = require('node:path');
const { results, outcome, check: real, expected, journey, guard, backTo } = require('./run.js'), { start, teardown } = require('./stack.js');
let bad = 0; const check = async (name, run) => { try { await run(); console.log('ok   ' + name); } catch (e) { bad++; console.log('FAIL ' + name + '\n     ' + e.message); } };

(async () => {
  const fake = (o = {}) => { const did = []; return { did, start: async () => ({ origin: 'https://127.0.0.1:1', to: 0, from: 0, events: [], stop: async () => { did.push('services'); if (o.stop) throw new Error('stop'); } }), browser: { newContext: async () => { throw new Error('journey'); }, close: async () => { did.push('browser'); if (o.close) throw new Error('close'); } } }; };
  await check('the browser does not start: the services are stopped', async () => { const f = fake(); await assert.rejects(journey({ start: f.start, launch: async () => { throw new Error('launch'); } }), /^Error: launch$/); assert.deepEqual(f.did, ['services']); });
  await check('the browser does not close: the services are stopped, and both errors are reported', async () => { const f = fake({ close: true }); await assert.rejects(journey({ start: f.start, launch: async () => f.browser }), /journey; teardown failed: browser: close/); assert.deepEqual(f.did, ['browser', 'services']); });
  await check('the services do not stop: reported', async () => { const f = fake({ stop: true }); await assert.rejects(journey({ start: f.start, launch: async () => f.browser }), /journey; teardown failed: services: stop/); });
  await check('a failed teardown after a good run is an error', () => assert.rejects(teardown([['a', () => { throw new Error('x'); }], ['b', () => {}]]), /^Error: teardown failed: a: x$/));

  // The journey's own counting and exit code, for each way a run can end.
  const good = () => real('good', () => {}), broken = () => real('broken', () => { throw new Error('x'); }), known = () => expected('known', '#0', { right: () => false, known: () => true }), fixed = () => expected('fixed', '#0', { right: () => true, known: () => false }), changed = () => expected('other', '#0', { right: () => false, known: () => false });
  for (const [name, run, want, counts] of [['all clean', [good, fixed], 0, [2, 0, 0]], ['only known gaps', [known], 2, [0, 0, 1]], ['passed checks and known gaps', [good, known], 2, [1, 0, 1]], ['a failure', [good, broken], 1, [1, 1, 0]], ['a failure and a known gap', [broken, known], 1, [0, 1, 1]], ['a gap that became something else', [changed], 1, [0, 1, 0]]])
    await check(`exit code ${want}: ${name}`, async () => {
      const say = console.log; Object.assign(results, { ok: 0, fail: 0, gap: 0 }); console.log = () => {}; try { for (const x of run) await x(); } finally { console.log = say; }
      assert.deepEqual([results.ok, results.fail, results.gap], counts); assert.equal(outcome(results), want);
    });

  // A stand-in for the docker command, and a temporary directory of its own.
  const box = fs.mkdtempSync(path.join(os.tmpdir(), '5tuple-controls-')), log = path.join(box, 'log'), tmp = path.join(box, 'tmp'), ID = 'ab'.repeat(32), { PATH, TMPDIR } = process.env;
  const docker = async script => { fs.rmSync(log, { force: true }); fs.writeFileSync(path.join(box, 'docker'), `#!/bin/sh\nprintf '%s\\n' "$1 $2 $3 $4" >> '${log}'\n${script}\n`, { mode: 0o755 }); let error; await start().catch(e => { error = e; }); return { error, log: fs.readFileSync(log, 'utf8').trim().split('\n').slice(1) }; };
  fs.mkdirSync(tmp); process.env.PATH = box + ':' + PATH; process.env.TMPDIR = tmp;
  try {
    await check('the container does not start: exactly this container and the folder are removed', async () => { const r = await docker(`case $1 in create) echo ${ID};; start) exit 1;; esac`); assert.match(r.error.message, /docker start/); assert.deepEqual(r.log.map(x => x.trim()), [`start ${ID}`, `rm -f -v ${ID}`]); assert.deepEqual(fs.readdirSync(tmp), []); });
    await check('the container can’t be removed: reported, and the folder is still removed', async () => { const r = await docker(`case $1 in create) echo ${ID};; *) exit 1;; esac`); assert.match(r.error.message, /docker start.*teardown failed: container: /); assert.deepEqual(fs.readdirSync(tmp), []); });
    await check('no container was made: nothing is removed by guess', async () => { const r = await docker('exit 1'); assert.deepEqual(r.log, []); assert.doesNotMatch(r.error.message, /teardown/); assert.deepEqual(fs.readdirSync(tmp), []); });
  } finally { process.env.PATH = PATH; if (TMPDIR === undefined) delete process.env.TMPDIR; else process.env.TMPDIR = TMPDIR; fs.rmSync(box, { recursive: true, force: true }); }

  const hits = [], listen = name => new Promise(done => { const s = http.createServer((q, a) => { hits.push(name + q.url); a.setHeader('Access-Control-Allow-Origin', '*'); a.end('{}'); }).listen(0, '127.0.0.1', () => done(s)); });
  const [own, other] = [await listen('own'), await listen('other')], at = s => 'http://127.0.0.1:' + s.address().port, browser = await chromium.launch();
  try {
    const c = await browser.newContext(), problems = [], p = await c.newPage(); await guard(c, at(own), r => r.fulfill({ contentType: 'text/html', body: '<!doctype html><title>x</title>' }), problems); await p.goto(at(own) + '/page');
    await check('a request to another origin is refused before it is sent, also for an API path', async () => {
      const ask = u => p.evaluate(u => fetch(u, { method: 'POST', body: '{}' }).then(r => r.status, () => 'refused'), u);
      assert.equal(await ask(at(own) + '/api/v1/status'), 200); for (const x of ['/api/v1/rankings/query', '/x']) assert.equal(await ask(at(other) + x), 'refused'); assert.deepEqual(hits, ['own/api/v1/status']); assert.equal(problems.length, 2);
    });
    await check('Back that does nothing, or ends elsewhere, fails', async () => {
      await p.evaluate(() => { history.replaceState({ flowFilter: 'a' }, ''); history.pushState({ flowFilter: 'b' }, ''); });
      const still = { evaluate: f => p.evaluate(f), url: () => p.url(), goBack: async () => {} }; await assert.rejects(backTo(still, 'a'), /never happened: Back leaves the entry/);
      await assert.rejects(backTo(p, 'z'), /did not reach/); await p.evaluate(() => { history.pushState({ flowFilter: 'b' }, ''); }); await backTo(p, 'a');
    });
  } finally { await browser.close(); own.close(); other.close(); }
  console.log(bad ? bad + ' failed' : 'all controls work'); process.exitCode = bad ? 1 : 0;
})().catch(e => { console.error('stopped: ' + e.message); process.exitCode = 1; });
