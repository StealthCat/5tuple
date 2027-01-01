// The live source for the shell. Loaded only by live.html.
const FlowLive = (() => {
  'use strict';
  const get = id => document.getElementById(id);
  const overview = FlowOverview.create(get('overview'), {
    api: FlowApi.create(), links: { signin: '../account/index.html', setup: '../onboarding/index.html' }
  });
  function draw(view) {
    const here = view.page === 'overview';
    get('overview').hidden = !here;
    get('later').hidden = here;
    get('later').textContent = 'This page is not connected yet. The time range and filters are kept.'; // #28 and #29
    if (here) overview.draw(view); else overview.leave();
  }
  return { start: overview.start, now: overview.now, draw };
})();
