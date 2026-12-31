// Each import is a transaction. Retain only the newest projected window and cadence.
const Sources = (() => {
  'use strict';
  const counts = 'datagrams rejected invalid missing_template templates options records ipv4 ipv6 vlan interfaces sampling octets'.split(' ');
  const maximum = 18446744073709551615n;
  const limit = 8 * 1024 * 1024;

  function parse(line) {
    const row = JSON.parse(line, (key, value, context) => {
      if (!counts.includes(key) || typeof value !== 'number') return value;
      if (Number.isSafeInteger(value)) return BigInt(value);
      if (/^[0-9]{1,20}$/.test(context?.source)) return BigInt(context.source);
      return null; // No exact digits available.
    });
    if (row?.schema !== 1 || !Number.isFinite(row.seconds) || row.seconds <= 0 ||
        typeof row.end_utc !== 'string' ||
        !/^\d{4}-\d\d-\d\dT\d\d:\d\d:[0-5]\d(?:\.\d+)?(?:Z|\+00:00)$/i.test(row.end_utc)) return null;
    const end = Date.parse(row.end_utc);
    if (!Number.isFinite(end) || new Date(end).toISOString().slice(0, 19) !== row.end_utc.slice(0, 19).toUpperCase()) return null;
    const window = { end, seconds: row.seconds };
    for (const key of counts) {
      if (typeof row[key] !== 'bigint' || row[key] < 0n || row[key] > maximum) return null;
      window[key] = row[key];
    }
    return window;
  }

  function read(text) {
    const durations = [];
    let latest;
    for (const [index, line] of text.split('\n').entries()) {
      if (!line.trim()) continue;
      let row;
      try { row = parse(line.trim()); } catch { /* Never display parser input. */ }
      if (!row) return { error: 'Check line ' + (index + 1) + ' for a complete summary v1 window.' };
      if (!latest || latest.end <= row.end) latest = row;
      durations.push(row.seconds);
    }
    if (!latest) return { error: 'The file contains no summary windows.' };
    durations.sort((a, b) => a - b);
    const middle = Math.floor(durations.length / 2);
    return { latest, count: durations.length, typical: durations[middle] };
  }

  // Titles, explanations, and the matching shared UI status.
  const states = {
    empty: ['No data yet', 'No summary windows have arrived. Check the selected source and wait for its next interval.', 'info'],
    idle: ['No datagrams', 'The collector reported an idle window. This alone cannot tell us whether the network was quiet or export stopped.', 'info'],
    pending: ['Waiting for a template', 'Messages referenced a template the collector did not have. Wait for a refresh and check the next window.', 'alert'],
    blocked: ['Sender rejected', 'All datagrams came from outside the allowed source. Ask the operator to verify the expected sender. This does not prove a firewall block.', 'alert'],
    stale: ['Stale source', 'The latest window is old. A saved file may be historical. Check its timestamp before treating it as current.', 'alert'],
    future: ['Check the clock', 'The window ends in the future. Verify the source clock before using these counts.', 'alert'],
    partial: ['Limited coverage', 'Some datagrams were rejected, invalid or missing a template. Decoded records may describe only part of the traffic.', 'alert'],
    waiting: ['No records decoded', 'Datagrams arrived without ordinary records. They may contain only templates or options.', 'info'],
    conflict: ['Inconsistent counts', 'These counts disagree. Check the summary producer before relying on this window.', 'alert'],
    healthy: ['Healthy data', 'The latest window contains decoded records with no reported datagram errors. Traffic lost before receipt is still unknown.', 'check']
  };

  function status(snapshot, now) {
    const w = snapshot.latest;
    if (!w) return 'empty';
    if (now - w.end > Math.max(120000, snapshot.typical * 3000)) return 'stale';
    if (w.end > now + 60000) return 'future';
    const accepted = w.datagrams - w.rejected;
    if (w.invalid + w.missing_template > accepted || (!accepted && w.records) ||
        w.sampling > w.records + w.options || ['ipv4','ipv6','vlan','interfaces'].some(k => w[k] > w.records)) return 'conflict';
    if (!w.datagrams) return 'idle';
    if (!accepted) return 'blocked';
    if (!w.records && w.missing_template) return 'pending';
    if (w.rejected || w.invalid || w.missing_template) return 'partial';
    return w.records ? 'healthy' : 'waiting';
  }

  function fixture(scenario, now) {
    if (scenario === 'empty') return {};
    const end = Math.floor(now / 60000) * 60000 - (scenario === 'stale' ? 3600000 : 0);
    const values = {
      blocked: { datagrams: 18, rejected: 18 },
      pending: { datagrams: 24, missing_template: 24 },
      healthy: { datagrams: 814, templates: 3, records: 28416, ipv4: 21312, ipv6: 5683, interfaces: 28416 },
      idle: {}
    };
    const row = Object.fromEntries(counts.map(key => [key, 0]));
    return read(JSON.stringify({ ...row, ...values[scenario === 'stale' ? 'healthy' : scenario],
      schema: 1, seconds: 60, end_utc: new Date(end).toISOString() }));
  }
  return { limit, read, status, states, fixture };
})();
if (typeof module !== 'undefined') module.exports = Sources;
