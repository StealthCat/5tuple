// The live source for the shell. Loaded only by live.html.
const FlowLive = (() => {
  'use strict';
  FlowView.pages.networks = 'Networks'; // live only, so the demo keeps its own pages
  FlowView.pages.conversations = 'Conversations';
  const get = id => document.getElementById(id);
  const ACCOUNT = '../account/live/index.html';
  const IDLE = 30 * FlowView.minute; // the service's own idle limit, api/auth
  const handoff = FlowHandoff.create(), session = FlowSession.create(), clock = FlowApi.clock();

  // Whether the service last answered this page as signed in. A 401 makes every page here drop its open requests.
  let signedIn = false, told = -Infinity, telling = null, looking = null, limit = null, confirmed = 0, timers = [], over = false;
  function drop() { signedIn = false; telling?.abort(); looking?.abort(); looking = null; timers.forEach(clearTimeout); limit = null; confirmed = 0; }
  const watched = calls => Object.fromEntries(Object.entries(calls).map(([op, ask]) => [op, async (...args) => {
    const r = await ask(...args);
    if ((op === 'status' || op === 'alerts') && r.ok) clock.set(r.data.now_utc);
    if (r.kind === 'signed_out') drop();
    else if (r.ok && !signedIn && !over) { signedIn = true; until(IDLE); look(); }
    return r;
  }]));
  const api = watched(FlowApi.create()), alerts = watched(AlertClient.create());
  const overview = FlowOverview.create(get('overview'), {
    api, handoff, links: { signin: ACCOUNT, setup: '../onboarding/index.html' }
  });
  const status = signal => overview.readStatus(signal, true);
  const flows = FlowExplorer.create(get('flows'), { api: { ...api, status }, handoff, pause: () => get('toggle').click() });
  const networks = FlowNetworksPage.create(get('networks'), { api: { ...api, status }, handoff, investigate, links: { signin: ACCOUNT } });
  const conversations = FlowConversations.create(get('conversations'), { api: { ...api, status }, handoff, investigate, signin: ACCOUNT });
  const health = FlowHealth.create(get('health'), { api: { ...api, status }, now: overview.now, handoff, links: { signin: ACCOUNT } });

  // Like the alerts page below, this one exists only here.
  FlowView.pages.devices = 'Devices';
  const devices = FlowDevices.create(get('devices'), { api, session: { status, now: overview.now }, handoff, investigate, links: { signin: ACCOUNT } });

  FlowView.pages.protocols = 'Protocols and ports';
  const protocols = FlowProtocolsPage.create(get('protocols'), { api: { ...api, status }, handoff, investigate, links: { signin: ACCOUNT } });

  // Alerts. The page exists only here, so the offline demo never shows its title. Without alerts the service has no such route
  // and says so to anyone, so the status decides whether somebody is signed in.
  FlowView.pages.alerts = 'Alerts';
  async function readAlerts(signal) {
    const r = await alerts.alerts(signal);
    if (r.kind !== 'off') return r;
    const s = await api.status(signal);
    return s.ok ? r : s;
  }
  const inbox = AlertInbox.create(get('alerts'), { api: { ...alerts, alerts: readAlerts }, clock: () => clock.now() ?? 0, handoff, links: { signin: ACCOUNT }, pivot });
  let due = false; // a hidden tab asks for nothing until it comes back
  function refresh() { due = document.hidden; if (!due) inbox.refresh(); }
  document.addEventListener('visibilitychange', () => { if (due && !over && !get('alerts').hidden) refresh(); });
  setInterval(() => { if (!over) inbox.tick(); }, 1000); // from memory only

  function draw(view, end) {
    if (over) return;
    const entered = view.page === 'alerts' && get('alerts').hidden;
    handoff.restore();
    get('overview').hidden = view.page !== 'overview';
    get('flows').hidden = view.page !== 'investigate';
    get('networks').hidden = view.page !== 'networks';
    get('conversations').hidden = view.page !== 'conversations';
    get('devices').hidden = view.page !== 'devices';
    get('protocols').hidden = view.page !== 'protocols';
    get('health').hidden = view.page !== 'collector';
    get('alerts').hidden = view.page !== 'alerts';
    if (view.page === 'overview') overview.draw(view); else overview.leave();
    if (view.page === 'investigate') flows.draw(view, end); else flows.leave();
    if (view.page === 'networks') networks.draw(view, end); else networks.leave();
    if (view.page === 'conversations') conversations.draw(view, end); else conversations.leave();
    if (view.page === 'devices') devices.draw(view); else devices.leave();
    if (view.page === 'protocols') protocols.draw(view, end); else protocols.leave();
    if (view.page === 'collector') health.draw(view); else health.leave();
    if (view.page === 'alerts') { inbox.draw(view, end); if (entered || view.end === null) refresh(); } else inbox.leave();
  }

  // Use the shell's own navigation path for focus, time controls and Back.
  function investigate({ range, filter, source, reason }) {
    if (over) return false;
    const start = Date.parse(range?.from_utc) / FlowView.minute;
    const end = Date.parse(range?.to_utc) / FlowView.minute;
    if (!FlowView.validRange(start, end) || end > overview.now() || end - start > 1440) return false;
    const next = { ...FlowView.parse(location.hash), page: 'investigate', minutes: end - start, end };
    open(next, { filter, source, reason });
    return true;
  }
  function open(view, selection) {
    handoff.set(selection);
    history.replaceState(history.state, '', FlowView.link(view));
    window.dispatchEvent(new PopStateEvent('popstate'));
  }
  // From an alert to the charts of its period. The source goes along in memory, and a filter that was set stays.
  function pivot(view, { source_id: source }) {
    if (!over) open({ ...view, end: Math.min(view.end, overview.now()) }, { filter: handoff.get().filter, source });
  }

  // Everything private goes now, and nothing that is still on its way can bring it back.
  function wipe() {
    over = true; drop();
    for (const id of ['overview', 'flows', 'devices', 'health', 'alerts', 'networks', 'conversations', 'protocols']) get(id).hidden = true;
    for (const dialog of document.querySelectorAll('dialog[open]')) dialog.close();
    handoff.clear(); // each page empties itself and stops its requests
  }
  // The session changed or ended. The reload asks again with nothing left from before.
  let leaving = false;
  function restart() { if (leaving) return; leaving = true; wipe(); location.reload(); }
  new BroadcastChannel('flowwatch-session').onmessage = restart; // another tab signed in or out

  // The session should have ended by now, and the service did not say. A reload could show the data again, so a person has to ask for it.
  let closed = false, asking = false;
  function close() {
    closed = true; wipe();
    const box = document.createElement('section'), title = document.createElement('h2'), text = document.createElement('p'), again = document.createElement('button');
    box.className = 'fw-card'; box.setAttribute('role', 'status'); again.className = 'fw-button'; again.onclick = restart;
    title.textContent = 'This page was cleared'; text.textContent = 'The service did not confirm that you are still signed in.'; again.textContent = 'Check again';
    document.querySelector('.controls').hidden = true; get('main').append(box); box.append(title, text, again);
    confirm();
  }
  // The usual end: the service says so too, perhaps a moment later. Then on to signing in. Any other answer changes nothing.
  async function confirm() {
    if (asking) return;
    asking = true; const r = await api.status(); asking = false;
    if (r.kind === 'signed_out') restart();
  }

  // The service ends a session after 30 minutes without this. Only a person's own click or key sends it, never a timer, a refresh or a script.
  // A held Enter clicks a button again and again, and those clicks do not say that they are repeats.
  let held = false;
  for (const type of ['pointerdown', 'keydown', 'click']) window.addEventListener(type, async e => {
    if (!e.isTrusted) return;
    if (type !== 'click') held = !!e.repeat;
    if (held || !signedIn || performance.now() - told < 60000) return;
    told = performance.now(); telling = new AbortController();
    const r = await session.activity(telling.signal);
    if (r.ok) note(r.data);
    if (r.kind === 'signed_out') restart(); // anything else changes nothing here, also an answer after a sign-out
  }, { capture: true, passive: true });
  for (const type of ['keyup', 'blur']) window.addEventListener(type, () => { held = false; }, { capture: true });

  // A paused page asks for nothing itself, and nobody may be there. So this page knows when its session ends at the latest: 30 minutes
  // after the first answer, or what the service last confirmed. Nothing else moves that.
  function until(left) {
    timers.forEach(clearTimeout);
    limit = { left, ticks: performance.now(), at: Date.now() };
    timers = [setTimeout(look, left - 10000), setTimeout(look, left + 50)]; // ask once more, then clear
  }
  // The end of one session only moves forward, so an older answer that comes late is ignored. One that is already over contradicts itself.
  function note({ idleEnds, ends }) {
    const last = Math.min(idleEnds, ends), left = last - (clock.now() ?? Infinity);
    if (left <= 0 || last <= confirmed) return;
    confirmed = last; until(left);
  }
  // The browser's clock only measures how long ago that was, because the other one can stand still during sleep.
  const past = () => limit && Math.max(performance.now() - limit.ticks, Date.now() - limit.at) >= limit.left;
  // Looking never extends the session. One look at a time.
  async function look() {
    if (closed) return confirm();
    if (signedIn && past()) return close();
    if (!signedIn) return;
    if (!document.hidden && !get('conversations').hidden) conversations.revalidate();
    if (!document.hidden && !get('protocols').hidden) protocols.revalidate();
    if (!document.hidden && !get('devices').hidden) devices.revalidate();
    if (looking) return;
    const mine = looking = new AbortController(), r = await session.read(mine.signal);
    if (looking === mine) looking = null;
    if (mine.signal.aborted || !signedIn) return;
    if (r.ok) note(r.data);
    // Without a session confirmed here before, the read API must agree. Otherwise a service that contradicts itself would reload this page for ever.
    else if (r.kind === 'signed_out') { if (confirmed || (await api.status()).kind === 'signed_out') restart(); }
  }
  setInterval(look, 30000);
  for (const type of ['visibilitychange', 'resume']) document.addEventListener(type, look);

  window.addEventListener('pagehide', handoff.clear);
  window.addEventListener('pageshow', e => { if (e.persisted) location.reload(); });
  return { start: overview.start, now: overview.now, draw, handoff, investigate, status };
})();
