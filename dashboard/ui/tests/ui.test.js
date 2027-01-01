'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { format } = require('../ui.js');
const { windowTrace } = require('../graphics.js');
const read = (f) => fs.readFileSync(path.join(__dirname, '..', f), 'utf8');

test('offline viewer embeds the same tokens, motion and graphics without a build', () => {
  const viewer = read('../index.html').replaceAll('\r', '');
  const components = read('components.css');
  const theme = read('ui.js').match(/function installTheme\(\) \{[\s\S]*?\n  \}/)[0];
  for (const part of [read('tokens.css'), theme, read('graphics.js'), components.slice(components.indexOf('.fw-spark {'), components.indexOf('.fw-legend {'))]) {
    assert.ok(part.length > 0 && viewer.includes(part.trim().replaceAll('\r', '')));
  }
});

test('sparkline uses elapsed time, exact rates and a new subpath after a gap', () => {
  const rows = [{ start: 0, end: 5, count: 0 }, { start: 5, end: 15, count: 20 }, { start: 18, end: 20, count: 2 }];
  const rate = row => row.count / (row.end - row.start);
  assert.deepEqual(windowTrace(rows, 0, 20, rate), {
    peak: 2, path: 'M0.00 28.00H25.00L25.00 2.00H75.00M90.00 15.00H100.00'
  });
  assert.equal(windowTrace(rows, 0, 20, () => 0).peak, 0);
  assert.equal(windowTrace([], 0, 20, rate), null);
  assert.equal(windowTrace(rows, 0, 20, () => NaN), null);
  assert.equal(windowTrace(rows, 0, 0, rate), null);
});

function tokens(css) {
  const out = {};
  for (const [, name, a, , b] of css.matchAll(/--fw-([\w-]+):\s*(?:light-dark\()?(#[0-9a-f]{6})(,\s*(#[0-9a-f]{6})\))?/g)) out[name] = [a, b || a];
  return out;
}
function luminance(hex) {
  const [r, g, b] = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255).map((v) => (v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4));
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}
const ratio = (a, b) => { const [x, y] = [luminance(a), luminance(b)].sort((p, q) => q - p); return (x + 0.05) / (y + 0.05); };

const [normal, more] = read('tokens.css').split('@media (prefers-contrast: more)');
function palettes(css) {
  const [shared, oxblood] = css.split(':root[data-theme="oxblood"]');
  const colors = tokens(shared);
  for (const [name, [value]] of Object.entries(tokens(oxblood))) colors[name].push(value);
  return colors;
}
const base = palettes(normal);
const TEXT = [['text', 'page'], ['text', 'panel'], ['text', 'soft'], ['text-2', 'page'], ['text-2', 'panel'], ['text-2', 'soft'], ['text-2', 'neutral-fill'],
  ['action', 'panel'], ['action', 'page'], ['action', 'soft'], ['on-action', 'action'], ['header-text', 'header'], ['header-active', 'header'], ['bad', 'panel'],
  ['good', 'good-fill'], ['warn', 'warn-fill'], ['bad', 'bad-fill'], ['neutral', 'neutral-fill']];
const SHAPES = [['control', 'panel'], ['control', 'page'], ['focus', 'panel'], ['focus', 'page'], ['header-focus', 'header'], ['observed', 'panel'], ['prior', 'panel'], ['warn', 'panel']];

for (const [name, set, text, shape] of [['normal', base, 4.5, 3], ['high contrast', { ...base, ...palettes(more) }, 4.5, 4.5]]) {
  test(`${name} token pairs meet contrast minimums in all three palettes`, () => {
    const low = [];
    for (const [pairs, min] of [[TEXT, text], [SHAPES, shape]]) {
      for (const [fg, bg] of pairs) {
        for (const i of [0, 1, 2]) {
          const r = ratio(set[fg][i], set[bg][i]);
          if (r < min) low.push(`${fg} on ${bg} (${['light', 'navy', 'oxblood'][i]}): ${r.toFixed(2)} < ${min}`);
        }
      }
    }
    assert.deepEqual(low, []);
  });
}

test('tokens preserve Light and use the approved Navy and Oxblood colors', () => {
  assert.deepEqual(base.page, ['#f3f6f6', '#081327', '#180e14']);
  assert.deepEqual(base.action, ['#007565', '#8edbff', '#ffadaa']);
  assert.deepEqual(base.observed, ['#009980', '#61b1ff', '#ff737a']);
  assert.deepEqual(base.prior, ['#8773d3', '#c8a7ff', '#a4cffe']);
  for (const set of [base, { ...base, ...palettes(more) }]) {
    for (const i of [1, 2]) {
      for (const [fg, bg] of [...SHAPES, ['control', 'header'], ['observed', 'soft'], ['prior', 'soft']]) {
        assert.ok(ratio(set[fg][i], set[bg][i]) >= 4.5, fg + ' on ' + bg);
      }
    }
  }
});

test('components use only defined tokens and no loose colors', () => {
  const css = read('components.css'), defined = new Set([...normal.matchAll(/(--fw-[\w-]+):/g)].map((m) => m[1]));
  assert.deepEqual([...css.matchAll(/var\((--fw-[\w-]+)/g)].map((m) => m[1]).filter((v) => !defined.has(v)), []);
  // White brand text on the fixed header and the dialog backdrop are the only literals.
  assert.deepEqual(css.match(/#[0-9a-f]{3,8}\b/g), ['#fff', '#01181fc2']);
});

test('formats counts, rates and shares with unknown distinct from zero', () => {
  assert.equal(format.count(1661100), '1,661,100');
  assert.equal(format.count(18446744073709551615n), '18,446,744,073,709,551,615');
  assert.deepEqual([format.count(0), format.count(null), format.count(NaN), format.count(undefined)], ['0', 'Unknown', 'Unknown', 'Unknown']);
  assert.deepEqual([0, 0.004, 1.734, 1284].map(format.rate), ['0 records/s', '<0.01 records/s', '1.73 records/s', '1,284 records/s']);
  assert.deepEqual([[0, 5], [1, 1e5], [99999, 1e5], [1, 3], [5, 5], [0, 0], [null, 5]].map((a) => format.percent(...a)),
    ['0%', '<0.1%', '>99.9%', '33.3%', '100%', 'Not measurable', 'Not measurable']);
});

test('formats bytes, durations and UTC times', () => {
  assert.deepEqual([0, 999, 1000, 532400, 999960, 2n ** 64n - 1n, null].map(format.bytes), ['0 B', '999 B', '1 kB', '532.4 kB', '1 MB', '18.4 EB', 'Unknown']);
  assert.deepEqual([0.4, 12.5, 59.96, 60, 90, 3600, 5400, 90000, -1].map(format.duration), ['0.4 s', '12.5 s', '1 min', '1 min', '1 min 30 s', '1 h', '1 h 30 min', '1 d 1 h', 'Unknown']);
  assert.deepEqual([format.time(Date.UTC(2026, 11, 1, 14)), format.time(null), format.time(NaN)], ['2026-12-01 14:00:00 UTC', 'Unknown', 'Unknown']);
});
