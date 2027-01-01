// The inbox on the real service, as a page of its own until the shell has an alerts route.
(() => {
  'use strict';
  const $ = id => document.getElementById(id), api = AlertClient.create(), time = FlowApi.clock(), MINUTE = 60000;
  FlowView.pages.alerts = 'Alerts'; // the line that shell/view.js will need
  const alerts = async signal => { const r = await api.alerts(signal); if (r.ok) { time.set(r.data.now_utc); place(); } return r; };
  const inbox = AlertInbox.create($('inbox'), { api: { ...api, alerts }, clock: () => time.now() ?? 0, pivot: view => location.assign('../../shell/live.html' + FlowView.link(view)) });
  const read = () => FlowView.parse(location.hash || '#page=alerts&minutes=1440&zone=UTC');
  function place() {
    const view = { ...read(), page: 'alerts' }, now = time.now(), end = view.end ?? Math.floor((now ?? 0) / MINUTE);
    if (now !== null) $('period').textContent = FlowView.formatter(view.zone, { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' }).formatRange((end - view.minutes) * MINUTE, end * MINUTE) + ' · ' + view.zone;
    inbox.draw(view, end);
  }
  addEventListener('hashchange', place);
  place();
  inbox.refresh();
  setInterval(() => { inbox.tick(); }, 1000);
  setInterval(() => { if (!document.hidden) inbox.refresh(); }, 30000); // reading never extends the session
})();
