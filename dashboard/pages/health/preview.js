// Stands in for the live shell until #28 is connected there. Shows how the shell uses the page.
(async () => {
  'use strict';
  const $ = id => document.getElementById(id), { parse, link, formatter, minute, defaults } = FlowView;
  const api = FlowApi.create(), clock = FlowApi.clock(), now = () => Math.floor(clock.now() / minute);
  const health = FlowHealth.create($('page'), { api, now, links: { signin: '../../account/index.html' } });
  let view, end;

  function read() {
    view = parse(location.hash);
    if (!/page=/.test(location.hash)) view.page = 'collector';
    if (view.end > now()) view = { ...view, end: null, minutes: defaults.minutes };
    if (location.hash !== link(view)) history.replaceState(history.state, '', link(view));
    render();
  }
  function render() {
    end = view.end ?? now();
    const fmt = formatter(view.zone, { day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit' });
    $('title').textContent = FlowView.pages[view.page];
    $('period').textContent = (view.end === null ? 'Live' : 'Paused') + ' · ' + fmt.formatRange((end - view.minutes) * minute, end * minute) + ' · ' + view.zone;
    $('toggle').textContent = view.end === null ? 'Pause' : 'Resume';
    if (![...$('preset').options].some(o => +o.value === view.minutes)) $('preset').add(new Option('Selected time', view.minutes));
    $('preset').value = String(view.minutes);
    const here = view.page === 'collector';
    $('page').hidden = !here; $('elsewhere').hidden = here;
    $('elsewhere').textContent = 'This page is not part of the preview. The range is kept.';
    if (here) health.draw(view); else health.leave();
  }
  function go(next) {
    if (link(next) === link(view)) return;
    history.pushState(null, '', link(next));
    view = next;
    render();
  }
  document.addEventListener('click', e => {
    const a = e.target.closest('a[href^="#"]');
    if (!a || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey || e.button) return;
    e.preventDefault(); go(parse(a.hash)); $('title').focus();
  });

  $('toggle').disabled = $('preset').disabled = true;
  for (let n = 0; ; n++) { // the shell starts only once the service clock is known
    const r = await api.status();
    if (r.ok) { clock.set(r.data.now_utc); break; }
    $('period').textContent = 'Waiting for the service clock';
    await new Promise(next => setTimeout(next, OverviewModel.backoff(n, r.retryAfter)));
  }
  $('toggle').disabled = $('preset').disabled = false;
  $('toggle').onclick = () => go({ ...view, end: view.end === null ? end : null });
  $('preset').onchange = () => go({ ...view, minutes: +$('preset').value });
  addEventListener('popstate', read);
  read();
  setInterval(() => { if (view.page === 'collector' && view.end === null && end !== now()) render(); }, 1000);
})();
