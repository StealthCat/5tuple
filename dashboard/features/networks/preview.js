// Replays the synthetic case matrix through the page. Makes no requests. Tests replace parts through window.preview*.
(() => {
  'use strict';
  const M = NetworkMatrix, answer = data => Promise.resolve({ ok: true, data }), end = Date.parse(M.response.range.to_utc) / 60000;
  const api = { status: () => answer({ capabilities: { flows: 'available' } }), flows: () => answer(M.response) };
  window.handoff = FlowHandoff.create();
  window.page = FlowNetworksPage.create(document.getElementById('networks'), { api: window.previewApi?.(api) ?? api, handoff, networks: window.previewList ?? M.text,
    links: { signin: '#signin' }, investigate: p => { window.opened = p; } });
  window.show = (minutes = 60, at = null) => { handoff.restore(); page.draw({ minutes, end: at }, at ?? end); };
  window.addEventListener('hashchange', () => { const v = FlowView.parse(location.hash); show(v.minutes, v.end); });
  show();
})();
