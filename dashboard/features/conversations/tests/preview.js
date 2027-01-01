'use strict';
// Only this offline harness supplies synthetic rows.
const preview = (() => {
  const chooser = document.querySelector('#fixture');
  const handoff = FlowHandoff.create();
  let data, pivot;
  const api = {
    async status() {
      return { ok: true, data: { capabilities: { flows: 'available' } } };
    },
    async flows({ cursor = 0, limit }) {
      const start = Number(cursor),
        end = start + limit;
      return {
        ok: true,
        data: {
          flows: data.rows.slice(start, end),
          coverage: data.coverage,
          next_cursor: end < data.rows.length ? String(end) : null
        }
      };
    }
  };
  const page = FlowConversations.create(document.querySelector('#feature'), {
    api,
    handoff,
    investigate: (q) => {
      pivot = q;
      document.querySelector('[role=status]').textContent =
        'Preview only. Flows would open a broader search for ' + q.filter.address[0] + '.';
      return true;
    }
  });
  function refresh() {
    page.leave(); // Each fixture replaces the dataset, even for the same endpoint and range.
    data = Fixtures[chooser.value]();
    handoff.set({ device: data.focus }, { replace: true });
    page.draw({ minutes: 60 }, Date.parse(data.range.to_utc) / 60000);
  }
  chooser.onchange = refresh;
  refresh();
  return { api, handoff, page, refresh, getPivot: () => pivot };
})();
