// The demo, or the live source that live.html loads first.
const FlowSource = typeof FlowLive === 'undefined' ? FlowDemo : FlowLive;
const startShell = () => {
  'use strict';
  const $ = id => document.getElementById(id);
  const now = FlowSource.now ?? FlowView.now;
  const { minute, pages, defaults, parse, link, formatter, wallTime, instant } = FlowView;
  const drawer = $('drawer'), picker = $('picker'), preset = $('preset'), zone = $('zone');
  const start = $('start'), end = $('end');
  let view, shownEnd, editingZone;

  for (const option of FlowView.zones) zone.add(new Option(option.replaceAll('_', ' '), option));
  const nav = document.querySelector('.fw-nav');
  for (const a of nav.children) drawer.querySelector('nav').append(a.cloneNode(true));

  function read() {
    const next = parse(location.hash);
    if (next.end > now()) return { ...next, end: null, minutes: defaults.minutes };
    return next;
  }

  function canonicalize() {
    view = read();
    const hash = link(view);
    if (location.search) {
      // file: cannot change its query via replaceState. Drop it with a clean navigation.
      location.replace(location.href.split(/[?#]/)[0] + hash);
      return false;
    }
    if (location.hash !== hash) history.replaceState(history.state, '', hash);
    return true;
  }

  function freshness() {
    if (!$('fresh')) return; // the live pages show the freshness of the stored data
    const stale = Date.now() - shownEnd * minute > 3 * minute;
    const label = stale ? 'Stale view' : 'Fresh view';
    if ($('fresh').textContent === label) return;
    $('fresh').className = 'fw-badge ' + (stale ? 'fw-warn' : 'fw-good');
    $('fresh').replaceChildren(FlowUI.icon(stale ? 'alert' : 'check'), label);
  }

  function render() {
    const live = view.end === null;
    shownEnd = view.end ?? now();
    const from = shownEnd - view.minutes;
    const title = pages[view.page];
    $('title').textContent = title;
    document.title = title + ' · 5Tuple';
    const fmt = formatter(view.zone, { day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit' });
    $('period').textContent = (live ? 'Live' : 'Paused') + ' · ' +
      fmt.formatRange(from * minute, shownEnd * minute) + ' · ' + view.zone.replaceAll('_', ' ');
    $('toggle').toggleAttribute('data-paused', !live);
    $('toggle').textContent = live ? 'Pause' : 'Resume';
    const choice = Array.from(preset.options).find(o => +o.value === view.minutes && !o.hasAttribute('data-duration'));
    $('duration').textContent = live && choice ? choice.text : FlowUI.format.duration(view.minutes * 60);
    for (const a of document.querySelectorAll('[data-page]')) {
      a.href = link({ ...view, page: a.dataset.page });
      if (a.closest('nav') && view.page === a.dataset.page) a.setAttribute('aria-current', 'page');
      else a.removeAttribute('aria-current');
    }
    FlowSource.draw(view, shownEnd);
    freshness();
  }

  function go(next, origin) {
    const drill = origin === $('drill');
    if (link(next) !== link(view)) {
      // A drill freezes the old viewport too, so Back recovers the exact spike.
      const previous = drill ? { ...view, end: shownEnd } : view;
      history.replaceState({ ...history.state, focus: drill ? 'drill' : origin === $('details') ? 'details' : 'title' }, '', link(previous));
      history.pushState(null, '', link(next));
    }
    view = next;
    render();
    $('announcement').textContent = pages[view.page] + '. ' + $('period').textContent;
    if (origin?.matches('a')) {
      window.scrollTo(0, 0);
      $('title').focus({ preventScroll: true });
    }
  }

  function restore() {
    if (!canonicalize()) return;
    const modal = document.querySelector('dialog[open]');
    const focus = history.state?.focus;
    const target = (['drill', 'details'].includes(focus) && $(focus)) || $('title');
    render();
    if (modal) {
      modal.addEventListener('close', () => target.focus(), { once: true });
      modal.close();
    } else target.focus();
  }
  window.addEventListener('popstate', restore);
  window.addEventListener('hashchange', () => {
    if (location.hash !== link(view)) restore();
  });

  $('skip').onclick = e => { e.preventDefault(); $('main').focus(); };
  function closeDrawer(action) {
    drawer.addEventListener('close', action, { once: true });
    drawer.close();
  }
  // In a wide window the button that opened the menu is hidden. Focus then goes to the same link in the header, or to this page's.
  // The dialog's own handler runs after this, so the button wins while it is visible, and a page that someone chose still gets the focus.
  let chosen;
  drawer.addEventListener('focusin', e => { chosen = e.target.dataset.page; });
  drawer.addEventListener('close', () => (nav.querySelector(`[data-page="${chosen}"]`) ?? nav.querySelector('[aria-current]'))?.focus());
  // The settings open from the menu or from the header, and the window can lose either button meanwhile.
  $('preferences').addEventListener('close', () => $($('menu').checkVisibility() ? 'menu' : 'settings').focus());
  $('mobile-settings').onclick = () => closeDrawer(() => FlowUI.openDialog($('preferences'), $('menu')));
  document.addEventListener('click', e => {
    const a = e.target.closest('a[data-page], #drill');
    if (!a || e.defaultPrevented || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey || e.button) return;
    e.preventDefault();
    const navigate = () => go(parse(a.hash), a);
    if (drawer.open) closeDrawer(navigate);
    else navigate();
  });

  $('toggle').onclick = () => go({ ...view, end: view.end === null ? shownEnd : null });
  $('reset').onclick = () => go({ ...defaults });
  // A repeated wall minute has two possible instants. Only reparse edited fields.
  const known = new Map();
  for (const input of [start, end]) {
    input.oninput = () => {
      known.delete(input);
      FlowUI.setError(input, '');
    };
  }
  function endpoint(input) {
    const value = known.get(input) ?? instant(input.value, editingZone);
    if (value === null) FlowUI.setError(input, 'Choose a unique, valid minute in this time zone.');
    return value;
  }
  function fields(from, to) {
    known.set(start, from);
    known.set(end, to);
    start.value = wallTime(from, zone.value);
    end.value = wallTime(to, zone.value);
  }
  function showCustom() {
    const custom = preset.value === 'custom';
    $('custom').hidden = !custom;
    $('hint').textContent = custom ? 'Custom ranges pause updates. Choose up to 30 days ending no later than now.'
      : 'Presets follow the latest completed minute.';
    FlowUI.setError(start, '');
    FlowUI.setError(end, '');
  }
  $('range').onclick = () => {
    editingZone = zone.value = view.zone;
    preset.querySelector('[data-duration]')?.remove();
    if (view.end === null && !Array.from(preset.options).some(o => +o.value === view.minutes)) {
      const following = new Option('Last ' + FlowUI.format.duration(view.minutes * 60), view.minutes);
      following.dataset.duration = '';
      preset.add(following, preset.lastElementChild);
    }
    preset.value = view.end === null ? String(view.minutes) : 'custom';
    fields(shownEnd - view.minutes, shownEnd);
    showCustom();
    FlowUI.openDialog(picker, $('range'));
  };
  preset.onchange = showCustom;
  zone.onchange = () => {
    if (preset.value === 'custom') {
      const a = endpoint(start), b = endpoint(end);
      if (a === null || b === null) {
        zone.value = editingZone;
        (a === null ? start : end).focus();
        return;
      }
      fields(a, b);
    } else {
      fields(shownEnd - Number(preset.value), shownEnd);
    }
    editingZone = zone.value;
    showCustom();
  };
  picker.querySelector('form').onsubmit = e => {
    e.preventDefault();
    const next = { ...view, zone: zone.value, minutes: +preset.value, end: null };
    if (preset.value === 'custom') {
      showCustom();
      const a = endpoint(start), b = endpoint(end);
      if (a !== null && b !== null) {
        if (b <= a) FlowUI.setError(end, 'End must be after start.');
        else if (b > now()) FlowUI.setError(end, 'End cannot be in the future.');
        else if (!FlowView.validRange(a, b)) FlowUI.setError(end, 'Choose up to 30 days within 2000–2099.');
      }
      const error = picker.querySelector('[aria-invalid]');
      if (error) { error.focus(); return; }
      next.minutes = b - a;
      next.end = b;
    }
    picker.close();
    go(next);
  };

  document.addEventListener('keydown', e => {
    if (!e.altKey || !e.shiftKey || e.ctrlKey || e.metaKey || e.repeat || e.isComposing ||
        e.target.isContentEditable || e.target.closest('input, select, textarea, [role="textbox"]') ||
        document.querySelector('dialog[open]')) return;
    const id = { KeyT: 'range', KeyP: 'toggle', KeyR: 'reset' }[e.code];
    if (id) { e.preventDefault(); $(id).click(); }
  });
  function tick() {
    if (view.end === null && shownEnd !== now()) render();
    else freshness();
  }
  if (!canonicalize()) return;
  document.querySelector('.controls').hidden = false; // live.html hides them until the service clock is known
  render();
  setInterval(tick, 1000);
  document.addEventListener('visibilitychange', tick);
};
if (FlowSource.start) FlowSource.start().then(startShell);
else startShell();
