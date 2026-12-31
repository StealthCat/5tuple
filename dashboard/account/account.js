'use strict';
const service = syntheticSession();
const $ = id => document.getElementById(id);
const nav = document.querySelector('nav');
const dialog = document.querySelector('dialog');
const minute = FlowView.minute;
let view = FlowView.parse(location.hash);
let signedIn = false, directory = false, lastActivity = 0;
let mode, target, pending;

function cleanAddress() {
  const hash = FlowView.link(view);
  if (location.search) location.replace(location.href.split(/[?#]/)[0] + hash);
  else history.replaceState(null, '', hash);
}
cleanAddress();

// Decorative strands stay independent of both the session and aggregate data.
for (let i=0; i<21; i++) {
  const path = document.createElementNS('http://www.w3.org/2000/svg','path');
  path.setAttribute('d', 'M0 '+(44+i*4)+' C116 '+(-54+i*13)+' 107 '+(210-i*10)+
    ' 206 88 S305 '+(-68+i*12)+' 400 '+(92+i*3));
  path.setAttribute('opacity', .18 + .025*i);
  $('waves').append(path);
}

const messages = {
  sign_in_failed:'Sign-in failed. Check your username and password.',
  wrong_password:'The current password is incorrect.',
  last_admin:'Keep at least one administrator enabled. Promote another account first.',
  invalid_name:'Use 1–64 characters. Start with a letter or digit and use only a–z, digits, dots, dashes, underscores or @.',
  name_taken:'That username is already in use.',
  password_length:'Choose a password with 15–128 characters.',
  forbidden:'Access denied. You do not have permission to manage accounts.',
  not_found:'That account is no longer available.'
};
function message(error) {
  if (error.status === 429) return 'Too many attempts. Try again in '+error.retryAfter+' seconds.';
  return messages[error.error] || 'Account service unavailable. Try again later.';
}
function notice(id, text, tone = 'bad') {
  const box = $(id);
  box.hidden = !text;
  box.className = 'fw-notice fw-'+tone;
  box.replaceChildren();
  if (text) box.append(FlowUI.icon(tone === 'good' ? 'check' : 'alert'), text);
}
const roleName = role => role === 'admin' ? 'Administrator' : 'Viewer';
const canManage = user => user.role === 'admin' && user.permissions.includes('manage_accounts');

function clearEditor() {
  if (dialog.open) dialog.close();
  $('editor').reset();
  $('owner').value = '';
  $('review').textContent = $('dialog-title').textContent = '';
  pending = target = mode = null;
  notice('problem','');
}
function leave(text, explicit = false) {
  signedIn = directory = false;
  clearEditor();
  service.logout();
  if (explicit) view = {...FlowView.defaults};
  cleanAddress();
  nav.hidden = $('private').hidden = $('logout').hidden = true;
  nav.replaceChildren();
  $('content').replaceChildren();
  $('identity').textContent = $('title').textContent = $('period').textContent = '';
  notice('notice','');
  document.title = 'Sign in · FlowWatch';
  $('entry').hidden = false;
  $('login').reset();
  $('password').type = 'password';
  $('reveal').textContent = 'Show';
  notice('error',text,explicit ? 'good' : 'warn');
  $('username').focus();
}
function failure(error) {
  if (error.status === 403 && error.error === 'forbidden') {
    clearEditor();
    directory = false;
    try {
      render(service.session());
      notice('notice',message(error));
      return;
    } catch (cause) { error = cause; }
  }
  leave(error.status === 401 ? 'Your session ended or access changed. Sign in again to continue.' : message(error));
}
function go(page) {
  try {
    const user = service.session();
    directory = page === 'accounts';
    if (!directory) view.page = page;
    render(user);
  } catch (error) { failure(error); }
}

function render(user) {
  if (!user.permissions.includes('read_summary')) return leave('Access denied.');
  const admin = canManage(user);
  if (directory && !admin) return failure({status:403,error:'forbidden'});
  const active = directory ? 'accounts' : view.page;
  const items = {overview:'Overview',investigate:'Investigate',collector:'Collector'};
  if (admin) items.accounts = 'Accounts';
  nav.replaceChildren();
  for (const [key, label] of Object.entries(items)) {
    const button = document.createElement('button');
    button.textContent = label;
    button.dataset.page = key;
    if (active === key) button.setAttribute('aria-current','page');
    button.onclick = () => go(key);
    nav.append(button);
  }
  $('entry').hidden = true;
  $('private').hidden = nav.hidden = $('logout').hidden = false;
  $('identity').textContent = user.name+' · '+roleName(user.role);
  $('title').textContent = directory ? 'Manage accounts' : FlowView.pages[active];
  document.title = $('title').textContent+' · FlowWatch';
  notice('notice','');
  cleanAddress();
  const content = $('content');
  content.replaceChildren($(directory ? 'directory' : 'preview').content.cloneNode(true));
  if (directory) {
    $('period').textContent = 'Role changes and disabling access end active sessions.';
    $('add').onclick = () => edit('create');
    for (const person of service.list().accounts) {
      const row = document.createElement('div');
      row.className = 'person';
      const name = document.createElement('b');
      name.dataset.initial = person.name[0].toUpperCase();
      name.textContent = person.name+(user.name === person.name ? ' (you)' : '');
      const role = document.createElement('span');
      role.className = 'fw-muted';
      role.textContent = roleName(person.role);
      const badge = document.createElement('span');
      badge.className = 'fw-badge'+(person.disabled ? '' : ' fw-good');
      badge.textContent = person.disabled ? 'Disabled' : 'Active';
      const button = document.createElement('button');
      button.className = 'fw-button';
      button.textContent = 'Edit';
      button.setAttribute('aria-label','Edit '+person.name);
      button.onclick = () => edit('update',person);
      row.append(name,role,badge,button);
      $('people').append(row);
    }
  } else {
    const end = view.end ?? FlowView.now();
    const stamp = t => FlowView.wallTime(t, view.zone).replace('T',' ');
    $('period').textContent = stamp(end-view.minutes)+' – '+stamp(end)+' · '+view.zone;
    FlowDemo.draw(view,end);
    $('details').href = FlowView.link({...view,page:'collector'});
  }
  $('title').focus();
}

$('reveal').onclick = () => {
  const show = $('password').type === 'password';
  $('password').type = show ? 'text' : 'password';
  $('reveal').textContent = show ? 'Hide' : 'Show';
};
$('login').onsubmit = event => {
  event.preventDefault();
  try {
    service.login({name:$('username').value,password:$('password').value});
  } catch (error) {
    notice('error',message(error));
    $('password').focus();
    return;
  } finally {
    $('password').value = '';
    $('password').type = 'password';
    $('reveal').textContent = 'Show';
  }
  $('login').reset();
  $('recovery').open = false;
  notice('error','');
  signedIn = true;
  lastActivity = Date.now();
  go(view.page);
};
$('logout').onclick = () => leave('Signed out.',true);
$('change').onclick = () => edit('password');
addEventListener('hashchange', () => {
  view = FlowView.parse(location.hash);
  cleanAddress();
  if (signedIn) { clearEditor(); go(view.page); }
});

// Only trusted interactions can extend idle time. Reads, visibility checks and
// the expiry timer cannot keep a session alive.
function check(event) {
  if (!signedIn) return;
  try {
    const now = Date.now();
    let user = service.session();
    if (event?.isTrusted && now-lastActivity >= minute) {
      user = service.activity();
      lastActivity = now;
    }
    const remaining = Math.min(Date.parse(user.ends_utc),Date.parse(user.idle_ends_utc))-now;
    if (directory && !canManage(user)) return failure({status:403,error:'forbidden'});
    if (remaining <= 2*minute && !$('notice').classList.contains('fw-warn')) {
      notice('notice','Session ending soon. Save any changes before signing in again.','warn');
    }
    else if (remaining > 2*minute && $('notice').classList.contains('fw-warn')) notice('notice','');
  } catch (error) { failure(error); }
}
for (const type of ['click','keydown']) document.addEventListener(type,event => {
  const active = signedIn;
  check(event);
  if (active && (!signedIn || !event.target.isConnected)) {
    event.preventDefault();
    event.stopImmediatePropagation();
  }
},true);
document.addEventListener('visibilitychange', () => check());
setInterval(check, 10000);
addEventListener('pagehide', () => leave('',true));

function edit(action, person) {
  clearEditor();
  mode = action;
  target = person;
  $('owner').value = action === 'password' ? service.session().name : '';
  $('dialog-title').textContent = action === 'create' ? 'Add account' :
    action === 'password' ? 'Change password' : 'Edit '+person.name;
  for (const [field,visible] of Object.entries({
    'new-name':action === 'create', 'old-field':action === 'password',
    'new-field':action !== 'update', 'role-field':action !== 'password',
    'disable-field':action === 'update'
  })) {
    $(field).hidden = !visible;
    $(field).querySelector('input,select').disabled = !visible;
  }
  $('role').value = person?.role || 'viewer';
  $('disable').checked = !!person?.disabled;
  $('remove').hidden = action !== 'update';
  $('fields').hidden = false;
  $('review').hidden = true;
  $('submit').textContent = 'Review change';
  // Native close restores the opener synchronously. A revoked session removes
  // that opener and explicitly moves focus to the sign-in form instead.
  dialog.showModal();
}
function review(action) {
  const role = $('role').value;
  const disabled = $('disable').checked;
  if (action === 'update' && role === target.role && disabled === target.disabled) {
    notice('problem','Choose a different role or change sign-in access.');
    return;
  }
  pending = action;
  const text = action === 'password' ? 'Change your password and end other sessions? This session will stay signed in.' :
    action === 'remove' ? 'Delete '+target.name+' and end their sessions? This cannot be undone.' :
    action === 'create' ? 'Create '+$('name').value.trim()+' as '+roleName(role)+'?' :
    'Update '+target.name+'?\nRole · '+roleName(role)+'\nSign-in · '+(disabled ? 'Disabled' : 'Enabled')+'\nTheir active sessions will end.';
  $('fields').hidden = true;
  $('review').hidden = false;
  $('review').textContent = text;
  notice('problem','');
  $('submit').textContent = action === 'remove' ? 'Confirm deletion' : 'Confirm change';
  $('cancel').focus();
}
$('remove').onclick = () => review('remove');
$('cancel').onclick = clearEditor;
dialog.oncancel = event => { event.preventDefault(); clearEditor(); };
$('editor').onsubmit = event => {
  event.preventDefault();
  if (!pending) return review(mode);
  try {
    const role = $('role').value;
    switch (pending) {
      case 'create': service.create({name:$('name').value, role, password:$('next').value}); break;
      case 'update': service.update(target.id,{role,disabled:$('disable').checked}); break;
      case 'remove': service.remove(target.id); break;
      case 'password':
        service.password({current:$('old').value, new:$('next').value});
        lastActivity = Date.now();
        break;
    }
    clearEditor();
    render(service.session());
    notice('notice','Account change saved.','good');
  } catch (error) {
    if (error.status === 401 || error.error === 'forbidden' || error.status === 503) return failure(error);
    pending = null;
    $('old').value = $('next').value = '';
    $('fields').hidden = false;
    $('review').hidden = true;
    $('submit').textContent = 'Review change';
    notice('problem',message(error));
    $('fields').querySelector('input:enabled,select:enabled').focus();
  }
};
