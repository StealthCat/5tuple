// The live source for the shell. Loaded only by live.html.
const FlowLive = (() => {
  'use strict';
  const get = id => document.getElementById(id);
  const handoff = FlowHandoff.create(), api = FlowApi.create();
  const overview = FlowOverview.create(get('overview'), {
    api, handoff, links: { signin: '../account/index.html', setup: '../onboarding/index.html' }
  });
  const status = signal => overview.readStatus(signal, true);
  const flows = FlowExplorer.create(get('flows'), { api: { ...api, status }, handoff, pause: () => get('toggle').click() });
  const health = FlowHealth.create(get('health'), { api: { ...api, status }, now: overview.now, handoff, links: { signin: '../account/index.html' } });
  function draw(view, end) {
    handoff.restore();
    get('overview').hidden = view.page !== 'overview';
    get('flows').hidden = view.page !== 'investigate';
    get('health').hidden = view.page !== 'collector';
    if (view.page === 'overview') overview.draw(view); else overview.leave();
    if (view.page === 'investigate') flows.draw(view, end); else flows.leave();
    if (view.page === 'collector') health.draw(view); else health.leave();
  }

  // Use the shell's own navigation path for focus, time controls and Back.
  function investigate({ range, filter, source, reason }) {
    const start = Date.parse(range?.from_utc) / FlowView.minute;
    const end = Date.parse(range?.to_utc) / FlowView.minute;
    if (!FlowView.validRange(start, end) || end > overview.now() || end - start > 1440) return false;
    const next = { ...FlowView.parse(location.hash), page: 'investigate', minutes: end - start, end };
    handoff.set({ filter, source, reason });
    history.replaceState(history.state, '', FlowView.link(next));
    window.dispatchEvent(new PopStateEvent('popstate'));
    return true;
  }
  window.addEventListener('pagehide', handoff.clear);
  window.addEventListener('pageshow', e => { if (e.persisted) location.reload(); });
  return { start: overview.start, now: overview.now, draw, handoff, investigate, status };
})();
