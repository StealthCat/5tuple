// Client for the local sign-in service (api/auth). No DOM, no storage. A result never carries a name or password that was sent.
const FlowSession = (() => {
  'use strict';
  const PATH = '/api/session', KINDS = { 400: 'invalid', 401: 'signed_out', 403: 'blocked', 413: 'invalid', 429: 'throttled', 502: 'unavailable', 503: 'unavailable', 504: 'timeout' };
  const time = v => typeof v === 'string' ? Date.parse(v) : NaN;
  function view(d) {
    const ok = d && typeof d.name === 'string' && ['viewer', 'admin'].includes(d.role) && Array.isArray(d.permissions) && Number.isFinite(time(d.idle_ends_utc)) && Number.isFinite(time(d.ends_utc));
    return ok ? { name: d.name, role: d.role, permissions: d.permissions.filter(p => typeof p === 'string'), idleEnds: time(d.idle_ends_utc), ends: time(d.ends_utc) } : null;
  }

  // Every call resolves to {ok: true, data} or {ok: false, kind, retryAfter}. It never rejects.
  function create({ fetch = (...a) => globalThis.fetch(...a), timeout = 15000 } = {}) {
    async function call(method, path, body, signal) {
      const late = AbortSignal.timeout(timeout), fail = (kind, retryAfter = null) => ({ ok: false, kind, retryAfter });
      try {
        const r = await fetch(path, { method, headers: body ? { 'Content-Type': 'application/json' } : {}, body: body ? JSON.stringify(body) : undefined,
          mode: 'same-origin', credentials: 'same-origin', cache: 'no-store', redirect: 'error', referrerPolicy: 'no-referrer', signal: signal ? AbortSignal.any([signal, late]) : late });
        if (!r.ok) {
          const wait = Number(r.headers.get('Retry-After'));
          return fail(Object.hasOwn(KINDS, r.status) ? KINDS[r.status] : 'broken', wait > 0 && wait < Infinity ? wait : null);
        }
        if (method === 'DELETE') return r.status === 204 ? { ok: true, data: null } : fail('broken');
        const data = view(await r.json());
        return data ? { ok: true, data } : fail('broken');
      } catch (e) {
        if (signal?.aborted) return fail('superseded');
        return fail(late.aborted ? 'timeout' : e instanceof SyntaxError ? 'broken' : 'offline');
      }
    }
    return {
      read: signal => call('GET', PATH, null, signal), // does not extend the session
      async signIn(name, password, signal) { const r = await call('POST', PATH, { name, password }, signal); return r.kind === 'signed_out' ? { ...r, kind: 'refused' } : r; },
      signOut: () => call('DELETE', PATH),
      activity: signal => call('POST', PATH + '/activity', null, signal) // only after a person did something
    };
  }
  return { create };
})();
if (typeof module !== 'undefined') module.exports = FlowSession;
