// 5Tuple interface behavior. Load in <head> without defer so the saved theme applies before first paint.
var FlowUI = (function () {
  'use strict';

  // --- Formatting. Unknown is never shown as zero. ---
  var UNKNOWN = 'Unknown';
  function known(n) { return typeof n === 'bigint' || (typeof n === 'number' && isFinite(n)); }
  function plain(n, digits) { return n.toLocaleString('en-US', { maximumFractionDigits: digits }); }
  var format = {
    count: function (n) { return known(n) ? plain(n, 0) : UNKNOWN; },
    rate: function (n) {
      if (!known(n)) return UNKNOWN;
      return (n > 0 && n < 0.01 ? '<0.01' : plain(n, 2)) + ' records/s';
    },
    // Reported octets as decimal units. Never add "per second": this is not bandwidth.
    bytes: function (n) {
      if (!known(n)) return UNKNOWN;
      var units = ['B', 'kB', 'MB', 'GB', 'TB', 'PB', 'EB'], i = 0, v = Number(n);
      // 999.95 would round up to "1,000", so move to the next unit first.
      while (v >= (i ? 999.95 : 1000) && i < units.length - 1) { v /= 1000; i++; }
      return plain(v, i ? 1 : 0) + ' ' + units[i];
    },
    percent: function (part, whole) {
      if (!known(part) || !known(whole) || Number(whole) === 0) return 'Not measurable';
      var p = 100 * Number(part) / Number(whole);
      if (p > 0 && p < 0.1) return '<0.1%';
      if (p < 100 && p > 99.9) return '>99.9%';
      return plain(p, 1) + '%';
    },
    duration: function (seconds) {
      if (!known(seconds) || seconds < 0) return UNKNOWN;
      if (seconds < 59.95) return plain(seconds, 1) + ' s';
      var s = Math.round(seconds), d = Math.floor(s / 86400), h = Math.floor(s % 86400 / 3600), m = Math.floor(s % 3600 / 60);
      return [[d, 'd'], [h, 'h'], [m, 'min'], [s % 60, 's']].filter(function (x) { return x[0]; }).slice(0, 2)
        .map(function (x) { return x[0] + ' ' + x[1]; }).join(' ');
    },
    time: function (ms) {
      var d = new Date(ms);
      return ms === null || isNaN(d) ? UNKNOWN : d.toISOString().slice(0, 19).replace('T', ' ') + ' UTC';
    }
  };
  if (typeof document === 'undefined') return { format: format };

  function installTheme() {
    var key = 'flowwatch.theme';
    // Preserve the existing dark control value and saved choices. Dark now means Navy.
    var choices = { dark: 'Navy', oxblood: 'Oxblood', light: 'Light', system: 'System' };
    function clean(value) {
      return Object.hasOwn(choices, value) ? value : 'dark';
    }
    function saved() {
      try { return clean(localStorage.getItem(key)); } catch { return 'dark'; }
    }
    function apply(value) {
      document.documentElement.dataset.theme = value;
      document.querySelectorAll('[data-fw-theme]').forEach(function (select) { select.value = value; });
    }
    function setTheme(value) {
      value = clean(value);
      // An explicit System selection must survive reloads. No key means Navy.
      try { localStorage.setItem(key, value); } catch { /* Keep the in-page choice. */ }
      apply(value);
    }
    apply(saved());
    document.addEventListener('DOMContentLoaded', function () {
      document.querySelectorAll('[data-fw-theme]').forEach(function (select) {
        select.replaceChildren(...Object.entries(choices).map(function ([id, label]) {
          return new Option(label, id);
        }));
      });
      apply(saved());
    });
    document.addEventListener('change', function (event) {
      if (event.target.matches('[data-fw-theme]')) setTheme(event.target.value);
    });
    addEventListener('storage', function (event) {
      if (event.key === key || event.key === null) apply(saved());
    });
    return setTheme;
  }
  var setTheme = installTheme();

  // --- Icons: 24-unit grid, always decorative. Put the meaning in text beside them. ---
  var ICONS = {
    check: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18M8 12l3 3 5-6',
    alert: 'M12 4 2.5 20h19zM12 10v4M12 17v.01',
    error: 'M8 3h8l5 5v8l-5 5H8l-5-5V8zM9 9l6 6M15 9l-6 6',
    info: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18M12 11v5M12 8v.01',
    clock: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18M12 7v5l3 2',
    close: 'M6 6l12 12M18 6 6 18',
    arrow: 'M5 12h14M13 6l6 6-6 6',
    file: 'M6 3h8l4 4v14H6zM14 3v4h4'
  };
  function icon(name) {
    var NS = 'http://www.w3.org/2000/svg', s = document.createElementNS(NS, 'svg'), p = document.createElementNS(NS, 'path');
    if (!ICONS[name]) throw new Error('Unknown icon: ' + name);
    s.setAttribute('class', 'fw-icon'); s.setAttribute('viewBox', '0 0 24 24'); s.setAttribute('aria-hidden', 'true');
    p.setAttribute('d', ICONS[name]); s.append(p);
    return s;
  }

  // --- Dialogs. The browser traps focus and handles Escape; we guarantee where focus goes after. ---
  var fallbacks = new WeakMap(), closing = new WeakMap();
  // Names a function that finds where focus goes when the opener cannot take it.
  function setFallback(dialog, find) { fallbacks.set(dialog, find); }
  function holdsFocus(target) {
    return !!target && target !== document.body && target === document.activeElement &&
      !target.matches(':disabled') && target.checkVisibility({ checkVisibilityCSS: true });
  }
  function takesFocus(target) {
    if (target) target.focus();
    return holdsFocus(target);
  }
  function openDialog(dialog, opener) {
    if (dialog.open) return;
    var before = document.activeElement;
    opener = opener || before;
    // One decision for each close, also if the dialog opened again before the browser reported the last close.
    dialog.removeEventListener('close', closing.get(dialog));
    function decide() {
      if (dialog.open) return;
      dialog.removeEventListener('close', decide);
      // The browser has already put focus back where it was before the dialog. A key pressed since then may have moved it on.
      var now = document.activeElement;
      if (now !== before && holdsFocus(now)) return;
      var find = fallbacks.get(dialog);
      if (takesFocus(opener) || (find && takesFocus(find()))) return;
      var main = document.querySelector('main');
      if (main) { main.tabIndex = -1; main.focus(); }
    }
    closing.set(dialog, decide);
    dialog.addEventListener('close', decide);
    dialog.showModal();
  }

  // Busy buttons keep focus, which the disabled attribute would drop.
  function setBusy(button, busy, label) {
    var text = button.querySelector('[data-fw-label]') || button;
    if (busy && button.dataset.fwIdle === undefined) {
      button.dataset.fwIdle = text.textContent;
      if (label) text.textContent = label;
    } else if (!busy && button.dataset.fwIdle !== undefined) {
      text.textContent = button.dataset.fwIdle;
      delete button.dataset.fwIdle;
    }
    ['aria-busy', 'aria-disabled'].forEach(function (a) { if (busy) button.setAttribute(a, 'true'); else button.removeAttribute(a); });
  }

  // Sets or clears a field's error and ties it to the input for screen readers.
  function setError(input, message) {
    var id = input.id + '-error', old = document.getElementById(id);
    var ids = (input.getAttribute('aria-describedby') || '').split(/\s+/).filter(function (x) { return x && x !== id; });
    if (old) old.remove();
    if (message) {
      var p = document.createElement('p');
      p.className = 'fw-field__error'; p.id = id;
      p.append(icon('error'), message);
      input.after(p);
      input.setAttribute('aria-invalid', 'true');
      ids.push(id);
    } else input.removeAttribute('aria-invalid');
    if (ids.length) input.setAttribute('aria-describedby', ids.join(' ')); else input.removeAttribute('aria-describedby');
  }

  document.addEventListener('click', function (e) {
    var t = e.target.closest ? e.target : e.target.parentElement;
    var off = t.closest('[aria-disabled="true"]');
    if (off) { e.preventDefault(); e.stopImmediatePropagation(); return; }
    var open = t.closest('[data-fw-open]'), close = t.closest('[data-fw-close]');
    if (open) openDialog(document.getElementById(open.dataset.fwOpen), open);
    else if (close) close.closest('dialog').close();
  }, true);
  document.addEventListener('DOMContentLoaded', function () {
    document.querySelectorAll('[data-fw-icon]').forEach(function (n) { n.replaceWith(icon(n.dataset.fwIcon)); });
  });

  return { format: format, setTheme: setTheme, icon: icon, openDialog: openDialog, setFallback: setFallback, setBusy: setBusy, setError: setError };
})();
if (typeof module !== 'undefined') module.exports = FlowUI;
