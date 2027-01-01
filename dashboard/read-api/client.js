// Read API v1 client. No DOM, no storage. Errors never carry a request, a response or an address.
const FlowApi = (() => {
  'use strict';
  const KINDS = { 401: 'signed_out', 403: 'denied', 410: 'expired', 429: 'throttled', 503: 'unavailable', 504: 'timeout' };
  // The paths are fixed, so a page can only ever ask its own origin.
  const PATHS = { status: '/api/v1/status', windows: '/api/v1/windows/query', rankings: '/api/v1/rankings/query', flows: '/api/v1/flows/query', entities: '/api/v1/entities/query' };

  // Every call resolves to {ok: true, data} or {ok: false, kind, retryAfter}. It never rejects.
  function create({ fetch = (...a) => globalThis.fetch(...a), timeout = 15000 } = {}) {
    async function call(op, body, signal) {
      const late = AbortSignal.timeout(timeout);
      const fail = (kind, retryAfter = null) => ({ ok: false, kind, retryAfter });
      try {
        const r = await fetch(PATHS[op], {
          method: body ? 'POST' : 'GET', headers: body ? { 'Content-Type': 'application/json' } : {}, body: body ? JSON.stringify(body) : undefined,
          mode: 'same-origin', credentials: 'same-origin', cache: 'no-store', redirect: 'error', referrerPolicy: 'no-referrer',
          signal: signal ? AbortSignal.any([signal, late]) : late
        });
        if (!r.ok) {
          const wait = Number(r.headers.get('Retry-After'));
          return fail(Object.hasOwn(KINDS, r.status) ? KINDS[r.status] : 'broken', wait > 0 && wait < Infinity ? wait : null);
        }
        const data = await r.json();
        return data && typeof data === 'object' ? { ok: true, data } : fail('broken');
      } catch (e) {
        if (signal?.aborted) return fail('superseded');
        return fail(late.aborted ? 'timeout' : e instanceof SyntaxError ? 'broken' : 'offline');
      }
    }
    return Object.fromEntries(Object.keys(PATHS).map(op => [op, op === 'status' ? signal => call(op, null, signal) : (body, signal) => call(op, body, signal)]));
  }

  /* Runs one job at a time. Starting another cancels the last, and nothing the old one still does counts:
     job(signal, still) must check still() after every wait before it shows anything. */
  function latest() {
    let current = null;
    return {
      run(job) {
        current?.abort();
        const mine = current = new AbortController();
        const still = () => current === mine;
        return Promise.resolve(job(mine.signal, still)).finally(() => { if (still()) current = null; });
      },
      stop() { current?.abort(); current = null; },
      get busy() { return current !== null; }
    };
  }

  // The server's clock, carried forward by elapsed time. The browser's own clock is never read.
  function clock(ticks = () => performance.now()) {
    let base = null, at = 0;
    return {
      set(utc) { const t = Date.parse(utc); if (Number.isFinite(t)) { base = t; at = ticks(); } },
      now: () => base === null ? null : base + (ticks() - at)
    };
  }
  return { create, latest, clock };
})();
if (typeof module !== 'undefined') module.exports = FlowApi;
