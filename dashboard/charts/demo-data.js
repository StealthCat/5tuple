// Synthetic windows for the demo and the tests. The same name always gives the same data.
var FlowChartDemo = (function () {
  'use strict';
  var MIN = 60000, HOUR = 60 * MIN, NOW = Date.UTC(2026, 11, 1, 14);
  function noise(seed) { // mulberry32
    return function () {
      seed = seed + 0x6D2B79F5 | 0;
      var t = Math.imul(seed ^ seed >>> 15, 1 | seed);
      t = t + Math.imul(t ^ t >>> 7, 61 | t) ^ t;
      return ((t ^ t >>> 14) >>> 0) / 4294967296;
    };
  }
  function windows(hours, seed, change) {
    var out = [], next = noise(seed), n = hours * 60;
    for (var i = 0; i < n; i++) {
      var start = NOW - (n - i) * MIN, hour = (start / HOUR) % 24;
      var level = 300 + 260 * Math.exp(-Math.pow((hour - 20) / 3, 2)) + 180 * Math.exp(-Math.pow((hour - 9) / 2, 2));
      var w = { start: start, end: start + MIN, seconds: 60, value: Math.round(60 * level * (0.75 + 0.5 * next())), sampled: false };
      w = change ? change(w, i, n) : w;
      if (w) out.push(w);
    }
    return out;
  }
  function value(w, v) { w.value = v; return w; }
  var SCENES = {
    day: { label: '24 hours with a spike and a gap', make: function () {
      return { hours: 24, prior: true, windows: windows(24, 1, function (w, i, n) {
        if (i >= n - 95 && i < n - 65) return null;
        return i >= n - 20 && i < n - 12 ? value(w, w.value * 3) : w;
      }) };
    } },
    month: { label: '30 days', make: function () {
      return { hours: 720, windows: windows(720, 2, function (w, i) {
        if (i >= 14400 && i < 15840 || i === 30000) return null; // a day, and a single minute
        return i % 1440 >= 120 && i % 1440 < 300 ? value(w, 0) : i === 36000 ? value(w, w.value * 5) : w;
      }) };
    } },
    hour: { label: '1 hour, short and missing windows', make: function () {
      return { hours: 1, prior: true, windows: windows(1, 3, function (w, i) {
        if (i >= 29 && i < 33 || i === 40 || i === 42) return null;
        if (i === 59) { w.end = w.start + 23400; w.seconds = 23.4; w.value = 9000; }
        return i >= 10 && i < 16 ? value(w, 0) : w;
      }) };
    } },
    outlier: { label: 'One extreme value', make: function () {
      return { hours: 6, windows: windows(6, 4, function (w, i) { return i === 200 ? value(w, w.value * 90) : w; }) };
    } },
    sampled: { label: 'Sampled, in partial 5-minute buckets', make: function () {
      var out = [];
      windows(3, 5).forEach(function (w, i) {
        if (i % 5 === 0) out.push({ start: w.start, end: w.start + 5 * MIN, seconds: 0, value: 0, sampled: true });
        if (i >= 62 && i < 64 || i >= 100 && i < 105) return;
        out[out.length - 1].seconds += 60;
        out[out.length - 1].value += w.value;
      });
      return { hours: 3, windows: out };
    } },
    idle: { label: 'Idle: every window measured zero', make: function () { return { hours: 2, windows: windows(2, 6, function (w) { return value(w, 0); }) }; } },
    empty: { label: 'No windows at all', make: function () { return { hours: 2, windows: [] }; } }
  };
  function scene(name) {
    var s = SCENES[name].make(), range = { start: NOW - s.hours * HOUR, end: NOW };
    var data = { range: range, windows: s.windows };
    if (s.prior) data.prior = { windows: windows(s.hours, 90), shift: 0, label: s.hours === 1 ? 'Prior hour' : 'Prior day' };
    return data;
  }
  return { SCENES: SCENES, NOW: NOW, windows: windows, scene: scene };
})();
if (typeof module !== 'undefined') module.exports = FlowChartDemo;
