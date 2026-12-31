'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const { windows, trace } = require('./chart.js');
const identity = x => x;

test('summary timestamps, zero and a fractional shutdown bucket', () => {
  const rows = windows([
    {schema:1, end_utc:'2026-11-01T00:01:00.000750000Z', seconds:60, records:0},
    {schema:1, end_utc:'2026-11-01T00:01:00.251125000Z', seconds:0.250375, records:5}
  ]);
  assert.equal(rows.length, 2);
  assert.equal(rows[0].rate, 0);
  assert.equal(rows[1].rate, 5/0.250375);
});

test('never connect observed, fill or comparison paths across missing time', () => {
  const rows = windows([
    {end:1000, seconds:1, records:0, prior:4},
    {end:3500, seconds:0.5, records:7, prior:0, sampled:true, partial:true}
  ]);
  assert.deepEqual(rows[1], {start:1000, end:3000, gap:true, seconds:2});
  assert.equal(rows[2].rate, 14);
  assert.ok(rows[2].sampled && rows[2].partial);
  for (const field of ['rate','prior']) {
    const line = trace(rows,field,identity,identity);
    assert.ok(line.includes('H1000M3000,'));
    const fill = trace(rows,field,identity,identity,100);
    assert.ok(fill.includes('H1000V100ZM3000,'));
  }
});

test('comparison can be independently absent', () => {
  const rows = windows([1,2,3].map(end=>({end:end*1000, seconds:1, records:1,
    prior:end===2 ? null : 1})));
  assert.equal(trace(rows,'rate',identity,identity).match(/M/g).length,1);
  assert.equal(trace(rows,'prior',identity,identity).match(/M/g).length,2);
});

test('reject ambiguous windows and unsafe counts', () => {
  const row = {end:1000, seconds:1, records:3};
  for (const change of [{schema:2},{end:NaN},{seconds:0},{records:-1},{records:2**53},
    {records:1.5},{prior:-1},{seconds:'1'}]) {
    assert.throws(()=>windows([{...row,...change}]),RangeError);
  }
  assert.throws(()=>windows([row,row]),RangeError);
});
