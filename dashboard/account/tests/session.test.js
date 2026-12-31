'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const session = require('../session.js');
const password = 'synthetic-demo-only';
const minute = 60000;

test('viewer reads summaries and cannot list or change accounts', () => {
  const api = session();
  const user = api.login({name:' SAM ', password});
  assert.deepEqual(user.permissions,['read_summary']);
  assert.deepEqual(Object.keys(user).sort(),['ends_utc','idle_ends_utc','name','permissions','role']);
  for (const op of [api.list, () => api.create({}), () => api.update('1',{}), () => api.remove('1')]) {
    assert.throws(op,{status:403,error:'forbidden'});
  }
  assert.equal(api.session().name,'sam');
  api.logout();
  api.logout();
  assert.throws(api.session,{status:401});
});

test('reads never extend inactivity and activity cannot extend the absolute deadline', () => {
  let clock = 0;
  const api = session(() => clock);
  const initial = api.login({name:'alex',password});
  clock += 29*minute;
  assert.equal(api.session().idle_ends_utc,initial.idle_ends_utc);
  clock += minute;
  assert.throws(api.activity,{status:401});
  const next = api.login({name:'alex',password});
  for (let i=0; i<35; i++) {
    clock += 20*minute;
    assert.equal(api.activity().ends_utc,next.ends_utc);
  }
  clock += 20*minute;
  assert.throws(api.session,{status:401});
});

test('the last enabled admin must remain, and a role change ends the session', () => {
  const api = session();
  api.login({name:'alex',password});
  assert.throws(()=>api.remove('1'),{status:409,error:'last_admin'});
  assert.throws(()=>api.update('1',{role:'admin',disabled:true}),{error:'last_admin'});
  api.update('2',{role:'admin',disabled:false});
  api.update('1',{role:'viewer',disabled:false});
  assert.throws(api.list,{status:401});
  assert.equal(api.login({name:'alex',password}).role,'viewer');
});

test('disabled accounts, unknown names and incorrect passwords get the same failure', () => {
  let clock = 0;
  const api = session(() => clock);
  for (const name of ['jules','missing']) {
    assert.throws(()=>api.login({name,password}),{status:401,error:'sign_in_failed'});
  }
  for (let i=0; i<5; i++) {
    assert.throws(()=>api.login({name:'sam',password:'invalid'}),{status:401,error:'sign_in_failed'});
  }
  assert.throws(()=>api.login({name:'sam',password}),{status:429,retryAfter:60});
  clock += minute;
  assert.equal(api.login({name:'sam',password}).role,'viewer');
});

test('account validation and password rotation do not expose secrets in responses', () => {
  const api = session();
  api.login({name:'alex',password});
  assert.throws(()=>api.create({name:'bad name',role:'viewer',password}),{error:'invalid_name'});
  assert.throws(()=>api.create({name:'SAM',role:'viewer',password}),{error:'name_taken'});
  assert.throws(()=>api.password({current:'wrong',new:password}),{error:'wrong_password'});
  assert.throws(()=>api.password({current:password,new:'short'}),{error:'password_length'});
  const replacement = 'different-fixture-only';
  api.password({current:password,new:replacement});
  assert.ok(!JSON.stringify(api.list()).includes(replacement));
  api.logout();
  assert.throws(()=>api.login({name:'alex',password}),{status:401});
  assert.equal(api.login({name:'alex',password:replacement}).role,'admin');
});
