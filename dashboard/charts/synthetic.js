// Invented data for the demo, tests and measurements. Seeded, so every run is identical. Clock frozen at 14:00 UTC, 1 December 2026.
var FlowSynthetic = (function () {
  'use strict';
  var NOW = Date.UTC(2026, 11, 1, 14), MIN = 60000;
  function random(seed) { return function () { seed = (seed * 48271) % 2147483647; return seed / 2147483647; }; }

  // One window a minute. options: drop(i) removes a window, rate(i, usual) replaces its records per second, sampled, seed.
  function windows(minutes, options) {
    options = options || {};
    var next = random(options.seed || 7), out = [], start = NOW - minutes * MIN;
    for (var i = 0; i < minutes; i++) {
      var t = start + i * MIN, hour = (t / 3600000) % 24;
      var usual = 300 + 220 * Math.sin((hour - 9) / 24 * 2 * Math.PI) + 60 * Math.sin(i / 9) + 90 * next();
      if (next() > 0.985) usual *= 2.2;
      if (options.drop && options.drop(i)) continue;
      var rate = Math.max(0, options.rate ? options.rate(i, usual) : usual);
      out.push({ start: t, end: t + MIN, seconds: 60, records: Math.round(rate * 60), datagrams: Math.round(rate * 60 / 24), sampling: options.sampled ? 3 : 0 });
    }
    return out;
  }
  var DAY = 24 * 60;
  return {
    NOW: NOW, windows: windows,
    day: function () { return windows(DAY, { drop: function (i) { return (i >= 400 && i < 447) || i === 900; } }); },
    month: function () { return windows(30 * DAY, { drop: function (i) { return (i >= 9000 && i < 11000) || i === 25000 || (i >= 33000 && i < 33012); } }); }
  };
})();
if (typeof module !== 'undefined') module.exports = FlowSynthetic;
