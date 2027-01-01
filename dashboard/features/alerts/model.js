// Alert inbox rules. No DOM, no network, no storage.
const AlertModel = (() => {
  'use strict';
  const MINUTE = 60000, STALE = 180000;
  const defaults = { show: 'open', severity: 'all', source: 'all' };
  const KIND = { stall: 'Input stopped', decode: 'Decoding problems', volume: 'Unusual volume' };
  const ms = utc => utc === null || utc === undefined ? null : Date.parse(utc);

  // Snoozes end by the server's clock, without waiting for a new answer.
  const snoozed = (x, now) => x.phase !== 'resolved' && ms(x.snoozed_until_utc) > now;
  function status(x, now) {
    if (x.phase === 'resolved') return 'resolved';
    if (snoozed(x, now)) return 'snoozed';
    return x.phase === 'acknowledged' ? 'acknowledged' : 'active';
  }

  // One row per incident id, newest revision. Later incidents of a rule stay separate.
  function dedupe(list) {
    const best = new Map();
    for (const x of list) if (!best.has(x.id) || best.get(x.id).revision < x.revision) best.set(x.id, x);
    return [...best.values()];
  }

  const shown = { open: s => s !== 'resolved', active: s => s === 'active', acknowledged: s => s === 'acknowledged', snoozed: s => s === 'snoozed', resolved: s => s === 'resolved', all: () => true };
  const order = { active: 0, acknowledged: 1, snoozed: 2, resolved: 3 }, weight = { critical: 0, warning: 1 };
  // range is {from, to} in ms. An incident counts when any part of it overlaps the range.
  function select(list, filters, range, now) {
    const match = list.filter(x => shown[filters.show](status(x, now)) && (filters.severity === 'all' || x.severity === filters.severity) &&
      (filters.source === 'all' || x.source_id === filters.source));
    const rows = match.filter(x => ms(x.started_utc) < range.to && (ms(x.resolved_utc) ?? Infinity) > range.from);
    rows.sort((a, b) => order[status(a, now)] - order[status(b, now)] || weight[a.severity] - weight[b.severity] || ms(b.opened_utc) - ms(a.opened_utc) || (a.id < b.id ? -1 : 1));
    return { rows, outside: match.filter(x => !rows.includes(x) && x.phase !== 'resolved').length };
  }

  // A rule without recent input is not healthy, whatever its last reason says.
  const REASONS = {
    'planned quiet period': 'Paused for maintenance', 'discontinuous coverage': 'Coverage was interrupted', 'unreliable counters': 'Counters contradict each other',
    'no accepted datagrams': 'No accepted datagrams to judge', 'unknown sampling': 'Sampling is unknown, so volume cannot be compared',
    'incomplete decoding': 'Decoding is incomplete, so volume cannot be compared', 'no decoded records': 'No decoded records to compare',
    'sampling changed': 'Sampling changed. Collecting new history', 'insufficient history': 'Not enough history yet', 'waiting for input': 'Waiting for the first data',
    'limits need confirmation': 'The configured limits changed, and other limits had been set here. An administrator has to choose, using “Try limits”'
  };
  // Why the service evaluates nothing. Each text says what to do, and none of it is about the network.
  const SUSPENDED = {
    state_missing: 'There is no saved alert state. The operator has to restore it or create a new one.', state_damaged: 'The saved alert state is damaged. The operator has to restore it or create a new one.',
    state_incompatible: 'The saved alert state does not fit this version or its rules. The operator has to check both.', state_unsafe: 'Other accounts on the server could change the saved alert state. The operator has to correct its access rights.',
    state_in_use: 'Another process is using the saved alert state. The operator has to stop one of them.', state_ahead: 'The saved alert state is from a later time than the server clock. The operator has to check the clock.',
    state_replaced: 'Someone changed the saved alert state while it was in use. The operator has to check it and restart the service.', state_unconfirmed: 'The disk did not confirm the last save. The operator has to check the disk and restart the service.',
    state_unwritable: 'The alert state cannot be saved, so nothing can be changed either. The operator has to check the disk.', history_unavailable: 'The stored history cannot be read.'
  };
  // These two end by themselves. All others need a restart, and until then nobody can change anything.
  const locked = data => data.evaluation.state !== 'running' && !['state_unwritable', 'history_unavailable'].includes(data.evaluation.reason);
  const suspended = data => data.evaluation.state === 'running' ? null : (Object.hasOwn(SUSPENDED, data.evaluation.reason) ? SUSPENDED[data.evaluation.reason] : 'The service gave no known reason.');
  function rule(r, now, halted = false) {
    if (halted) return { state: 'blocked', text: 'Not checked at the moment' };
    if (r.phase === 'disabled') return { state: 'off', text: 'Turned off' };
    if (ms(r.quiet_until_utc) > now) return { state: 'maintenance', text: REASONS['planned quiet period'] };
    if (Object.hasOwn(REASONS, r.reason)) return { state: 'blocked', text: REASONS[r.reason] };
    if (r.kind !== 'stall' && now - ms(r.last_input_utc) > STALE) return { state: 'blocked', text: 'No recent data, so this rule cannot judge' };
    if (r.phase === 'pending') return { state: 'watching', text: 'Limit reached. Waiting to see if it lasts' };
    if (r.phase !== 'resolved') return { state: 'open', text: 'Judging now' };
    return { state: 'watching', text: r.reason === 'cooldown' ? 'Cooling down after an alert' : 'Within limits' };
  }
  const stale = (data, now) => data.evaluated_through_utc === null || now - ms(data.evaluated_through_utc) > STALE;

  /* The period worth opening: the whole incident with five minutes either side, as whole minutes inside retention.
     Gives null when nothing of it is still stored. */
  function pivot(x, now, retention = 30 * 1440) {
    const last = Math.floor(now / MINUTE), first = last - retention + 1, context = 5;
    const from = Math.max(first, Math.floor(ms(x.started_utc) / MINUTE) - context);
    const end = Math.min(last, x.resolved_utc ? Math.ceil(ms(x.resolved_utc) / MINUTE) + context : last);
    // Volume belongs with traffic. Stalls and decoding belong with collection. Neither needs detail access.
    return end > from ? { page: x.kind === 'volume' ? 'overview' : 'collector', minutes: end - from, end } : null;
  }

  const multiple = v => v.toLocaleString('en-US', { maximumFractionDigits: 1 }) + '×';
  const value = (kind, v, format) => kind === 'stall' ? format.duration(v) : kind === 'decode' ? format.percent(v, 1) : multiple(v);
  const limit = (kind, l, format) => (kind === 'stall' ? 'No input for ' : kind === 'decode' ? 'Problems in at least ' : 'At least ') + value(kind, l.threshold, format) +
    (kind === 'decode' ? ' of datagrams' : kind === 'volume' ? ' the usual records/s' : '') + (l.hold_seconds ? ', lasting ' + format.duration(l.hold_seconds) : ', at once');
  // The measurement that opened the incident. Later transitions, such as an acknowledgment, do not replace it.
  const opening = x => x.timeline.find(t => t.to === 'active')?.evidence ?? null; // null once it has expired

  return { defaults, KIND, REASONS, SUSPENDED, suspended, locked, MINUTE, ms, status, dedupe, select, rule, stale, pivot, value, limit, opening };
})();
if (typeof module !== 'undefined') module.exports = AlertModel;
