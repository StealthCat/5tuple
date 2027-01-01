// Simulated alert service for tests and the preview. In memory, synthetic, no network. The real service and its role checks are in /features/alerts.
const AlertMock = (() => {
  'use strict';
  function create(seed, { role = 'admin' } = {}) {
    const data = { ...structuredClone(seed.list), previews: seed.previews };
    let now = Date.parse(seed.list.now_utc);
    const audit = [], state = { role, fail: null, delay: null, calls: [] };
    const actor = () => state.role === 'admin' ? '0'.repeat(31) + '1' : '0'.repeat(31) + '2';
    const iso = t => new Date(t).toISOString().replace('.000Z', 'Z');
    const no = kind => ({ ok: false, kind, retryAfter: null });
    const ok = () => ({ ok: true, data: {} });
    const log = (action, result, reason, target = '') => audit.push({ at_utc: iso(now), actor: actor(), action, result, reason, target });
    const halted = () => data.evaluation.state !== 'running' && !['state_unwritable', 'history_unavailable'].includes(data.evaluation.reason);
    const admin = () => state.role === 'admin';

    // Permission first, before the body is looked at. A denial never says whether the target exists.
    async function gate(name, signal, work) {
      state.calls.push(name);
      const fail = state.fail;
      if (state.delay) await state.delay;
      if (signal?.aborted) return no('superseded');
      if (fail) return no(fail);
      if (state.role === null) return no('signed_out');
      if (name !== 'alerts' && !admin()) { log(name, 'denied', 'not_permitted'); return no('denied'); }
      return structuredClone(work());
    }
    const find = body => data.incidents.find(x => x.id === body.id);
    const quiet = source => data.rules.some(r => r.source_id === source && Date.parse(r.quiet_until_utc) > now);

    return {
      audit, state, data,
      at: () => now, set: t => { now = t; },
      alerts: signal => gate('alerts', signal, () => ({ ok: true, data: { now_utc: iso(now), evaluated_through_utc: data.evaluated_through_utc, evaluation: data.evaluation, can: { triage: admin() && !halted(), rules: admin() && !halted() }, rules: data.rules, incidents: data.incidents } })),
      act: (body, signal) => gate('act', signal, () => {
        // Input never reaches the audit log, so an unknown action gets a fixed name.
        const name = ['acknowledge', 'snooze', 'unsnooze'].includes(body.action) ? body.action : 'act';
        const x = find(body), refuse = (kind, reason) => { log(name, 'refused', reason, x?.id); return no(kind); };
        if (!x || x.revision !== body.revision || x.phase === 'resolved') return refuse('changed', 'stale_revision');
        const until = Date.parse(body.until_utc);
        if (body.action === 'acknowledge') {
          if (quiet(x.source_id)) return refuse('maintenance', 'maintenance');
          if (x.phase !== 'active') return refuse('changed', 'not_active');
          x.phase = 'acknowledged';
          x.timeline.push({ at_utc: iso(now), to: 'acknowledged', reason: 'operator acknowledged', evidence: x.timeline.at(-1).evidence });
        } else if (body.action === 'snooze') {
          if (!(until > now && until <= now + 864e5)) return refuse('invalid', 'invalid_time');
          x.snoozed_until_utc = iso(until);
        } else if (body.action === 'unsnooze') x.snoozed_until_utc = null;
        else return refuse('invalid', 'invalid_action');
        x.revision++;
        log(name, 'ok', '', x.id);
        return ok();
      }),
      maintain: (body, signal) => gate('maintain', signal, () => {
        const rules = data.rules.filter(r => r.source_id === body.source_id), until = body.until_utc === null ? null : Date.parse(body.until_utc);
        if (!rules.length || until !== null && !(until > now && until <= now + 864e5)) { log('maintain', 'refused', 'invalid_request'); return no('invalid'); }
        if (rules[0].maintenance_revision !== body.revision) { log('maintain', 'refused', 'stale_revision', body.source_id); return no('changed'); }
        for (const r of rules) {
          r.maintenance_revision++;
          r.quiet_until_utc = until && iso(until);
          r.reason = until ? 'planned quiet period' : 'waiting for input';
          if (r.phase === 'pending') r.phase = 'resolved';
        }
        log('maintain', 'ok', until ? 'started' : 'ended', body.source_id);
        return ok();
      }),
      preview: (body, signal) => gate('preview', signal, () => {
        const key = JSON.stringify([body.rule_id, body.threshold, body.hold_seconds]);
        return Object.hasOwn(data.previews, key) ? { ok: true, data: data.previews[key] } : no('invalid');
      }),
      change: (body, signal) => gate('change', signal, () => {
        const r = data.rules.find(r => r.id === body.rule_id), p = data.previews[JSON.stringify([body.rule_id, body.threshold, body.hold_seconds])];
        if (!r || !p) { log('change', 'refused', 'invalid_request'); return no('invalid'); }
        if (r.revision !== body.revision) { log('change', 'refused', 'stale_revision', r.id); return no('changed'); }
        // A new policy starts a new evaluator, so nothing carries over.
        for (const x of data.incidents) if (x.rule_id === r.id && x.phase !== 'resolved') {
          Object.assign(x, { phase: 'resolved', resolved_utc: iso(now), snoozed_until_utc: null, revision: x.revision + 1 });
          x.timeline.push({ at_utc: iso(now), to: 'resolved', reason: 'limits changed', evidence: null });
        }
        Object.assign(r, { limits: p.limits, revision: r.revision + 1, phase: 'resolved', reason: 'waiting for input' });
        log('change', 'ok', '', r.id);
        return ok();
      })
    };
  }
  return { create };
})();
if (typeof module !== 'undefined') module.exports = AlertMock;
