// Shows made-up answers. Makes no requests. Tests replace the reader through window.previewRead.
(() => {
  'use strict';
  const pick = document.getElementById('case');
  const NAMES = { no_answers: 'Flow: Blockinator today', timeline: 'Address: Blockinator today', timeline_cut: 'Address: cut off, with a gap', timeline_empty: 'Address: no lookups', client_unknown: 'Flow: address not confirmed', reassigned: 'Flow: address changed device',
    incomplete: 'Flow: history cut off', none: 'Flow: no lookups', blocked_only: 'Flow: only blocked', time_unknown: 'Flow: no start time', unmatched: 'Flow: invented answers, no match', ambiguous: 'Flow: invented answers, several match', consistent: 'Flow: invented answers, one matches',
    no_source: 'No source', unavailable: 'Source fails', disabled: 'Switched off', forbidden: 'Not an administrator', signed_out: 'Signed out' };
  for (const [value, text] of Object.entries(NAMES)) { const o = document.createElement('option'); o.value = value; o.textContent = text; pick.append(o); }
  window.view = FlowDNS.create(document.getElementById('dns'), { read: window.previewRead ?? (async r => ANSWERS[r.name] ?? { state: r.name }) });
  pick.addEventListener('change', () => view.show({ name: pick.value }));
  view.show({ name: pick.value });
})();
