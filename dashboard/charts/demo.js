(function () {
  'use strict';
  var select = document.getElementById('scene');
  Object.keys(FlowChartDemo.SCENES).forEach(function (k) { select.add(new Option(FlowChartDemo.SCENES[k].label, k)); });
  var chart = FlowChart.create(document.getElementById('chart'), { label: 'Decoded records per second', metric: 'records' });
  function load() { chart.resetZoom(); chart.update(FlowChartDemo.scene(select.value)); }
  select.addEventListener('change', load);
  load();
})();
