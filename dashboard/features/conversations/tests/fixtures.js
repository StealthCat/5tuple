'use strict';
const Fixtures = (() => {
  const focus = '192.0.2.14',
    peer = '198.51.100.42';
  const source_id = '0'.repeat(31) + '1';
  const range = { from_utc: '2026-12-01T13:00:00.000000001Z', to_utc: '2026-12-01T14:00:00Z' };
  function row(id, patch = {}, reverse = false, at = '2026-12-01T13:01:00Z') {
    const socket = reverse
      ? { src_addr: peer, dst_addr: focus, src_port: 443, dst_port: 49152 }
      : { src_addr: focus, dst_addr: peer, src_port: 49152, dst_port: 443 };
    return {
      id: 'fixture-' + id,
      observed_utc: at,
      received_utc: '2026-12-01T14:01:00Z',
      observed_from: 'end',
      source_id,
      flow: {
        family: 4,
        ...socket,
        end_utc: at,
        protocol: 6,
        bytes_delta: '100',
        packets_delta: '1',
        ...patch
      }
    };
  }
  function input(rows, extra = {}) {
    return { rows, range, focus, coverage: { state: 'complete' }, next_cursor: null, ...extra };
  }
  function mixed() {
    return input(
      [
        row('a', {
          bytes_delta: '18446744073709551615',
          sampling: { source: 'record', legacy_interval: 50 }
        }),
        row('b', { bytes_delta: '2' }, true),
        row('c', { bytes_delta: 'unknown', packets_delta: 'unsupported' }, true),
        row('d', { src_port: 0 }),
        row('e', { protocol: 17 }, true),
        row('f', { nat_evidence: 'post_translation_fields' }, true),
        row('g', { dst_addr: '203.0.113.7', dst_port: 53, protocol: 17, bytes_delta: '0' }),
        row('h', { dst_addr: '203.0.113.8', dst_port: 53, protocol: 17, bytes_delta: 'unsupported' }),
        row('i', { src_addr: '203.0.113.9' }, true),
        row('j', { dst_addr: '203.0.113.10', dst_port: 22 }),
        row('k', { dst_addr: '203.0.113.11', dst_port: 123 }),
        row('l', { dst_addr: '203.0.113.12', dst_port: 123 }),
        row('m', { dst_addr: '203.0.113.13', dst_port: 22 })
      ],
      { coverage: { state: 'partial' } }
    );
  }
  function many(n = 4096) {
    return input(
      Array.from({ length: n }, (_, i) =>
        row('many-' + i, {
          dst_addr: '198.18.' + Math.floor(i / 256) + '.' + (i % 256),
          bytes_delta: String(i % 127)
        })
      )
    );
  }
  const empty = () => input([], { coverage: { state: 'none' } });
  const partial = () =>
    input(
      [row('only', { bytes_delta: 'unknown', packets_delta: '0' }), row('unknown', { dst_addr: 'unknown' })],
      { coverage: { state: 'partial' } }
    );
  return { focus, peer, range, row, input, mixed, many, empty, partial };
})();
if (typeof module !== 'undefined') module.exports = Fixtures;
