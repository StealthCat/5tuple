'use strict';
function fixture(month) {
  const size = month ? 720 : 288;
  const seconds = month ? 3600 : 300;
  const start = Date.UTC(2026, 10, 1);
  const rows = [];
  for (let i=0; i<size; i++) {
    const t = i/size;
    if ((t>=.26 && t<.30) || (t>=.83 && t<.85)) continue;
    const partial = i===size-1;
    const duration = partial ? 42.5 : seconds;
    const wave = 310 + 90*Math.sin(t*28) + 35*Math.cos(t*59);
    const spike = 910*Math.exp(-Math.abs(t-.68)*52);
    const noise = 30*Math.sin(i*12.1) + 18*Math.cos(i*1.7);
    const rate = t>.43 && t<.47 ? 0 : wave+noise+spike;
    // Split the final bucket to demonstrate a short shutdown window.
    if (partial) rows.push({
      end:start+((i+1)*seconds-duration)*1000, seconds:seconds-duration,
      records:Math.round(rate*(seconds-duration)), partial:true, prior:280
    });
    rows.push({end_utc:new Date(start+(i+1)*seconds*1000).toISOString(),
      seconds:duration, records:Math.round(rate*duration), partial, sampled:t>.6 && t<.75,
      prior:Math.round(280+70*Math.cos(t*29)+35*Math.sin(i*.3))});
  }
  return rows;
}
let chart;
function show(month) {
  chart?.destroy();
  document.querySelector('#day').setAttribute('aria-pressed',!month);
  document.querySelector('#month').setAttribute('aria-pressed',month);
  chart = FlowChart.mount(document.querySelector('#history'), fixture(month));
}
document.querySelector('#day').onclick = () => show(false);
document.querySelector('#month').onclick = () => show(true);
show(false);
