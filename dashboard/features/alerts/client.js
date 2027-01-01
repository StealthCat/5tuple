// Client for the alert routes. Same results as FlowApi: {ok: true, data} or {ok: false, kind, retryAfter}. It never rejects.
// 'off': the service runs without alerts, so it has no such routes.
const AlertClient = (() => {
  'use strict';
  const KINDS = { 400: 'invalid', 401: 'signed_out', 403: 'denied', 404: 'off', 429: 'throttled', 503: 'unavailable', 504: 'timeout' };
  function create({ fetch = (...a) => globalThis.fetch(...a), timeout = 15000 } = {}) {
    async function call(path, body, signal) {
      const late = AbortSignal.timeout(timeout), fail = (kind, retryAfter = null) => ({ ok: false, kind, retryAfter });
      try {
        const r = await fetch('/api/alerts' + path, {
          method: body ? 'POST' : 'GET', headers: body ? { 'Content-Type': 'application/json' } : {}, body: body ? JSON.stringify(body) : undefined,
          mode: 'same-origin', credentials: 'same-origin', cache: 'no-store', redirect: 'error', referrerPolicy: 'no-referrer', signal: signal ? AbortSignal.any([signal, late]) : late
        });
        if (r.ok) { const data = await r.json(); return data && typeof data === 'object' ? { ok: true, data } : fail('broken'); }
        if (r.status === 409) return fail((await r.json()).error === 'maintenance' ? 'maintenance' : 'changed');
        const wait = Number(r.headers.get('Retry-After'));
        return fail(Object.hasOwn(KINDS, r.status) ? KINDS[r.status] : 'broken', wait > 0 && wait < Infinity ? wait : null);
      } catch (e) {
        if (signal?.aborted) return fail('superseded');
        return fail(late.aborted ? 'timeout' : e instanceof SyntaxError ? 'broken' : 'offline');
      }
    }
    return {
      alerts: signal => call('', null, signal), act: (b, s) => call('/actions', b, s), maintain: (b, s) => call('/maintenance', b, s),
      preview: (b, s) => call('/preview', b, s), change: (b, s) => call('/rules', b, s)
    };
  }
  return { create };
})();
if (typeof module !== 'undefined') module.exports = AlertClient;
