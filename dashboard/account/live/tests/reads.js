'use strict';
// Synthetic read answers for the real live shell, from the fixtures of its pages.
const collector = require('../../../pages/health/tests/fixtures.js'), { status, flows } = require('../../../pages/flows/tests/fixtures.json'), recorded = require('../../../pages/overview/tests/answers.json');
const ranking = dimension => { const key = Object.keys(recorded.answers).find(k => k.startsWith('healthy rankings/query') && JSON.parse(k.slice(23)).dimension === dimension); return JSON.parse(recorded.bodies[recorded.answers[key][1]]); };
module.exports = (path, body, now) => {
  const op = path.slice('/api/v1/'.length);
  if (op === 'status') return { ...collector.status('recovered', now), capabilities: status.capabilities, limits: status.limits, retention: status.retention };
  if (op === 'flows/query') return { ...flows, range: body.range };
  if (op === 'rankings/query') return { ...ranking(body.dimension), range: body.range };
  return collector.build('recovered', { from: Date.parse(body.range.from_utc), to: Date.parse(body.range.to_utc), bucket: body.bucket_seconds, now, source: body.source_id });
};
