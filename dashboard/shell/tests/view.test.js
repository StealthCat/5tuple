'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { defaults, parse, link, instant, wallTime, validRange, minute } = require('../view.js');
const end = Date.parse('2026-12-01T14:00Z') / minute;

test('only the allowlisted route, zone, duration and end survive sharing', () => {
  const view = { page: 'investigate', zone: 'America/New_York', minutes: 5, end };
  const hash = link({ ...view, token: 'TEST-ONLY', search: 'redact-me' });
  assert.deepEqual(parse(hash), view);
  assert.equal(link(parse(hash + '&token=TEST-ONLY&search=redact-me')), hash);
  assert.doesNotMatch(hash, /TEST-ONLY|redact-me/);
  for (const bad of ['__proto__', 'constructor', '<script>', '%', 'search', '']) {
    assert.deepEqual(parse('#page=' + bad + '&minutes=60&zone=' + bad), defaults);
  }
});

test('invalid or repeated range values do not propagate', () => {
  for (const p of ['-1', '0', '3.5', '010', '43201', '1e4', '20&minutes=20', '2&end=abc',
    '5&end=99999999', '15&end=15778080', '60&end=30000000&end=30000001']) {
    assert.deepEqual(parse('#minutes=' + p), defaults);
  }
  assert.equal(validRange(end - 43200, end), true);
  for (const start of [end, end + 1, end - 43201, NaN, end - .5]) assert.equal(validRange(start, end), false);
});

test('zone changes preserve the UTC minute including fractional-hour offsets', () => {
  for (const zone of ['UTC', 'Local', 'America/New_York', 'Australia/Adelaide', 'Asia/Kathmandu']) {
    assert.equal(instant(wallTime(end, zone), zone), end);
  }
  assert.equal(wallTime(end, 'America/New_York'), '2026-12-01T09:00');
  assert.equal(wallTime(end, 'Asia/Kathmandu'), '2026-12-01T19:45');
});

test('impossible dates, skipped minutes and repeated wall times are rejected', () => {
  const zone = 'America/New_York';
  for (const text of ['', '2026-02-30T12:00', '2026-03-08T02:15', '2026-11-01T01:30']) {
    assert.equal(instant(text, zone), null);
  }
  assert.equal(instant('2026-03-08T03:30', zone) - instant('2026-03-08T01:30', zone), 60);
});
