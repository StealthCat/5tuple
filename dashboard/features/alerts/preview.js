// Preview harness. Stands in for the shell until the shared routing change is agreed.
(() => {
  'use strict';
  const $ = id => document.getElementById(id);
  FlowView.pages.alerts = 'Alerts'; // the one line view.js would need
  const mock = AlertMock.create(ALERT_FIXTURES, { role: new URLSearchParams(location.search).get('role') === 'viewer' ? 'viewer' : 'admin' });
  let handoff = null;
  const inbox = AlertInbox.create($('inbox'), { api: mock, clock: mock.at, pivot: (view, context) => { handoff = context; history.pushState(null, '', FlowView.link(view)); route(); $('title').focus(); } });
  function route() {
    const parsed = FlowView.parse(location.hash || '#page=alerts&minutes=1440&zone=UTC'), here = parsed.page === 'alerts', end = parsed.end ?? Math.floor(mock.at() / 60000);
    if (!location.hash) history.replaceState(null, '', FlowView.link(parsed));
    $('title').textContent = FlowView.pages[parsed.page];
    const fmt = FlowView.formatter(parsed.zone, { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' });
    $('period').textContent = fmt.formatRange((end - parsed.minutes) * 60000, end * 60000) + ' · ' + parsed.zone;
    $('inbox').hidden = !here; $('other').hidden = here;
    if (here) { inbox.draw(parsed, end); inbox.refresh(); } else { inbox.leave(); $('context').textContent = 'The related charts would open here.' + (handoff ? ' The source is passed in memory.' : ''); }
  }
  $('return').onclick = e => { e.preventDefault(); history.back(); };
  addEventListener('popstate', route);
  window.preview = { mock, inbox, get handoff() { return handoff; } };
  route();
})();
