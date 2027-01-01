// Stands in for the live shell entry until that exists. Shows how the shell uses the overview.
(async () => {
  'use strict';
  const $ = id => document.getElementById(id), { parse, link, formatter, minute, defaults } = FlowView;
  const overview = FlowOverview.create($('page'), { api: FlowApi.create() });
  let view, end;

  function read() {
    view = parse(location.hash);
    if (view.end > overview.now()) view = { ...view, end: null, minutes: defaults.minutes };
    if (location.hash !== link(view)) history.replaceState(history.state, '', link(view)); // keeps the filter number
    render();
  }
  function render() {
    end = view.end ?? overview.now();
    const fmt = formatter(view.zone, { day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit' });
    $('title').textContent = FlowView.pages[view.page];
    $('period').textContent = (view.end === null ? 'Live' : 'Paused') + ' · ' + fmt.formatRange((end - view.minutes) * minute, end * minute) + ' · ' + view.zone;
    $('toggle').textContent = view.end === null ? 'Pause' : 'Resume';
    $('preset').value = String(view.minutes);
    $('page').hidden = view.page !== 'overview'; $('elsewhere').hidden = view.page === 'overview';
    $('elsewhere').textContent = 'This page is not part of the preview. Range and filters are kept: ' + Object.keys(overview.filter()).length + ' filter(s).';
    if (view.page === 'overview') overview.draw(view); else overview.leave();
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
  await overview.start();
  $('toggle').disabled = $('preset').disabled = false;
  $('toggle').onclick = () => go({ ...view, end: view.end === null ? end : null });
  $('preset').onchange = () => go({ ...view, minutes: +$('preset').value });
  addEventListener('popstate', read);
  read();
  setInterval(() => { if (view.page === 'overview' && view.end === null && end !== overview.now()) render(); }, 1000);
})();
