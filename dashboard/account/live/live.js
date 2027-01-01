// Sign-in, session and sign-out for the live service. The offline demo is ../index.html and shares no code with this page.
(() => {
  'use strict';
  const get = id => document.getElementById(id), F = FlowUI.format, api = FlowSession.create(), jobs = FlowApi.latest();
  const HOME = '../../shell/live.html'; // the only place a sign-in leads to. Nothing in the address can change it.
  const CHECK = 30000;
  const SAY = {
    refused: 'The username or password is not right.', invalid: 'The username or password is too long or has characters that cannot be used.',
    blocked: 'The service refused this request. Open FlowWatch at its usual address and try again.', unavailable: 'The sign-in service is not available. Try again later.',
    timeout: 'The service did not answer in time.', offline: 'The service cannot be reached. Check your connection.', broken: 'The service gave an unexpected answer.'
  };
  let timer = 0, release = 0, leaving = false;

  function say(text, tone = 'bad') {
    get('message').replaceChildren(); get('news').replaceChildren();
    if (!text) return;
    const box = document.createElement('div'); box.className = 'fw-notice fw-' + tone; box.append(FlowUI.icon(tone === 'good' ? 'check' : 'alert'), text);
    get(tone === 'good' ? 'news' : 'message').append(box);
  }
  function wipe() {
    clearTimeout(timer);
    get('login').reset(); hide();
    for (const id of ['name', 'role', 'detail', 'idle', 'ends']) get(id).textContent = '';
  }
  function show(part, title) {
    for (const id of ['login', 'account', 'again']) get(id).hidden = id !== part;
    get('title').textContent = title; get('card').removeAttribute('aria-busy');
  }
  function hide() { get('password').type = 'password'; get('reveal').textContent = 'Show'; get('reveal').setAttribute('aria-pressed', 'false'); }

  function form(text, tone) { wipe(); show('login', 'Sign in'); say(text, tone); get('username').focus(); }
  function account(s) {
    get('name').textContent = s.name; get('role').textContent = s.role === 'admin' ? 'Administrator' : 'Viewer';
    get('detail').textContent = s.permissions.includes('read_detail') ? 'Available' : 'Not available';
    get('idle').textContent = F.time(s.idleEnds); get('ends').textContent = F.time(s.ends);
    clearTimeout(timer); timer = setTimeout(check, CHECK);
  }
  function stopped(kind) { wipe(); show('again', 'Account'); say(SAY[kind] ?? SAY.broken); }

  // An address never carries anything for this page, so remove what a link or a password tool added.
  if (location.search || location.hash) history.replaceState(null, '', location.pathname);
  // Refuse before anything below can listen or ask. A refused page stays inert.
  if (location.protocol !== 'https:' || window.top !== window) {
    show('', 'Sign in');
    return say(window.top !== window ? 'This page cannot be used inside another page.' : 'Passwords are only sent over HTTPS. Open FlowWatch at its https:// address.', 'warn');
  }
  const others = new BroadcastChannel('flowwatch-session'); // carries no data, only "look again"

  // Looks at the session. This never extends it.
  function check() {
    if (leaving || get('submit').getAttribute('aria-busy') === 'true') return; // a sign-out or sign-in will give the newer answer
    const was = !get('account').hidden;
    return jobs.run(async (signal, still) => {
      const r = await api.read(signal);
      if (!still()) return;
      if (r.ok) {
        if (!was) { show('account', 'Signed in'); say(''); get('title').focus(); }
        account(r.data);
      } else if (r.kind === 'signed_out') { if (get('login').hidden) form(was ? 'Your session has ended. Sign in again.' : '', 'warn'); } // never clear what someone is typing
      else stopped(r.kind);
    });
  }

  get('login').addEventListener('submit', e => {
    e.preventDefault();
    if (get('submit').getAttribute('aria-busy') === 'true' || release) return;
    const name = get('username').value, password = get('password').value;
    get('password').value = ''; hide();
    if (!name || !password) { say('Enter your username and password.'); get(name ? 'password' : 'username').focus(); return; }
    say(''); FlowUI.setBusy(get('submit'), true, 'Signing in…');
    jobs.run(async (signal, still) => {
      const r = await api.signIn(name, password, signal);
      FlowUI.setBusy(get('submit'), false);
      if (!still()) return;
      if (r.ok) { wipe(); others.postMessage(0); location.replace(HOME); return; } // Back does not return to the form
      if (r.kind === 'throttled') {
        const wait = r.retryAfter ?? 60;
        say('Too many attempts. Try again in ' + F.duration(wait) + '.'); get('submit').disabled = true;
        release = setTimeout(() => { release = 0; get('submit').disabled = false; say('You can try again now.', 'good'); }, wait * 1000);
      } else say(SAY[r.kind] ?? SAY.broken);
      get('password').focus();
    });
  });
  get('reveal').addEventListener('click', () => {
    if (get('password').type === 'text') return hide();
    get('password').type = 'text'; get('reveal').textContent = 'Hide'; get('reveal').setAttribute('aria-pressed', 'true');
  });
  get('stay').addEventListener('click', () => leaving || jobs.run(async (signal, still) => {
    const r = await api.activity(signal);
    if (!still()) return;
    if (r.ok) { account(r.data); say('Your session was extended.', 'good'); } else if (r.kind === 'signed_out') form('Your session has ended. Sign in again.', 'warn'); else stopped(r.kind);
  }));
  get('leave').addEventListener('click', async () => {
    if (leaving) return;
    leaving = true; jobs.stop(); wipe(); show('', 'Signing out'); say(''); // private content goes first, whatever the service answers
    const r = await api.signOut();
    leaving = false; jobs.stop(); // nothing asked earlier counts any more
    others.postMessage(0);
    if (r.ok) return form('You are signed out.', 'good');
    stopped(r.kind); say('Sign-out is not confirmed, so you may still be signed in. ' + (SAY[r.kind] ?? SAY.broken)); get('again').focus();
  });
  get('again').addEventListener('click', () => { show('', 'Checking your session'); say(''); check(); });
  others.addEventListener('message', check);
  addEventListener('visibilitychange', () => { if (!document.hidden && !get('account').hidden) check(); });
  addEventListener('pagehide', () => { jobs.stop(); wipe(); });
  addEventListener('pageshow', e => { if (e.persisted) location.reload(); });

  get('host').textContent = 'FlowWatch service at ' + location.host;
  check();
})();
