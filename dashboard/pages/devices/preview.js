// Stands in for the live shell, which has no devices page yet. Shows how the shell would use it.
(async () => {
  'use strict';
  const $ = id => document.getElementById(id), { parse, link, formatter, minute, defaults } = FlowView;
  const api = FlowApi.create(), clock = FlowApi.clock();
  const handoff = FlowHandoff.create();
  let view, end, last = null, at = -Infinity;
  // One status answer for all pages of the shell. Kept for five seconds.
  const session = {
    now() { const t = clock.now(); return t === null ? null : Math.floor(t / minute); },
    async status(signal) {
      if (last && performance.now() - at < 5000) return { ok: true, data: last };
      last = null;
      const r = await api.status(signal);
      if (r.ok) { last = r.data; at = performance.now(); clock.set(r.data.now_utc); }
      return r;
    }
  };
  // The same as FlowLive.investigate, without the explorer itself.
  function investigate({ range, filter, source, reason }) {
    handoff.set({ filter, source, reason });
    const from = Date.parse(range.from_utc) / minute, to = Date.parse(range.to_utc) / minute;
    history.replaceState(history.state, '', link({ ...view, page: 'investigate', minutes: to - from, end: to }));
    read(); $('title').focus();
  }
  const devices = FlowDevices.create($('page'), { api, session, handoff, investigate, links: { signin: '../../account/index.html' } });
  addEventListener('pagehide', handoff.clear);

  function read() {
    view = parse(location.hash);
    if (view.end > session.now()) view = { ...view, end: null, minutes: defaults.minutes };
    if (location.hash !== link(view)) history.replaceState(history.state, '', link(view));
    render();
  }
  function render() {
    handoff.restore();
    end = view.end ?? session.now();
    const fmt = formatter(view.zone, { day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit' });
    const away = view.page === 'investigate'; // the shell's list has no devices page, so the preview shows it for every other one
    $('title').textContent = away ? FlowView.pages.investigate : 'Devices';
    $('period').textContent = (view.end === null ? 'Live' : 'Paused') + ' · ' + fmt.formatRange((end - view.minutes) * minute, end * minute) + ' · ' + view.zone;
    $('toggle').textContent = view.end === null ? 'Pause' : 'Resume';
    $('preset').value = String(view.minutes);
    $('page').hidden = away; $('elsewhere').hidden = !away;
    $('elsewhere').textContent = 'The flow explorer (#29) is not part of this preview. It would open with ' + Object.keys(handoff.get().filter).length + ' filter(s).';
    if (away) devices.leave(); else devices.draw(view);
  }
  function go(next) {
    if (link(next) === link(view)) return;
    history.pushState(null, '', link(next));
    view = next; render();
  }
  document.addEventListener('click', e => {
    const a = e.target.closest('a[href^="#"]');
    if (!a || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey || e.button) return;
    e.preventDefault(); go(parse(a.hash)); $('title').focus();
  });
  $('toggle').disabled = $('preset').disabled = true;
  for (let wait = 1000, r; !(r = await session.status()).ok; wait = Math.min(wait * 2, 60000)) {
    if (r.kind === 'signed_out') { $('period').textContent = 'Sign in first.'; return; }
    $('period').textContent = 'The service clock is not known. Trying again.';
    await new Promise(r => setTimeout(r, wait));
  }
  $('toggle').disabled = $('preset').disabled = false;
  $('toggle').onclick = () => go({ ...view, end: view.end === null ? end : null });
  $('preset').onchange = () => go({ ...view, minutes: +$('preset').value });
  addEventListener('popstate', read);
  read();
  setInterval(() => { if (view.page !== 'investigate' && view.end === null && end !== session.now()) render(); }, 1000);
  window.previewHandoff = handoff; // for the tests
})();
