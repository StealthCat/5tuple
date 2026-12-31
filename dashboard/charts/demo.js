// Demo page. Every chart is kept in window.charts for the browser tests.
(function () {
  'use strict';
  var S = FlowSynthetic, HOUR = 3600000;
  function show(id, options) {
    options.rows = FlowChart.fromSummary(options.rows, options.measure || 'records');
    window.charts[id] = FlowChart.create(document.getElementById(id), options);
  }
  window.charts = {};
  show('hour', { title: 'Decoded records, last hour', rows: S.windows(60, { drop: function (i) { return i >= 29 && i < 33; } }), from: S.NOW - HOUR, to: S.NOW,
    prior: { name: 'Prior hour', rows: FlowChart.fromSummary(S.windows(120, { seed: 11 }).slice(0, 60), 'records'), shift: HOUR } });
  show('day', { title: 'Decoded records, 24 hours', rows: S.day(), from: S.NOW - 24 * HOUR, to: S.NOW });
  show('month', { title: 'Decoded records, 30 days', rows: S.month(), from: S.NOW - 720 * HOUR, to: S.NOW });
  show('idle', { title: 'Idle collector', rows: S.windows(60, { rate: function () { return 0; } }) });
  show('outlier', { title: 'One extreme window', rows: S.windows(60, { rate: function (i, usual) { return i === 40 ? 52300 : usual; } }) });
  var cut = S.windows(30);
  cut.push({ start: S.NOW, end: S.NOW + 17500, seconds: 17.5, records: 6100, datagrams: 250, sampling: 0 });
  show('partial', { title: 'Collector stopped mid-window', rows: cut });
  show('sampled', { title: 'Datagrams from rack-17-gateway-with-an-unusually-long-exporter-name.example.net', measure: 'datagrams', rows: S.windows(60, { sampled: true, seed: 23 }) });
  show('empty', { title: 'No windows received', rows: [], from: S.NOW - HOUR, to: S.NOW });
})();
