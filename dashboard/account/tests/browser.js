'use strict';
const assert = require('node:assert/strict');
const path = require('node:path');
const {pathToFileURL} = require('node:url');
const {chromium} = require('playwright');
const root = path.join(__dirname,'..');
const url = pathToFileURL(path.join(root,'index.html')).href;
const safe = '#page=collector&minutes=15&zone=UTC&end=29935545';
const password = 'synthetic-demo-only';

(async () => {
  const browser = await chromium.launch();
  try {
    for (const width of [1440,360,320,768]) {
      const context = await browser.newContext({offline:true, viewport:{width,height:900},
        reducedMotion:'reduce', colorScheme:'light', timezoneId:'UTC'});
      const page = await context.newPage();
      const errors = [];
      page.setDefaultTimeout(3500);
      page.on('pageerror', e => errors.push(e.message));
      page.on('request', req => { if (!req.url().startsWith('file:')) errors.push('external request'); });
      await page.clock.install({time:new Date('2026-12-01T14:00:00Z')});
      const key = k => page.keyboard.press(k);
      const focus = selector => page.locator(selector).focus();
      const active = async selector => assert.ok(await page.locator(selector+':focus').count(),selector);
      const enter = async selector => { await focus(selector); await key('Enter'); };
      async function shot(name) {
        assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),name);
        if (process.argv.includes('--update') && [1440,360].includes(width)) {
          await page.screenshot({path:path.join(root,'screenshots',name+'-'+width+'.png'),fullPage:true});
        }
      }
      async function login(name, pass=password) {
        await focus('#username');
        await page.keyboard.type(name);
        await key('Tab');
        await active('#password');
        await page.keyboard.type(pass);
        await key('Enter');
        assert.equal(await page.inputValue('#password'),'');
      }
      async function clean() {
        assert.ok(!page.url().includes('secret') && !page.url().includes('alex') && !page.url().includes(password));
        assert.deepEqual(await page.evaluate(()=>[Object.keys(localStorage),Object.keys(sessionStorage),history.state]),[[],[],null]);
      }

      await page.goto(url+safe+'&token=secret&next=accounts');
      assert.equal(page.url(),url+safe);
      assert.equal(await page.getAttribute('#username','autocomplete'),'username');
      assert.equal(await page.getAttribute('#password','autocomplete'),'current-password');
      assert.equal(await page.title(), 'Sign in · 5Tuple');
      assert.equal(await page.innerText('#sign-title'), 'Sign in to 5Tuple');
      assert.equal(await page.evaluate(() => getComputedStyle(document.body).backgroundColor), 'rgb(8, 19, 39)');
      await page.emulateMedia({colorScheme:'dark'});
      await shot('login-dark');
      await page.emulateMedia({colorScheme:'light'});
      await enter('#recovery summary');
      assert.ok(await page.locator('#recovery p').isVisible());
      await key('Enter');
      await login('alex','wrong');
      assert.match(await page.innerText('#error'),/failed/);
      await active('#password');
      await shot('error');
      await page.fill('#username','');
      await login('alex');
      await active('#title');
      assert.equal(await page.innerText('#title'),'Collector health');
      await clean();
      await enter('[data-page="accounts"]');
      await active('#title');
      await shot('accounts');
      // Simulate a permission denial between rendering navigation and listing.
      await page.evaluate(() => {
        const list = service.list;
        service.list = () => {
          service.list = list;
          throw {status:403,error:'forbidden'};
        };
      });
      await enter('[data-page="accounts"]');
      assert.match(await page.innerText('#notice'),/Access denied/);
      assert.equal(await page.locator('#people').count(),0);
      await enter('[data-page="accounts"]');
      await enter('[aria-label="Edit sam"]');
      await page.selectOption('#role','admin');
      await enter('#submit');
      await active('#cancel');
      await shot('confirm');
      await key('Escape');
      await active('[aria-label="Edit sam"]');
      assert.equal(await page.locator('.person').nth(1).locator('.fw-muted').innerText(),'Viewer');
      await enter('[aria-label="Edit alex"]');
      await page.check('#disable');
      await enter('#submit');
      await enter('#submit');
      assert.match(await page.innerText('#problem'),/at least one administrator/);
      await key('Escape');
      await enter('[aria-label="Edit sam"]');
      await page.selectOption('#role','admin');
      await enter('#submit');
      await enter('#submit');
      assert.equal(await page.locator('.person').nth(1).locator('.fw-muted').innerText(),'Administrator');

      // A role change invalidates the current session, including pending edits.
      await enter('#add');
      await page.fill('#next','discard-this-synthetic-input');
      await page.evaluate(()=>service.externalChange('1',{role:'viewer',disabled:false}));
      await page.clock.fastForward(11000);
      await active('#username');
      assert.equal(await page.inputValue('#next'),'');
      assert.equal(await page.locator('.person').count(),0);
      await login('alex');
      await active('#title');
      assert.equal(await page.locator('[data-page="accounts"]').count(),0);
      assert.equal(page.url(),url+safe);
      assert.equal(await page.innerText('#title'),'Collector health');
      await page.evaluate(()=>go('accounts'));
      assert.match(await page.innerText('#notice'),/Access denied/);
      assert.equal(await page.locator('#people').count(),0);
      await shot('denied');

      const idle = () => page.evaluate(()=>service.session().idle_ends_utc);
      const initial = await idle();
      await page.clock.fastForward(61000);
      assert.equal(await idle(),initial);
      await key('Tab');
      const extended = await idle();
      assert.notEqual(extended,initial);
      await key('Tab');
      assert.equal(await idle(),extended);
      await page.clock.fastForward(29*60000);
      assert.match(await page.innerText('#notice'),/ending soon/);
      await page.clock.fastForward(61000);
      await active('#username');
      assert.match(await page.innerText('#error'),/session ended/);
      await shot('expired');
      await login('sam');
      await active('#title');
      assert.equal(page.url(),url+safe);
      await enter('[data-page="accounts"]');
      await enter('#add');
      await page.fill('#name','river');
      await page.fill('#next','temporary-fixture-only');
      await enter('#submit');
      await enter('#submit');
      await enter('[aria-label="Edit river"]');
      await enter('#remove');
      await enter('#submit');
      assert.equal(await page.locator('[aria-label="Edit river"]').count(),0);
      await enter('#change');
      await page.fill('#old',password);
      await page.fill('#next','replacement-demo-only');
      await enter('#submit');
      await enter('#submit');
      assert.match(await page.innerText('#notice'),/saved/);
      await enter('#logout');
      await active('#username');
      assert.equal(page.url(),url+'#page=overview&minutes=60&zone=UTC');
      await login('sam','replacement-demo-only');
      await active('#title');
      assert.equal(await page.innerText('#title'),'Network overview');
      await clean();
      await page.evaluate(()=>service.externalChange('1',{role:'admin',disabled:false}));
      await page.evaluate(()=>service.externalChange('2',{role:'admin',disabled:true}));
      await page.clock.fastForward(11000);
      await active('#username');
      assert.equal(await page.locator('#traffic').count(),0);
      await page.goto(url+'?token=secret#page=accounts&next=secret');
      await page.waitForURL(url+'#page=overview&minutes=60&zone=UTC');
      await clean();
      // Exercise the explicit Light choice after the fresh-profile storage checks.
      await page.evaluate(() => FlowUI.setTheme('light'));
      assert.equal(await page.evaluate(() => getComputedStyle(document.body).backgroundColor), 'rgb(243, 246, 246)');
      await shot('login');
      assert.deepEqual(errors,[]);
      await context.close();
      console.log(width+'px offline account journey passed');
    }
  } finally { await browser.close(); }
})().catch(error=>{ console.error(error); process.exitCode=1; });
