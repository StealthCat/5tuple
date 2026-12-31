// Only these four values can cross the URL boundary. Times are whole UTC minutes.
const FlowView = (() => {
  'use strict';
  const minute = 60000;
  const limit = 30 * 1440;
  const pages = { overview: 'Network overview', investigate: 'Investigation', collector: 'Collector health' };
  const zones = ['UTC', 'Local', ...Intl.supportedValuesOf('timeZone').filter(z => z !== 'UTC')];
  const defaults = { page: 'overview', minutes: 60, zone: 'UTC', end: null };
  const now = () => Math.floor(Date.now() / minute);
  const validRange = (start, end) => Number.isInteger(start) && Number.isInteger(end)
    && start >= Date.UTC(2000, 0, 1) / minute && end < Date.UTC(2100, 0, 1) / minute
    && end > start && end - start <= limit;

  function parse(hash) {
    const params = new URLSearchParams(hash.replace(/^#/, ''));
    const single = key => params.getAll(key).length === 1 ? params.get(key) : null;
    const page = single('page'), zone = single('zone');
    const view = {
      ...defaults,
      page: Object.hasOwn(pages, page) ? page : defaults.page,
      zone: zones.includes(zone) ? zone : defaults.zone
    };
    const duration = single('minutes'), end = single('end');
    if (!/^[1-9]\d{0,4}$/.test(duration) || +duration > limit) return view;
    if (params.has('end')) {
      if (!/^\d{8}$/.test(end) || !validRange(+end - +duration, +end)) return view;
      view.end = +end;
    }
    view.minutes = +duration;
    return view;
  }

  function link({ page, zone, minutes, end }) {
    const params = new URLSearchParams({ page, minutes, zone });
    if (end !== null) params.set('end', end);
    return '#' + params;
  }

  function formatter(zone, options) {
    return new Intl.DateTimeFormat('en-GB', {
      timeZone: zone === 'Local' ? undefined : zone,
      hourCycle: 'h23', ...options
    });
  }

  // Interpret a datetime-local value in the selected zone, independent of the host.
  function wallTime(value, zone) {
    const parts = formatter(zone, {
      year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit'
    }).formatToParts(value * minute);
    const p = Object.fromEntries(parts.map(({ type, value }) => [type, value]));
    return p.year + '-' + p.month + '-' + p.day + 'T' + p.hour + ':' + p.minute;
  }

  function instant(text, zone) {
    if (!/^20\d\d-\d\d-\d\dT\d\d:\d\d$/.test(text)) return null;
    const naive = Date.parse(text + 'Z') / minute;
    if (!Number.isInteger(naive)) return null;
    // Try offsets on both sides of a daylight-saving transition. Reject skipped
    // and repeated local minutes instead of silently choosing the wrong instant.
    const matches = new Set();
    for (const probe of [naive - 1440, naive, naive + 1440]) {
      const offset = Date.parse(wallTime(probe, zone) + 'Z') / minute - probe;
      const candidate = naive - offset;
      if (wallTime(candidate, zone) === text) matches.add(candidate);
    }
    return matches.size === 1 ? [...matches][0] : null;
  }

  return { minute, pages, zones, defaults, now, validRange, parse, link, formatter, wallTime, instant };
})();
if (typeof module !== 'undefined') module.exports = FlowView;
