'use strict';
// The simulated alert service as HTTP answers, for tests in the real live shell. Synthetic.
const fixtures = require('./fixtures.js'), create = require('./mock.js').create;
const STATUS = { signed_out: 401, denied: 403, off: 404, changed: 409, maintenance: 409, throttled: 429, unavailable: 503, timeout: 504, invalid: 400 };
module.exports = role => {
  const mock = create(fixtures, { role }), ops = { '': 'alerts', '/actions': 'act', '/maintenance': 'maintain', '/preview': 'preview', '/rules': 'change' };
  return {
    mock, on: true,
    list: () => ({ ...structuredClone(fixtures.list) }),
    // service: {signedIn, now}. Without alerts there are no routes, for anyone.
    async answer(path, body, service) {
      if (!this.on) return [404];
      if (!service.signedIn) return [401, { error: 'sign_in_required' }];
      mock.set(service.now);
      const op = ops[path.slice('/api/alerts'.length)], r = op === 'alerts' ? await mock.alerts() : await mock[op](body);
      return r.ok ? [200, r.data] : [STATUS[r.kind], { error: r.kind }];
    }
  };
};
