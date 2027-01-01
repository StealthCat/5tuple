// The live source for the shell. Loaded only by live.html.
const FlowLive = (() => {
  'use strict';
  const get = id => document.getElementById(id);
  const ACCOUNT = '../account/live/index.html';
  const handoff = FlowHandoff.create(), session = FlowSession.create();

  // Whether the service last answered this page as signed in. A 401 makes every page here drop its open requests.
  let signedIn = false, told = -Infinity, telling = null, looking = null, known = null, over = false;
  function drop() { signedIn = false; telling?.abort(); looking?.abort(); looking = null; }
  const api = Object.fromEntries(Object.entries(FlowApi.create()).map(([op, ask]) => [op, async (...args) => {
    const r = await ask(...args);
    if (r.kind === 'signed_out') drop();
    else if (r.ok && !signedIn && !over) { signedIn = true; look(); }
    return r;
  }]));
  const overview = FlowOverview.create(get('overview'), {
    api, handoff, links: { signin: ACCOUNT, setup: '../onboarding/index.html' }
  });
  const status = signal => overview.readStatus(signal, true);
  const flows = FlowExplorer.create(get('flows'), { api: { ...api, status }, handoff, pause: () => get('toggle').click() });
  const health = FlowHealth.create(get('health'), { api: { ...api, status }, now: overview.now, handoff, links: { signin: ACCOUNT } });
  function draw(view, end) {
    if (over) return;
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
    if (over) return false;
    const start = Date.parse(range?.from_utc) / FlowView.minute;
    const end = Date.parse(range?.to_utc) / FlowView.minute;
    if (!FlowView.validRange(start, end) || end > overview.now() || end - start > 1440) return false;
    const next = { ...FlowView.parse(location.hash), page: 'investigate', minutes: end - start, end };
    handoff.set({ filter, source, reason });
    history.replaceState(history.state, '', FlowView.link(next));
    window.dispatchEvent(new PopStateEvent('popstate'));
    return true;
  }

  // The session changed or ended. Everything private goes now. The reload then asks again with nothing left from before.
  function restart() {
    if (over) return;
    over = true; drop();
    for (const id of ['overview', 'flows', 'health']) get(id).hidden = true;
    for (const dialog of document.querySelectorAll('dialog[open]')) dialog.close();
    handoff.clear(); // each page empties itself and stops its requests
    location.reload();
  }
  new BroadcastChannel('flowwatch-session').onmessage = restart; // another tab signed in or out

  // The service ends a session after 30 minutes without this. Only a person's own click or key sends it, never a timer, a refresh or a script.
  for (const type of ['pointerdown', 'keydown', 'click']) window.addEventListener(type, async e => {
    if (!e.isTrusted || e.repeat || !signedIn || performance.now() - told < 60000) return;
    told = performance.now(); telling = new AbortController();
    const r = await session.activity(telling.signal);
    if (r.ok) note(r.data);
    if (r.kind === 'signed_out') restart(); // anything else changes nothing here, also an answer after a sign-out
  }, { capture: true, passive: true });

  // A paused page asks for nothing itself, and nobody may be there. Looking never extends the session. One look at a time.
  function note({ idleEnds, ends }) { known = { left: Math.min(idleEnds, ends) - overview.now() * FlowView.minute, ticks: performance.now(), clock: Date.now() }; }
  // The browser's clock only measures how long ago that was, because the other one can stand still during sleep.
  const past = () => known && Math.max(performance.now() - known.ticks, Date.now() - known.clock) >= known.left;
  async function look() {
    if (!signedIn || looking) return;
    const mine = looking = new AbortController(), r = await session.read(mine.signal);
    if (looking === mine) looking = null;
    if (mine.signal.aborted || !signedIn) return;
    if (r.ok) note(r.data);
    // Without a session seen here before, the read API must agree. Otherwise a service that contradicts itself would reload this page for ever.
    else if (r.kind === 'signed_out') { if (known || (await api.status()).kind === 'signed_out') restart(); }
    else if (past()) restart(); // not reachable, but the session has ended by its last known time
  }
  setInterval(look, 30000);
  for (const type of ['visibilitychange', 'resume']) document.addEventListener(type, look);

  window.addEventListener('pagehide', handoff.clear);
  window.addEventListener('pageshow', e => { if (e.persisted) location.reload(); });
  return { start: overview.start, now: overview.now, draw, handoff, investigate, status };
})();
