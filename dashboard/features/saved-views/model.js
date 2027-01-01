// Compare equal elapsed periods. Local clocks can skip or repeat a minute.
const SavedModel = (() => {
  'use strict';
  const id = /^[a-f0-9]{32}$/;
  function link(key) {
    if (!id.test(key)) throw Error('Invalid link');
    return '#saved=' + key;
  }
  function handle(hash) {
    return /^#saved=([a-f0-9]{32})$/.exec(hash)?.[1] ?? null;
  }
  const columns = ['observed_utc', 'src_addr', 'dst_addr', 'protocol', 'src_port', 'dst_port',
    'bytes_delta', 'packets_delta', 'direction', 'family', 'ingress_vlan', 'egress_vlan',
    'ingress_interface', 'egress_interface'];
  function compatible(view) {
    return view?.version === 1 && typeof view.name === 'string' && view.name.trim().length > 0 &&
      Number.isInteger(view.minutes) && view.minutes >= 1 && view.minutes <= 1440 &&
      (view.end_utc === null || (typeof view.end_utc === 'string' && Date.parse(view.end_utc) % 60000 === 0)) &&
      Array.isArray(view.columns) && view.columns.length > 0 && view.columns.every(k => columns.includes(k)) &&
      new Set(view.columns).size === view.columns.length;
  }
  function periods(view, now) {
    const end = view.end_utc === null ? Math.floor(Date.parse(now) / 60000) * 60000 : Date.parse(view.end_utc);
    if (!compatible(view) || !(end <= Date.parse(now))) throw Error('Invalid period');
    const duration = view.minutes * 60000;
    return [end, end - duration].map(to => ({
      from_utc: new Date(to - duration).toISOString(), to_utc: new Date(to).toISOString()
    }));
  }

  function compare(current, prior) {
    const complete = p => p?.coverage?.state === 'complete' && !p.coverage.gaps?.length &&
      !p.coverage.gaps_truncated && !p.coverage.reasons?.length && /^\d+$/.test(p.totals?.records);
    if (![current, prior].every(complete)) return { warning: 'Incomplete coverage. Missing windows cannot be counted as zero.' };
    const now = BigInt(current.totals.records), before = BigInt(prior.totals.records);
    const base = { current: now, prior: before };
    const [a, b] = [current, prior].map(p => p.sampling?.state);
    if ((now && before && a !== b) || [a, b].includes('mixed'))
      return { ...base, warning: 'Sampling changed or is mixed. Changes are withheld.' };
    if (![a, b].every(state => ['reported', 'unresolved', 'none'].includes(state)))
      return { ...base, warning: 'Sampling evidence unavailable.' };
    const delta = now - before;
    // Hundredths of one percent. Round magnitude before restoring the sign.
    const magnitude = delta < 0n ? -delta : delta;
    const points = before ? (magnitude * 10000n + before / 2n) / before : null;
    const relative = points === null ? null :
      (delta < 0n ? '−' : delta > 0n ? '+' : '') + points / 100n + '.' + String(points % 100n).padStart(2, '0') + '%';
    return { ...base, delta, relative, note: a === 'reported' || b === 'reported' ?
      'Sampled observations only. Equal sampling rates cannot be verified.' : 'Observed counts only. Sampling rates are unknown.' };
  }
  return { compatible, periods, compare, link, handle, columns };
})();
if (typeof module !== 'undefined') module.exports = SavedModel;
