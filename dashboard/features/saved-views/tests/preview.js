// Synthetic host for the standalone browser test. No network routes.
'use strict';
const handoff = FlowHandoff.create();
const defaults = () => ({ minutes: 60, end_utc: null, shown_end_utc: '2026-12-01T14:00:00Z',
  filter: {}, columns: ['observed_utc', 'src_addr', 'dst_addr', 'bytes_delta'] });
let epoch = 1;
let selection = { ...defaults(), filter: { address: ['192.0.2.0/24'], vlan: [0] } };
const label = document.querySelector('#selection');
function describe() {
  label.textContent = selection.minutes + ' minutes · ' + Object.keys(selection.filter || {}).length +
    ' filters · ' + selection.columns.length + ' columns';
}
describe();
const ok = data => ({ ok: true, data });
const now = '2026-12-01T14:00:20Z';
let held = null, lastSignal;
const api = {
  status: async () => ok({ capabilities: { flows: 'available' }, now_utc: now }),
  async flows({ range, filter }, signal) {
    lastSignal = signal;
    if (held) { const blocked = held; held = null; await blocked; }
    const current = range.to_utc.startsWith('2026-12-01T14');
    return ok({ coverage: { state: 'complete', gaps: [], reasons: [] },
      totals: { records: current ? '15300' : '12000' }, sampling: { state: 'unresolved' } });
  }
};
const panel = SavedViews.create(document.getElementById('panel'), {
  session: () => epoch, handoff, api, service: command => window.fixtureCommand(command),
  capture: () => structuredClone(selection),
  apply(view, interval) {
    selection = { ...view, shown_end_utc: interval.to_utc };
    describe();
  },
  reset() { selection = defaults(); describe(); }
});
panel.start();
